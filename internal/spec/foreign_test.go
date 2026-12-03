package spec

import (
	"reflect"
	"strings"
	"testing"
)

const foreignAccounts = `apiVersion: yumdrake/v1
kind: Accounts
accounts:
  - aws_account: "111111111111"
    environments:
      - name: dev-1
        label: dev
      - name: dev-2
        label: dev
  - aws_account: "222222222222"
    environments:
      - name: prod-1
        label: prod
      - name: prod-2
        label: prod
`

const foreignSite = `apiVersion: yumdrake/v1
kind: Service
name: site
environments:
  dev-1:
    vars: {bucket: site-dev, target: "111111111111"}
  dev-2:
    vars: {bucket: site-dev2, target: "222222222222"}
  prod-1:
    vars: {bucket: site-prod, target: "222222222222"}
  prod-2:
    vars: {bucket: site-prod2, target: "222222222222"}
`

const foreignDocs = `apiVersion: yumdrake/v1
kind: Service
name: docs
environments:
  dev-1:
    vars: {bucket: docs-dev, target: "111111111111"}
  dev-2:
    vars: {bucket: docs-dev2, target: "111111111111"}
  prod-1:
    vars: {bucket: docs-prod, target: "222222222222"}
  prod-2:
    vars: {bucket: docs-prod2, target: "222222222222"}
`

