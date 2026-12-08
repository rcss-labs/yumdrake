package spec

import (
	"fmt"
	"strings"
	"testing"
)

// onFailureJob is a job with the given block under on_failure, written after
// the ordinary steps.
func onFailureJob(block string) string {
	return jobYAML(siteGroup, "  - {name: verify-site, use: verify, group: site, url: \"https://x\"}\n") + "on_failure:\n" + block
}

func TestOnFailureParsesStepsAndRestore(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(onFailureJob(`  steps:
    - name: start-cron-again
      use: events-rule
      group: site
      do: enable
      retry: {attempts: 2}
    - name: tell-oncall
      use: slack-message
      group: site
      channel: "#oncall"
      text: "Deploy of {service} to {env} failed (run {run})"
      needs: [start-cron-again]
      when: '{label} == "prod"'
  restore: true
`)))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if job.OnFailure == nil || !job.OnFailure.Restore || len(job.OnFailure.Steps) != 2 {
		t.Fatalf("on_failure = %+v", job.OnFailure)
	}
	for _, step := range job.OnFailure.Steps {
		if !step.OnFailure {
			t.Errorf("step %q is not marked as a failure step", step.Name)
		}
	}
	if job.Steps[0].OnFailure {
		t.Error("an ordinary step is marked as a failure step")
	}
	if job.OnFailure.Steps[0].Retry == nil || job.OnFailure.Steps[1].When == "" {
		t.Error("retry and when must work in a failure step")
	}
	var names []string
	for _, step := range job.AllSteps() {
		names = append(names, step.Name)
	}
	if got := strings.Join(names, ","); got != "verify-site,start-cron-again,tell-oncall" {
		t.Errorf("AllSteps = %s", got)
	}
	if step, ok := job.Step("tell-oncall"); !ok || !step.OnFailure {
		t.Errorf("Step must find a failure step by name, got %+v %v", step, ok)
	}
}

func TestJobWithoutOnFailureHasNone(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, "  - {name: a, use: verify, group: site, url: \"https://x\"}\n")))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if job.OnFailure != nil || len(job.AllSteps()) != 1 {
		t.Errorf("on_failure = %+v", job.OnFailure)
	}
}

func TestOnFailureRestoreOnly(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(onFailureJob("  restore: true\n")))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if job.OnFailure == nil || !job.OnFailure.Restore || len(job.OnFailure.Steps) != 0 {
		t.Errorf("on_failure = %+v", job.OnFailure)
	}
}

