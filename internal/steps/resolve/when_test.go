package resolve_test

import (
	"strings"
	"testing"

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
