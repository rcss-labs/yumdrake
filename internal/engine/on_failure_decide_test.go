package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// A job with ordinary step 1 and failure steps 2 and 3 (3 needs 2 per service).
func failureView(state string, legs ...store.Leg) View {
	return View{
		Run: run(state), Now: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), LocksHeld: true,
		Steps: []store.RunStep{
			{ID: 1, Name: "deploy", Position: 0, Phase: store.PhaseRun},
			{ID: 2, Name: "cleanup-a", Position: 1, Phase: store.PhaseOnFailure},
			{ID: 3, Name: "cleanup-b", Position: 2, Phase: store.PhaseOnFailure, Needs: []byte(`[{"step":"cleanup-a","scope":"service"}]`)},
		},
		Legs: withRevalidated(legs...),
	}
}

func heldPair(service string, firstID int64, state string) []store.Leg {
	return []store.Leg{stepLeg(firstID, 2, service, state), stepLeg(firstID+1, 3, service, state)}
}

func TestDecideHeldFailureLegsAreSkippedWhenTheRunSucceeds(t *testing.T) {
	legs := append([]store.Leg{stepLeg(10, 1, "s1", "succeeded")}, heldPair("s1", 11, "pending")...)
	d := Decide(failureView("running", legs...))
	if d.NewState != "succeeded" || d.StartFailureSteps {
		t.Fatalf("decision = %+v", d)
	}
	wantIDs(t, "skipped legs", d.SkipLegs, 11, 12)
}

func TestDecideReleasesFailureLegsWhenTheRunWouldEndFailed(t *testing.T) {
	legs := append([]store.Leg{stepLeg(10, 1, "s1", "failed")}, heldPair("s1", 11, "pending")...)
	d := Decide(failureView("running", legs...))
	if !d.StartFailureSteps || d.NewState != "" || d.WaitReason != FailureStepsText {
		t.Fatalf("decision = %+v, want the failure steps released and the run kept open", d)
	}
	wantIDs(t, "queued legs", d.QueueLegs, 11)
	wantIDs(t, "skipped legs", d.SkipLegs)
}

func TestDecideReleasesFailureLegsWhenTheRunWouldEndPartiallySucceeded(t *testing.T) {
	legs := append([]store.Leg{stepLeg(10, 1, "s1", "succeeded"), stepLeg(20, 1, "s2", "failed")}, heldPair("s1", 11, "pending")...)
	d := Decide(failureView("running", legs...))
	if !d.StartFailureSteps || d.NewState != "" {
		t.Fatalf("decision = %+v, want the failure steps released", d)
	}
	wantIDs(t, "queued legs", d.QueueLegs, 11)
}

func TestDecideDoesNotReleaseFailureLegsWhileALegIsUnknown(t *testing.T) {
	legs := append([]store.Leg{stepLeg(10, 1, "s1", "unknown"), stepLeg(20, 1, "s2", "failed")}, heldPair("s1", 11, "pending")...)
	d := Decide(failureView("running", legs...))
	if d.StartFailureSteps || d.NewState != "needs_reconciliation" {
		t.Fatalf("decision = %+v", d)
	}
	wantIDs(t, "queued legs", d.QueueLegs)
}

func TestDecideStartFailureStepsMovesAReconciledRunBackToRunning(t *testing.T) {
	legs := append([]store.Leg{stepLeg(10, 1, "s1", "failed")}, heldPair("s1", 11, "pending")...)
	d := Decide(failureView("needs_reconciliation", legs...))
	if !d.StartFailureSteps || d.NewState != "running" {
		t.Fatalf("decision = %+v", d)
	}
	if strings.Contains(d.WaitReason, "settled") || d.WaitReason != FailureStepsText {
		t.Errorf("wait reason = %q", d.WaitReason)
	}
}

func releasedView(state string, ordinary []store.Leg, failure ...store.Leg) View {
	v := failureView(state, append(ordinary, failure...)...)
	at := v.Now
	v.Run.FailureStepsStartedAt = &at
	return v
}

func TestDecideEndAfterFailureStepsRecomputesTheEndState(t *testing.T) {
	cases := []struct {
		name      string
		ordinary  []store.Leg
		wantState string
		wantStart string
	}{
		{"nothing succeeded", []store.Leg{stepLeg(10, 1, "s1", "failed")}, "failed", "no step succeeded"},
		{"some succeeded", []store.Leg{stepLeg(10, 1, "s1", "succeeded"), stepLeg(20, 1, "s2", "failed")}, "partially_succeeded", "some steps did not succeed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			done := heldPair("s1", 11, "succeeded")
			d := Decide(releasedView("running", tc.ordinary, done...))
			if d.NewState != tc.wantState {
				t.Fatalf("decision = %+v, want %s", d, tc.wantState)
			}
			if d.Reason != "" && d.Reason != tc.wantStart {
				t.Errorf("reason = %q", d.Reason)
			}
			failedAfter := []store.Leg{stepLeg(11, 2, "s1", "failed"), stepLeg(12, 3, "s1", "skipped")}
			d = Decide(releasedView("running", tc.ordinary, failedAfter...))
			if want := tc.wantStart + AlsoFailedAfterwards + "cleanup-a"; d.NewState != tc.wantState || d.Reason != want {
				t.Fatalf("decision = %+v, want %s with reason %q", d, tc.wantState, want)
			}
		})
	}
}

func TestDecideEndAfterFailureStepsKeepsTheOutcomeWhenCancelled(t *testing.T) {
	v := releasedView("cancelling", []store.Leg{stepLeg(10, 1, "s1", "succeeded"), stepLeg(20, 1, "s2", "failed")},
		stepLeg(11, 2, "s1", "cancelled"), stepLeg(12, 3, "s1", "cancelled"))
	v.Run = cancelled(v.Run)
	if d := Decide(v); d.NewState != "partially_succeeded" {
		t.Fatalf("decision = %+v", d)
	}
}
