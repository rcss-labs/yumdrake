//go:build integration

package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// partlyFailed takes a run of s1 and s2 to the point where s1 was updated, s2
// failed, and the failure steps are released.
func partlyFailed(t *testing.T, h *harness) store.Run {
	t.Helper()
	run := h.runningWithPlan("s1", "s2")
	s1 := h.stepLeg(run.ID, "deploy", "s1")
	h.recordOp(s1.ID, "update-service", "done")
	h.setLeg(s1.ID, "succeeded")
	s2 := h.stepLeg(run.ID, "deploy", "s2")
	h.recordOp(s2.ID, "update-service", "done")
	h.failLeg(s2.ID, "the service did not become stable")
	h.advance(run.ID)
	return run
}

// finishFailureSteps succeeds every failure leg of the services and advances.
func (h *harness) finishFailureSteps(runID int64, services ...string) {
	h.t.Helper()
	for _, step := range []string{"cleanup-a", "cleanup-b"} {
		for _, service := range services {
			h.setLeg(h.failureLeg(runID, step, service).ID, "succeeded")
		}
		h.advance(runID)
	}
}

// ---- A: a run that failed halfway also runs its failure steps ---------------------

func TestOnFailureRunsWhenSomeServiceWasUpdatedAndEndsPartiallySucceeded(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := partlyFailed(t, h)
	got := h.expectState(run.ID, "running")
	if got.WaitReason != failureStepsText || got.FailureStepsStartedAt == nil {
		t.Fatalf("wait reason %q, started %v: the failure steps were not released", got.WaitReason, got.FailureStepsStartedAt)
	}
	if len(h.locks(run.ID)) == 0 {
		t.Error("the run released its locks while the failure steps still have to run")
	}
	if state := h.failureLeg(run.ID, "cleanup-a", "s1").State; state != "queued" {
		t.Errorf("cleanup-a for s1 is %s, want queued", state)
	}
	h.expectKinds(run.ID, "started")

	h.finishFailureSteps(run.ID, "s1", "s2")
	final := h.expectState(run.ID, "partially_succeeded")
	if final.EndReason != "some steps did not succeed" {
		t.Errorf("end reason = %q", final.EndReason)
	}
	restores := h.restoresOf(run.ID)
	if len(restores) != 1 {
		t.Fatalf("%d restore runs, want 1", len(restores))
	}
	// What the Restore button does for this run: every service it changed.
	var services []string
	for _, l := range h.phaseLegs(restores[0].ID, store.PhaseRun) {
		services = append(services, l.Service)
	}
	for _, want := range []string{"s1", "s2"} {
		if !strings.Contains(strings.Join(services, ","), want) {
			t.Errorf("the restore covers %v, want it to include %s", services, want)
		}
	}
	finished := h.expectKinds(run.ID, "started", "finished")
	if !strings.Contains(finished[1].Text, "Partly succeeded") || !strings.Contains(finished[1].Text, "Restore run #") {
		t.Errorf("finished message %q", finished[1].Text)
	}
}

func TestOnFailureFailedStepKeepsTheOriginalReasonForAPartlyFailedRun(t *testing.T) {
	h := onFailureHarness(t, false, harnessOptions{slackChannel: testSlackChannel})
	run := partlyFailed(t, h)
	h.failLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "the rule is gone")
	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s2").ID, "succeeded")
	h.advance(run.ID)
	h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s2").ID, "succeeded")
	h.advance(run.ID)
	got := h.expectState(run.ID, "partially_succeeded")
	if want := "some steps did not succeed Also failed afterwards: cleanup-a"; got.EndReason != want {
		t.Errorf("end reason = %q, want %q", got.EndReason, want)
	}
	finished := h.expectKinds(run.ID, "started", "finished")
	if !strings.Contains(finished[1].Text, "Also failed afterwards") || !strings.Contains(finished[1].Text, "Partly succeeded") {
		t.Errorf("finished message %q", finished[1].Text)
	}
}

func TestOnFailureStartsOnceForAPartlyFailedRunUnderConcurrentAdvance(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{})
	run := h.runningWithPlan("s1", "s2")
	s1 := h.stepLeg(run.ID, "deploy", "s1")
	h.recordOp(s1.ID, "update-service", "done")
	h.setLeg(s1.ID, "succeeded")
	h.failLeg(h.stepLeg(run.ID, "deploy", "s2").ID, "boom") // no advance: the racing callers decide

	engines := []*Engine{h.eng, New(Deps{DB: h.pool, Now: h.clock.Now}), New(Deps{DB: h.pool, Now: h.clock.Now})}
	var wg sync.WaitGroup
	for i := range 9 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := engines[i%len(engines)].Advance(context.Background(), run.ID); err != nil {
				t.Errorf("Advance: %v", err)
			}
		}()
	}
	wg.Wait()
	if n := h.countRunLines(run.ID, "partly failed"); n != 1 {
		t.Errorf("%d run lines announce the failure steps, want 1", n)
	}
	h.finishFailureSteps(run.ID, "s1", "s2")
	var wg2 sync.WaitGroup
	for i := range 9 {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			_ = engines[i%len(engines)].Advance(context.Background(), run.ID)
		}()
	}
	wg2.Wait()
	h.expectState(run.ID, "partially_succeeded")
	if n := len(h.restoresOf(run.ID)); n != 1 {
		t.Errorf("%d restore runs, want exactly 1", n)
	}
}

