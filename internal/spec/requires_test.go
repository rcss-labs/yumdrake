package spec

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// requiresJob is a job file (job id frontend) whose requires block is the text given.
func requiresJob(block string) string {
	return jobYAML(siteGroup, "  - {name: build, use: verify, group: site, url: \"https://example.org\"}\n") +
		"requires:\n" + block
}

func TestParseWithin(t *testing.T) {
	good := map[string]time.Duration{
		"1h":    time.Hour,
		"12h":   12 * time.Hour,
		"7d":    7 * 24 * time.Hour,
		"365d":  365 * 24 * time.Hour,
		"8760h": 365 * 24 * time.Hour,
	}
	for text, want := range good {
		if got, ok := parseWithin(text); !ok || got != want {
			t.Errorf("parseWithin(%q) = %v, %v; want %v", text, got, ok, want)
		}
	}
	for _, text := range []string{"", "0h", "0d", "366d", "8761h", "7", "d", "7 d", "7 days", "1.5h", "-1h", "07d", "1w", "30m", "7D", "+7d"} {
		if _, ok := parseWithin(text); ok {
			t.Errorf("parseWithin(%q) was accepted", text)
		}
	}
}

func TestRequiresParseValid(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(requiresJob(`  - job: deploy-backends
    label: staging
    when: {labels: [prod]}
    within: 7d
  - job: backup-db
    environment: prod-01
    when: {labels: [dev, prod]}
    same_version: false
    within: 1h
`)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if len(job.Requires) != 2 {
		t.Fatalf("requires = %+v", job.Requires)
	}
	first, second := job.Requires[0], job.Requires[1]
	if first.Job != "deploy-backends" || first.Label != "staging" || first.Environment != "" || !first.SameVersion ||
		first.Within != 7*24*time.Hour || first.WithinText != "7d" || first.Line == 0 || strings.Join(first.WhenLabels, ",") != "prod" {
		t.Errorf("first = %+v", first)
	}
	if second.Environment != "prod-01" || second.Label != "" || second.SameVersion || second.Within != time.Hour || second.Target() != "prod-01" {
		t.Errorf("second = %+v", second)
	}
	if first.Target() != "staging" {
		t.Errorf("target = %q", first.Target())
	}
	if got := job.RequiresFor("prod"); len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Errorf("RequiresFor(prod) = %v", got)
	}
	if got := job.RequiresFor("dev"); len(got) != 1 || got[0] != 1 {
		t.Errorf("RequiresFor(dev) = %v", got)
	}
	if got := job.RequiresFor("staging"); len(got) != 0 {
		t.Errorf("RequiresFor(staging) = %v", got)
	}
}

func TestRequiresParseSameVersionWithoutWithinIsUnlimited(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(requiresJob("  - {job: deploy-backends, label: staging, when: {labels: [prod]}}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if len(job.Requires) != 1 {
		t.Fatalf("requires = %+v", job.Requires)
	}
	if entry := job.Requires[0]; !entry.SameVersion || entry.Within != 0 || entry.WithinText != "" {
		t.Errorf("entry = %+v", entry)
	}
}

func TestRequiresParseRefusals(t *testing.T) {
	entry := func(extra string) string {
		return "  - {job: deploy-backends, when: {labels: [prod]}" + extra + "}\n"
	}
	cases := map[string]struct{ block, want string }{
		"six entries": {
			strings.Repeat(entry(", label: staging"), 6),
			"requires: at most 5 entries",
		},
		"both label and environment": {
			entry(", label: staging, environment: stg-01"),
			"requires[0]: write label or environment, not both",
		},
		"neither": {
			entry(""),
			"requires[0]: label or environment is required",
		},
		"no when": {
			"  - {job: deploy-backends, label: staging}\n",
			"requires[0].when.labels is required: say which runs of this job the rule is for",
		},
		"when without labels": {
			"  - {job: deploy-backends, label: staging, when: {}}\n",
			"requires[0].when.labels is required: say which runs of this job the rule is for",
		},
		"empty when labels": {
			"  - {job: deploy-backends, label: staging, when: {labels: []}}\n",
			"requires[0].when.labels is required: say which runs of this job the rule is for",
		},
		"no job": {
			"  - {label: staging, when: {labels: [prod]}}\n",
			`missing required field "job"`,
		},
		"job placeholder": {
			`  - {job: "{env}", label: staging, when: {labels: [prod]}}` + "\n",
			"must be written out",
		},
		"label placeholder": {
			`  - {job: deploy-backends, label: "{env}", when: {labels: [prod]}}` + "\n",
			"requires[0].label",
		},
		"environment placeholder": {
			`  - {job: deploy-backends, environment: "{env}", when: {labels: [prod]}}` + "\n",
			"requires[0].environment",
		},
		"within words": {
			entry(`, label: staging, within: "7 days"`),
			`requires[0].within "7 days" is not a time such as 12h or 7d (1h to 365d)`,
		},
		"within too long": {
			entry(", label: staging, within: 366d"),
			`requires[0].within "366d" is not a time such as 12h or 7d (1h to 365d)`,
		},
		"within minutes": {
			entry(", label: staging, within: 30m"),
			`requires[0].within "30m" is not a time such as 12h or 7d (1h to 365d)`,
		},
		"within needed without same_version": {
			entry(", label: staging, same_version: false"),
			"requires[0]: within is required when same_version is false",
		},
		"same_version not a boolean": {
			entry(", label: staging, same_version: maybe"),
			"requires[0].same_version must be a boolean",
		},
		"repeat": {
			entry(", label: staging") + entry(", label: staging, within: 1d"),
			"requires[1] repeats requires[0]",
		},
		"self through label": {
			"  - {job: frontend, label: staging, when: {labels: [staging]}}\n",
			"requires[0] asks for a run in staging before a run in staging; it could never start",
		},
		"unknown field": {
			entry(", label: staging, soak: 2h"),
			`unknown field "soak" in`,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(requiresJob(c.block)))
			expectProblem(t, problems, c.want)
		})
	}
}

