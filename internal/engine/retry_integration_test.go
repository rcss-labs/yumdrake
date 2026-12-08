//go:build integration

package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const retryWait = 30 * time.Second

// retrySteps is a verify step that may be tried three times, and a restart
// that needs it.
func retrySteps() []spec.Step {
	return []spec.Step{
		{Name: "check", Use: "verify", Group: "g", URL: "https://example.test/{version}", Retry: &spec.Retry{Attempts: 3, Wait: retryWait}},
		{Name: "restart", Use: "ecs-restart", Group: "g", Needs: []spec.Need{{Step: "check", Scope: "service"}}},
	}
}

// retryRun starts a run of retrySteps for the services and gets it past
// revalidation, so the check legs are queued.
func retryRun(t *testing.T, h *harness, services ...string) store.Run {
	t.Helper()
	run := h.running(services...)
	h.pastRevalidation(run.ID)
	return run
}

// failLeg stands in for a runner that ends the leg failed.
func (h *harness) failLeg(legID int64, short string) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(),
		`UPDATE legs SET state = 'failed', failure_short = $2, failure_detail = 'detail', finished_at = $3 WHERE id = $1`,
		legID, short, h.clock.Now()); err != nil {
		h.t.Fatalf("fail leg %d: %v", legID, err)
	}
}

func (h *harness) legLines(runID, legID int64) []string {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), "SELECT text FROM log_lines WHERE run_id = $1 AND leg_id = $2 ORDER BY seq", runID, legID)
	if err != nil {
		h.t.Fatalf("leg lines: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			h.t.Fatalf("scan leg line: %v", err)
		}
		lines = append(lines, text)
	}
	return lines
}

func (h *harness) legByID(id int64) store.Leg {
	h.t.Helper()
	leg, err := store.GetLeg(context.Background(), h.pool, id)
	if err != nil {
		h.t.Fatalf("GetLeg %d: %v", id, err)
	}
	return leg
}

func TestRetryStoresTheRuleOnTheStepAndStartsLegsAtTryOne(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: retrySteps()})
	run := retryRun(t, h, "s1")
	steps, err := store.StepsOfRun(context.Background(), h.pool, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].RetryAttempts != 3 || steps[0].RetryWait != retryWait || steps[1].RetryAttempts != 0 {
		t.Fatalf("steps = %+v", steps)
	}
	if leg := h.stepLeg(run.ID, "check", "s1"); leg.Try != 1 || leg.RetryAt != nil {
		t.Fatalf("leg = try %d retry_at %v", leg.Try, leg.RetryAt)
	}
}