func foreignInventory(t *testing.T) Inventory {
	t.Helper()
	envs, problems := ParseAccounts("accounts.yaml", []byte(foreignAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	var services []Service
	for name, text := range map[string]string{"site": foreignSite, "docs": foreignDocs} {
		service, problems := ParseService("services/"+name+".yaml", []byte(text))
		if len(problems) > 0 {
			t.Fatalf("service %s: %v", name, problems)
		}
		services = append(services, service)
	}
	inv, problems := BuildInventory("accounts.yaml", envs, services)
	if len(problems) > 0 {
		t.Fatalf("inventory: %v", problems)
	}
	return inv
}

func foreignJob(t *testing.T, labels, groups, steps string) Job {
	t.Helper()
	text := "apiVersion: yumdrake/v1\nkind: Job\njob: pages\ntitle: Pages\nfolder: Web\nenvironment:\n  labels: " + labels + "\ngroups:\n" + groups + "\nsteps:\n" + steps
	job, problems := ParseJob("jobs/pages.yaml", []byte(text))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	return job
}

const siteOnly = "  g:\n    services: [site]\n"

func TestChangingAnotherAccountNeedsTheJobToRunThere(t *testing.T) {
	inv := foreignInventory(t)
	const del = "  - {name: wipe, use: s3-action, do: delete, group: g, target: \"s3://b-x/y/\", account: \"222222222222\"}\n"
	const msg = `step "wipe" changes AWS account 222222222222, but the job may not run in any environment of that account (its labels are dev)`

	job := foreignJob(t, "[dev]", siteOnly, del)
	problems := ValidateJob(job, inv)
	expectProblem(t, problems, msg)
	if got := problems[0].Line; got != 13 {
		t.Errorf("problem line = %d, want the step's line 13 (%v)", got, problems)
	}

	if problems := ValidateJob(foreignJob(t, "[dev, prod]", siteOnly, del), inv); len(problems) > 0 {
		t.Errorf("a job that may run in the account is valid, got %v", problems)
	}
}

func TestReadingFromAnotherAccountIsFree(t *testing.T) {
	inv := foreignInventory(t)
	steps := "  - {name: fetch, use: s3-action, do: get, group: g, from: \"s3://b-x/k\", to: dist, from_account: \"222222222222\"}\n"
	if problems := ValidateJob(foreignJob(t, "[dev]", siteOnly, steps), inv); len(problems) > 0 {
		t.Errorf("a get from another account is valid, got %v", problems)
	}
}

func TestAnAccountThatIsTheEnvironmentsOwnIsNotForeign(t *testing.T) {
	inv := foreignInventory(t)
	for _, account := range []string{`"{account}"`, `"{target}"`} {
		steps := "  - {name: wipe, use: s3-action, do: delete, group: g, target: \"s3://{bucket}/y/\", account: " + account + "}\n"
		job := foreignJob(t, "[dev]", "  g:\n    services: [docs]\n", steps)
		if problems := ValidateJob(job, inv); len(problems) > 0 {
			t.Errorf("account %s resolving to the environment's own account is valid, got %v", account, problems)
		}
	}
}

func TestAVarForeignInOneEnvironmentOnlyNamesThatEnvironment(t *testing.T) {
	inv := foreignInventory(t)
	steps := "  - {name: wipe, use: s3-action, do: delete, group: g, target: \"s3://{bucket}/y/\", account: \"{target}\"}\n"
	problems := ValidateJob(foreignJob(t, "[dev]", siteOnly, steps), inv)
	expectProblem(t, problems, `step "wipe" changes AWS account 222222222222`)
	text := problemsText(problems)
	if !strings.Contains(text, "dev-2") || strings.Contains(text, "dev-1") {
		t.Errorf("the problem should name dev-2 only, got:\n%s", text)
	}
}

func TestEveryChangingActionCountsAsAChange(t *testing.T) {
	inv := foreignInventory(t)
	steps := map[string]string{
		"put":     "  - {name: s, use: s3-action, do: put, group: g, from: dist, to: \"s3://{bucket}/k\", to_account: \"222222222222\"}\n",
		"publish": "  - {name: s, use: s3-publish, group: g, from: dist, to: \"s3://{bucket}/site/\", to_account: \"222222222222\"}\n",
		"cf":      "  - {name: s, use: cf-invalidation, group: g, distribution: \"arn:aws:cloudfront::222222222222:distribution/E1\", paths: [\"/*\"]}\n",
	}
	prelude := "  - {name: w, use: s3-action, do: get, group: g, from: \"s3://b-x/k\", to: dist}\n"
	for name, step := range steps {
		t.Run(name, func(t *testing.T) {
			job := foreignJob(t, "[dev]", siteOnly, prelude+strings.Replace(step, "}\n", ", needs: [w]}\n", 1))
			expectProblem(t, ValidateJob(job, inv), `step "s" changes AWS account 222222222222`)
		})
	}
}

func TestForeignChangesListsEnvironmentsOfTheAccountTheJobMayRunIn(t *testing.T) {
	inv := foreignInventory(t)
	steps := "  - {name: wipe, use: s3-action, do: delete, group: g, target: \"s3://{bucket}/y/\", account: \"{target}\"}\n" +
		"  - {name: wipe-docs, use: s3-action, do: delete, group: h, target: \"s3://{bucket}/z/\", account: \"{target}\"}\n"
	job := foreignJob(t, "[dev, prod]", "  g:\n    services: [site]\n  h:\n    services: [docs]\n", steps)
	dev1, _ := inv.Environment("dev-1")

	got, err := ForeignChanges(job, inv, dev1, []ChosenService{{Group: "g", Service: "site"}})
	if err != nil {
		t.Fatal(err)
	}
	// site in dev-1 has the account of its own environment: nothing foreign.
	if len(got) != 0 {
		t.Fatalf("site in dev-1 changes only its own account, got %+v", got)
	}

	dev2, _ := inv.Environment("dev-2")
	got, err = ForeignChanges(job, inv, dev2, []ChosenService{{Group: "g", Service: "site"}, {Group: "h", Service: "docs"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []ForeignChange{{
		Account: "222222222222", Steps: []string{"wipe"},
		Environments: []ForeignEnvironment{{Name: "prod-1", Label: "prod"}, {Name: "prod-2", Label: "prod"}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ForeignChanges = %+v, want %+v", got, want)
	}

	// Only selected services count: group g's step is foreign, but only group h is selected.
	got, err = ForeignChanges(job, inv, dev2, []ChosenService{{Group: "h", Service: "docs"}})
	if err != nil || len(got) != 0 {
		t.Errorf("an unselected group's step must not count, got %+v, %v", got, err)
	}
}

// Review focus 4: a step skipped for a service by its when changes no account.
func TestForeignChangesLeavesOutAStepSkippedByItsWhen(t *testing.T) {
	inv := foreignInventory(t)
	dev2, _ := inv.Environment("dev-2")
	step := func(when string) string {
		return "  - {name: wipe, use: s3-action, do: delete, group: g, target: \"s3://{bucket}/y/\", account: \"{target}\", when: '" + when + "'}\n"
	}
	chosen := []ChosenService{{Group: "g", Service: "site"}}

	got, err := ForeignChanges(foreignJob(t, "[dev, prod]", siteOnly, step(`{label} == "prod"`)), inv, dev2, chosen)
	if err != nil || len(got) != 0 {
		t.Errorf("a skipped step changes no account, got %+v, %v", got, err)
	}
	got, err = ForeignChanges(foreignJob(t, "[dev, prod]", siteOnly, step(`{label} == "dev"`)), inv, dev2, chosen)
	if err != nil || len(got) != 1 || got[0].Account != "222222222222" {
		t.Errorf("a step that runs still changes its account, got %+v, %v", got, err)
	}
}
