//go:build integration

package engine

import (
	"context"
	"fmt"
	"strings"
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