// Review focus 1: try 2 starts clean of the operations and checkpoint try 1 left.
func TestRetriedLegStartsCleanAndRepeatsTheWork(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: retrySteps()})
	ctx := context.Background()
	q := queue.New(h.pool, time.Minute, h.clock.Now)
	run := retryRun(t, h, "s1")
	leg := h.stepLeg(run.ID, "check", "s1")

	// Try 1: a runner claims the leg, records and finishes an operation, saves a checkpoint, fails.
	claimed, err := q.Claim(ctx, "runner-1")
	if err != nil || claimed == nil || claimed.Leg.ID != leg.ID {
		t.Fatalf("Claim = %+v, %v", claimed, err)
	}
	op, err := q.Intend(ctx, leg.ID, claimed.Leg.Generation, "probe", "probe-key", []byte(`{}`))
	if err != nil {
		t.Fatalf("Intend: %v", err)
	}
	if err := q.Finish(ctx, leg.ID, claimed.Leg.Generation, op.ID, true, []byte(`{"done":true}`)); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if err := q.Checkpoint(ctx, leg.ID, claimed.Leg.Generation, []byte(`{"stage":"probed"}`)); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if err := q.Complete(ctx, leg.ID, claimed.Leg.Generation, queue.Outcome{State: "failed", FailureShort: "health check failed", Result: []byte(`{"partial":true}`)}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	h.advance(run.ID)
	waiting := h.legByID(leg.ID)
	if waiting.State != "pending" || waiting.Try != 2 || waiting.RetryAt == nil || !waiting.RetryAt.Equal(h.clock.Now().Add(retryWait)) {
		t.Fatalf("after the failure the leg is %s, try %d, retry_at %v; want pending, try 2, 30s from now", waiting.State, waiting.Try, waiting.RetryAt)
	}
	if len(waiting.Resume) != 0 || len(waiting.Result) != 0 || waiting.FailureShort != "" || waiting.Attempt != 0 || waiting.StartedAt != nil || waiting.FinishedAt != nil {
		t.Fatalf("the leg kept something of try 1: %+v", waiting)
	}
	if ops, err := q.Ops(ctx, leg.ID); err != nil || len(ops) != 0 {
		t.Fatalf("ops of the leg = %v, %v; want none", ops, err)
	}

	h.clock.Advance(retryWait)
	h.advance(run.ID)
	if got := h.legByID(leg.ID); got.State != "queued" || got.Try != 2 {
		t.Fatalf("leg is %s try %d, want queued try 2", got.State, got.Try)
	}

	// Try 2: asking for the same operation gives a new, intended one, not the finished one of try 1.
	second, err := q.Claim(ctx, "runner-2")
	if err != nil || second == nil || second.Leg.ID != leg.ID {
		t.Fatalf("second Claim = %+v, %v", second, err)
	}
	if second.Leg.Attempt != 1 || len(second.Leg.Resume) != 0 {
		t.Fatalf("claimed leg attempt %d resume %q; want attempt 1 and no checkpoint", second.Leg.Attempt, second.Leg.Resume)
	}
	again, err := q.Intend(ctx, leg.ID, second.Leg.Generation, "probe", "probe-key", []byte(`{}`))
	if err != nil {
		t.Fatalf("Intend on try 2: %v", err)
	}
	if again.State != "intended" {
		t.Fatalf("operation on try 2 is %q: the work of try 1 was taken as done", again.State)
	}
}

func TestRetrySucceedsOnTheSecondTryAndLogsTheFirst(t *testing.T) {
	// A reason that already ends in a period does not get a second one.
	cases := []struct{ name, reason, want string }{
		{"plain reason", "got status 503", "Try 1 of 3 failed: got status 503. Trying again in 30s."},
		{"reason ending in a period", "the code exited with status 3.", "Try 1 of 3 failed: the code exited with status 3. Trying again in 30s."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, harnessOptions{steps: retrySteps()})
			run := retryRun(t, h, "s1")
			leg := h.stepLeg(run.ID, "check", "s1")
			h.setLeg(leg.ID, "running")
			h.failLeg(leg.ID, tc.reason)
			h.advance(run.ID)

			lines := h.legLines(run.ID, leg.ID)
			if len(lines) == 0 || lines[len(lines)-1] != tc.want {
				t.Fatalf("leg log = %q, want it to end with %q", lines, tc.want)
			}
			h.expectState(run.ID, "running")

			h.clock.Advance(retryWait)
			h.advance(run.ID)
			h.setLeg(leg.ID, "running")
			h.setLeg(leg.ID, "succeeded")
			h.advance(run.ID)
			if got := h.stepLeg(run.ID, "restart", "s1"); got.State != "queued" {
				t.Fatalf("the dependent leg is %s, want queued once check succeeded", got.State)
			}
			if got := h.legByID(leg.ID); got.State != "succeeded" || got.Try != 2 {
				t.Fatalf("check leg = %s try %d, want succeeded on try 2", got.State, got.Try)
			}
			h.setLeg(h.stepLeg(run.ID, "restart", "s1").ID, "succeeded")
			h.advance(run.ID)
			h.expectState(run.ID, "succeeded")
		})
	}
}

