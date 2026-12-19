package spec

import (
	"slices"
	"strings"
	"testing"
)

// withApproveSteps lets the parser take the actions of ApproveSteps for the
// test, as it will once those steps register in Actions.
func withApproveSteps(t *testing.T) {
	t.Helper()
	saved := Actions
	Actions = append(slices.Clone(Actions), ApproveSteps...)
	t.Cleanup(func() { Actions = saved })
}

func parseProblems(t *testing.T, steps string) (Job, string) {
	t.Helper()
	job, problems := ParseJob("jobs/apply.yaml", []byte(jobYAML(siteGroup, steps)))
	var texts []string
	for _, p := range problems {
		texts = append(texts, p.Message)
	}
	return job, strings.Join(texts, "\n")
}

func TestApproveIsRequiredOnApproveSteps(t *testing.T) {
	withApproveSteps(t)
	for _, use := range ApproveSteps {
		t.Run(use, func(t *testing.T) {
			_, problems := parseProblems(t, "  - {name: apply, use: "+use+", group: site}\n")
			if !strings.Contains(problems, "needs approve") {
				t.Fatalf("problems = %q, want approve required", problems)
			}
		})
	}
}

func TestApproveParsesGroupsAndUsers(t *testing.T) {
	withApproveSteps(t)
	steps := "  - name: apply\n    use: terragrunt-apply\n    group: site\n    from: infra\n    run_in: ai-use1\n    approve: {groups: [SRE, platform], users: [Alice@Example.org]}\n"
	job, problems := parseProblems(t, steps)
	if problems != "" {
		t.Fatalf("parse: %s", problems)
	}
	step, _ := job.Step("apply")
	if step.Approvers == nil || !slices.Equal(step.Approvers.Groups, []string{"SRE", "platform"}) || !slices.Equal(step.Approvers.Users, []string{"alice@example.org"}) {
		t.Fatalf("approvers = %+v", step.Approvers)
	}
	if step.Approvers.Empty() {
		t.Error("approvers with names are not empty")
	}
}

func TestApproveRefusals(t *testing.T) {
	withApproveSteps(t)
	cases := map[string]struct{ approve, want string }{
		"empty mapping":     {"{}", "must name groups or users"},
		"unknown key":       {"{groups: [a], people: [b]}", `unknown field "people"`},
		"not an email":      {"{users: [alice]}", "must be an email address"},
		"placeholder user":  {"{users: [\"{input.who}@x.org\"]}", "must be an email address"},
		"placeholder group": {"{groups: [\"{input.team}\"]}", "not a placeholder"},
		"duplicate group":   {"{groups: [sre, SRE]}", "twice"},
		"duplicate user":    {"{users: [a@x.org, A@x.org]}", "twice"},
		"empty list":        {"{groups: []}", "must not be empty"},
		"not a mapping":     {"[sre]", "must be a mapping"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, problems := parseProblems(t, "  - {name: apply, use: terraducktel-apply, group: site, approve: "+c.approve+"}\n")
			if !strings.Contains(problems, c.want) {
				t.Fatalf("problems = %q, want %q", problems, c.want)
			}
		})
	}
}

func TestApproveIsRefusedOnOtherSteps(t *testing.T) {
	_, problems := parseProblems(t, "  - {name: check, use: verify, group: site, url: \"https://example.org\", approve: {groups: [sre]}}\n")
	if !strings.Contains(problems, "approve is only allowed on terraducktel-apply and terragrunt-apply and helm-uninstall and helm-upgrade and helm-rollback and k8s-job and k8s-restart and k8s-scale and k8s-shutdown and k8s-resume and k8s-apply and k8s-cronjob and eks-nodegroup and eks-addon and lambda-alias and lambda-shift and snyk-check steps") {
		t.Fatalf("problems = %q", problems)
	}
}
