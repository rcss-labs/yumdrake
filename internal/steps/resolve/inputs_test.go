package resolve_test

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// The plan fills {input.x} from the values stored with the run, in a field and
// in a when, so what the person approves is what runs.
func TestThePlanFillsInTheRunsInputs(t *testing.T) {
	loud := slackStep("deploying: {input.reason}")
	quiet := slackStep("never shown")
	quiet.Name = "quiet"
	quiet.When = `{input.tell} == "no"`
	h, task := newFrontendHarness(t, []spec.Step{loud, quiet})
	task.Run.Inputs = []byte(`{"reason":"hotfix 7","tell":"yes"}`)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	steps := serviceOf(t, m, "site").Steps
	if len(steps) != 1 || steps[0].Text != "deploying: hotfix 7" {
		t.Errorf("steps = %+v, want only the message with the reason filled in", steps)
	}
}

func TestAnInputWithoutAValueFailsThePlanWithTheReason(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{slackStep("{input.reason}")})
	out, _ := h.run(t, task)
	if out.State != "failed" {
		t.Fatalf("State = %q, want failed: the run has no value for {input.reason}", out.State)
	}
}

// A when on an input is decided with the run's own values where the targets are
// listed: a skipped ecs-scale makes no scaling read.
func TestAnEcsScaleWhoseWhenOnAnInputIsFalseMakesNoScalingRead(t *testing.T) {
	job := spec.Job{
		ID:     testJobID,
		Groups: []spec.Group{{ID: "sized", Services: []string{"web", "api"}}},
		Steps:  []spec.Step{{Name: "size", Use: "ecs-scale", Group: "sized", Desired: "4", When: `{input.resize} == "yes"`}},
	}
	h := newHarness()
	task := claimed(t, "prod", selectionOf("sized"))
	task.Run.JobSnapshot = mustJSON(t, job)
	task.Run.Inputs = []byte(`{"resize":"no"}`)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	if steps := serviceOf(t, m, "web").Steps; len(steps) != 0 {
		t.Errorf("steps = %+v, want none", steps)
	}
	if h.aws.callCount("aas:DescribeScalableTargets") != 0 {
		t.Errorf("a skipped ecs-scale read scaling: %v", h.aws.calls)
	}
}

// An optional input left empty is the empty text: a command item filled from it
// reaches the plan as an empty argument.
func TestAnEmptyOptionalInputFillsACommandItemWithEmptyText(t *testing.T) {
	h := newHarness()
	task := withRunTask(t, claimed(t, "prod", selectionOf("migrate")), []string{"migrate", "{input.note}"}, "")
	task.Run.Inputs = []byte(`{"note":""}`)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if got := serviceOf(t, m, "web").Steps[0].Command; len(got) != 2 || got[0] != "migrate" || got[1] != "" {
		t.Errorf("command = %q, want [migrate \"\"]", got)
	}
}