func TestRetryGivesUpAfterTheLastTryWithItsCount(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: retrySteps()})
	run := retryRun(t, h, "s1")
	leg := h.stepLeg(run.ID, "check", "s1")
	for try := 1; try <= 3; try++ {
		if got := h.legByID(leg.ID); got.Try != try || got.State != "queued" {
			t.Fatalf("before try %d the leg is %s try %d", try, got.State, got.Try)
		}
		h.setLeg(leg.ID, "running")
		h.failLeg(leg.ID, fmt.Sprintf("status 50%d", try))
		h.advance(run.ID)
		h.clock.Advance(retryWait)
		h.advance(run.ID)
	}
	final := h.legByID(leg.ID)
	if final.State != "failed" || final.Try != 3 || final.FailureShort != "after 3 tries: status 503" {
		t.Fatalf("leg = %s try %d reason %q; want failed on try 3 with the count in the reason", final.State, final.Try, final.FailureShort)
	}
	if got := h.stepLeg(run.ID, "restart", "s1"); got.State != "skipped" {
		t.Fatalf("the dependent leg is %s, want skipped after the final failure", got.State)
	}
	h.expectState(run.ID, "failed")
	// Advancing again must not prefix the reason twice.
	h.advance(run.ID)
	if got := h.legByID(leg.ID).FailureShort; got != "after 3 tries: status 503" {
		t.Fatalf("reason after another advance = %q", got)
	}
}

// Review focus 5: a step that needs the retried step starts only after the final success.
func TestDependentOfARetriedStepNeverStartsAfterAnIntermediateFailure(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: retrySteps()})
	run := retryRun(t, h, "s1", "s2")
	check1, check2 := h.stepLeg(run.ID, "check", "s1"), h.stepLeg(run.ID, "check", "s2")
	h.setLeg(check2.ID, "succeeded") // s2 passes at once
	h.setLeg(check1.ID, "running")
	h.failLeg(check1.ID, "status 503")
	h.advance(run.ID)

	if got := h.stepLeg(run.ID, "restart", "s1"); got.State != "pending" {
		t.Fatalf("restart of s1 is %s while check of s1 waits for its second try, want pending (neither queued nor skipped)", got.State)
	}
	if got := h.stepLeg(run.ID, "restart", "s2"); got.State != "queued" {
		t.Fatalf("restart of s2 is %s, want queued: s2's check passed and retry is per service", got.State)
	}
	h.expectState(run.ID, "running")
	// The run does not end while a leg waits for its next try, even with every other leg settled.
	h.setLeg(h.stepLeg(run.ID, "restart", "s2").ID, "succeeded")
	h.advance(run.ID)
	h.expectState(run.ID, "running")

	h.clock.Advance(retryWait)
	h.advance(run.ID)
	h.setLeg(check1.ID, "running")
	h.setLeg(check1.ID, "succeeded")
	h.advance(run.ID)
	if got := h.stepLeg(run.ID, "restart", "s1"); got.State != "queued" {
		t.Fatalf("restart of s1 is %s after the final success, want queued", got.State)
	}
}

// Review focus 2: an unknown outcome is never retried.
func TestRetryDoesNotRetryAnUnknownOutcome(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: retrySteps()})
	run := retryRun(t, h, "s1")
	leg := h.stepLeg(run.ID, "check", "s1")
	h.setLeg(leg.ID, "running")
	h.setLeg(leg.ID, "unknown")
	h.advance(run.ID) // its dependent is skipped
	h.advance(run.ID)
	got := h.legByID(leg.ID)
	if got.State != "unknown" || got.Try != 1 {
		t.Fatalf("leg = %s try %d, want unknown on try 1", got.State, got.Try)
	}
	h.expectState(run.ID, "needs_reconciliation")
}

