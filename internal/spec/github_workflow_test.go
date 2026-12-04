package spec

import (
	"strings"
	"testing"
	"time"
)

const workflowStep = `  - name: e2e
    use: github-workflow
    group: site
    repo: example-org/e2e
    workflow: smoke.yml
    ref: main
    inputs: {env: "{env}", version: "{version}"}
    timeout: 45m
`

func TestGitHubWorkflowStepParses(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, workflowStep)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, ok := job.Step("e2e")
	if !ok || step.Use != "github-workflow" || step.Repo != "example-org/e2e" || step.Workflow != "smoke.yml" || step.Ref != "main" || step.Timeout != 45*time.Minute {
		t.Fatalf("step = %+v", step)
	}
	if step.Inputs["env"] != "{env}" || step.Inputs["version"] != "{version}" || len(step.Inputs) != 2 {
		t.Errorf("inputs = %v", step.Inputs)
	}
	if !step.NeedsVersion() {
		t.Error("an input written as {version} needs a version")
	}
	if class, err := step.ChangeClass(); err != nil || class != ChangesOwnAccountOnly {
		t.Errorf("change class = %q, %v", class, err)
	}
	if step.UsesWorkspace() {
		t.Error("github-workflow does not use the workspace")
	}
	if !contains(Actions, "github-workflow") {
		t.Error("github-workflow is not in Actions")
	}
}

func TestGitHubWorkflowMinimalStepNeedsNoVersion(t *testing.T) {
	steps := "  - {name: e2e, use: github-workflow, group: site, repo: example-org/e2e, workflow: smoke.yaml}\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, _ := job.Step("e2e")
	if step.NeedsVersion() {
		t.Error("a step with no {version} needs no version")
	}
	if step.Ref != "" || len(step.Inputs) != 0 {
		t.Errorf("step = %+v", step)
	}
	if got := step.EffectiveWorkflowTimeout(); got != 30*time.Minute {
		t.Errorf("default timeout = %v", got)
	}
	if got := (Step{Timeout: time.Hour}).EffectiveWorkflowTimeout(); got != time.Hour {
		t.Errorf("timeout = %v", got)
	}
}

func TestGitHubWorkflowParseRejections(t *testing.T) {
	long := strings.Repeat("x", 1001)
	var many strings.Builder
	for i := 0; i < 11; i++ {
		if i > 0 {
			many.WriteString(", ")
		}
		many.WriteString("i" + string(rune('a'+i)) + ": v")
	}
	const base = "  - {name: e2e, use: github-workflow, group: site, "
	cases := []struct{ name, steps, fragment string }{
		{"missing repo", base + "workflow: smoke.yml}", `missing required field "repo"`},
		{"missing workflow", base + "repo: example-org/e2e}", `missing required field "workflow"`},
		{"repo without owner", base + "repo: e2e, workflow: smoke.yml}", "owner/name"},
		{"placeholder in repo", base + `repo: "example-org/{service}", workflow: smoke.yml}`, "placeholders are not allowed"},
		{"workflow with a path", base + "repo: example-org/e2e, workflow: .github/workflows/smoke.yml}", "file name"},
		{"workflow without extension", base + "repo: example-org/e2e, workflow: smoke}", ".yml or .yaml"},
		{"workflow with placeholder", base + `repo: example-org/e2e, workflow: "{env}.yml"}`, "placeholders are not allowed"},
		{"bad placeholder syntax in ref", base + `repo: example-org/e2e, workflow: smoke.yml, ref: "{version"}`, "unclosed"},
		{"bad placeholder syntax in an input", base + `repo: example-org/e2e, workflow: smoke.yml, inputs: {a: "{version"}}`, "unclosed"},
		{"too many inputs", base + "repo: example-org/e2e, workflow: smoke.yml, inputs: {" + many.String() + "}}", "at most 10"},
		{"long input", base + "repo: example-org/e2e, workflow: smoke.yml, inputs: {a: " + long + "}}", "at most 1000"},
		{"input name with a space", base + `repo: example-org/e2e, workflow: smoke.yml, inputs: {"a b": x}}`, "input name"},
		{"inputs as a list", base + "repo: example-org/e2e, workflow: smoke.yml, inputs: [a]}", "mapping"},
		{"timeout above 6h", base + "repo: example-org/e2e, workflow: smoke.yml, timeout: 7h}", "more than 6h"},
		{"ref that is a commit id", base + "repo: example-org/e2e, workflow: smoke.yml, ref: " + strings.Repeat("0123456789", 4) + "}", "a branch or tag is needed"},
		{"retry", base + "repo: example-org/e2e, workflow: smoke.yml, retry: {attempts: 2}}", "retry is not allowed on github-workflow steps"},
		{"workflow on git-checkout", "  - {name: co, use: git-checkout, group: site, repo: example-org/e2e, ref: main, to: app, workflow: a.yml}", "workflow is only allowed on github-workflow"},
		{"inputs on verify", "  - {name: v, use: verify, group: site, inputs: {a: b}}", "inputs is only allowed on github-workflow"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, tc.steps+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestGitHubWorkflowRefAndRepoOnOtherActionsStillWork(t *testing.T) {
	_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, "  - {name: a, use: run-code, group: site, image: n:1, code: x, ref: main}\n")))
	expectProblem(t, problems, "ref is only allowed on git-checkout and github-workflow")
}

