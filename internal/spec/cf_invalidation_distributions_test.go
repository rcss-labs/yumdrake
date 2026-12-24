package spec

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const (
	distE1 = "arn:aws:cloudfront::111111111111:distribution/E1"
	distE2 = "arn:aws:cloudfront::111111111111:distribution/E2"
)

func invalidationStep(extra string) string {
	return "  - {name: a, use: cf-invalidation, group: site, " + extra + "}\n"
}

func TestCFInvalidationParsesADistributionList(t *testing.T) {
	step := invalidationStep(`distributions: ["` + distE1 + `", "` + distE2 + `"], paths: [/a]`)
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, step)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	got := job.Steps[0]
	if got.Distribution != "" || !reflect.DeepEqual(got.Distributions, []string{distE1, distE2}) {
		t.Errorf("step = %+v", got)
	}
	if !reflect.DeepEqual(got.InvalidationDistributions(), []string{distE1, distE2}) {
		t.Errorf("InvalidationDistributions = %v", got.InvalidationDistributions())
	}
}

func TestCFInvalidationDistributionsRefusals(t *testing.T) {
	var many []string
	for i := 0; i <= maxListEntries; i++ {
		many = append(many, fmt.Sprintf("arn:aws:cloudfront::111111111111:distribution/E%d", i))
	}
	cases := []struct{ name, fields, fragment string }{
		{"neither", "paths: [/a]", `missing required field "distribution"`},
		{"neither mentions the list", "paths: [/a]", "distributions"},
		{"both", `distribution: "` + distE1 + `", distributions: ["` + distE2 + `"]`, "not both"},
		{"empty list", "distributions: []", "distributions must not be empty"},
		{"not a list", "distributions: " + distE1, "distributions must be a list"},
		{"too many", `distributions: ["` + strings.Join(many, `", "`) + `"]`, "distributions has 101 entries, at most 100 are allowed"},
		{"entry not an arn", `distributions: ["` + distE1 + `", E2]`, `distributions[1] "E2" is invalid`},
		{"input in the account of an entry", `distributions: ["` + distE1 + `", "arn:aws:cloudfront::{input.reason}:distribution/E2"]`, "an account cannot depend on an input"},
		{"run in the account of an entry", `distributions: ["` + distE1 + `", "arn:aws:cloudfront::{run}:distribution/E2"]`, "an account cannot depend on {run}"},
		{"same arn twice", `distributions: ["` + distE1 + `", "` + distE1 + `"]`, `distributions[1] "` + distE1 + `" is listed twice`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(withInputs("  reason: {type: text, required: true}\n", siteGroup, invalidationStep(tc.fields))))
			expectProblem(t, problems, tc.fragment)
		})
	}
	t.Run("an entry's own line", func(t *testing.T) {
		steps := "  - name: a\n    use: cf-invalidation\n    group: site\n    distributions:\n      - \"" + distE1 + "\"\n      - E2\n"
		_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
		expectProblem(t, problems, `distributions[1] "E2" is invalid`)
		if problems[0].Line != 18 {
			t.Errorf("problem line = %d, want the entry's line 18 (%v)", problems[0].Line, problems)
		}
	})
	t.Run("on cf-origin", func(t *testing.T) {
		step := "  - {name: a, use: cf-origin, group: site, distribution: \"" + distE1 + "\", distributions: [\"" + distE2 + "\"], behaviour: default, origin: green}\n"
		_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, step)))
		expectProblem(t, problems, "distributions is only allowed on cf-invalidation")
	})
	t.Run("cf-origin still needs distribution", func(t *testing.T) {
		_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, "  - {name: a, use: cf-origin, group: site, behaviour: default, origin: green}\n")))
		expectProblem(t, problems, `missing required field "distribution"`)
		if strings.Contains(problemsText(problems), "distributions") {
			t.Errorf("the cf-origin message must not mention distributions: %v", problems)
		}
	})
}

