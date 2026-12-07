package engine

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const batchViewWait = 2 * time.Minute

// batchView is a run of "deploy" (batched, wait 2m), "verify" that needs it per
// service (step 2) and "tell" that needs it as a whole step (step 3). Legs finish
// finishedAgo before the view's clock.
func batchView(legs ...store.Leg) View {
	snapshot, _ := json.Marshal(spec.Job{})
	r := run("running")
	r.Kind, r.JobSnapshot = "deploy", snapshot
	return View{
		Run: r, Now: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC), LocksHeld: true,
		Steps: []store.RunStep{
			{ID: 1, Name: "deploy", Position: 0, Phase: store.PhaseRun, BatchSize: 2, BatchWait: batchViewWait},
			{ID: 2, Name: "verify", Position: 1, Phase: store.PhaseRun, Needs: []byte(`[{"step":"deploy","scope":"service"}]`)},
			{ID: 3, Name: "tell", Position: 2, Phase: store.PhaseRun, Needs: []byte(`[{"step":"deploy","scope":"step"}]`)},
		},
		Legs: withRevalidated(legs...),
	}
}

// deployLeg is a leg of "deploy" in a wave; finishedAgo < 0 means not finished.
func deployLeg(id int64, wave int, service, state string, finishedAgo time.Duration, now time.Time) store.Leg {
	l := stepLeg(id, 1, service, state)
	l.Batch = wave
	if finishedAgo >= 0 {
		at := now.Add(-finishedAgo)
		l.FinishedAt = &at
	}
	return l
}

// fourInTwoWaves are api, web (wave 1) and worker, cron (wave 2); wave 1 is in
// the state and finished three minutes ago (the wait is over) when it is settled.
func fourInTwoWaves(api, web string) []store.Leg {
	now := batchView().Now
	return []store.Leg{
		deployLeg(10, 1, "api", api, 3*time.Minute, now), deployLeg(11, 1, "web", web, 3*time.Minute, now),
		deployLeg(12, 2, "worker", "pending", -1, now), deployLeg(13, 2, "cron", "pending", -1, now),
	}
}

func TestDecideABatchedStepStartsOnlyItsFirstWave(t *testing.T) {
	now := batchView().Now
	d := Decide(batchView(
		deployLeg(10, 1, "api", "pending", -1, now), deployLeg(11, 1, "web", "pending", -1, now),
		deployLeg(12, 2, "worker", "pending", -1, now), deployLeg(13, 3, "cron", "pending", -1, now)))
	wantIDs(t, "queued legs", d.QueueLegs, 10, 11)
	if len(d.LegSkips) != 0 || len(d.BatchStops) != 0 {
		t.Errorf("nothing is stopped: %+v", d)
	}
}

func TestDecideALaterWaveWaitsWhileALegOfTheWaveBeforeIsNotSettled(t *testing.T) {
	for _, state := range []string{"queued", "claimed", "running", "pending"} {
		d := Decide(batchView(fourInTwoWaves("succeeded", state)...))
		for _, id := range d.QueueLegs {
			if id == 12 || id == 13 {
				t.Errorf("a wave-1 leg %s: wave-2 leg %d was queued", state, id)
			}
		}
		if len(d.LegSkips) != 0 {
			t.Errorf("a wave-1 leg %s: skips = %+v, want none", state, d.LegSkips)
		}
	}
}

func TestDecideALaterWaveWaitsForTheWaitAfterTheLastFinishAndThenOpens(t *testing.T) {
	v := batchView(fourInTwoWaves("succeeded", "succeeded")...)
	finish := func(ago time.Duration) {
		at := v.Now.Add(-ago)
		v.Legs[2].FinishedAt, v.Legs[3].FinishedAt = &at, &at
	}
	finish(batchViewWait - time.Nanosecond)
	wantIDs(t, "queued just before the wait is over", Decide(v).QueueLegs)
	finish(batchViewWait)
	wantIDs(t, "queued exactly when the wait is over", Decide(v).QueueLegs, 12, 13)
}

func TestDecideTheWaitCountsFromTheLastLegOfTheWaveToFinish(t *testing.T) {
	v := batchView(fourInTwoWaves("succeeded", "succeeded")...)
	early, late := v.Now.Add(-10*time.Minute), v.Now.Add(-time.Minute)
	v.Legs[2].FinishedAt, v.Legs[3].FinishedAt = &early, &late
	wantIDs(t, "queued", Decide(v).QueueLegs)
}