// Review focus 2: a run cancelled during the wait ends cancelled and the leg is never queued again.
func TestRetryRunCancelledDuringTheWaitEndsCancelled(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: retrySteps()})
	ctx := context.Background()
	run := retryRun(t, h, "s1")
	leg := h.stepLeg(run.ID, "check", "s1")
	h.setLeg(leg.ID, "running")
	h.failLeg(leg.ID, "status 503")
	h.advance(run.ID)
	if got := h.legByID(leg.ID); got.State != "pending" || got.Try != 2 {
		t.Fatalf("leg = %s try %d, want waiting on try 2", got.State, got.Try)
	}

	if err := h.eng.Cancel(ctx, h.starter, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	h.advance(run.ID)
	h.clock.Advance(time.Hour) // far past the wait
	h.advance(run.ID)
	h.expectState(run.ID, "cancelled")
	if got := h.legByID(leg.ID); got.State != "cancelled" || got.Try != 2 {
		t.Fatalf("leg = %s try %d, want cancelled on try 2: never queued again", got.State, got.Try)
	}
}

// A failure while the run is being cancelled is not retried.
func TestRetryDoesNotRetryALegOfARunBeingCancelled(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: retrySteps()})
	ctx := context.Background()
	run := retryRun(t, h, "s1")
	leg := h.stepLeg(run.ID, "check", "s1")
	h.setLeg(leg.ID, "running")
	if err := h.eng.Cancel(ctx, h.starter, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	h.advance(run.ID)
	h.expectState(run.ID, "cancelling")
	h.failLeg(leg.ID, "status 503")
	h.advance(run.ID)
	if got := h.legByID(leg.ID); got.State != "failed" || got.Try != 1 {
		t.Fatalf("leg = %s try %d, want failed on try 1", got.State, got.Try)
	}
	h.expectState(run.ID, "cancelled")
}

// a retriedLegOnTry2 takes the check leg of s1 through one failed try and into
// the running state of its second.
func retriedLegOnTry2(t *testing.T, h *harness) (store.Run, store.Leg) {
	t.Helper()
	run := retryRun(t, h, "s1")
	leg := h.stepLeg(run.ID, "check", "s1")
	h.setLeg(leg.ID, "running")
	h.failLeg(leg.ID, "status 503")
	h.advance(run.ID)
	h.clock.Advance(retryWait)
	h.advance(run.ID)
	h.setLeg(leg.ID, "running")
	if got := h.legByID(leg.ID); got.Try != 2 || got.State != "running" {
		t.Fatalf("leg = %s try %d, want running on try 2", got.State, got.Try)
	}
	return run, leg
}

// The count in the reason is told wherever a retried leg ends failed for good,
// not only when the run is still running; a first try that fails while the run
// is being cancelled was never repeated, so its reason is not "after 1 tries".
func TestAFailedLegsReasonSaysHowManyTriesItHad(t *testing.T) {
	cases := []struct {
		name      string
		run       func(t *testing.T, h *harness) (store.Run, store.Leg)
		wantState string
		wantTry   int // 0: not checked
		wantShort string
	}{
		{"retried leg failing while the run is being cancelled", func(t *testing.T, h *harness) (store.Run, store.Leg) {
			run, leg := retriedLegOnTry2(t, h)
			if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
				t.Fatalf("Cancel: %v", err)
			}
			h.advance(run.ID)
			h.expectState(run.ID, "cancelling")
			h.failLeg(leg.ID, "status 503")
			h.advance(run.ID)
			return run, leg
		}, "cancelled", 0, "after 2 tries: status 503"},
		{"first try failing while the run is being cancelled", func(t *testing.T, h *harness) (store.Run, store.Leg) {
			run := retryRun(t, h, "s1")
			leg := h.stepLeg(run.ID, "check", "s1")
			h.setLeg(leg.ID, "running")
			if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
				t.Fatalf("Cancel: %v", err)
			}
			h.advance(run.ID)
			h.failLeg(leg.ID, "status 503")
			h.advance(run.ID)
			return run, leg
		}, "cancelled", 1, "status 503"},
		{"retried leg failing after check again", func(t *testing.T, h *harness) (store.Run, store.Leg) {
			run, leg := retriedLegOnTry2(t, h)
			h.setLeg(leg.ID, "unknown")
			h.advance(run.ID)
			h.advance(run.ID) // the dependent is skipped first
			h.expectState(run.ID, "needs_reconciliation")
			// Check again found that the work had failed.
			h.failLeg(leg.ID, "status 503")
			h.advance(run.ID)
			return run, leg
		}, "failed", 0, "after 2 tries: status 503"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, harnessOptions{steps: retrySteps()})
			run, leg := tc.run(t, h)
			h.expectState(run.ID, tc.wantState)
			got := h.legByID(leg.ID)
			if got.FailureShort != tc.wantShort || (tc.wantTry != 0 && got.Try != tc.wantTry) {
				t.Fatalf("leg try %d reason %q, want reason %q", got.Try, got.FailureShort, tc.wantShort)
			}
		})
	}
}

