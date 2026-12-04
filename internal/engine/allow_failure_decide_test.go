package engine

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// allowView is a run of "warm" (allow_failure, step 1), "restart" that needs
// it per service (step 2), "tell" that needs it as a whole step (step 3) and
// the on_failure step "cleanup" (step 4).
func allowView(state string, legs ...store.Leg) View {
	snapshot, _ := json.Marshal(spec.Job{OnFailure: &spec.OnFailure{Restore: true}})
	r := run(state)
	r.Kind, r.JobSnapshot = "deploy", snapshot
	return View{
		Run: r, Now: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), LocksHeld: true,
		Steps: []store.RunStep{
			{ID: 1, Name: "warm", Position: 0, Phase: store.PhaseRun, AllowFailure: true},
			{ID: 2, Name: "restart", Position: 1, Phase: store.PhaseRun, Needs: []byte(`[{"step":"warm","scope":"service"}]`)},
			{ID: 3, Name: "tell", Position: 2, Phase: store.PhaseRun, Needs: []byte(`[{"step":"warm","scope":"step"}]`)},
			{ID: 4, Name: "cleanup", Position: 3, Phase: store.PhaseOnFailure},
		},
		Legs: withRevalidated(legs...),
	}
}

func TestDecideARunWhoseOnlyFailureIsAllowedSucceedsAndNamesIt(t *testing.T) {
	v := allowView("running",
		stepLeg(10, 1, "api", "failed"), stepLeg(11, 1, "web", "succeeded"),
		stepLeg(20, 2, "api", "succeeded"), stepLeg(21, 2, "web", "succeeded"),
		stepLeg(30, 3, "api", "succeeded"), stepLeg(31, 3, "web", "succeeded"),
		stepLeg(40, 4, "api", "pending"), stepLeg(41, 4, "web", "pending"))
	d := Decide(v)
	if d.NewState != "succeeded" || !d.ReleaseLocks {
		t.Fatalf("decision = %+v, want succeeded", d)
	}
	if d.Reason != "Succeeded with warnings: warm failed for api" {
		t.Errorf("reason = %q", d.Reason)
	}
	if d.StartFailureSteps || d.RestoreAutomatically {
		t.Errorf("an allowed failure started the failure steps or a restore: %+v", d)
	}
	wantIDs(t, "held failure legs skipped", d.SkipLegs, 40, 41)
}

func TestDecideARunWhereEveryLegOfTheAllowedStepFailedStillSucceeds(t *testing.T) {
	v := allowView("running", stepLeg(10, 1, "api", "failed"), stepLeg(20, 2, "api", "succeeded"), stepLeg(30, 3, "api", "succeeded"), stepLeg(40, 4, "api", "pending"))
	if d := Decide(v); d.NewState != "succeeded" {
		t.Fatalf("decision = %+v", d)
	}
}

func TestDecideStepsThatNeedAnAllowedFailureRunAsAfterASuccess(t *testing.T) {
	v := allowView("running",
		stepLeg(10, 1, "api", "failed"), stepLeg(11, 1, "web", "succeeded"),
		stepLeg(20, 2, "api", "pending"), stepLeg(21, 2, "web", "pending"),
		stepLeg(30, 3, "api", "pending"), stepLeg(31, 3, "web", "pending"),
		stepLeg(40, 4, "api", "pending"), stepLeg(41, 4, "web", "pending"))
	d := Decide(v)
	wantIDs(t, "queued legs", d.QueueLegs, 20, 21, 30, 31)
	wantIDs(t, "skipped legs", d.SkipLegs)
	if d.NewState != "" {
		t.Errorf("decision = %+v", d)
	}
}