func TestOnFailureCanBeCancelledAndAPartlyFailedRunStillEndsPartiallySucceeded(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{})
	run := partlyFailed(t, h)
	h.expectState(run.ID, "running")
	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "running")
	if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	h.expectState(run.ID, "cancelling")
	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "failed")
	h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s1").ID, "cancelled")
	h.advance(run.ID)
	got := h.expectState(run.ID, "partially_succeeded")
	if !strings.HasPrefix(got.EndReason, "some steps did not succeed") {
		t.Errorf("end reason = %q", got.EndReason)
	}
	// The automatic restore still runs after a person cancelled the failure steps.
	if n := len(h.restoresOf(run.ID)); n != 1 {
		t.Errorf("%d restore runs, want 1", n)
	}
}

// ---- B: a restore that breaks must not trap the run -------------------------------

func TestOnFailureRestoreThatCannotBePlannedLeavesTheRunEndedWithANote(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{})
	run := h.runningWithPlan("s1")
	h.failDeploy(run.ID, "s1")
	// The stored plan cannot be read any more.
	if _, err := h.pool.Exec(context.Background(), `UPDATE runs SET manifest = '{"services": "garbage"}' WHERE id = $1`, run.ID); err != nil {
		t.Fatal(err)
	}
	h.finishFailureSteps(run.ID, "s1")
	got := h.expectState(run.ID, "failed")
	if want := "Could not restore automatically: internal error"; got.RestoreNote != want {
		t.Errorf("restore note = %q, want %q", got.RestoreNote, want)
	}
	if len(h.locks(run.ID)) != 0 {
		t.Error("the run still holds its locks")
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs", n)
	}
	if n := h.countRunLines(run.ID, "garbage"); n == 0 && h.countRunLines(run.ID, "decode") == 0 {
		t.Errorf("the run log does not carry the details: %v", h.runLines(run.ID))
	}
}

// ---- C: releasing the locks by hand -----------------------------------------------

func TestOnFailureReleaseLocksSkipsTheFailureStepsAndTheRestore(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	deploy := h.stepLeg(run.ID, "deploy", "s1")
	h.recordOp(deploy.ID, "update-service", "done")
	h.setLeg(deploy.ID, "unknown")
	h.advance(run.ID)
	h.expectState(run.ID, "needs_reconciliation")

	if err := h.eng.ReleaseLocks(context.Background(), h.admin, run.ID); err != nil {
		t.Fatalf("ReleaseLocks: %v", err)
	}
	got := h.expectState(run.ID, "failed")
	for _, l := range h.phaseLegs(run.ID, store.PhaseOnFailure) {
		if l.State != "skipped" {
			t.Errorf("failure leg %d is %s, want skipped", l.ID, l.State)
		}
	}
	if got.FailureStepsStartedAt != nil {
		t.Error("failure steps were started after the locks were released by hand")
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs", n)
	}
	if want := "Failure steps and automatic restore were skipped: the run's locks were released by hand"; got.RestoreNote != want {
		t.Errorf("restore note = %q, want %q", got.RestoreNote, want)
	}
	for range 3 {
		h.advance(run.ID)
	}
	for _, l := range h.phaseLegs(run.ID, store.PhaseOnFailure) {
		if l.State != "skipped" {
			t.Errorf("failure leg %d is %s after more advances", l.ID, l.State)
		}
	}
}

// ---- D: the final outcome is announced once, also after an unknown outcome ----------

