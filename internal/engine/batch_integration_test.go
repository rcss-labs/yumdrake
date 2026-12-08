//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const batchWait = 2 * time.Minute

// batchedDeploy is the deploy step rolled out in waves of size, then steps.
func batchedDeploy(size int, steps ...spec.Step) []spec.Step {
	deploy := spec.Step{Name: "deploy", Use: "ecs-deploy", Group: "g", Batch: &spec.Batch{Size: size, Wait: batchWait}}
	return append([]spec.Step{deploy}, steps...)
}

// batchRun starts a run of the harness job for the services, past revalidation.
func batchRun(h *harness, services ...string) store.Run {
	h.t.Helper()
	return h.runningWithPlan(services...)
}

// endLeg stands in for a runner that ends the leg in state at the harness
// clock, so the wait after a wave counts from the time the test says.
func (h *harness) endLeg(legID int64, state, short string) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(),
		`UPDATE legs SET state = $2, failure_short = $3, finished_at = $4,
			result = CASE WHEN $2 = 'succeeded' THEN '{"ok":true}'::jsonb ELSE result END WHERE id = $1`,
		legID, state, short, h.clock.Now()); err != nil {
		h.t.Fatalf("end leg %d as %s: %v", legID, state, err)
	}
}

// deployStates maps each service to the state of its deploy leg.
func (h *harness) deployStates(runID int64, step string) map[string]string {
	h.t.Helper()
	states := map[string]string{}
	for _, l := range h.phaseLegs(runID, store.PhaseRun) {
		for _, s := range h.stepsOf(runID) {
			if l.StepID != nil && *l.StepID == s.ID && s.Name == step {
				states[l.Service] = l.State
			}
		}
	}
	return states
}

func wantStates(t *testing.T, got map[string]string, want map[string]string) {
	t.Helper()
	for service, state := range want {
		if got[service] != state {
			t.Errorf("%s is %q, want %q (all: %v)", service, got[service], state, got)
		}
	}
}

// settleWave ends the deploy legs of the services as the state says, after
// recording that the deploy changed the service.
func (h *harness) settleWave(runID int64, state string, services ...string) {
	h.t.Helper()
	for _, service := range services {
		leg := h.stepLeg(runID, "deploy", service)
		h.recordOp(leg.ID, "update-service", "done")
		short := ""
		if state == "failed" {
			short = "the service did not become stable"
		}
		h.endLeg(leg.ID, state, short)
	}
}

func TestBatchOnlyTheFirstWaveStartsAndTheLegsAreNumbered(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(2)})
	run := batchRun(h, "s1", "s2", "s3", "s4", "s5")
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s1": "queued", "s2": "queued", "s3": "pending", "s4": "pending", "s5": "pending"})
	var waves []int
	for _, l := range h.phaseLegs(run.ID, store.PhaseRun) {
		waves = append(waves, l.Batch)
	}
	if !slices.Equal(waves, []int{1, 1, 2, 2, 3}) {
		t.Errorf("waves = %v, want 1 1 2 2 3", waves)
	}
	h.clock.Advance(time.Hour)
	h.advance(run.ID) // time alone does not open a wave while the first one runs
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "pending", "s4": "pending", "s5": "pending"})
}

// Review focus 2: a failed wave stops the rest; the run ends partially_succeeded,
// the log says so once, and the skipped services are offered to run again.
func TestBatchAFailedWaveSkipsEveryLaterWaveAndEndsThePartiallySucceededRun(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(2)})
	run := batchRun(h, "s1", "s2", "s3", "s4", "s5")
	h.settleWave(run.ID, "succeeded", "s1", "s2")
	h.clock.Advance(batchWait)
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "queued", "s4": "queued", "s5": "pending"})

	h.settleWave(run.ID, "failed", "s3")
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s4": "queued", "s5": "pending"}) // the open wave runs to its end
	h.settleWave(run.ID, "succeeded", "s4")
	h.advance(run.ID)

	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s5": "skipped"})
	skipped := h.stepLeg(run.ID, "deploy", "s5")
	if want := "not started: batch 2 of 3 did not succeed (s3 failed)"; skipped.FailureShort != want {
		t.Errorf("reason = %q, want %q", skipped.FailureShort, want)
	}
	if skipped.FinishedAt == nil {
		t.Error("the skipped leg has no finish time")
	}
	h.advance(run.ID)
	final := h.expectState(run.ID, "partially_succeeded")
	if len(h.locks(run.ID)) != 0 {
		t.Errorf("locks still held after %s", final.State)
	}
	want := "Step deploy: batch 2 of 3 did not succeed (s3 failed). Batch 3 is not started: s5."
	if n := h.countRunLines(run.ID, want); n != 1 {
		t.Errorf("the stop line was written %d times, want once; lines: %v", n, h.runLines(run.ID))
	}

	_, _, sel, err := h.eng.RerunSelection(context.Background(), h.starter, run.ID)
	if err != nil {
		t.Fatalf("RerunSelection: %v", err)
	}
	var again []string
	for name := range sel["g"].Services {
		again = append(again, name)
	}
	slices.Sort(again)
	if !slices.Equal(again, []string{"s3", "s5"}) {
		t.Errorf("run again covers %v, want the failed s3 and the never started s5", again)
	}
}