func TestDecideAnAllowedFailureThatIsStillBeingRetriedWaits(t *testing.T) {
	v := allowView("running", stepLeg(10, 1, "api", "failed"), stepLeg(20, 2, "api", "pending"))
	v.Steps[0].RetryAttempts, v.Steps[0].RetryWait = 3, time.Minute
	v.Legs[2].Try = 1
	d := Decide(v)
	if len(d.RetryLegs) != 1 || d.RetryLegs[0].LegID != 10 {
		t.Fatalf("decision = %+v, want leg 10 tried again", d)
	}
	wantIDs(t, "queued legs", d.QueueLegs) // the step that needs it waits for the try
	wantIDs(t, "skipped legs", d.SkipLegs)

	// After the last try the failure is final, and then it is allowed.
	v.Legs[2].Try = 3
	d = Decide(v)
	if len(d.RetryLegs) != 0 || len(d.GiveUpLegs) != 1 {
		t.Fatalf("decision = %+v, want leg 10 given up", d)
	}
	wantIDs(t, "queued legs", d.QueueLegs, 20)
}

func TestDecideAFailureThatIsNotAllowedStillDoesEverything(t *testing.T) {
	v := allowView("running",
		stepLeg(10, 1, "api", "failed"), stepLeg(11, 1, "web", "succeeded"),
		stepLeg(20, 2, "api", "succeeded"), stepLeg(21, 2, "web", "failed"),
		stepLeg(30, 3, "api", "skipped"), stepLeg(31, 3, "web", "skipped"),
		stepLeg(40, 4, "api", "pending"), stepLeg(41, 4, "web", "pending"))
	d := Decide(v)
	if !d.StartFailureSteps || d.NewState != "" {
		t.Fatalf("decision = %+v, want the failure steps released", d)
	}
	wantIDs(t, "queued legs", d.QueueLegs, 40, 41)
}

func TestDecideAFailedDependentOfAnAllowedFailureCountsFully(t *testing.T) {
	// restart failed for api (not allowed); warm failed for api (allowed): the run failed
	// partly, because web restarted.
	v := allowView("running",
		stepLeg(10, 1, "api", "failed"), stepLeg(11, 1, "web", "succeeded"),
		stepLeg(20, 2, "api", "failed"), stepLeg(21, 2, "web", "succeeded"),
		stepLeg(30, 3, "api", "succeeded"), stepLeg(31, 3, "web", "succeeded"),
		stepLeg(40, 4, "api", "succeeded"), stepLeg(41, 4, "web", "succeeded"))
	v.Run.FailureStepsStartedAt = &v.Now
	if d := Decide(v); d.NewState != "partially_succeeded" || !d.RestoreAutomatically {
		t.Fatalf("decision = %+v", d)
	}
	// Nothing really succeeded and one real failure: failed, not partial.
	v = allowView("running", stepLeg(10, 1, "api", "failed"), stepLeg(20, 2, "api", "failed"), stepLeg(40, 4, "api", "succeeded"))
	v.Run.FailureStepsStartedAt = &v.Now
	if d := Decide(v); d.NewState != "failed" {
		t.Fatalf("decision = %+v", d)
	}
}

func TestDecideAnUnknownLegOfAnAllowedStepIsNeverAllowed(t *testing.T) {
	v := allowView("running", stepLeg(10, 1, "api", "unknown"), stepLeg(11, 1, "web", "failed"),
		stepLeg(20, 2, "api", "skipped"), stepLeg(21, 2, "web", "succeeded"), stepLeg(30, 3, "api", "skipped"), stepLeg(31, 3, "web", "skipped"),
		stepLeg(40, 4, "api", "pending"), stepLeg(41, 4, "web", "pending"))
	d := Decide(v)
	if d.NewState != "needs_reconciliation" || d.StartFailureSteps {
		t.Fatalf("decision = %+v", d)
	}
	// An unknown leg skips the steps that need it, unlike an allowed failure.
	v = allowView("running", stepLeg(10, 1, "api", "unknown"), stepLeg(20, 2, "api", "pending"), stepLeg(30, 3, "api", "pending"))
	d = Decide(v)
	wantIDs(t, "skipped legs", d.SkipLegs, 20, 30)
}

