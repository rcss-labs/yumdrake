package engine

import (
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

var batchBase = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// batchLeg is a leg of a batched step: wave, service, state, and the minutes
// after batchBase it finished (negative: not finished).
func batchLeg(id int64, wave int, service, state string, finishedMin int) store.Leg {
	leg := store.Leg{ID: id, Kind: "step", Service: service, State: state, Batch: wave}
	if finishedMin >= 0 {
		at := batchBase.Add(time.Duration(finishedMin) * time.Minute)
		leg.FinishedAt = &at
	}
	return leg
}

var twoMinutes = store.RunStep{BatchSize: 2, BatchWait: 2 * time.Minute}

func TestJudgeBatchOpensTheFirstWaveAndAStepWithoutBatch(t *testing.T) {
	legs := []store.Leg{batchLeg(1, 1, "a", "running", -1), batchLeg(2, 2, "b", "pending", -1)}
	if g := JudgeBatch(twoMinutes, legs, 1, batchBase); g.Verdict != BatchOpen {
		t.Errorf("wave 1 = %+v, want open", g)
	}
	if g := JudgeBatch(store.RunStep{}, legs, 2, batchBase); g.Verdict != BatchOpen {
		t.Errorf("no batch = %+v, want open", g)
	}
}

func TestJudgeBatchWaitsWhileAnEarlierLegIsNotSettled(t *testing.T) {
	for _, state := range []string{"running", "queued", "claimed", "pending"} {
		legs := []store.Leg{batchLeg(1, 1, "a", "succeeded", 0), batchLeg(2, 1, "b", state, -1), batchLeg(3, 2, "c", "pending", -1)}
		g := JudgeBatch(twoMinutes, legs, 2, batchBase.Add(time.Hour))
		if g.Verdict != BatchWaiting || !g.OpensAt.IsZero() {
			t.Errorf("a wave-1 leg %s: %+v, want waiting without a time", state, g)
		}
	}
}

func TestJudgeBatchOpensOnceTheWaitHasPassedFromTheLastFinish(t *testing.T) {
	legs := []store.Leg{batchLeg(1, 1, "a", "succeeded", 0), batchLeg(2, 1, "b", "succeeded", 3), batchLeg(3, 2, "c", "pending", -1)}
	opens := batchBase.Add(5 * time.Minute) // the later finish (3m) plus the wait (2m)
	g := JudgeBatch(twoMinutes, legs, 2, opens.Add(-time.Nanosecond))
	if g.Verdict != BatchWaiting || !g.OpensAt.Equal(opens) {
		t.Errorf("just before = %+v, want waiting until %v", g, opens)
	}
	if g = JudgeBatch(twoMinutes, legs, 2, opens); g.Verdict != BatchOpen {
		t.Errorf("exactly at the time = %+v, want open", g)
	}
	if g = JudgeBatch(twoMinutes, legs, 2, opens.Add(time.Second)); g.Verdict != BatchOpen {
		t.Errorf("after = %+v, want open", g)
	}
}

func TestJudgeBatchCountsARetriedSuccessFromItsLastFinish(t *testing.T) {
	// The retried leg succeeded at 10m, long after its sibling: the wait runs from then.
	legs := []store.Leg{batchLeg(1, 1, "a", "succeeded", 0), batchLeg(2, 1, "b", "succeeded", 10), batchLeg(3, 2, "c", "pending", -1)}
	g := JudgeBatch(twoMinutes, legs, 2, batchBase.Add(11*time.Minute))
	if g.Verdict != BatchWaiting || !g.OpensAt.Equal(batchBase.Add(12*time.Minute)) {
		t.Errorf("= %+v, want waiting until 12m", g)
	}
}

func TestJudgeBatchLetsAnAllowedFailurePass(t *testing.T) {
	legs := []store.Leg{batchLeg(1, 1, "a", "succeeded", 0), batchLeg(2, 1, "b", "failed", 1), batchLeg(3, 2, "c", "pending", -1)}
	step := twoMinutes
	if g := JudgeBatch(step, legs, 2, batchBase.Add(time.Hour)); g.Verdict != BatchStopped {
		t.Errorf("a failure = %+v, want stopped", g)
	}
	step.AllowFailure = true
	if g := JudgeBatch(step, legs, 2, batchBase.Add(time.Hour)); g.Verdict != BatchOpen {
		t.Errorf("an allowed failure = %+v, want open", g)
	}
	// Allowed failure does not make a skipped or unknown leg pass.
	legs[1].State = "unknown"
	if g := JudgeBatch(step, legs, 2, batchBase.Add(time.Hour)); g.Verdict != BatchStopped {
		t.Errorf("unknown with allow_failure = %+v, want stopped", g)
	}
}

func TestJudgeBatchStopsAtAWaveThatDidNotSucceedAndSaysWhich(t *testing.T) {
	legs := []store.Leg{
		batchLeg(1, 1, "api", "succeeded", 0),
		batchLeg(2, 1, "web", "succeeded", 0),
		batchLeg(3, 2, "worker", "failed", 1),
		batchLeg(4, 2, "cron", "cancelled", 1),
		batchLeg(5, 2, "mailer", "succeeded", 1),
		batchLeg(6, 3, "a", "pending", -1),
		batchLeg(7, 4, "b", "pending", -1),
	}
	g := JudgeBatch(twoMinutes, legs, 3, batchBase.Add(time.Hour))
	want := "not started: batch 2 of 4 did not succeed (worker failed, cron cancelled)"
	if g.Verdict != BatchStopped || g.StoppedAt != 2 || g.Waves != 4 || g.Reason != want {
		t.Errorf("= %+v, want stopped at 2 of 4: %s", g, want)
	}
	if got := JudgeBatch(twoMinutes, legs, 4, batchBase.Add(time.Hour)); got.Verdict != BatchStopped || got.StoppedAt != 2 {
		t.Errorf("wave 4 = %+v, want the same stop", got)
	}
	// Skipped and unknown legs do not pass either.
	for _, state := range []string{"skipped", "unknown"} {
		legs := []store.Leg{batchLeg(1, 1, "api", state, 0), batchLeg(2, 2, "web", "pending", -1)}
		g := JudgeBatch(twoMinutes, legs, 2, batchBase.Add(time.Hour))
		if g.Verdict != BatchStopped || g.Reason != "not started: batch 1 of 2 did not succeed (api "+state+")" {
			t.Errorf("%s: %+v", state, g)
		}
	}
}

func TestJudgeBatchLetsAStoppedEarlierWaveWinOverALaterUnsettledOne(t *testing.T) {
	legs := []store.Leg{
		batchLeg(1, 1, "a", "failed", 0),
		batchLeg(2, 1, "b", "succeeded", 0),
		batchLeg(3, 2, "c", "running", -1), // cannot be, but a stop already stands
		batchLeg(4, 3, "d", "pending", -1),
	}
	if g := JudgeBatch(twoMinutes, legs, 3, batchBase); g.Verdict != BatchStopped || g.StoppedAt != 1 {
		t.Errorf("= %+v, want stopped at 1", g)
	}
	// While a wave still has an unsettled leg it has not stopped yet.
	legs[0].State = "running"
	if g := JudgeBatch(twoMinutes, legs, 3, batchBase); g.Verdict != BatchWaiting {
		t.Errorf("= %+v, want waiting", g)
	}
}

func TestBatchWavesAndNextBatchAt(t *testing.T) {
	legs := []store.Leg{batchLeg(1, 1, "a", "succeeded", 0), batchLeg(2, 1, "b", "succeeded", 1), batchLeg(3, 2, "c", "pending", -1), batchLeg(4, 3, "d", "pending", -1)}
	if got := BatchWaves(legs); got != 3 {
		t.Errorf("BatchWaves = %d, want 3", got)
	}
	if got := BatchWaves([]store.Leg{{Kind: "step"}}); got != 0 {
		t.Errorf("BatchWaves without batch = %d, want 0", got)
	}
	next := NextBatchAt(twoMinutes, legs, batchBase.Add(2*time.Minute))
	if next == nil || !next.Equal(batchBase.Add(3*time.Minute)) {
		t.Errorf("NextBatchAt = %v, want 3m", next)
	}
	// Wave 2 is open and not yet queued: wave 3 waits on it, not on the clock.
	if next := NextBatchAt(twoMinutes, legs, batchBase.Add(10*time.Minute)); next != nil {
		t.Errorf("NextBatchAt with an open wave = %v, want nil", next)
	}
	legs[2].State = "running"
	if next := NextBatchAt(twoMinutes, legs, batchBase.Add(2*time.Minute)); next != nil {
		t.Errorf("NextBatchAt while wave 2 runs = %v, want nil", next)
	}
	legs[2].State, legs[2].FinishedAt = "failed", legs[1].FinishedAt
	if next := NextBatchAt(twoMinutes, legs, batchBase); next != nil {
		t.Errorf("NextBatchAt after a stop = %v, want nil", next)
	}
}

func TestJudgeBatchNamesTheLowestWaveThatDidNotPass(t *testing.T) {
	legs := []store.Leg{
		batchLeg(1, 1, "a", "failed", 0), batchLeg(2, 1, "b", "succeeded", 0),
		batchLeg(3, 2, "c", "failed", 1), batchLeg(4, 3, "d", "pending", -1),
	}
	g := JudgeBatch(twoMinutes, legs, 3, batchBase.Add(time.Hour))
	if g.Verdict != BatchStopped || g.StoppedAt != 1 || g.Reason != "not started: batch 1 of 3 did not succeed (a failed)" {
		t.Errorf("= %+v, want stopped at batch 1 naming a", g)
	}
}
