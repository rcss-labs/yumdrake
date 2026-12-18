package spec

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const terragruntCheckout = "  - {name: co, use: git-checkout, group: site, repo: example-org/infra, ref: main, to: infra}\n"

// terragruntStep is a terragrunt step that needs the checkout, with fields
// (written as flow-mapping entries) replacing or adding to the valid ones.
func terragruntStep(use string, fields ...string) string {
	line := "  - {name: tg, use: " + use + ", group: site, needs: [co]"
	given := strings.Join(fields, ", ")
	for _, field := range []string{"from: infra", "run_in: ai-use1"} {
		if !strings.Contains(given, strings.SplitN(field, ":", 2)[0]+":") {
			line += ", " + field
		}
	}
	if use == ActionTerragruntApply && !strings.Contains(given, "approve:") {
		line += ", approve: {groups: [platform]}"
	}
	for _, field := range fields {
		line += ", " + field
	}
	return line + "}\n"
}

func parseTerragruntJob(steps string) (Job, Problems) {
	return ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
}

func terragruntStepOf(t *testing.T, use string, fields ...string) Step {
	t.Helper()
	job, problems := parseTerragruntJob(terragruntCheckout + terragruntStep(use, fields...))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	for _, step := range job.Steps {
		if step.Name == "tg" {
			return step
		}
	}
	t.Fatal("no step tg")
	return Step{}
}