func TestDecideAWaveStartsWithNoWaitWhenTheStepHasNone(t *testing.T) {
	v := batchView(fourInTwoWaves("succeeded", "succeeded")...)
	v.Steps[0].BatchWait = 0
	v.Legs[2].FinishedAt, v.Legs[3].FinishedAt = &v.Now, &v.Now
	wantIDs(t, "queued", Decide(v).QueueLegs, 12, 13)
}

func TestDecideAFailedWaveSkipsEveryLegOfTheLaterWavesWithTheReason(t *testing.T) {
	now := batchView().Now
	v := batchView(
		deployLeg(10, 1, "api", "failed", time.Minute, now), deployLeg(11, 1, "web", "succeeded", time.Minute, now),
		deployLeg(12, 2, "worker", "pending", -1, now), deployLeg(13, 2, "cron", "pending", -1, now),
		deployLeg(14, 3, "mailer", "pending", -1, now))
	d := Decide(v)
	wantIDs(t, "queued legs", d.QueueLegs)
	reason := "not started: batch 1 of 3 did not succeed (api failed)"
	want := []LegSkip{{12, reason}, {13, reason}, {14, reason}}
	if len(d.LegSkips) != len(want) {
		t.Fatalf("skips = %+v, want %+v", d.LegSkips, want)
	}
	for i, s := range d.LegSkips {
		if s != want[i] {
			t.Errorf("skip %d = %+v, want %+v", i, s, want[i])
		}
	}
	wantIDs(t, "plain skips", d.SkipLegs)
	if len(d.BatchStops) != 1 || d.BatchStops[0].Step != "deploy" {
		t.Fatalf("stops = %+v, want one for deploy", d.BatchStops)
	}
	wantIDs(t, "legs of the stop", d.BatchStops[0].LegIDs, 12, 13, 14)
	line := "Step deploy: batch 1 of 3 did not succeed (api failed). Batches 2 and 3 are not started: worker, cron, mailer."
	if d.BatchStops[0].Line != line {
		t.Errorf("line = %q, want %q", d.BatchStops[0].Line, line)
	}
}

func TestDecideEveryWayAWaveCanEndWithoutPassingStopsTheLaterWaves(t *testing.T) {
	for _, state := range []string{"failed", "skipped", "cancelled", "unknown"} {
		d := Decide(batchView(fourInTwoWaves("succeeded", state)...))
		wantIDs(t, "queued after "+state, d.QueueLegs)
		if len(d.LegSkips) != 2 || !strings.Contains(d.LegSkips[0].Reason, "(web "+state+")") {
			t.Errorf("a wave-1 leg %s: skips = %+v, want both later legs skipped naming web", state, d.LegSkips)
		}
	}
}

func TestDecideAWaveThatIsOpenRunsToItsEndEvenWhenOneOfItsLegsFailed(t *testing.T) {
	now := batchView().Now
	d := Decide(batchView(
		deployLeg(10, 1, "api", "succeeded", time.Hour, now), deployLeg(11, 1, "web", "succeeded", time.Hour, now),
		deployLeg(12, 2, "worker", "failed", time.Second, now), deployLeg(13, 2, "cron", "running", -1, now),
		deployLeg(14, 3, "mailer", "pending", -1, now)))
	if len(d.LegSkips) != 0 || len(d.QueueLegs) != 0 {
		t.Fatalf("decision = %+v: wave 3 waits for cron, nothing is skipped yet", d)
	}
}

func TestDecideALaterWaveIsSkippedOnceTheWaveThatFailedIsSettled(t *testing.T) {
	now := batchView().Now
	d := Decide(batchView(
		deployLeg(10, 1, "api", "succeeded", time.Hour, now), deployLeg(11, 1, "web", "succeeded", time.Hour, now),
		deployLeg(12, 2, "worker", "failed", time.Second, now), deployLeg(13, 2, "cron", "succeeded", time.Second, now),
		deployLeg(14, 3, "mailer", "pending", -1, now)))
	if len(d.LegSkips) != 1 || d.LegSkips[0].LegID != 14 || d.LegSkips[0].Reason != "not started: batch 2 of 3 did not succeed (worker failed)" {
		t.Fatalf("skips = %+v", d.LegSkips)
	}
	if want := "Step deploy: batch 2 of 3 did not succeed (worker failed). Batch 3 is not started: mailer."; d.BatchStops[0].Line != want {
		t.Errorf("line = %q, want %q", d.BatchStops[0].Line, want)
	}
}