func TestBatchAStoppedRunRestoresWhatChangedAndNotTheSkippedServices(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(2), onFailure: &spec.OnFailure{Restore: true}})
	run := batchRun(h, "s1", "s2", "s3")
	h.settleWave(run.ID, "failed", "s1")
	h.settleWave(run.ID, "succeeded", "s2")
	h.advance(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "partially_succeeded")
	restores := h.restoresOf(run.ID)
	if len(restores) != 1 {
		t.Fatalf("%d restore runs, want 1", len(restores))
	}
	var sel Selection
	if err := json.Unmarshal(restores[0].Selection, &sel); err != nil {
		t.Fatal(err)
	}
	var restored []string
	for name := range sel["restore"].Services {
		restored = append(restored, name)
	}
	slices.Sort(restored)
	if !slices.Equal(restored, []string{"s1", "s2"}) {
		t.Errorf("restore covers %v, want s1 and s2 and not the skipped s3", restored)
	}
}

// Review focus 1: the wait is derived from stored times, so a new orchestrator
// after a restart opens the wave at the same moment, not earlier.
func TestBatchTheWaitSurvivesARestartAndOpensExactlyWhenItHasPassed(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(2)})
	run := batchRun(h, "s1", "s2", "s3")
	h.settleWave(run.ID, "succeeded", "s1")
	h.clock.Advance(30 * time.Second)
	h.settleWave(run.ID, "succeeded", "s2") // the wave's last finish: the wait counts from here
	h.advance(run.ID)

	restarted := New(Deps{DB: h.pool, Now: h.clock.Now})
	advance := func() {
		t.Helper()
		if err := restarted.Advance(context.Background(), run.ID); err != nil {
			t.Fatalf("Advance: %v", err)
		}
	}
	advance()
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "pending"})
	h.clock.Advance(batchWait - time.Second)
	advance()
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "pending"})
	h.clock.Advance(time.Second)
	advance()
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "queued"})
}

func TestBatchCancelDuringTheWaitCancelsTheWavesNotStarted(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(2)})
	run := batchRun(h, "s1", "s2", "s3")
	h.settleWave(run.ID, "succeeded", "s1", "s2")
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "pending"})
	if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	h.advance(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "cancelled")
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "cancelled"})
}

func TestBatchARetryInsideAWaveHoldsTheNextWaveAndTheWaitCountsFromTheLastFinish(t *testing.T) {
	steps := batchedDeploy(2)
	steps[0].Retry = &spec.Retry{Attempts: 2, Wait: retryWait}
	h := newHarness(t, harnessOptions{steps: steps})
	run := batchRun(h, "s1", "s2", "s3")
	h.settleWave(run.ID, "succeeded", "s2")
	leg := h.stepLeg(run.ID, "deploy", "s1")
	h.endLeg(leg.ID, "failed", "first try")
	h.clock.Advance(batchWait * 3) // far past the wait counted from the first finishes
	h.advance(run.ID)
	if got := h.legByID(leg.ID); got.State != "pending" || got.Try != 2 {
		t.Fatalf("s1 is %s try %d, want pending try 2", got.State, got.Try)
	}
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "pending"})

	h.clock.Advance(retryWait)
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s1": "queued", "s3": "pending"})
	h.endLeg(leg.ID, "succeeded", "") // the retried success finishes now
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "pending"})
	h.clock.Advance(batchWait)
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "queued"})
}