func TestOnFailureAnnouncesTheFinalOutcomeOnceAfterAnUnknownLeg(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	deploy := h.stepLeg(run.ID, "deploy", "s1")
	h.recordOp(deploy.ID, "update-service", "done")
	h.setLeg(deploy.ID, "unknown")
	h.advance(run.ID)
	h.expectKinds(run.ID, "started", "finished") // the needs-reconciliation message

	if err := h.eng.Reconcile(context.Background(), h.starter, run.ID, deploy.ID, "failed"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "failed")
	h.advance(run.ID)
	h.advance(run.ID)
	got := h.expectState(run.ID, "failed")
	messages := h.expectKinds(run.ID, "started", "finished", notify.KindFinishedFinal)
	if !strings.HasPrefix(messages[1].Text, "Needs reconciliation") {
		t.Errorf("first finished message = %q", messages[1].Text)
	}
	final := messages[2].Text
	for _, want := range []string{"Failed:", "Also failed afterwards", "cleanup-a", "Restore run #"} {
		if !strings.Contains(final, want) {
			t.Errorf("final message %q lacks %q", final, want)
		}
	}
	if got.EndReason == "" || len(h.restoresOf(run.ID)) != 1 {
		t.Errorf("end reason %q, %d restores", got.EndReason, len(h.restoresOf(run.ID)))
	}
	for range 3 {
		h.advance(run.ID)
	}
	h.expectKinds(run.ID, "started", "finished", notify.KindFinishedFinal)
}

func TestOnFailureDoesNotAnnounceTwiceAfterAnUnknownLegSettledAsSucceeded(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	deploy := h.stepLeg(run.ID, "deploy", "s1")
	h.setLeg(deploy.ID, "unknown")
	h.advance(run.ID)
	if err := h.eng.Reconcile(context.Background(), h.starter, run.ID, deploy.ID, "succeeded"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	h.expectState(run.ID, "succeeded")
	h.expectKinds(run.ID, "started", "finished")
}

func TestOnFailureAnnouncesTheReleaseOfLocksByHandOnceMore(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	deploy := h.stepLeg(run.ID, "deploy", "s1")
	h.setLeg(deploy.ID, "unknown")
	h.advance(run.ID)
	if err := h.eng.ReleaseLocks(context.Background(), h.admin, run.ID); err != nil {
		t.Fatalf("ReleaseLocks: %v", err)
	}
	messages := h.expectKinds(run.ID, "started", "finished", notify.KindFinishedFinal)
	if !strings.Contains(messages[2].Text, "were skipped") {
		t.Errorf("final message %q does not carry the note", messages[2].Text)
	}
}

func TestOnFailureFinishedMessageSaysTheRestoreRunStartedOnEveryPath(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := failedWithRestore(t, h)
	restores := h.restoresOf(run.ID)
	if len(restores) != 1 {
		t.Fatalf("%d restore runs", len(restores))
	}
	finished := h.expectKinds(run.ID, "started", "finished")
	want := fmt.Sprintf("Restore run #%d started automatically", restores[0].ID)
	if !strings.Contains(finished[1].Text, want) {
		t.Errorf("finished message %q lacks %q", finished[1].Text, want)
	}
}

// ---- G: released failure legs respect capacity ------------------------------------

func TestOnFailureLegsReleasedFromReconciliationRespectEnvironmentCapacity(t *testing.T) {
	h := onFailureHarness(t, false, harnessOptions{limits: Limits{PerEnvironment: 1, PerAccount: 20}})
	x := h.runningWithPlan("s1")
	deploy := h.stepLeg(x.ID, "deploy", "s1")
	h.setLeg(deploy.ID, "unknown")
	h.advance(x.ID)
	h.expectState(x.ID, "needs_reconciliation")

	other := h.runningWithPlan("s2") // takes the one place the environment has
	if state := h.stepLeg(other.ID, "deploy", "s2").State; state != "queued" {
		t.Fatalf("the other run's deploy leg is %s, want queued", state)
	}
	if err := h.eng.Reconcile(context.Background(), h.starter, x.ID, deploy.ID, "failed"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	h.expectState(x.ID, "running")
	if state := h.failureLeg(x.ID, "cleanup-a", "s1").State; state != "pending" {
		t.Errorf("cleanup-a is %s: it must wait for room in the environment", state)
	}
}

// When the failure steps had already been released, the note must not claim
// they were skipped: only the automatic restore is.
func TestOnFailureReleaseLocksAfterTheFailureStepsRanOnlySaysTheRestoreWasSkipped(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: onFailureOrdinarySteps(),
		onFailure: onFailureBlock(true, spec.Step{Name: "cleanup", Use: "ecs-restart", Group: "g"})})
	run := h.runningWithPlan("s1")
	h.failDeploy(run.ID, "s1")
	h.expectState(run.ID, "running")
	h.setLeg(h.failureLeg(run.ID, "cleanup", "s1").ID, "unknown")
	h.advance(run.ID)
	h.expectState(run.ID, "needs_reconciliation")

	if err := h.eng.ReleaseLocks(context.Background(), h.admin, run.ID); err != nil {
		t.Fatalf("ReleaseLocks: %v", err)
	}
	got := h.expectState(run.ID, "failed")
	if want := "Automatic restore was skipped: the run's locks were released by hand"; got.RestoreNote != want {
		t.Errorf("restore note = %q, want %q", got.RestoreNote, want)
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs", n)
	}
}
