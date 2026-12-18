package spec

import (
	"slices"
	"testing"
	"time"
)

const approvalStepYAML = `  - name: sign-off
    use: approval
    from: {groups: [SRE], users: [Alice@Example.org]}
    required: 2
    expires: 4h
    needs: [build]
  - {name: build, use: verify, group: site, url: "https://example.org"}
`

const verifyStepYAML = `  - {name: build, use: verify, group: site, url: "https://example.org"}
`

func TestApprovalStepParses(t *testing.T) {
	job, problems := ParseJob("jobs/release.yaml", []byte(jobYAML(siteGroup, approvalStepYAML)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, ok := job.Step("sign-off")
	if !ok || step.Use != "approval" || step.Group != "" {
		t.Fatalf("step = %+v", step)
	}
	if step.Approvers == nil || !slices.Equal(step.Approvers.Groups, []string{"SRE"}) || !slices.Equal(step.Approvers.Users, []string{"alice@example.org"}) {
		t.Errorf("approvers = %+v", step.Approvers)
	}
	if step.Required != 2 || step.Expires != 4*time.Hour {
		t.Errorf("required = %d, expires = %v", step.Required, step.Expires)
	}
	if !RunsOnOrchestrator("approval") {
		t.Error("the orchestrator carries out approval")
	}
	if problems := ValidateJob(job, genericInventory(t, apiService, siteService)); len(problems) > 0 {
		t.Errorf("a group-less approval step is valid: %v", problems)
	}
}

func TestApprovalStepDefaults(t *testing.T) {
	steps := "  - {name: sign-off, use: approval, from: {users: [alice@example.org]}}\n" + verifyStepYAML
	job, problems := ParseJob("jobs/release.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, _ := job.Step("sign-off")
	if step.Required != 0 || step.Expires != 0 || step.Approvers.Empty() {
		t.Errorf("step = %+v, want required 0, expires 0 and approvers", step)
	}
}

func TestApprovalStepRefusals(t *testing.T) {
	cases := map[string]struct{ step, want string }{
		"missing from":           {"  - {name: x, use: approval}\n", `missing required field "from"`},
		"empty from":             {"  - {name: x, use: approval, from: {}}\n", "must name groups or users"},
		"group":                  {"  - {name: x, use: approval, from: {users: [a@x.org]}, group: site}\n", "group is not allowed on approval steps"},
		"max_parallel":           {"  - {name: x, use: approval, from: {users: [a@x.org]}, max_parallel: 2}\n", "max_parallel is not allowed on approval steps"},
		"batch":                  {"  - {name: x, use: approval, from: {users: [a@x.org]}, batch: {size: 2}}\n", "batch is not allowed on approval steps"},
		"timeout":                {"  - {name: x, use: approval, from: {users: [a@x.org]}, timeout: 1h}\n", "timeout is not allowed on approval steps"},
		"retry":                  {"  - {name: x, use: approval, from: {users: [a@x.org]}, retry: {attempts: 2}}\n", "retry is not allowed on approval steps"},
		"allow_failure":          {"  - {name: x, use: approval, from: {users: [a@x.org]}, allow_failure: true}\n", "allow_failure is not allowed on approval steps"},
		"required 0":             {"  - {name: x, use: approval, from: {users: [a@x.org]}, required: 0}\n", "required is 0, must be between 1 and 10"},
		"required 11":            {"  - {name: x, use: approval, from: {users: [a@x.org]}, required: 11}\n", "required is 11, must be between 1 and 10"},
		"expires 30s":            {"  - {name: x, use: approval, from: {users: [a@x.org]}, expires: 30s}\n", "expires 30s must be between 1m and 168h"},
		"expires 8d":             {"  - {name: x, use: approval, from: {users: [a@x.org]}, expires: 192h}\n", "expires 192h must be between 1m and 168h"},
		"required on other step": {"  - {name: x, use: verify, group: site, url: \"https://e.org\", required: 2}\n", "required is only allowed on approval and snyk-check steps"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, problems := ParseJob("jobs/release.yaml", []byte(jobYAML(siteGroup, c.step+verifyStepYAML)))
			expectProblem(t, problems, c.want)
		})
	}
}

func TestApprovalStepIsRefusedAfterTheRun(t *testing.T) {
	step := "    - {name: sign, use: approval, from: {users: [a@x.org]}}\n"
	for block, want := range map[string]string{
		"on_failure": "on_failure.steps does not allow",
		"on_success": "on_success.steps does not allow",
		"always":     "always.steps does not allow",
	} {
		t.Run(block, func(t *testing.T) {
			text := jobYAML(siteGroup, verifyStepYAML) + block + ":\n  steps:\n" + step
			if block == "always" {
				text = jobYAML(siteGroup, verifyStepYAML) + "always:\n  steps:\n" + step
			}
			_, problems := ParseJob("jobs/release.yaml", []byte(text))
			expectProblem(t, problems, "uses approval, which "+want)
		})
	}
}