func TestRequiresParseNotARepeatWhenTargetsOrLabelsDiffer(t *testing.T) {
	_, problems := ParseJob("jobs/frontend.yaml", []byte(requiresJob(`  - {job: deploy-backends, label: staging, when: {labels: [dev]}}
  - {job: deploy-backends, label: staging, when: {labels: [prod]}}
  - {job: deploy-backends, environment: stg-01, when: {labels: [prod]}}
  - {job: other, label: staging, when: {labels: [prod]}}
`)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
}

func TestRequiresParseSelfIsFineWhenWhenLabelsDoNotContainTarget(t *testing.T) {
	_, problems := ParseJob("jobs/frontend.yaml", []byte(requiresJob("  - {job: frontend, label: dev, when: {labels: [prod]}}\n")))
	if len(problems) > 0 {
		t.Fatalf("promotion inside the same job is allowed: %v", problems)
	}
}

func TestRequiresAbsentFromJobWithoutBlock(t *testing.T) {
	job, problems := ParseJob(testJobFile, readFixture(t, "valid/jobs/deploy-backend.yaml"))
	if len(problems) > 0 || len(job.Requires) != 0 {
		t.Fatalf("job = %+v, problems = %v", job.Requires, problems)
	}
}

const ownJobID = "deploy-backend" // the job of the valid fixture

// requiresFixture is the valid fixture job with the entries given.
func requiresFixture(t *testing.T, entries ...Requirement) (Job, Inventory) {
	t.Helper()
	job, inv := validJobAndInventory(t)
	job.Requires = entries
	return job, inv
}

func TestRequiresValidateAcceptsSelfPromotion(t *testing.T) {
	job, inv := requiresFixture(t, Requirement{Job: ownJobID, Label: "preprod", WhenLabels: []string{"prod"}, SameVersion: true})
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	job.Requires[0] = Requirement{Job: ownJobID, Environment: "preprod-01", WhenLabels: []string{"prod"}, SameVersion: true, Within: time.Hour, WithinText: "1h"}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

func TestRequiresValidateRefusals(t *testing.T) {
	cases := map[string]struct {
		entry Requirement
		want  string
	}{
		"when label not offered": {
			Requirement{Job: ownJobID, Label: "preprod", WhenLabels: []string{"staging"}, SameVersion: true},
			`requires[0].when.labels contains "staging", which is not in environment.labels`,
		},
		"label not offered by the job itself": {
			Requirement{Job: ownJobID, Label: "staging", WhenLabels: []string{"prod"}, SameVersion: true},
			`requires[0].label "staging" is not a label of job deploy-backend`,
		},
		"environment not in the inventory": {
			Requirement{Job: ownJobID, Environment: "stg-01", WhenLabels: []string{"prod"}, SameVersion: true},
			`requires[0].environment "stg-01" is not an environment job deploy-backend can run in`,
		},
		"self through the label of an environment": {
			Requirement{Job: ownJobID, Environment: "prod-01", WhenLabels: []string{"prod"}, SameVersion: true},
			"requires[0] asks for a run in prod before a run in prod; it could never start",
		},
		"environment missing from the inventory, other job": {
			Requirement{Job: "other", Environment: "stg-01", WhenLabels: []string{"prod"}, SameVersion: true},
			`requires[0].environment "stg-01"`,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			job, inv := requiresFixture(t, c.entry)
			problems := ValidateJob(job, inv)
			expectProblem(t, problems, c.want)
			for _, problem := range problems {
				if problem.OtherJob {
					t.Errorf("an in-file requires problem must not be marked OtherJob: %+v", problem)
				}
			}
		})
	}
}

func TestRequiresValidateSameVersionNeedsAVersionGroup(t *testing.T) {
	job, inv := requiresFixture(t, Requirement{Job: ownJobID, Label: "preprod", WhenLabels: []string{"prod"}, SameVersion: true})
	job.Steps = nil // no step is left that needs a version
	for _, group := range job.Groups {
		if job.GroupNeedsVersion(group.ID) {
			t.Fatalf("group %q still needs a version", group.ID)
		}
	}
	expectProblem(t, ValidateJob(job, inv), "requires[0]: same_version needs a group with a version; write same_version: false and within")
}

func TestRequiresValidateSameVersionFalseNeedsNoVersionGroup(t *testing.T) {
	job, inv := requiresFixture(t, Requirement{Job: ownJobID, Label: "preprod", WhenLabels: []string{"prod"}, SameVersion: false, Within: time.Hour, WithinText: "1h"})
	job.Steps = nil
	for _, problem := range ValidateJob(job, inv) {
		if strings.Contains(problem.Message, "same_version") {
			t.Errorf("unexpected: %v", problem)
		}
	}
}

func TestRequiresValidateLeavesOtherJobsToCheckRequires(t *testing.T) {
	job, inv := requiresFixture(t, Requirement{Job: "deploy-frontends", Label: "staging", WhenLabels: []string{"prod"}, SameVersion: true})
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Fatalf("an entry for another job is judged by CheckRequires: %v", problems)
	}
}

func TestCheckRequires(t *testing.T) {
	job, inv := requiresFixture(t)
	other := Job{ID: "deploy-frontends", Labels: []string{"dev", "staging"}}
	staging := Inventory{Environments: append(append([]Environment(nil), inv.Environments...), Environment{Name: "stg-01", Label: "staging"})}

	cases := map[string]struct {
		entry Requirement
		want  string
	}{
		"job not in the repository": {
			Requirement{Job: "x", Label: "staging", WhenLabels: []string{"prod"}, SameVersion: true, Line: 7},
			`requires[0].job "x" is not a job in this repository`,
		},
		"label not offered": {
			Requirement{Job: "deploy-frontends", Label: "prod", WhenLabels: []string{"prod"}, SameVersion: true, Line: 7},
			`requires[0].label "prod" is not a label of job deploy-frontends`,
		},
		"environment not in the inventory": {
			Requirement{Job: "deploy-frontends", Environment: "stg-09", WhenLabels: []string{"prod"}, SameVersion: true, Line: 7},
			`requires[0].environment "stg-09" is not an environment job deploy-frontends can run in`,
		},
		"environment label not offered": {
			Requirement{Job: "deploy-frontends", Environment: "prod-01", WhenLabels: []string{"prod"}, SameVersion: true, Line: 7},
			`requires[0].environment "prod-01" is not an environment job deploy-frontends can run in`,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			j := job
			j.Requires = []Requirement{c.entry}
			problems := CheckRequires(j, map[string]Job{j.ID: j, other.ID: other}, staging)
			expectProblem(t, problems, c.want)
			for _, problem := range problems {
				if !problem.OtherJob || problem.File != j.File || problem.Line != 7 {
					t.Errorf("problem = %+v, want OtherJob, file %q, line 7", problem, j.File)
				}
			}
		})
	}

	t.Run("accepts valid entries and leaves the job itself to ValidateJob", func(t *testing.T) {
		j := job
		j.Requires = []Requirement{
			{Job: "deploy-frontends", Label: "staging", WhenLabels: []string{"prod"}, SameVersion: true},
			{Job: "deploy-frontends", Environment: "stg-01", WhenLabels: []string{"dev"}, SameVersion: true},
			{Job: j.ID, Label: "not-judged-here", WhenLabels: []string{"prod"}, SameVersion: true},
		}
		if problems := CheckRequires(j, map[string]Job{j.ID: j, other.ID: other}, staging); len(problems) > 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
	})
}

func TestRequiresJSONRoundTrip(t *testing.T) {
	job, _ := requiresFixture(t, Requirement{Job: "a", Label: "staging", WhenLabels: []string{"prod"}, SameVersion: true, Within: 48 * time.Hour, WithinText: "2d", Line: 3})
	data, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	var back Job
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Requires) != 1 || back.Requires[0].Within != 48*time.Hour || back.Requires[0].WithinText != "2d" || !back.Requires[0].SameVersion {
		t.Errorf("round trip = %+v", back.Requires)
	}
}