func TestTerragruntStepsAreValid(t *testing.T) {
	cases := []struct {
		name, use string
		fields    []string
	}{
		{"minimal plan", ActionTerragruntPlan, nil},
		{"minimal apply", ActionTerragruntApply, nil},
		{"plan with every field", ActionTerragruntPlan, []string{`path: live/vpc`, `all: true`, `image: "ghcr.io/acme/tg:1.0"`, `cpu: 1024`, `memory: 4096`, `timeout: 2h`, `expect: no-changes`}},
		{"apply with every field", ActionTerragruntApply, []string{`path: live/vpc`, `image: "ghcr.io/acme/tg:1.0"`, `cpu: 1024`, `memory: 4096`, `timeout: 6h`, `allow_destroy: true`, `outputs: [vpc_id, subnets]`}},
		{"apply all", ActionTerragruntApply, []string{`all: true`, `allow_destroy: false`}},
		{"path is the whole folder", ActionTerragruntPlan, []string{`path: "."`}},
		{"placeholders in path", ActionTerragruntPlan, []string{`path: "live/{label}/vpc"`}},
		{"whole path a placeholder", ActionTerragruntApply, []string{`path: "{env}"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			terragruntStepOf(t, tc.use, tc.fields...)
		})
	}
}

func TestTerragruntStepFields(t *testing.T) {
	plan := terragruntStepOf(t, ActionTerragruntPlan, "path: live/vpc", "all: true", "expect: no-changes", "timeout: 90m")
	if plan.From != "infra" || plan.RunIn != "ai-use1" || plan.TerragruntPath() != "live/vpc" || !plan.TerragruntAll() || plan.Expect != ExpectNoChanges || plan.Timeout != 90*time.Minute {
		t.Errorf("plan step = %+v", plan)
	}
	apply := terragruntStepOf(t, ActionTerragruntApply, "allow_destroy: true", "outputs: [vpc_id]")
	if apply.TerragruntPath() != "." || apply.TerragruntAll() || !apply.TerragruntAllowsDestroy() {
		t.Errorf("apply step = %+v", apply)
	}
	if apply.EffectiveCPU() != DefaultRunCodeCPU || apply.EffectiveMemory() != DefaultRunCodeMemory {
		t.Errorf("size defaults = %d, %d", apply.EffectiveCPU(), apply.EffectiveMemory())
	}
}

func TestTerragruntRefusals(t *testing.T) {
	plan, apply := ActionTerragruntPlan, ActionTerragruntApply
	cases := []struct {
		name, step, fragment string
	}{
		{"missing from", "  - {name: tg, use: terragrunt-plan, group: site, needs: [co], run_in: ai-use1}\n", `missing required field "from"`},
		{"missing run_in", "  - {name: tg, use: terragrunt-apply, group: site, needs: [co], from: infra}\n", `missing required field "run_in"`},
		{"from with dot dot", terragruntStep(plan, "from: ../x"), "workspace path"},
		{"path with dot dot", terragruntStep(plan, `path: "live/../x"`), `path "live/../x" is invalid`},
		{"path is dot dot", terragruntStep(plan, `path: ".."`), `path ".." is invalid`},
		{"path with dot segment", terragruntStep(apply, `path: "live/./x"`), `path "live/./x" is invalid`},
		{"absolute path", terragruntStep(apply, `path: "/live"`), "no leading /"},
		{"path with a backslash", terragruntStep(plan, `path: 'live\x'`), "backslash"},
		{"path with an empty segment", terragruntStep(plan, `path: "live//x"`), `path "live//x" is invalid`},
		{"path too long", terragruntStep(plan, `path: "`+strings.Repeat("a", MaxWorkspacePath+1)+`"`), "is longer than"},
		{"expect value", terragruntStep(plan, "expect: changes"), `expect "changes" is invalid: the only value is no-changes`},
		{"expect on apply", terragruntStep(apply, "expect: no-changes"), `expect is only allowed on terragrunt-plan and terraducktel-plan and helm-diff and k8s-apply steps, but step "tg" uses "terragrunt-apply"`},
		{"allow_destroy on plan", terragruntStep(plan, "allow_destroy: true"), `allow_destroy is only allowed on terragrunt-apply and terraducktel-apply steps, but step "tg" uses "terragrunt-plan"`},
		{"outputs on plan", terragruntStep(plan, "outputs: [a]"), `outputs is only allowed on run-code and terragrunt-apply steps, but step "tg" uses "terragrunt-plan"`},
		{"outputs with all", terragruntStep(apply, "outputs: [a]", "all: true"), "outputs cannot be used together with all: true"},
		{"run_in placeholder", terragruntStep(plan, `run_in: "{env}"`), "run_in is written out"},
		{"bad run_in name", terragruntStep(plan, `run_in: Not_A_Name`), `run_in "Not_A_Name" is invalid`},
		{"all not a boolean", terragruntStep(plan, `all: "yes"`), "all"},
		{"image with latest", terragruntStep(plan, `image: "alpine:latest"`), "latest"},
		{"bad fargate size", terragruntStep(apply, "cpu: 256", "memory: 4096"), "cpu"},
		{"timeout over 6h", terragruntStep(plan, "timeout: 7h"), "timeout 7h is more than 6h on a terragrunt-plan step"},
		{"timeout over 6h on apply", terragruntStep(apply, "timeout: 7h"), "timeout 7h is more than 6h on a terragrunt-apply step"},
		{"duplicate output", terragruntStep(apply, "outputs: [a, a]"), `output "a" is listed more than once`},
		{"unknown field", terragruntStep(plan, "colour: red"), `unknown field "colour"`},
		{"code is run-code's", terragruntStep(plan, "code: 'true'"), `code is only allowed on run-code steps, but step "tg" uses "terragrunt-plan"`},
		{"keep is run-code's", terragruntStep(apply, "keep: [a]"), `keep is only allowed on run-code steps`},
		{"cache is run-code's", terragruntStep(apply, "cache: true"), `cache is only allowed on run-code steps`},
		{"all on run-code", `  - {name: x, use: run-code, group: site, image: "alpine:3.20", code: "true", all: true}` + "\n", `all is only allowed on terragrunt-plan and terragrunt-apply steps, but step "x" uses "run-code"`},
		{"allow_failure on apply", terragruntStep(apply, "allow_failure: true"), "allow_failure is not allowed on terragrunt-apply steps"},
		{"apply without approve", strings.Replace(terragruntStep(apply), ", approve: {groups: [platform]}", "", 1), "needs approve"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseTerragruntJob(terragruntCheckout + tc.step)
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestTerragruntStepsUseTheWorkspace(t *testing.T) {
	for _, use := range []string{ActionTerragruntPlan, ActionTerragruntApply} {
		step := terragruntStepOf(t, use)
		if !step.UsesWorkspace() || !ActionUsesWorkspace(use) {
			t.Errorf("%s does not use the workspace", use)
		}
		if got := step.WorkspaceReads(); !slices.Equal(got, []string{"infra"}) {
			t.Errorf("%s reads %v, want [infra]", use, got)
		}
		if got := step.WorkspaceWrites(); len(got) != 0 {
			t.Errorf("%s writes %v, want nothing", use, got)
		}
		if ActionNeedsVersion(use) || step.NeedsVersion() {
			t.Errorf("%s needs a version", use)
		}
		if class, err := step.ChangeClass(); err != nil || class != ChangesNoAccount {
			t.Errorf("%s class = %q, %v", use, class, err)
		}
	}
}

func TestTerragruntFromMustBeWrittenByANeededStep(t *testing.T) {
	inv := runInInventory(t, "  e1:\n    vars: {a: b}\n")
	cases := []struct {
		name, steps, want string
	}{
		{"written by a checkout it needs", terragruntCheckout + terragruntStep(ActionTerragruntPlan), ""},
		{"nobody writes it", terragruntCheckout + terragruntStep(ActionTerragruntPlan, "from: elsewhere"), `step "tg" reads "elsewhere" from the workspace`},
		{"the writer is not needed", terragruntCheckout + strings.Replace(terragruntStep(ActionTerragruntApply), "needs: [co], ", "", 1), `step "tg" reads "infra" from the workspace`},
		{"a folder inside the written path is not enough", terragruntCheckout + terragruntStep(ActionTerragruntPlan, "from: infra/live"), `step "tg" reads "infra/live" from the workspace`},
		{"run location missing", terragruntCheckout + terragruntStep(ActionTerragruntPlan, "run_in: nowhere"), `has no run location "nowhere"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := parseTerragruntJob(tc.steps)
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.want == "" {
				if len(problems) > 0 {
					t.Fatalf("want valid, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.want)
		})
	}
}

func TestTerragruntRunInNeedsTheLocationInEveryAccount(t *testing.T) {
	inv := runInInventory(t, bothEnvironments)
	job, problems := parseTerragruntJob(terragruntCheckout + terragruntStep(ActionTerragruntApply))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), `step "tg" runs in "ai-use1", but account 222222222222 (environment "e2") has no run location "ai-use1"`)
}

func TestTerragruntPathIsFilledInAndCheckedAgain(t *testing.T) {
	step := terragruntStepOf(t, ActionTerragruntPlan, `path: "live/{label}/vpc"`)
	filled, err := step.Expand(map[string]string{"label": "dev"})
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if filled.Path != "live/dev/vpc" {
		t.Errorf("path = %q, want live/dev/vpc", filled.Path)
	}
	if problems := filled.CheckExpanded(); len(problems) > 0 {
		t.Errorf("problems for a good path: %v", problems)
	}
	for _, bad := range []string{"../x", "/abs", "a//b", "a\\b", ""} {
		step := filled
		step.Path = bad
		if bad == "" {
			continue // an empty path is the root of from
		}
		problems := step.CheckExpanded()
		if len(problems) == 0 || !strings.Contains(problems[0], "path") {
			t.Errorf("path %q: problems = %v, want a path problem", bad, problems)
		}
	}
	dotted := filled
	dotted.Path = "."
	if problems := dotted.CheckExpanded(); len(problems) > 0 {
		t.Errorf(`path "." refused: %v`, problems)
	}
}

func TestTerragruntOutputNames(t *testing.T) {
	apply := terragruntStepOf(t, ActionTerragruntApply, "outputs: [vpc_id, subnets]")
	if got := apply.OutputNames(); !slices.Equal(got, []string{"vpc_id", "subnets"}) {
		t.Errorf("apply outputs = %v", got)
	}
	if !apply.HasOutput("vpc_id") || apply.HasOutput("other") {
		t.Error("HasOutput does not follow the declared names")
	}
	if got := terragruntStepOf(t, ActionTerragruntPlan).OutputNames(); len(got) != 0 {
		t.Errorf("plan outputs = %v, want none", got)
	}
	for _, use := range []string{ActionTerragruntPlan, ActionTerragruntApply} {
		if field := OutputReadableField(use); field != "" {
			t.Errorf("%s reads an output in %q, want none", use, field)
		}
	}
}

func TestTerragruntApplyOutputsCanBeReadByALaterStep(t *testing.T) {
	steps := terragruntCheckout + terragruntStep(ActionTerragruntApply, "outputs: [vpc_id]") +
		"  - {name: tell, use: slack-message, group: site, needs: [tg], channel: \"#ops\", text: \"vpc {steps.tg.vpc_id}\"}\n"
	job, problems := parseTerragruntJob(steps)
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, runInInventory(t, "  e1:\n    vars: {a: b}\n")); len(problems) > 0 {
		t.Fatalf("validate: %v", problems)
	}
	bad := strings.Replace(steps, "steps.tg.vpc_id", "steps.tg.nope", 1)
	job, problems = parseTerragruntJob(bad)
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, runInInventory(t, "  e1:\n    vars: {a: b}\n")), `declares no output "nope"`)
}