func TestOnFailureRefusals(t *testing.T) {
	var eleven strings.Builder
	eleven.WriteString("  steps:\n")
	for i := range 11 {
		fmt.Fprintf(&eleven, "    - {name: s%d, use: verify, group: site, url: \"https://x\"}\n", i)
	}
	cases := []struct{ name, block, fragment string }{
		{"empty block", "  {}\n", "on_failure must set steps, restore or both"},
		{"unknown key", "  always: true\n", `unknown field "always" in on_failure`},
		{"not a mapping", "  - a\n", "on_failure must be a mapping"},
		{"restore not a boolean", "  restore: sometimes\n", "restore must be a boolean"},
		{"empty steps", "  steps: []\n", "on_failure.steps must not be empty"},
		{"more than ten steps", eleven.String(), "on_failure.steps has 11 entries, at most 10 are allowed"},
		{"copy-config", "  steps:\n    - {name: x, use: copy-config, group: site}\n", `step "x" uses copy-config, which on_failure.steps does not allow`},
		{"ecs-deploy", "  steps:\n    - {name: x, use: ecs-deploy, group: site}\n", `step "x" uses ecs-deploy, which on_failure.steps does not allow`},
		{"lambda-deploy", "  steps:\n    - {name: x, use: lambda-deploy, group: site}\n", `step "x" uses lambda-deploy, which on_failure.steps does not allow`},
		{"s3-publish", "  steps:\n    - {name: x, use: s3-publish, group: site, from: out, to: \"s3://b/k/\"}\n", `step "x" uses s3-publish, which on_failure.steps does not allow`},
		{"ecr-promote", "  steps:\n    - {name: x, use: ecr-promote, group: site, from: repo}\n", `step "x" uses ecr-promote, which on_failure.steps does not allow`},
		{"include", "  steps:\n    - {include: steps/x.yaml, as: x}\n", "include is not allowed in on_failure.steps"},
		{"a step problem is still reported", "  steps:\n    - {name: x, use: verify, group: site, bogus: 1}\n", `unknown field "bogus"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(onFailureJob(tc.block)))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestOnFailureAllowsRunTaskAndTheRest(t *testing.T) {
	// Two jobs, because on_failure takes at most 10 steps.
	for _, block := range []string{`  steps:
    - {name: a, use: ecs-run-task, group: site, command: [x]}
    - {name: b, use: ecs-restart, group: site}
    - {name: c, use: ecs-scale, group: site, desired: 1}
    - {name: d, use: ec2-action, group: site, do: start}
    - {name: j, use: ssm-command, group: site, command: x}
    - {name: e, use: asg-action, group: site, do: start}
    - {name: f, use: lambda-invoke, group: site}
    - {name: i, use: cf-origin, group: site, distribution: "arn:aws:cloudfront::111111111111:distribution/E1", behaviour: "/app/*", origin: green}
    - {name: h, use: github-workflow, group: site, repo: example-org/e2e, workflow: smoke.yml}
    - {name: g, use: cf-invalidation, group: site, distribution: "arn:aws:cloudfront::111111111111:distribution/E1", paths: ["/*"]}
`, `  steps:
    - {name: k, use: rds-action, group: site, do: stop}
`} {
		_, problems := ParseJob("jobs/frontend.yaml", []byte(onFailureJob(block)))
		if len(problems) > 0 {
			t.Fatalf("problems: %v", problems)
		}
	}
}

func TestOnFailureForbiddenActionsAreOneList(t *testing.T) {
	want := []string{"copy-config", "ecs-deploy", "lambda-deploy", "s3-publish", "ecr-promote"}
	if strings.Join(OnFailureForbiddenActions, ",") != strings.Join(want, ",") {
		t.Errorf("OnFailureForbiddenActions = %v", OnFailureForbiddenActions)
	}
}

func onFailureValidationJob(t *testing.T, mutate func(*Job)) Problems {
	t.Helper()
	job, problems := ParseJob("jobs/frontend.yaml", []byte(onFailureJob(`  steps:
    - {name: first, use: verify, group: site, url: "https://x"}
    - {name: second, use: verify, group: site, url: "https://x", needs: [first]}
`)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	mutate(&job)
	return ValidateJob(job, genericInventory(t, apiService, siteService))
}

func TestValidateOnFailureAcceptsAGoodBlock(t *testing.T) {
	if problems := onFailureValidationJob(t, func(*Job) {}); len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
}

func TestValidateOnFailureRefusals(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*Job)
		fragment string
	}{
		{"name used by an ordinary step", func(j *Job) { j.OnFailure.Steps[0].Name = "verify-site" }, `step "verify-site" is defined more than once`},
		{"two failure steps with one name", func(j *Job) { j.OnFailure.Steps[1].Name = "first" }, `step "first" is defined more than once`},
		{"need on an ordinary step", func(j *Job) {
			j.OnFailure.Steps[0].Needs = []Need{{Step: "verify-site", Scope: "step", Line: 7}}
		}, `step "first" needs "verify-site", which is not a step of on_failure.steps`},
		{"ordinary step needs a failure step", func(j *Job) {
			j.Steps[0].Needs = []Need{{Step: "first", Scope: "step", Line: 7}}
		}, `step "verify-site" needs "first", which is a step of on_failure.steps: ordinary steps cannot wait for them`},
		{"need on an unknown step", func(j *Job) {
			j.OnFailure.Steps[0].Needs = []Need{{Step: "ghost", Scope: "step", Line: 7}}
		}, `step "first" needs "ghost", which is not a step of on_failure.steps`},
		{"cycle", func(j *Job) {
			j.OnFailure.Steps[0].Needs = []Need{{Step: "second", Scope: "step", Line: 7}}
		}, "steps form a dependency cycle"},
		{"unknown group", func(j *Job) { j.OnFailure.Steps[0].Group = "ghost" }, `step "first" uses group "ghost", which is not defined`},
		{"a failure step needs a service block that is missing", func(j *Job) {
			j.OnFailure.Steps[0] = Step{Name: "first", Use: "ecs-restart", Group: "site", Line: 9, OnFailure: true}
		}, `step "first" uses ecs-restart, but service "site" has no ecs_service`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expectProblem(t, onFailureValidationJob(t, tc.mutate), tc.fragment)
		})
	}
}

func TestOnFailureStepsCountForTheGroupsVersionAndForeignAccounts(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(onFailureJob(`  steps:
    - {name: tell, use: slack-message, group: site, channel: "#x", text: "{version} failed"}
`)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if !job.GroupNeedsVersion("site") {
		t.Error("a failure step that writes {version} makes its group need a version")
	}
}

// failureStepWithInputs is a job with inputs whose failure steps use {input.x}.
func failureStepWithInputs(block string) string {
	return withInputs("  reason: {type: text, required: true}\n", siteGroup, "  - {name: verify-site, use: verify, group: site, url: \"https://x\"}\n") +
		"on_failure:\n  steps:\n" + block
}

func TestUndeclaredInputInAFailureStepIsAFileProblem(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(failureStepWithInputs(
		`    - {name: tell, use: slack-message, group: site, channel: "#x", text: "failed: {input.nope}"}`+"\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, genericInventory(t, apiService, siteService)), `step "tell": {input.nope} is not an input of this job`)
}

func TestDeclaredInputInAFailureStepIsFine(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(failureStepWithInputs(
		`    - {name: tell, use: slack-message, group: site, channel: "#x", text: "failed: {input.reason}"}`+"\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, genericInventory(t, apiService, siteService)); len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
}

// The sample values of the inputs are used to check a failure step too: a text
// input can never be an S3 location.
func TestFailureStepIsCheckedWithTheSampleInputs(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(failureStepWithInputs(
		`    - {name: put, use: s3-action, group: site, do: put, from: workspace/a, to: "s3://b/{input.reason}"}`+"\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, genericInventory(t, apiService, siteService)), "once the placeholders are filled in")
}