// Review focus 3: two orchestrators, or a restart, during the wait: the try is queued once and the count never skips or repeats.
func TestRetryTwoOrchestratorsNeverSkipOrRepeatATry(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: retrySteps()})
	run := retryRun(t, h, "s1")
	leg := h.stepLeg(run.ID, "check", "s1")
	h.setLeg(leg.ID, "running")
	h.failLeg(leg.ID, "status 503")

	// A second orchestrator over the same database: a restart looks the same.
	other := New(Deps{DB: h.pool, Now: h.clock.Now, Publisher: h.pub, PublicURL: "https://yum.example"})
	advanceBoth := func() {
		var wg sync.WaitGroup
		for _, eng := range []*Engine{h.eng, other, h.eng, other} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := eng.Advance(context.Background(), run.ID); err != nil {
					t.Errorf("Advance: %v", err)
				}
			}()
		}
		wg.Wait()
	}

	advanceBoth()
	if got := h.legByID(leg.ID); got.State != "pending" || got.Try != 2 {
		t.Fatalf("after the failure, leg = %s try %d, want pending try 2 (not 3 or 4)", got.State, got.Try)
	}
	if lines := h.legLines(run.ID, leg.ID); len(lines) != 1 {
		t.Fatalf("leg log = %q, want the one line about try 1", lines)
	}

	advanceBoth() // still waiting
	if got := h.legByID(leg.ID); got.State != "pending" || got.Try != 2 {
		t.Fatalf("during the wait, leg = %s try %d", got.State, got.Try)
	}
	h.clock.Advance(retryWait)
	advanceBoth()
	got := h.legByID(leg.ID)
	if got.State != "queued" || got.Try != 2 {
		t.Fatalf("after the wait, leg = %s try %d, want queued try 2", got.State, got.Try)
	}
	var queuedLines int
	for _, l := range h.runLines(run.ID) {
		if strings.Contains(l, "queued") {
			queuedLines++
		}
	}
	if err := h.pool.QueryRow(context.Background(), `SELECT count(*) FROM legs WHERE run_id = $1 AND state = 'queued'`, run.ID).Scan(&queuedLines); err != nil || queuedLines != 1 {
		t.Fatalf("%d legs queued, %v; want exactly 1", queuedLines, err)
	}
}

func TestRetryCountsTriesPerService(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: retrySteps()})
	run := retryRun(t, h, "s1", "s2")
	first, second := h.stepLeg(run.ID, "check", "s1"), h.stepLeg(run.ID, "check", "s2")
	h.setLeg(first.ID, "running")
	h.failLeg(first.ID, "status 503")
	h.setLeg(second.ID, "succeeded")
	h.advance(run.ID)
	if got := h.legByID(first.ID); got.Try != 2 {
		t.Fatalf("s1 try = %d, want 2", got.Try)
	}
	if got := h.legByID(second.ID); got.Try != 1 || got.State != "succeeded" {
		t.Fatalf("s2 = %s try %d, want succeeded on try 1", got.State, got.Try)
	}
}
