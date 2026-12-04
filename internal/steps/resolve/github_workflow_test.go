package resolve_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

const (
	e2eRepo     = "example-org/e2e"
	e2eWorkflow = "on:\n  workflow_dispatch:\n    inputs:\n      env: {}\n"
)

func workflowStep() spec.Step {
	return spec.Step{Name: "e2e", Use: "github-workflow", Group: "site", Repo: e2eRepo, Workflow: "smoke.yml", Ref: "{version}",
		Inputs: map[string]string{"env": "{env}", "version": "{version}", "service": "{service}"}}
}

func TestWorkflowPlanPinsRepositoryWorkflowRefAndFilledInInputs(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{workflowStep()})
	h.gh.workflows = map[string]string{e2eRepo + "@1.2.3:smoke.yml": e2eWorkflow}
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	step := serviceOf(t, m, "site").Steps[0]
	if step.Use != "github-workflow" || step.Repo != e2eRepo || step.Workflow != "smoke.yml" || step.Ref != "1.2.3" {
		t.Errorf("step = %+v", step)
	}
	if step.Inputs["env"] != "prod-1" || step.Inputs["version"] != "1.2.3" || step.Inputs["service"] != "site" || step.Unreadable {
		t.Errorf("inputs = %v, unreadable = %v", step.Inputs, step.Unreadable)
	}
	c, ok := check(m, "site", "source readable e2e")
	if !ok || c.Status != "passed" || c.Detail != e2eRepo+" smoke.yml at 1.2.3 can be started by hand" {
		t.Errorf("check = %+v, %v", c, ok)
	}
	if got := strings.Join(h.gh.workflowAsks, ","); got != "read "+e2eRepo+"@1.2.3:smoke.yml,can-start "+e2eRepo+":smoke.yml" {
		t.Errorf("asks = %s", got)
	}
}

func TestWorkflowPlanWithoutARefPinsTheDefaultBranch(t *testing.T) {
	step := workflowStep()
	step.Ref = ""
	h, task := newFrontendHarness(t, []spec.Step{step})
	h.gh.defaultBranches = map[string]string{e2eRepo: "trunk"}
	h.gh.workflows = map[string]string{e2eRepo + "@trunk:smoke.yml": e2eWorkflow}
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if got := serviceOf(t, m, "site").Steps[0].Ref; got != "trunk" {
		t.Errorf("ref = %q: the plan pins the default branch it saw", got)
	}
}

func TestWorkflowPlanNeedsNoWorkspaceAndNoVersionUnlessWritten(t *testing.T) {
	step := spec.Step{Name: "e2e", Use: "github-workflow", Group: "site", Repo: e2eRepo, Workflow: "smoke.yml", Ref: "main"}
	h, task := newFrontendHarness(t, []spec.Step{step})
	h.deps.WorkspaceBucket = ""
	h.gh.workflows = map[string]string{e2eRepo + "@main:smoke.yml": e2eWorkflow}
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if _, found := check(m, "site", "workspace configured"); found {
		t.Error("github-workflow does not use the workspace")
	}
}

