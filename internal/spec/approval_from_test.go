package spec

import (
	"slices"
	"testing"
)

// approvalJobYAML is a job with one verify step and the approval block given.
func approvalJobYAML(block string) string {
	return jobYAML(siteGroup, verifyStepYAML) + "approval:\n  when: {labels: [dev, prod]}\n" + block
}

func TestApprovalFromMapping(t *testing.T) {
	job, problems := ParseJob("jobs/release.yaml", []byte(approvalJobYAML("  from: {groups: [SRE], users: [Alice@Example.org]}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if job.Approval == nil || len(job.Approval.From) != 1 {
		t.Fatalf("approval.from = %+v, want one entry", job.Approval)
	}
	entry := job.Approval.From[0]
	if len(entry.Labels) != 0 || !slices.Equal(entry.Groups, []string{"SRE"}) || !slices.Equal(entry.Users, []string{"alice@example.org"}) {
		t.Errorf("entry = %+v, want every label and the named approvers", entry)
	}
}

func TestApprovalFromPerLabel(t *testing.T) {
	block := "  from:\n    - {labels: [prod], groups: [SRE]}\n    - {labels: [dev], users: [bob@example.org]}\n"
	job, problems := ParseJob("jobs/release.yaml", []byte(approvalJobYAML(block)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if len(job.Approval.From) != 2 {
		t.Fatalf("approval.from = %+v, want two entries", job.Approval.From)
	}
	prod, dev := job.Approval.From[0], job.Approval.From[1]
	if !slices.Equal(prod.Labels, []string{"prod"}) || !slices.Equal(prod.Groups, []string{"SRE"}) {
		t.Errorf("first entry = %+v", prod)
	}
	if !slices.Equal(dev.Labels, []string{"dev"}) || !slices.Equal(dev.Users, []string{"bob@example.org"}) {
		t.Errorf("second entry = %+v", dev)
	}
	if got := problemsOf(t, approvalJobYAML(block)); len(got) > 0 {
		t.Errorf("valid per-label approval.from: %v", got)
	}
}

func TestApprovalFromRefusals(t *testing.T) {
	cases := map[string]struct{ block, want string }{
		"label not in when": {
			"  from:\n    - {labels: [staging], groups: [SRE]}\n",
			`approval.from labels contains "staging", which is not in approval.when.labels`,
		},
		"label twice": {
			"  from:\n    - {labels: [prod], groups: [SRE]}\n    - {labels: [prod], users: [bob@example.org]}\n",
			`approval.from names label "prod" twice`,
		},
		"entry without labels": {
			"  from:\n    - {groups: [SRE]}\n",
			`missing required field "labels"`,
		},
		"entry with only labels": {
			"  from:\n    - {labels: [prod]}\n",
			"approval.from entry must name groups or users",
		},
		"entry with empty labels": {
			"  from:\n    - {labels: [], groups: [SRE]}\n",
			"must not be empty",
		},
		"unknown key": {
			"  from:\n    - {labels: [prod], groups: [SRE], people: [bob]}\n",
			`unknown field "people"`,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			expectProblem(t, problemsOf(t, approvalJobYAML(c.block)), c.want)
		})
	}
}

func problemsOf(t *testing.T, text string) Problems {
	t.Helper()
	_, problems := ParseJob("jobs/release.yaml", []byte(text))
	if len(problems) == 0 {
		job, _ := ParseJob("jobs/release.yaml", []byte(text))
		problems = ValidateJob(job, genericInventory(t, apiService, siteService))
	}
	return problems
}
