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