func TestWorkflowPlanFailsWithAClearTextAndPinsNothing(t *testing.T) {
	cases := []struct {
		name  string
		setup func(h *frontendHarness)
		want  string
	}{
		{"no connection for the owner", func(h *frontendHarness) {
			h.deps.GitHub = func(context.Context, string) (resolve.Source, error) {
				return nil, errors.New("no GitHub connection is configured for owner \"example-org\"")
			}
		}, `no GitHub connection for owner "example-org": add one in Admin, GitHub`},
		{"workflow or ref not found", func(h *frontendHarness) { h.gh.workflows = map[string]string{} },
			"workflow smoke.yml was not found in " + e2eRepo + " at 1.2.3, or the GitHub connection of example-org cannot read the repository"},
		{"no workflow_dispatch", func(h *frontendHarness) {
			h.gh.workflows[e2eRepo+"@1.2.3:smoke.yml"] = "on:\n  push:\n"
		}, "workflow smoke.yml in " + e2eRepo + " cannot be started by hand: add the workflow_dispatch trigger"},
		{"unreadable workflow", func(h *frontendHarness) {
			h.gh.workflows[e2eRepo+"@1.2.3:smoke.yml"] = "on: [unclosed"
		}, "workflow smoke.yml in " + e2eRepo + " could not be read as YAML"},
		{"no Actions write permission", func(h *frontendHarness) { h.gh.cannotStart = map[string]bool{e2eRepo: true} },
			"the GitHub connection cannot start workflows in " + e2eRepo + ": give it Actions read and write"},
		{"the permission check started a run", func(h *frontendHarness) { h.gh.probeStartedRun = map[string]bool{e2eRepo: true} },
			"asking GitHub whether the connection may start workflows in " + e2eRepo + " started a run of smoke.yml: GitHub accepted a branch that cannot exist; look at the workflow's runs and stop it"},
		{"rate limited", func(h *frontendHarness) {
			h.gh.workflowErrs = map[string]error{e2eRepo: &github.RateLimitError{}}
		}, "GitHub rate limit reached; plan again later"},
		{"other failure", func(h *frontendHarness) {
			h.gh.workflowErrs = map[string]error{e2eRepo: errors.New("github: GET /x: unexpected status 502")}
		}, "could not read smoke.yml in " + e2eRepo + ": github: GET /x: unexpected status 502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newFrontendHarness(t, []spec.Step{workflowStep()})
			h.gh.workflows = map[string]string{e2eRepo + "@1.2.3:smoke.yml": e2eWorkflow}
			tc.setup(h)
			out, m := h.run(t, task)
			c, ok := check(m, "site", "source readable e2e")
			if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != tc.want {
				t.Fatalf("state %q, check %+v (%v), want detail %q", out.State, c, ok, tc.want)
			}
			if step := serviceOf(t, m, "site").Steps[0]; !step.Unreadable {
				t.Errorf("a failed plan must say it could not read the step: %+v", step)
			}
		})
	}
}

func TestWorkflowPlanFailsWhenAnInputFillsInTooLong(t *testing.T) {
	step := workflowStep()
	step.Inputs = map[string]string{"long": "{big}{big}{big}{big}{big}"}
	step.Ref = "main"
	h, task := newFrontendHarness(t, []spec.Step{step})
	h.gh.workflows = map[string]string{e2eRepo + "@main:smoke.yml": e2eWorkflow}
	inv := inventory()
	inv.Services["site"] = spec.Service{Name: "site", Environments: map[string]spec.ServiceEnv{"prod-1": {Vars: map[string]string{"big": strings.Repeat("x", 256)}}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	out, m := h.run(t, task)
	c, ok := check(m, "site", "placeholders e2e")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "input long is 1280 characters once the placeholders are filled in, at most 1000") {
		t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
	}
	if len(h.gh.workflowAsks) != 0 {
		t.Errorf("GitHub was asked about a step that cannot be sent: %v", h.gh.workflowAsks)
	}
}

// A when that is false for the service leaves the step unplanned: GitHub is
// not asked anything and no step is recorded.
func TestSkippedWorkflowStepReadsNothingAndLeavesNoStep(t *testing.T) {
	step := workflowStep()
	step.When = `{label} == "dev"`
	h, task := newFrontendHarness(t, []spec.Step{step})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if steps := serviceOf(t, m, "site").Steps; len(steps) != 0 {
		t.Errorf("steps = %+v, want none", steps)
	}
	if len(h.gh.workflowAsks) != 0 {
		t.Errorf("asks = %v", h.gh.workflowAsks)
	}
}

func TestWorkflowPlanRefusesACommitIdFromAPlaceholder(t *testing.T) {
	step := workflowStep()
	step.Ref = "{sha}"
	h, task := newFrontendHarness(t, []spec.Step{step})
	inv := inventory()
	inv.Services["site"] = spec.Service{Name: "site", Environments: map[string]spec.ServiceEnv{"prod-1": {Vars: map[string]string{"sha": strings.Repeat("ab12", 10)}}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	out, m := h.run(t, task)
	c, ok := check(m, "site", "placeholders e2e")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "a branch or tag is needed") {
		t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
	}
	if len(h.gh.workflowAsks) != 0 {
		t.Errorf("asks = %v", h.gh.workflowAsks)
	}
}