func TestDecideACancelledLegIsNotAnAllowedFailure(t *testing.T) {
	v := allowView("cancelling", stepLeg(10, 1, "api", "cancelled"), stepLeg(11, 1, "web", "failed"),
		stepLeg(20, 2, "api", "skipped"), stepLeg(21, 2, "web", "cancelled"), stepLeg(30, 3, "api", "skipped"), stepLeg(31, 3, "web", "skipped"),
		stepLeg(40, 4, "api", "cancelled"), stepLeg(41, 4, "web", "cancelled"))
	v.Run = cancelled(v.Run)
	if d := Decide(v); d.NewState != "cancelled" {
		t.Fatalf("decision = %+v", d)
	}
	// An allowed step whose leg was cancelled does not let its dependents run.
	v = allowView("running", stepLeg(10, 1, "api", "cancelled"), stepLeg(20, 2, "api", "pending"), stepLeg(30, 3, "api", "pending"))
	wantIDs(t, "skipped legs", Decide(v).SkipLegs, 20, 30)
}

func TestDecideAFailedAllowedFailureStepOfOnFailureIsNotNamedAfterwards(t *testing.T) {
	steps := []store.RunStep{
		{ID: 1, Name: "deploy", Position: 0, Phase: store.PhaseRun},
		{ID: 2, Name: "tell", Position: 1, Phase: store.PhaseOnFailure, AllowFailure: true},
		{ID: 3, Name: "page", Position: 2, Phase: store.PhaseOnFailure},
	}
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	v := View{Run: run("running"), Now: at, LocksHeld: true, Steps: steps}
	v.Run.FailureStepsStartedAt = &at
	v.Legs = withRevalidated(stepLeg(10, 1, "s1", "failed"), stepLeg(11, 2, "s1", "failed"), stepLeg(12, 3, "s1", "succeeded"))
	d := Decide(v)
	if d.NewState != "failed" || strings.Contains(d.Reason, AlsoFailedAfterwards) {
		t.Fatalf("decision = %+v, want failed without calling the allowed failure a failure", d)
	}
	if want := "no step succeeded" + AllowedToFailAfterwards + "tell"; d.Reason != want {
		t.Fatalf("reason = %q, want %q", d.Reason, want)
	}
	v.Legs = withRevalidated(stepLeg(10, 1, "s1", "failed"), stepLeg(11, 2, "s1", "failed"), stepLeg(12, 3, "s1", "failed"))
	d = Decide(v)
	if want := "no step succeeded" + AlsoFailedAfterwards + "page" + AllowedToFailAfterwards + "tell"; d.Reason != want {
		t.Fatalf("reason = %q, want %q", d.Reason, want)
	}
}

func TestAllowedFailuresAreListedByStepThenService(t *testing.T) {
	v := allowView("succeeded", stepLeg(10, 1, "web", "failed"), stepLeg(11, 1, "api", "failed"), stepLeg(12, 1, "db", "succeeded"))
	v.Legs[2].FailureShort = "no such alias"
	got := AllowedFailures(v.Steps, v.Legs)
	if len(got) != 2 || got[0].Service != "api" || got[1].Service != "web" || got[0].Step != "warm" {
		t.Fatalf("allowed failures = %+v", got)
	}
	if text := AllowedWarningsReason(got); text != "Succeeded with warnings: warm failed for api, web" {
		t.Errorf("reason = %q", text)
	}
	many := make([]AllowedFailure, 0, 8)
	for i := 0; i < 8; i++ {
		many = append(many, AllowedFailure{Step: "warm", Service: string(rune('a' + i))})
	}
	if text := AllowedWarningsReason(many); text != "Succeeded with warnings: warm failed for a, b, c, d, e and 3 more" {
		t.Errorf("reason = %q", text)
	}
}

func TestDecideAnAllowedLegSettledAsFailedWithSkippedDependentsStillFailsTheRun(t *testing.T) {
	// The person settled the unknown leg of "warm" as failed; its dependents were
	// skipped while it was unknown. Skipped legs are no successes: the run failed.
	v := allowView("needs_reconciliation", stepLeg(10, 1, "api", "failed"),
		stepLeg(20, 2, "api", "skipped"), stepLeg(30, 3, "api", "skipped"), stepLeg(40, 4, "api", "pending"))
	d := Decide(v)
	if !d.StartFailureSteps || d.NewState != "running" {
		t.Fatalf("decision = %+v, want the failure steps released", d)
	}
	v = allowView("running", stepLeg(10, 1, "api", "failed"),
		stepLeg(20, 2, "api", "skipped"), stepLeg(30, 3, "api", "skipped"), stepLeg(40, 4, "api", "succeeded"))
	at := v.Now
	v.Run.FailureStepsStartedAt = &at
	if d := Decide(v); d.NewState != "failed" || !d.ReleaseLocks {
		t.Fatalf("decision = %+v, want failed", d)
	}
}