func TestGitHubWorkflowAtTheLimitsIsAccepted(t *testing.T) {
	var ten strings.Builder
	for i := 0; i < 10; i++ {
		if i > 0 {
			ten.WriteString(", ")
		}
		ten.WriteString("i" + string(rune('a'+i)) + ": v")
	}
	steps := "  - {name: e2e, use: github-workflow, group: site, repo: example-org/e2e, workflow: smoke.yml, timeout: 6h, inputs: {" +
		ten.String() + "}}\n"
	if _, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps))); len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	steps = "  - {name: e2e, use: github-workflow, group: site, repo: example-org/e2e, workflow: smoke.yml, inputs: {long: " + strings.Repeat("x", 1000) + "}}\n"
	if _, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps))); len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
}

func TestGitHubWorkflowValidation(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	cases := []struct {
		name, steps, fragment string // fragment "" means valid
	}{
		{"unknown placeholder in ref", "  - {name: e2e, use: github-workflow, group: site, repo: example-org/e2e, workflow: a.yml, ref: \"{nope}\"}\n", "{nope}"},
		{"unknown placeholder in an input", "  - {name: e2e, use: github-workflow, group: site, repo: example-org/e2e, workflow: a.yml, inputs: {a: \"{nope}\"}}\n", "{nope}"},
		{"known placeholders", workflowStep, ""},
		{"when and needs work", workflowStep + "  - {name: after, use: verify, group: site, url: \"https://example.com\", needs: [e2e], when: '{env} == \"dev-1\"'}\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, tc.steps)))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("validate: %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestGitHubWorkflowFillsInRefAndInputs(t *testing.T) {
	step := Step{Use: "github-workflow", Repo: "example-org/e2e", Workflow: "smoke.yml", Ref: "{version}", Inputs: map[string]string{"env": "{env}", "plain": "x"}}
	expanded, err := step.Expand(map[string]string{"version": "release/1.2", "env": "dev-1"})
	if err != nil {
		t.Fatal(err)
	}
	if expanded.Ref != "release/1.2" || expanded.Inputs["env"] != "dev-1" || expanded.Inputs["plain"] != "x" {
		t.Errorf("expanded = %+v", expanded)
	}
	if step.Ref != "{version}" || step.Inputs["env"] != "{env}" {
		t.Errorf("Expand changed the step it was called on: %+v", step)
	}
	// A value is data: it never reaches the repository or workflow.
	hostile, err := step.Expand(map[string]string{"version": "main", "env": "../../other: evil.yml"})
	if err != nil {
		t.Fatal(err)
	}
	if hostile.Repo != "example-org/e2e" || hostile.Workflow != "smoke.yml" || hostile.Ref != "main" {
		t.Errorf("a value changed the target: %+v", hostile)
	}
}

func TestGitHubWorkflowIsCheckedOnceFilledIn(t *testing.T) {
	base := Step{Use: "github-workflow", Repo: "example-org/e2e", Workflow: "smoke.yml"}
	bad := []Step{base, base, base}
	bad[0].Ref = "a..b"
	bad[1].Inputs = map[string]string{"a": strings.Repeat("x", 1001)}
	bad[2].Ref = "has space"
	bad = append(bad, base)
	bad[3].Ref = strings.Repeat("a1", 20)
	for i, step := range bad {
		if problems := step.CheckExpanded(); len(problems) == 0 {
			t.Errorf("case %d was accepted", i)
		}
	}
	good := base
	good.Ref = "release/1.0"
	good.Inputs = map[string]string{"a": strings.Repeat("x", 1000)}
	if problems := good.CheckExpanded(); len(problems) > 0 {
		t.Errorf("problems: %v", problems)
	}
	if problems := base.CheckExpanded(); len(problems) > 0 {
		t.Errorf("a step with no ref is valid: %v", problems)
	}
}

func TestGitHubWorkflowFieldsAreKnown(t *testing.T) {
	found := map[string]bool{}
	for _, path := range KnownFields("Job") {
		found[path] = true
	}
	for _, want := range []string{"steps[].workflow", "steps[].inputs", "steps[].inputs.*"} {
		if !found[want] {
			t.Errorf("%s is not a known field", want)
		}
	}
	found = map[string]bool{}
	for _, path := range KnownFields("Steps") {
		found[path] = true
	}
	for _, want := range []string{"steps[].workflow", "steps[].inputs", "steps[].inputs.*"} {
		if !found[want] {
			t.Errorf("Steps: %s is not a known field", want)
		}
	}
}

func TestGitHubWorkflowParamsInRefAndInputs(t *testing.T) {
	const path = "jobs/shared/e2e.yaml"
	const use = "  - {include: shared/e2e.yaml, as: x, with: {branch: release/1, suite: smoke}}\n"
	file := includeStepsHeader + `params: [branch, suite]
steps:
  - {name: e2e, use: github-workflow, group: backends, repo: example-org/e2e, workflow: smoke.yml, ref: "{param.branch}", inputs: {suite: "{param.suite}"}}
`
	job, problems, _ := includeRun(t, use, map[string]string{path: file})
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, ok := job.Step("x-e2e")
	if !ok || step.Ref != "release/1" || step.Inputs["suite"] != "smoke" {
		t.Fatalf("step = %+v", step)
	}
	bad := strings.Replace(file, `{param.suite}`, `{param.other}`, 1)
	_, problems, _ = includeRun(t, use, map[string]string{path: bad})
	expectProblem(t, problems, "params of the file do not list")
}

func TestInputPlaceholdersInAWorkflowStep(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	const inputs = "  branch: {type: text, required: true}\n  suite: {type: text, required: true}\n"
	const head = "  - {name: e2e, use: github-workflow, group: site, "
	cases := []struct{ name, step, fragment string }{
		{"in ref and in an input value", head + `repo: example-org/e2e, workflow: smoke.yml, ref: "{input.branch}", inputs: {suite: "{input.suite}"}}`, ""},
		{"an unknown input in ref", head + `repo: example-org/e2e, workflow: smoke.yml, ref: "{input.nope}"}`, "{input.nope} is not an input of this job"},
		{"in repo", head + `repo: "example-org/{input.suite}", workflow: smoke.yml}`, "placeholders are not allowed"},
		{"in workflow", head + `repo: example-org/e2e, workflow: "{input.suite}.yml"}`, "placeholders are not allowed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(withInputs(inputs, siteGroup, tc.step+"\n")))
			if tc.fragment != "" && len(problems) > 0 {
				expectProblem(t, problems, tc.fragment)
				return
			}
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("validate: %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
	step := Step{Use: "github-workflow", Repo: "example-org/e2e", Workflow: "smoke.yml", Ref: "{input.branch}", Inputs: map[string]string{"suite": "{input.suite}"}}
	filled, err := step.Expand(map[string]string{"input.branch": "release/1", "input.suite": "smoke"})
	if err != nil || filled.Ref != "release/1" || filled.Inputs["suite"] != "smoke" {
		t.Errorf("filled = %+v, %v", filled, err)
	}
}