func TestCFInvalidationFillsInEveryEntryWithoutSharingTheList(t *testing.T) {
	step := Step{Use: "cf-invalidation", Distributions: []string{
		"arn:aws:cloudfront::{account}:distribution/{first}",
		"arn:aws:cloudfront::{account}:distribution/{second}",
	}}
	if !step.UsesPlaceholder("second") {
		t.Error("every entry must be a template field")
	}
	one, err := step.Expand(map[string]string{"account": "111111111111", "first": "E1", "second": "E2"})
	if err != nil {
		t.Fatal(err)
	}
	two, err := step.Expand(map[string]string{"account": "222222222222", "first": "E3", "second": "E4"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(one.Distributions, []string{distE1, distE2}) {
		t.Errorf("first service = %v", one.Distributions)
	}
	if want := []string{"arn:aws:cloudfront::222222222222:distribution/E3", "arn:aws:cloudfront::222222222222:distribution/E4"}; !reflect.DeepEqual(two.Distributions, want) {
		t.Errorf("second service = %v, want %v", two.Distributions, want)
	}
	if step.Distributions[0] != "arn:aws:cloudfront::{account}:distribution/{first}" {
		t.Errorf("expanding wrote into the shared step: %v", step.Distributions)
	}
	if _, err := step.Expand(map[string]string{"account": "111111111111", "first": "E1"}); err == nil || !strings.Contains(err.Error(), "distributions[1]") {
		t.Errorf("a missing value must name distributions[1], got %v", err)
	}
}

func TestCheckExpandedCatchesEntriesThatResolveToTheSameDistribution(t *testing.T) {
	step := Step{Use: "cf-invalidation", Distributions: []string{distE1, "arn:aws:cloudfront::111111111111:distribution/{id}"}}
	same, err := step.Expand(map[string]string{"id": "E1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(same.CheckExpanded(), "\n"); !strings.Contains(got, "is listed twice once the placeholders are filled in") {
		t.Errorf("CheckExpanded = %q", got)
	}
	bad, _ := step.Expand(map[string]string{"id": "not an id"})
	if got := strings.Join(bad.CheckExpanded(), "\n"); !strings.Contains(got, `distributions[1] "arn:aws:cloudfront::111111111111:distribution/not an id" is not a CloudFront distribution ARN`) {
		t.Errorf("CheckExpanded = %q", got)
	}
	distinct, _ := step.Expand(map[string]string{"id": "E2"})
	if got := distinct.CheckExpanded(); len(got) != 0 {
		t.Errorf("CheckExpanded = %v", got)
	}
}

// Safety: every account in the list counts, or a run could change an account
// the cross-account approval never saw.
func TestEveryDistributionAccountCountsAsChanged(t *testing.T) {
	step := Step{Use: "cf-invalidation", Distributions: []string{
		distE1, "arn:aws:cloudfront::222222222222:distribution/E2", "arn:aws:cloudfront::222222222222:distribution/E3", "arn:aws:cloudfront::333333333333:distribution/E4",
	}}
	if got, want := step.ChangedAccounts(), []string{"111111111111", "222222222222", "333333333333"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ChangedAccounts = %v, want %v", got, want)
	}
	want := map[string]string{
		"distributions[0]": "111111111111", "distributions[1]": "222222222222",
		"distributions[2]": "222222222222", "distributions[3]": "333333333333",
	}
	if got := step.AccountFields(); !reflect.DeepEqual(got, want) {
		t.Errorf("AccountFields = %v, want %v", got, want)
	}
	single := Step{Use: "cf-invalidation", Distribution: distE1}
	if got := single.AccountFields(); !reflect.DeepEqual(got, map[string]string{"distribution": "111111111111"}) {
		t.Errorf("single AccountFields = %v", got)
	}
}

func TestASecondDistributionInAnotherAccountNeedsTheCrossAccountApproval(t *testing.T) {
	inv := foreignInventory(t)
	steps := "  - {name: s, use: cf-invalidation, group: g, distributions: [\"" + distE1 + "\", \"arn:aws:cloudfront::222222222222:distribution/E2\"]}\n"

	expectProblem(t, ValidateJob(foreignJob(t, "[dev]", siteOnly, steps), inv), `step "s" changes AWS account 222222222222`)

	dev1, _ := inv.Environment("dev-1")
	got, err := ForeignChanges(foreignJob(t, "[dev, prod]", siteOnly, steps), inv, dev1, []ChosenService{{Group: "g", Service: "site"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Account != "222222222222" || !reflect.DeepEqual(got[0].Steps, []string{"s"}) {
		t.Errorf("ForeignChanges = %+v, want account 222222222222 changed by step s", got)
	}
}

func TestASecondDistributionInAnUnknownAccountIsRefused(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	steps := invalidationStep(`distributions: ["` + distE1 + `", "arn:aws:cloudfront::999999999999:distribution/E2"]`)
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), "999999999999")
}