func TestDecideAFailureThatHasTriesLeftDoesNotStopTheWaves(t *testing.T) {
	v := batchView(fourInTwoWaves("succeeded", "failed")...)
	v.Steps[0].RetryAttempts, v.Steps[0].RetryWait = 3, time.Minute
	v.Legs[3].Try = 1
	d := Decide(v)
	if len(d.RetryLegs) != 1 || d.RetryLegs[0].LegID != 11 {
		t.Fatalf("decision = %+v, want leg 11 tried again", d)
	}
	if len(d.LegSkips) != 0 || len(d.QueueLegs) != 0 {
		t.Errorf("the wave waits through the tries: %+v", d)
	}
}

func TestDecideAFailureOnItsLastTryStopsTheWaves(t *testing.T) {
	v := batchView(fourInTwoWaves("succeeded", "failed")...)
	v.Steps[0].RetryAttempts, v.Steps[0].RetryWait = 3, time.Minute
	v.Legs[3].Try = 3
	d := Decide(v)
	if len(d.RetryLegs) != 0 || len(d.LegSkips) != 2 {
		t.Fatalf("decision = %+v, want both later legs skipped", d)
	}
}

func TestDecideAnAllowedFailureLetsTheWavesGoOn(t *testing.T) {
	v := batchView(fourInTwoWaves("succeeded", "failed")...)
	v.Steps[0].AllowFailure = true
	wantIDs(t, "queued", Decide(v).QueueLegs, 12, 13)
	if d := Decide(v); len(d.LegSkips) != 0 {
		t.Errorf("skips = %+v", d.LegSkips)
	}
}

func TestDecideAnAllowedFailureDoesNotPassASkippedOrUnknownLeg(t *testing.T) {
	for _, state := range []string{"skipped", "cancelled", "unknown"} {
		v := batchView(fourInTwoWaves("succeeded", state)...)
		v.Steps[0].AllowFailure = true
		if d := Decide(v); len(d.LegSkips) != 2 {
			t.Errorf("allow_failure with a %s leg: %+v, want the later legs skipped", state, d)
		}
	}
}

func TestDecideASkippedStepEndsTheRunPartiallySucceededOnceEveryLegIsSettled(t *testing.T) {
	now := batchView().Now
	v := batchView(
		deployLeg(10, 1, "api", "failed", time.Minute, now), deployLeg(11, 1, "web", "succeeded", time.Minute, now),
		deployLeg(12, 2, "worker", "skipped", time.Minute, now), deployLeg(13, 2, "cron", "skipped", time.Minute, now),
		stepLeg(20, 2, "api", "skipped"), stepLeg(21, 2, "web", "succeeded"),
		stepLeg(22, 2, "worker", "skipped"), stepLeg(23, 2, "cron", "skipped"),
		stepLeg(30, 3, "api", "skipped"), stepLeg(31, 3, "web", "skipped"),
		stepLeg(32, 3, "worker", "skipped"), stepLeg(33, 3, "cron", "skipped"))
	d := Decide(v)
	if d.NewState != "partially_succeeded" || len(d.LegSkips) != 0 {
		t.Fatalf("decision = %+v, want partially_succeeded", d)
	}
}

func TestDecideAStoppedStepsDependentsAreSkippedAsAlways(t *testing.T) {
	now := batchView().Now
	v := batchView(
		deployLeg(10, 1, "api", "failed", time.Minute, now), deployLeg(11, 1, "web", "succeeded", time.Minute, now),
		deployLeg(12, 2, "worker", "skipped", time.Minute, now), deployLeg(13, 2, "cron", "skipped", time.Minute, now),
		stepLeg(20, 2, "api", "pending"), stepLeg(21, 2, "web", "pending"),
		stepLeg(22, 2, "worker", "pending"), stepLeg(23, 2, "cron", "pending"),
		stepLeg(30, 3, "api", "pending"), stepLeg(31, 3, "web", "pending"),
		stepLeg(32, 3, "worker", "pending"), stepLeg(33, 3, "cron", "pending"))
	d := Decide(v)
	wantIDs(t, "queued", d.QueueLegs, 21)
	wantIDs(t, "skipped", d.SkipLegs, 20, 22, 23, 30, 31, 32, 33)
}

func TestDecideAServiceScopedNeedStartsWithoutWaitingForTheWaveOrTheWait(t *testing.T) {
	now := batchView().Now
	d := Decide(batchView(
		deployLeg(10, 1, "api", "succeeded", time.Second, now), deployLeg(11, 1, "web", "running", -1, now),
		deployLeg(12, 2, "worker", "pending", -1, now),
		stepLeg(20, 2, "api", "pending"), stepLeg(21, 2, "web", "pending"), stepLeg(22, 2, "worker", "pending"),
		stepLeg(30, 3, "api", "pending"), stepLeg(31, 3, "web", "pending"), stepLeg(32, 3, "worker", "pending")))
	wantIDs(t, "queued", d.QueueLegs, 20)
	wantIDs(t, "skipped", d.SkipLegs)
}

