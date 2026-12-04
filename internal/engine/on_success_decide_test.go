package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// A job with ordinary step 1, a failure step 2, a success step 3 and always
// steps 4 and 5 (5 needs 4 per service).
func phasedView(state string, legs ...store.Leg) View {
	return View{
		Run: run(state), Now: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), LocksHeld: true,
		Steps: []store.RunStep{
			{ID: 1, Name: "deploy", Position: 0, Phase: store.PhaseRun},
			{ID: 2, Name: "undo", Position: 1, Phase: store.PhaseOnFailure},
			{ID: 3, Name: "tell-team", Position: 2, Phase: store.PhaseOnSuccess},
			{ID: 4, Name: "cron-on", Position: 3, Phase: store.PhaseAlways},
			{ID: 5, Name: "cron-check", Position: 4, Phase: store.PhaseAlways, Needs: []byte(`[{"step":"cron-on","scope":"service"}]`)},
		},
		Legs: withRevalidated(legs...),
	}
}

// pendingAfterLegs are the pending legs of the four after-steps of one service,
// with ids from firstID.
func pendingAfterLegs(service string, firstID int64) []store.Leg {
	return []store.Leg{
		stepLeg(firstID, 2, service, "pending"), stepLeg(firstID+1, 3, service, "pending"),
		stepLeg(firstID+2, 4, service, "pending"), stepLeg(firstID+3, 5, service, "pending"),
	}
}

func startedAt(v View, phases ...string) View {
	at := v.Now
	for _, phase := range phases {
		switch phase {
		case store.PhaseOnFailure:
			v.Run.FailureStepsStartedAt = &at
		case store.PhaseOnSuccess:
			v.Run.SuccessStepsStartedAt = &at
		case store.PhaseAlways:
			v.Run.AlwaysStepsStartedAt = &at
		}
	}
	return v
}

func TestDecideReleasesOnSuccessStepsOfASucceededRun(t *testing.T) {
	legs := append([]store.Leg{stepLeg(10, 1, "s1", "succeeded")}, pendingAfterLegs("s1", 11)...)
	d := Decide(phasedView("running", legs...))
	if d.StartPhase != store.PhaseOnSuccess || d.StartFailureSteps || d.NewState != "" || d.WaitReason != FinishedRunStepsText {
		t.Fatalf("decision = %+v, want the on_success steps released and the run kept open", d)
	}
	wantIDs(t, "queued legs", d.QueueLegs, 12)
	wantIDs(t, "skipped legs: the failure step of the other outcome", d.SkipLegs, 11)
}

func TestDecideReleasesOnFailureStepsOfAFailedRunAndSkipsOnSuccess(t *testing.T) {
	for name, ordinary := range map[string][]store.Leg{
		"failed":              {stepLeg(10, 1, "s1", "failed")},
		"partially succeeded": {stepLeg(10, 1, "s1", "succeeded"), stepLeg(20, 1, "s2", "failed")},
	} {
		t.Run(name, func(t *testing.T) {
			legs := append(ordinary, pendingAfterLegs("s1", 11)...)
			d := Decide(phasedView("running", legs...))
			if d.StartPhase != store.PhaseOnFailure || !d.StartFailureSteps || d.WaitReason != FailureStepsText {
				t.Fatalf("decision = %+v", d)
			}
			wantIDs(t, "queued legs", d.QueueLegs, 11)
			wantIDs(t, "skipped legs: the success step of the other outcome", d.SkipLegs, 12)
		})
	}
}

