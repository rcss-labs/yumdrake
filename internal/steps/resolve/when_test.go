package resolve_test

import (
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// A step whose when is false for the service is not planned: no placeholder
// check, no read of its sources, no account needed.
func TestASkippedStepIsNotPlannedAndNeedsNoAccountOrWorkspace(t *testing.T) {
	skipped := getStep("s3://builds/x.zip", unknownAccount)
	skipped.When = `{label} == "dev"`
	h, task := newFrontendHarness(t, []spec.Step{skipped})
	h.deps.WorkspaceBucket = ""
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	for _, c := range m.Checks {
		if strings.Contains(c.Name, "pull") || c.Name == "workspace configured" {
			t.Errorf("a check of the skipped step was made: %+v", c)
		}
	}
	if site := serviceOf(t, m, "site"); len(site.Steps) != 0 {
		t.Errorf("steps = %+v, want none", site.Steps)
	}
}

func TestAStepWhoseWhenHoldsIsPlannedAsBefore(t *testing.T) {
	step := getStep("s3://builds/x.zip", unknownAccount)
	step.When = `{label} == "prod"`
	h, task := newFrontendHarness(t, []spec.Step{step})
	out, m := h.run(t, task)
	c, _ := check(m, "site", "source readable pull")
	if out.State != "failed" || c.Status != "failed" {
		t.Errorf("state %q, check %+v: the step runs, so its unconnected account must fail the plan", out.State, c)
	}
}

// Validation refuses such a when, so this is a job that was never validated:
// the run fails with the reason before anything is planned.
func TestAWhenThatCannotBeEvaluatedFailsTheRunWithTheReason(t *testing.T) {
	step := getStep("s3://builds/x.zip", "")
	step.When = `{nope} == "x"`
	h, task := newFrontendHarness(t, []spec.Step{step})
	out, _ := h.run(t, task)
	if out.State != "failed" || !strings.Contains(out.FailureDetail, "when: unknown placeholder {nope}") {
		t.Errorf("state %q, detail %q", out.State, out.FailureDetail)
	}
}

func TestASkippedShutdownReadsNoScalingOrTags(t *testing.T) {
	job := spec.Job{
		ID:     testJobID,
		Groups: []spec.Group{{ID: "off", Services: []string{"web", "api"}}},
		Steps:  []spec.Step{{Name: "stop", Use: "ecs-shutdown", Group: "off", When: `{label} == "dev"`}},
	}
	h := newHarness()
	task := claimed(t, "prod", selectionOf("off"))
	task.Run.JobSnapshot = mustJSON(t, job)
	out, _ := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	if h.aws.callCount("aas:DescribeScalableTargets") != 0 || h.aws.callCount("ecs:DescribeServices+tags") != 0 {
		t.Errorf("the plan of a skipped shutdown read tags or scaling: %v", h.aws.calls)
	}
}

// With every step that deploys a version or copies config skipped for the
// service, the plan looks for no image and no version and reads no config; a
// step that runs still gets its checks.
func TestAPlanMakesNoImageVersionOrConfigCheckWhenTheStepsThatUseThemAreSkipped(t *testing.T) {
	job := spec.Job{
		ID:     testJobID,
		Groups: []spec.Group{{ID: "all", Services: []string{"web", "api"}}},
		Steps: []spec.Step{
			{Name: "restart", Use: "ecs-restart", Group: "all"},
			{Name: "config", Use: "copy-config", Group: "all", When: `{label} == "dev"`},
			{Name: "roll", Use: "ecs-deploy", Group: "all", When: `{label} == "dev"`},
		},
	}
	h := newHarness()
	task := claimed(t, "prod", engine.Selection{"all": {Version: "1.4.2", Services: map[string]string{"web": ""}}})
	task.Run.JobSnapshot = mustJSON(t, job)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	for _, name := range []string{"image exists", "config source web.env", "config source web.toml", "destination readable web.env"} {
		if c, found := check(m, "web", name); found {
			t.Errorf("check %q was made for a service whose deploy and config steps are skipped: %+v", name, c)
		}
	}
	if h.aws.callCount("ecr:DescribeImages") != 0 {
		t.Errorf("the image was looked up: %v", h.aws.calls)
	}
	if web := serviceOf(t, m, "web"); len(web.Config) != 0 {
		t.Errorf("config = %+v, want none", web.Config)
	}

	// The same job in dev runs those steps and plans them.
	h2 := newHarness()
	task = claimed(t, "dev", engine.Selection{"all": {Version: "1.4.2", Services: map[string]string{"web": ""}}})
	task.Run.JobSnapshot = mustJSON(t, job)
	if out, m := h2.run(t, task); out.State != "succeeded" || len(serviceOf(t, m, "web").Config) != 2 {
		t.Errorf("dev: state %q, config %+v", out.State, serviceOf(t, m, "web").Config)
	}
}

// A service whose ecs-scale and ecs-run-task steps are skipped by their when
// gets no step in the plan and no scaling read, so no leg is made for it.
func TestSkippedEcsScaleAndRunTaskStepsLeaveNoStepAndNoScalingRead(t *testing.T) {
	job := spec.Job{
		ID:     testJobID,
		Groups: []spec.Group{{ID: "sized", Services: []string{"web", "api"}}},
		Steps: []spec.Step{
			{Name: "size", Use: "ecs-scale", Group: "sized", Desired: "4", When: `{label} == "dev"`},
			{Name: "migrate", Use: "ecs-run-task", Group: "sized", Command: []string{"./manage"}, When: `{label} == "dev"`},
		},
	}
	h := newHarness()
	task := claimed(t, "prod", selectionOf("sized"))
	task.Run.JobSnapshot = mustJSON(t, job)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	if web := serviceOf(t, m, "web"); len(web.Steps) != 0 {
		t.Errorf("steps = %+v, want none", web.Steps)
	}
	if h.aws.callCount("aas:DescribeScalableTargets") != 0 {
		t.Errorf("the plan of a skipped ecs-scale read scaling: %v", h.aws.calls)
	}
}