func TestAllowedFailuresLeaveAnUnknownLegOut(t *testing.T) {
	v := allowView("running", stepLeg(10, 1, "api", "unknown"))
	if got := AllowedFailures(v.Steps, v.Legs); len(got) != 0 {
		t.Fatalf("allowed failures = %+v", got)
	}
}

// allowedIn marks the steps with the given ids of a phased job as allow_failure.
func allowedIn(v View, ids ...int64) View {
	steps := append([]store.RunStep(nil), v.Steps...)
	for i := range steps {
		for _, id := range ids {
			if steps[i].ID == id {
				steps[i].AllowFailure = true
			}
		}
	}
	v.Steps = steps
	return v
}

func TestDecideAnAllowedFailureInAnAfterBlockDoesNotFailTheRun(t *testing.T) {
	cases := []struct {
		name       string
		allowed    int64
		legs       []store.Leg
		wantState  string
		wantReason string
	}{
		{"on_success", 3, []store.Leg{stepLeg(10, 1, "s1", "succeeded"), stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", "failed"),
			stepLeg(13, 4, "s1", "succeeded"), stepLeg(14, 5, "s1", "succeeded")}, "succeeded", "Succeeded with warnings: tell-team failed for s1"},
		{"always", 4, []store.Leg{stepLeg(10, 1, "s1", "succeeded"), stepLeg(11, 2, "s1", "skipped"), stepLeg(12, 3, "s1", "succeeded"),
			stepLeg(13, 4, "s1", "failed"), stepLeg(14, 5, "s1", "skipped")}, "succeeded", "Succeeded with warnings: cron-on failed for s1"},
		{"on_failure", 2, []store.Leg{stepLeg(10, 1, "s1", "failed"), stepLeg(11, 2, "s1", "failed"), stepLeg(12, 3, "s1", "skipped"),
			stepLeg(13, 4, "s1", "succeeded"), stepLeg(14, 5, "s1", "succeeded")}, "failed", defaultEndReason("failed") + AllowedToFailAfterwards + "undo"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			phases := []string{store.PhaseOnSuccess, store.PhaseAlways}
			if tc.wantState == "failed" {
				phases = []string{store.PhaseOnFailure, store.PhaseAlways}
			}
			d := Decide(allowedIn(startedAt(phasedView("running", tc.legs...), phases...), tc.allowed))
			if d.NewState != tc.wantState || d.Reason != tc.wantReason || !d.ReleaseLocks {
				t.Fatalf("decision = %+v, want %s %q", d, tc.wantState, tc.wantReason)
			}
		})
	}
}

func TestDecideOnlyAllowedFailuresReleaseOnSuccessAndSkipOnFailure(t *testing.T) {
	legs := append([]store.Leg{stepLeg(10, 1, "s1", "failed")}, pendingAfterLegs("s1", 11)...)
	d := Decide(allowedIn(phasedView("running", legs...), 1))
	if d.StartPhase != store.PhaseOnSuccess || d.StartFailureSteps {
		t.Fatalf("decision = %+v, want the on_success steps released", d)
	}
	wantIDs(t, "skipped legs: the failure step", d.SkipLegs, 11)
}

func TestDecideARealFailureBesideAnAllowedOneReleasesOnFailure(t *testing.T) {
	v := allowedIn(phasedView("running"), 1)
	v.Steps = append(v.Steps, store.RunStep{ID: 6, Name: "build", Position: 5, Phase: store.PhaseRun})
	v.Legs = withRevalidated(append([]store.Leg{stepLeg(10, 1, "s1", "failed"), stepLeg(20, 6, "s1", "failed")}, pendingAfterLegs("s1", 11)...)...)
	d := Decide(v)
	if d.StartPhase != store.PhaseOnFailure || !d.StartFailureSteps {
		t.Fatalf("decision = %+v, want the on_failure steps released", d)
	}
	wantIDs(t, "skipped legs: the success step", d.SkipLegs, 12)
}