func TestBatchAFailureOnTheLastTryStopsTheLaterWaves(t *testing.T) {
	steps := batchedDeploy(1)
	steps[0].Retry = &spec.Retry{Attempts: 2, Wait: retryWait}
	h := newHarness(t, harnessOptions{steps: steps})
	run := batchRun(h, "s1", "s2")
	leg := h.stepLeg(run.ID, "deploy", "s1")
	h.endLeg(leg.ID, "failed", "first")
	h.advance(run.ID)
	h.clock.Advance(retryWait)
	h.advance(run.ID)
	h.endLeg(leg.ID, "failed", "second")
	h.advance(run.ID)
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s2": "skipped"})
	if got := h.stepLeg(run.ID, "deploy", "s2").FailureShort; !strings.HasPrefix(got, "not started: batch 1 of 2 did not succeed (s1 failed") {
		t.Errorf("reason = %q", got)
	}
	h.expectState(run.ID, "failed")
}

func TestBatchAnAllowedFailureLetsTheWavesGoOnAndTheRunSucceedsWithWarnings(t *testing.T) {
	steps := batchedDeploy(1)
	steps[0].AllowFailure = true
	h := newHarness(t, harnessOptions{steps: steps})
	run := batchRun(h, "s1", "s2")
	h.settleWave(run.ID, "failed", "s1")
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s2": "pending"})
	h.clock.Advance(batchWait)
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s2": "queued"})
	h.settleWave(run.ID, "succeeded", "s2")
	h.advance(run.ID)
	final := h.expectState(run.ID, "succeeded")
	if !strings.Contains(final.EndReason, "deploy failed for s1") {
		t.Errorf("end reason = %q", final.EndReason)
	}
}

func TestBatchAnUnknownLegStopsTheLaterWavesAndTheRunNeedsReconciliation(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(2)})
	run := batchRun(h, "s1", "s2", "s3", "s4")
	h.settleWave(run.ID, "succeeded", "s2")
	h.settleWave(run.ID, "unknown", "s1")
	h.advance(run.ID)
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "skipped", "s4": "skipped"})
	if got := h.stepLeg(run.ID, "deploy", "s3").FailureShort; got != "not started: batch 1 of 2 did not succeed (s1 unknown)" {
		t.Errorf("reason = %q", got)
	}
	h.expectState(run.ID, "needs_reconciliation")
	if len(h.locks(run.ID)) == 0 {
		t.Error("an unknown outcome released the run's locks")
	}
	h.clock.Advance(time.Hour)
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "skipped", "s4": "skipped"})
}

func TestBatchAServiceScopedNeedStartsPerServiceAndAWholeStepNeedWaitsForEveryWave(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(2,
		spec.Step{Name: "verify", Use: "verify", Group: "g", URL: "https://example.test/{version}", Needs: []spec.Need{{Step: "deploy", Scope: "service"}}},
		spec.Step{Name: "tell", Use: "ecs-restart", Group: "g", Needs: []spec.Need{{Step: "deploy", Scope: "step"}}},
	)})
	run := batchRun(h, "s1", "s2", "s3")
	h.settleWave(run.ID, "succeeded", "s1")
	h.advance(run.ID)
	// s1 is verified at once: neither the other leg of its wave nor the wait holds it.
	if state := h.stepLeg(run.ID, "verify", "s1").State; state != "queued" {
		t.Fatalf("verify for s1 is %s, want queued", state)
	}
	if state := h.stepLeg(run.ID, "verify", "s2").State; state != "pending" {
		t.Errorf("verify for s2 is %s, want pending while its deploy runs", state)
	}
	h.settleWave(run.ID, "succeeded", "s2")
	h.clock.Advance(batchWait)
	h.advance(run.ID)
	h.settleWave(run.ID, "succeeded", "s3")
	h.advance(run.ID)
	for _, service := range []string{"s1", "s2", "s3"} {
		if state := h.stepLeg(run.ID, "tell", service).State; state != "queued" {
			t.Errorf("tell for %s is %s, want queued once every wave is done", service, state)
		}
	}
}

func TestBatchAWholeStepNeedWaitsWhileALaterWaveHasNotRun(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(1,
		spec.Step{Name: "tell", Use: "ecs-restart", Group: "g", Needs: []spec.Need{{Step: "deploy", Scope: "step"}}},
	)})
	run := batchRun(h, "s1", "s2")
	h.settleWave(run.ID, "succeeded", "s1")
	h.advance(run.ID)
	if state := h.stepLeg(run.ID, "tell", "s1").State; state != "pending" {
		t.Errorf("tell for s1 is %s, want pending while wave 2 waits", state)
	}
}