func TestDecideAWholeStepNeedWaitsForEveryWave(t *testing.T) {
	v := batchView(fourInTwoWaves("succeeded", "succeeded")...)
	v.Legs[4].State, v.Legs[5].State = "succeeded", "pending" // wave 2: worker done, cron not started
	v.Legs = append(v.Legs, stepLeg(30, 3, "api", "pending"))
	d := Decide(v)
	wantIDs(t, "queued", d.QueueLegs, 13) // wave 2 is open; tell waits for cron
	wantIDs(t, "skipped", d.SkipLegs)
}

func TestDecideALegSkippedByItsOwnNeedsStopsTheLaterWaves(t *testing.T) {
	v := batchView(fourInTwoWaves("succeeded", "skipped")...)
	if d := Decide(v); len(d.LegSkips) != 2 || !strings.Contains(d.LegSkips[0].Reason, "(web skipped)") {
		t.Fatalf("skips = %+v", d.LegSkips)
	}
}

func TestDecideLegsWithoutABatchAreUntouched(t *testing.T) {
	v := batchView(stepLeg(10, 1, "api", "pending"), stepLeg(11, 1, "web", "pending"), stepLeg(12, 1, "worker", "pending"))
	v.Steps[0].BatchSize, v.Steps[0].BatchWait = 0, 0
	wantIDs(t, "queued", Decide(v).QueueLegs, 10, 11, 12)
}

func TestDecideAStoppedStepIsNotSkippedAgainOnceItsLegsAreSettled(t *testing.T) {
	v := batchView(fourInTwoWaves("succeeded", "failed")...)
	for i := range v.Legs {
		if v.Legs[i].State == "pending" {
			v.Legs[i].State = "skipped"
		}
	}
	if d := Decide(v); len(d.LegSkips) != 0 || len(d.BatchStops) != 0 {
		t.Fatalf("decision = %+v, want no new skips", d)
	}
}

func TestBatchStopLineWordsOneTwoAndManyBatches(t *testing.T) {
	reason := "not started: batch 2 of 5 did not succeed (api failed)"
	cases := []struct {
		skipped []batchSkipped
		want    string
	}{
		{[]batchSkipped{{3, "worker"}}, "Step deploy: batch 2 of 5 did not succeed (api failed). Batch 3 is not started: worker."},
		{[]batchSkipped{{3, "worker"}, {4, "cron"}}, "Step deploy: batch 2 of 5 did not succeed (api failed). Batches 3 and 4 are not started: worker, cron."},
		{[]batchSkipped{{3, "worker"}, {4, "cron"}, {5, "mailer"}, {5, "cache"}}, "Step deploy: batch 2 of 5 did not succeed (api failed). Batches 3, 4 and 5 are not started: worker, cron, mailer, cache."},
	}
	for _, c := range cases {
		if got := batchStopLine("deploy", reason, c.skipped); got != c.want {
			t.Errorf("line = %q, want %q", got, c.want)
		}
	}
}

// Leg finish times written by runners come from the database clock, so the
// wait is judged on View.DBNow, not on the orchestrator's View.Now.
func TestDecideTheBatchWaitIsJudgedOnTheDatabaseClockNotOnNow(t *testing.T) {
	v := batchView(fourInTwoWaves("succeeded", "succeeded")...)
	finish := v.Now
	v.Legs[2].FinishedAt, v.Legs[3].FinishedAt = &finish, &finish
	v.Now, v.DBNow = finish.Add(time.Hour), finish.Add(batchViewWait-time.Second)
	wantIDs(t, "queued while the database clock is before the wait", Decide(v).QueueLegs)
	v.Now, v.DBNow = finish, finish.Add(batchViewWait)
	wantIDs(t, "queued once the database clock has passed the wait", Decide(v).QueueLegs, 12, 13)
}

// In production no clock is given: the batch wait must then be judged on the
// database's clock, which stamps a runner's finish. A test clock keeps its own.
func TestNewWithoutAClockJudgesTheBatchWaitOnTheDatabaseClock(t *testing.T) {
	if !New(Deps{}).dbClock {
		t.Error("an engine without a clock does not read the database clock for the batch wait")
	}
	if New(Deps{Now: time.Now}).dbClock {
		t.Error("an engine with a given clock reads the database clock instead of it")
	}
}