func TestDecideReleasesAlwaysStepsOnlyAfterTheOutcomeStepsSettled(t *testing.T) {
	base := []store.Leg{stepLeg(10, 1, "s1", "succeeded")}
	// on_success still running: nothing more is released.
	running := phasedView("running", append(append([]store.Leg{}, base...),
		stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", "running"), stepLeg(13, 4, "s1", "pending"), stepLeg(14, 5, "s1", "pending"))...)
	d := Decide(startedAt(running, store.PhaseOnSuccess))
	if d.StartPhase != "" || d.NewState != "" || len(d.QueueLegs) != 0 {
		t.Fatalf("while on_success runs: decision = %+v", d)
	}
	// on_success settled, even failed: always is released, in the finished-run wording.
	for _, state := range []string{"succeeded", "failed"} {
		settled := phasedView("running", append(append([]store.Leg{}, base...),
			stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", state), stepLeg(13, 4, "s1", "pending"), stepLeg(14, 5, "s1", "pending"))...)
		d = Decide(startedAt(settled, store.PhaseOnSuccess))
		if d.StartPhase != store.PhaseAlways || d.NewState != "" || d.WaitReason != FinishedRunStepsText {
			t.Fatalf("on_success %s: decision = %+v", state, d)
		}
		wantIDs(t, "queued legs", d.QueueLegs, 13)
	}
}

func TestDecideReleasesAlwaysStepsAfterFailureStepsToo(t *testing.T) {
	legs := []store.Leg{stepLeg(10, 1, "s1", "failed"), stepLeg(11, 2, "s1", "failed"), stepLeg(12, 3, "s1", "skipped"),
		stepLeg(13, 4, "s1", "pending"), stepLeg(14, 5, "s1", "pending")}
	d := Decide(startedAt(phasedView("running", legs...), store.PhaseOnFailure))
	if d.StartPhase != store.PhaseAlways || d.StartFailureSteps || d.WaitReason != FinishedRunStepsText {
		t.Fatalf("decision = %+v", d)
	}
	wantIDs(t, "queued legs", d.QueueLegs, 13)
}

func TestDecideReleasesAlwaysStepsAtOnceWhenThereAreNoOutcomeSteps(t *testing.T) {
	v := phasedView("running", stepLeg(10, 1, "s1", "succeeded"), stepLeg(13, 4, "s1", "pending"), stepLeg(14, 5, "s1", "pending"))
	d := Decide(v)
	if d.StartPhase != store.PhaseAlways || d.NewState != "" {
		t.Fatalf("decision = %+v", d)
	}
	wantIDs(t, "queued legs", d.QueueLegs, 13)
}

func TestDecideSucceededRunEndsAfterItsAfterSteps(t *testing.T) {
	legs := []store.Leg{stepLeg(10, 1, "s1", "succeeded"), stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", "succeeded"),
		stepLeg(13, 4, "s1", "succeeded"), stepLeg(14, 5, "s1", "succeeded")}
	d := Decide(startedAt(phasedView("running", legs...), store.PhaseOnSuccess, store.PhaseAlways))
	if d.NewState != "succeeded" || d.Reason != "" || !d.ReleaseLocks || d.RestoreAutomatically {
		t.Fatalf("decision = %+v", d)
	}
}

// A run whose steps all succeeded and whose after-step then failed is failed,
// says which step, and starts neither the failure steps nor a restore.
func TestDecideSucceededRunWhoseAfterStepFailedEndsFailedWithoutOnFailureOrRestore(t *testing.T) {
	cases := []struct {
		name                         string
		onSuccess, always, wantNames string
		always2                      string
	}{
		{"on_success step failed", "failed", "succeeded", "tell-team", "succeeded"},
		{"always step failed", "succeeded", "failed", "cron-on", "skipped"},
		{"both failed", "failed", "failed", "tell-team, cron-on", "skipped"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			legs := []store.Leg{stepLeg(10, 1, "s1", "succeeded"), stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", tc.onSuccess),
				stepLeg(13, 4, "s1", tc.always), stepLeg(14, 5, "s1", tc.always2)}
			v := startedAt(phasedView("running", legs...), store.PhaseOnSuccess, store.PhaseAlways)
			v.Run.Kind = "deploy"
			v.Run.JobSnapshot = []byte(`{"on_failure":{"restore":true}}`)
			d := Decide(v)
			if d.NewState != "failed" || d.Reason != FailedAfterwardsPrefix+tc.wantNames || d.RestoreAutomatically || !d.ReleaseLocks || d.StartPhase != "" {
				t.Fatalf("decision = %+v", d)
			}
		})
	}
}

func TestDecideFailedRunKeepsItsOutcomeWhenAnAlwaysStepFailsAndStillRestores(t *testing.T) {
	legs := []store.Leg{stepLeg(10, 1, "s1", "failed"), stepLeg(11, 2, "s1", "succeeded"), stepLeg(12, 3, "s1", "skipped"),
		stepLeg(13, 4, "s1", "failed"), stepLeg(14, 5, "s1", "skipped")}
	v := startedAt(phasedView("running", legs...), store.PhaseOnFailure, store.PhaseAlways)
	v.Run.Kind = "deploy"
	v.Run.JobSnapshot = []byte(`{"on_failure":{"restore":true}}`)
	d := Decide(v)
	want := "no step succeeded" + AlsoFailedAfterwards + "cron-on"
	if d.NewState != "failed" || d.Reason != want || !d.RestoreAutomatically {
		t.Fatalf("decision = %+v, want failed with %q and the restore of the ordinary failure", d, want)
	}
	// Partly succeeded stays partly succeeded.
	legs[0].State = "succeeded"
	legs = append(legs, stepLeg(20, 1, "s2", "failed"))
	d = Decide(startedAt(phasedView("running", legs...), store.PhaseOnFailure, store.PhaseAlways))
	if d.NewState != "partially_succeeded" || !strings.Contains(d.Reason, "cron-on") {
		t.Fatalf("decision = %+v", d)
	}
}

func TestDecideAnUnknownAfterLegSendsTheRunToReconciliation(t *testing.T) {
	for _, phase := range []string{store.PhaseOnSuccess, store.PhaseAlways} {
		legs := []store.Leg{stepLeg(10, 1, "s1", "succeeded"), stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", "succeeded"),
			stepLeg(13, 4, "s1", "succeeded"), stepLeg(14, 5, "s1", "succeeded")}
		if phase == store.PhaseOnSuccess {
			legs[2].State = "unknown"
			legs[3].State, legs[4].State = "pending", "pending"
		} else {
			legs[3].State = "unknown"
			legs[4].State = "skipped"
		}
		released := []string{store.PhaseOnSuccess, store.PhaseAlways}
		if phase == store.PhaseOnSuccess {
			released = released[:1] // always is still held
		}
		d := Decide(startedAt(phasedView("running", legs...), released...))
		if d.NewState != "needs_reconciliation" || d.StartPhase != "" || len(d.QueueLegs) != 0 {
			t.Fatalf("unknown in %s: decision = %+v", phase, d)
		}
	}
}

// Once a person settled the unknown leg, the run goes on where it was: to the
// always steps still held, or to its end.
func TestDecideAReconciledRunGoesOnWithTheNextPhase(t *testing.T) {
	legs := []store.Leg{stepLeg(10, 1, "s1", "succeeded"), stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", "failed"),
		stepLeg(13, 4, "s1", "pending"), stepLeg(14, 5, "s1", "pending")}
	d := Decide(startedAt(phasedView("needs_reconciliation", legs...), store.PhaseOnSuccess))
	if d.StartPhase != store.PhaseAlways || d.NewState != "running" {
		t.Fatalf("decision = %+v", d)
	}
	wantIDs(t, "queued legs", d.QueueLegs, 13)

	legs[3].State, legs[4].State = "succeeded", "succeeded"
	d = Decide(startedAt(phasedView("needs_reconciliation", legs...), store.PhaseOnSuccess, store.PhaseAlways))
	if d.NewState != "failed" || d.Reason != FailedAfterwardsPrefix+"tell-team" {
		t.Fatalf("decision = %+v", d)
	}
}

// Held legs of a phase that was never released are skipped on every path that
// ends the run without releasing them.
func TestDecideSkipsTheLegsOfPhasesThatWereNeverReleased(t *testing.T) {
	t.Run("cancelled before the ordinary steps ended", func(t *testing.T) {
		legs := append([]store.Leg{stepLeg(10, 1, "s1", "cancelled")}, pendingAfterLegs("s1", 11)...)
		v := phasedView("cancelling", legs...)
		v.Run = cancelled(v.Run)
		d := Decide(v)
		wantIDs(t, "cancelled legs", d.CancelLegs, 11, 12, 13, 14)
	})
	t.Run("cancel found by a reconciling run", func(t *testing.T) {
		legs := append([]store.Leg{stepLeg(10, 1, "s1", "succeeded")}, pendingAfterLegs("s1", 11)...)
		v := phasedView("needs_reconciliation", legs...)
		v.Run = cancelled(v.Run)
		d := Decide(v)
		if d.NewState != "cancelled" {
			t.Fatalf("decision = %+v", d)
		}
		wantIDs(t, "skipped legs", d.SkipLegs, 11, 12, 13, 14)
	})
	t.Run("always still held when a reconciling run is cancelled after on_failure ran", func(t *testing.T) {
		legs := []store.Leg{stepLeg(10, 1, "s1", "failed"), stepLeg(11, 2, "s1", "succeeded"), stepLeg(12, 3, "s1", "skipped"),
			stepLeg(13, 4, "s1", "pending"), stepLeg(14, 5, "s1", "pending")}
		v := startedAt(phasedView("needs_reconciliation", legs...), store.PhaseOnFailure)
		v.Run = cancelled(v.Run)
		d := Decide(v)
		if d.NewState != "failed" {
			t.Fatalf("decision = %+v", d)
		}
		wantIDs(t, "skipped legs", d.SkipLegs, 13, 14)
	})
	t.Run("a succeeded run without on_success steps skips the failure steps", func(t *testing.T) {
		v := phasedView("running", stepLeg(10, 1, "s1", "succeeded"), stepLeg(11, 2, "s1", "pending"))
		v.Steps = v.Steps[:2]
		d := Decide(v)
		if d.NewState != "succeeded" {
			t.Fatalf("decision = %+v", d)
		}
		wantIDs(t, "skipped legs", d.SkipLegs, 11)
	})
}

// The held legs of phases not released yet never block the end of the run and
// are never scheduled.
func TestDecideDoesNotScheduleHeldLegsOfAnyPhase(t *testing.T) {
	legs := append([]store.Leg{stepLeg(10, 1, "s1", "running")}, pendingAfterLegs("s1", 11)...)
	d := Decide(phasedView("running", legs...))
	if d.StartPhase != "" || len(d.QueueLegs) != 0 || len(d.SkipLegs) != 0 || d.NewState != "" {
		t.Fatalf("decision = %+v", d)
	}
}

// A cancel while the steps of the outcome run leaves the always steps unrun:
// the end reason says so, and only then.
func TestDecideSaysTheAlwaysStepsDidNotRunAfterACancel(t *testing.T) {
	cancelledView := func(state string, started []string, legs ...store.Leg) View {
		v := startedAt(phasedView(state, legs...), started...)
		v.Run = cancelled(v.Run)
		return v
	}
	t.Run("always legs cancelled while on_success ran", func(t *testing.T) {
		d := Decide(cancelledView("cancelling", []string{store.PhaseOnSuccess},
			stepLeg(10, 1, "s1", "succeeded"), stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", "cancelled"),
			stepLeg(13, 4, "s1", "cancelled"), stepLeg(14, 5, "s1", "cancelled")))
		if d.NewState != "succeeded" || d.Reason != AlwaysDidNotRunNote {
			t.Fatalf("decision = %+v", d)
		}
	})
	t.Run("a failed run keeps its reason and adds the note", func(t *testing.T) {
		d := Decide(cancelledView("cancelling", []string{store.PhaseOnFailure},
			stepLeg(10, 1, "s1", "failed"), stepLeg(11, 2, "s1", "cancelled"), stepLeg(12, 3, "s1", "skipped"),
			stepLeg(13, 4, "s1", "cancelled"), stepLeg(14, 5, "s1", "cancelled")))
		if d.NewState != "failed" || d.Reason != "no step succeeded "+AlwaysDidNotRunNote {
			t.Fatalf("decision = %+v", d)
		}
	})
	t.Run("always legs still held when a reconciling run is cancelled", func(t *testing.T) {
		d := Decide(cancelledView("needs_reconciliation", []string{store.PhaseOnSuccess},
			stepLeg(10, 1, "s1", "succeeded"), stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", "succeeded"),
			stepLeg(13, 4, "s1", "pending"), stepLeg(14, 5, "s1", "pending")))
		if d.NewState != "succeeded" || d.Reason != AlwaysDidNotRunNote {
			t.Fatalf("decision = %+v", d)
		}
		wantIDs(t, "skipped legs", d.SkipLegs, 13, 14)
	})
	t.Run("always steps that ran before the cancel", func(t *testing.T) {
		d := Decide(cancelledView("cancelling", []string{store.PhaseOnSuccess, store.PhaseAlways},
			stepLeg(10, 1, "s1", "succeeded"), stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", "succeeded"),
			stepLeg(13, 4, "s1", "succeeded"), stepLeg(14, 5, "s1", "succeeded")))
		if d.Reason != "" {
			t.Fatalf("reason = %q: the always steps ran", d.Reason)
		}
	})
	t.Run("a job without always steps", func(t *testing.T) {
		v := cancelledView("cancelling", []string{store.PhaseOnSuccess},
			stepLeg(10, 1, "s1", "succeeded"), stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", "cancelled"))
		v.Steps = v.Steps[:3]
		if d := Decide(v); d.Reason != "" {
			t.Fatalf("reason = %q", d.Reason)
		}
	})
}