// Review focus 1: a leg held back by the capacity limit keeps its wave open.
func TestBatchAWaveHeldBackByCapacityKeepsTheNextWaveWaiting(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(2), limits: Limits{PerEnvironment: 1}})
	run := batchRun(h, "s1", "s2", "s3")
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s1": "queued", "s2": "pending", "s3": "pending"})
	h.settleWave(run.ID, "succeeded", "s1")
	h.clock.Advance(time.Hour)
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s2": "queued", "s3": "pending"})
	h.settleWave(run.ID, "succeeded", "s2")
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "pending"}) // the wait counts from s2
	h.clock.Advance(batchWait)
	h.advance(run.ID)
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "queued"})
}

func TestBatchTwoOrchestratorsAdvancingTogetherQueueAWaveOnceAndWriteTheStopLineOnce(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(2)})
	run := batchRun(h, "s1", "s2", "s3", "s4")
	h.settleWave(run.ID, "succeeded", "s1", "s2")
	engines := []*Engine{h.eng, New(Deps{DB: h.pool, Now: h.clock.Now}), New(Deps{DB: h.pool, Now: h.clock.Now, Publisher: h.pub})}
	advanceAll := func() {
		var wg sync.WaitGroup
		for _, e := range engines {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := e.Advance(context.Background(), run.ID); err != nil {
					t.Errorf("Advance: %v", err)
				}
			}()
		}
		wg.Wait()
	}
	advanceAll()
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "pending", "s4": "pending"}) // the wait is not over
	h.clock.Advance(batchWait)
	advanceAll()
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "queued", "s4": "queued"})
	queued := 0
	for _, l := range h.legs(run.ID) {
		if l.Service == "s3" && l.State == "queued" {
			queued++
		}
	}
	if queued != 1 {
		t.Errorf("%d queued legs for s3, want 1", queued)
	}
}

func TestBatchTwoOrchestratorsStoppingTheSameStepWriteTheStopLineOnce(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(1)})
	run := batchRun(h, "s1", "s2", "s3")
	h.settleWave(run.ID, "failed", "s1")
	engines := []*Engine{h.eng, New(Deps{DB: h.pool, Now: h.clock.Now}), New(Deps{DB: h.pool, Now: h.clock.Now})}
	var wg sync.WaitGroup
	for _, e := range engines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := e.Advance(context.Background(), run.ID); err != nil {
				t.Errorf("Advance: %v", err)
			}
		}()
	}
	wg.Wait()
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s2": "skipped", "s3": "skipped"})
	line := "Step deploy: batch 1 of 3 did not succeed (s1 failed). Batches 2 and 3 are not started: s2, s3."
	if n := h.countRunLines(run.ID, line); n != 1 {
		t.Errorf("the stop line was written %d times, want once; lines: %v", n, h.runLines(run.ID))
	}
}

func TestBatchAStepWithoutBatchStillStartsEveryLegAtOnce(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: []spec.Step{{Name: "deploy", Use: "ecs-deploy", Group: "g"}}})
	run := batchRun(h, "s1", "s2", "s3")
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s1": "queued", "s2": "queued", "s3": "queued"})
}

// A runner stamps a finished leg with the database clock, so an engine with no
// clock of its own counts the wait on that clock.
func TestBatchAnEngineWithoutAClockCountsTheWaitOnTheDatabaseClock(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: batchedDeploy(2)})
	run := batchRun(h, "s1", "s2", "s3")
	for _, service := range []string{"s1", "s2"} {
		h.setLeg(h.stepLeg(run.ID, "deploy", service).ID, "succeeded") // finished_at = the database's now()
	}
	real := New(Deps{DB: h.pool})
	if err := real.Advance(context.Background(), run.ID); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "pending"})
	if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET finished_at = clock_timestamp() - interval '3 minutes' WHERE run_id = $1 AND batch = 1`, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := real.Advance(context.Background(), run.ID); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	wantStates(t, h.deployStates(run.ID, "deploy"), map[string]string{"s3": "queued"})
}

func TestDatabaseNowIsTheDatabaseClock(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	got, err := DatabaseNow(context.Background(), h.pool)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(got); d < -time.Minute || d > time.Minute {
		t.Errorf("database time %v is %v from the test clock", got, d)
	}
}
