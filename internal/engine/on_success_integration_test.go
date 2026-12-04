//go:build integration

package engine

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// The job of these tests has one deploy step (so a run whose deploy leg fails
// ends failed), a failure step "undo", success steps tell-team and tag (tag
// waits for tell-team per service) and always steps cron-on and cron-check
// (cron-check waits for cron-on).
func phasedHarness(t *testing.T, restore bool, opts harnessOptions) *harness {
	t.Helper()
	opts.steps = onFailureOrdinarySteps()
	opts.onFailure = onFailureBlock(restore, spec.Step{Name: "undo", Use: "ecs-restart", Group: "g"})
	opts.onSuccess = &spec.StepBlock{Steps: []spec.Step{
		{Name: "tell-team", Use: "ecs-restart", Group: "g", OnSuccess: true},
		{Name: "tag", Use: "ecs-restart", Group: "g", OnSuccess: true, Needs: []spec.Need{{Step: "tell-team", Scope: "service"}}},
	}}
	opts.always = &spec.StepBlock{Steps: []spec.Step{
		{Name: "cron-on", Use: "ecs-restart", Group: "g", Always: true},
		{Name: "cron-check", Use: "ecs-restart", Group: "g", Always: true, Needs: []spec.Need{{Step: "cron-on", Scope: "service"}}},
	}}
	return newHarness(t, opts)
}

// succeedDeploy succeeds the deploy leg of each service and advances once.
func (h *harness) succeedDeploy(runID int64, services ...string) {
	h.t.Helper()
	for _, service := range services {
		leg := h.stepLeg(runID, "deploy", service)
		h.recordOp(leg.ID, "update-service", "done")
		h.setLeg(leg.ID, "succeeded")
	}
	h.advance(runID)
}

// finishSteps settles the legs of the steps for the services in the given
// state, then advances once per step (so a step that waits for another is
// queued before its turn).
func (h *harness) finishSteps(runID int64, state string, services []string, steps ...string) {
	h.t.Helper()
	for _, step := range steps {
		for _, service := range services {
			h.setLeg(h.stepLeg(runID, step, service).ID, state)
		}
		h.advance(runID)
	}
}

func legStateOf(h *harness, runID int64, step, service string) string {
	return h.stepLeg(runID, step, service).State
}

// ---- when they run ---------------------------------------------------------------

func TestAfterStepsAreHeldBackWhileTheRunRuns(t *testing.T) {
	h := phasedHarness(t, false, harnessOptions{})
	run := h.runningWithPlan("s1")
	for range 3 {
		h.advance(run.ID)
	}
	for _, phase := range []string{store.PhaseOnFailure, store.PhaseOnSuccess, store.PhaseAlways} {
		legs := h.phaseLegs(run.ID, phase)
		if len(legs) == 0 {
			t.Fatalf("the plan has no legs for the %s steps", phase)
		}
		for _, l := range legs {
			if l.State != "pending" {
				t.Errorf("a %s leg is %s while the deploy leg has not finished", phase, l.State)
			}
		}
	}
	got := h.run(run.ID)
	if got.FailureStepsStartedAt != nil || got.SuccessStepsStartedAt != nil || got.AlwaysStepsStartedAt != nil {
		t.Errorf("a phase is marked as started: %+v", got)
	}
}

func TestASucceededRunRunsOnSuccessThenAlwaysAndEndsSucceeded(t *testing.T) {
	h := phasedHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1", "s2")
	h.succeedDeploy(run.ID, "s1", "s2")

	got := h.expectState(run.ID, "running") // open: it holds its locks while the steps run
	if got.WaitReason != FinishedRunStepsText || got.SuccessStepsStartedAt == nil {
		t.Fatalf("wait reason %q, started %v", got.WaitReason, got.SuccessStepsStartedAt)
	}
	if got.AlwaysStepsStartedAt != nil || got.FailureStepsStartedAt != nil {
		t.Errorf("always or on_failure released too early: %+v", got)
	}
	if len(h.locks(run.ID)) == 0 {
		t.Error("the run released its locks while its on_success steps still have to run")
	}
	for _, service := range []string{"s1", "s2"} {
		if state := legStateOf(h, run.ID, "tell-team", service); state != "queued" {
			t.Errorf("tell-team for %s is %s, want queued", service, state)
		}
		if state := legStateOf(h, run.ID, "tag", service); state != "pending" {
			t.Errorf("tag for %s is %s, want pending until tell-team is done", service, state)
		}
		if state := legStateOf(h, run.ID, "cron-on", service); state != "pending" {
			t.Errorf("cron-on for %s is %s: always steps wait for the on_success steps", service, state)
		}
		if state := legStateOf(h, run.ID, "undo", service); state != "skipped" {
			t.Errorf("undo for %s is %s: a succeeded run never runs its failure steps", service, state)
		}
	}

	h.finishSteps(run.ID, "succeeded", []string{"s1", "s2"}, "tell-team")
	for _, service := range []string{"s1", "s2"} {
		if state := legStateOf(h, run.ID, "cron-on", service); state != "pending" {
			t.Errorf("cron-on for %s is %s while tag has not run", service, state)
		}
	}
	h.finishSteps(run.ID, "succeeded", []string{"s1", "s2"}, "tag")
	got = h.expectState(run.ID, "running")
	if got.AlwaysStepsStartedAt == nil || got.WaitReason != FinishedRunStepsText {
		t.Fatalf("always not released: %+v", got)
	}
	for _, service := range []string{"s1", "s2"} {
		if state := legStateOf(h, run.ID, "cron-on", service); state != "queued" {
			t.Errorf("cron-on for %s is %s, want queued", service, state)
		}
	}
	h.expectKinds(run.ID, "started")
	h.finishSteps(run.ID, "succeeded", []string{"s1", "s2"}, "cron-on", "cron-check")

	final := h.expectState(run.ID, "succeeded")
	if final.EndReason != "" {
		t.Errorf("end reason = %q", final.EndReason)
	}
	if len(h.locks(run.ID)) != 0 {
		t.Error("a finished run holds locks")
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs for a succeeded run", n)
	}
	h.expectKinds(run.ID, "started", "finished")
	for range 3 {
		h.advance(run.ID)
	}
	h.expectKinds(run.ID, "started", "finished")
}

func TestAFailedRunRunsOnFailureThenAlwaysThenRestoresAndSkipsOnSuccess(t *testing.T) {
	h := phasedHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	h.failDeploy(run.ID, "s1")
	got := h.expectState(run.ID, "running")
	if got.WaitReason != FailureStepsText || got.FailureStepsStartedAt == nil {
		t.Fatalf("wait reason %q, started %v", got.WaitReason, got.FailureStepsStartedAt)
	}
	for _, step := range []string{"tell-team", "tag"} {
		if state := legStateOf(h, run.ID, step, "s1"); state != "skipped" {
			t.Errorf("%s is %s: a failed run never runs its on_success steps", step, state)
		}
	}
	if state := legStateOf(h, run.ID, "cron-on", "s1"); state != "pending" {
		t.Errorf("cron-on is %s while the failure steps run", state)
	}

	h.finishSteps(run.ID, "succeeded", []string{"s1"}, "undo")
	got = h.expectState(run.ID, "running")
	if got.AlwaysStepsStartedAt == nil || got.WaitReason != FinishedRunStepsText {
		t.Fatalf("always not released after the failure steps: %+v", got)
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Fatalf("%d restore runs before the always steps are done: the restore comes last", n)
	}
	h.finishSteps(run.ID, "succeeded", []string{"s1"}, "cron-on", "cron-check")
	final := h.expectState(run.ID, "failed")
	if final.EndReason != "no step succeeded" {
		t.Errorf("end reason = %q", final.EndReason)
	}
	if n := len(h.restoresOf(run.ID)); n != 1 {
		t.Errorf("%d restore runs, want 1", n)
	}
	h.expectKinds(run.ID, "started", "finished")
}

func TestAnAlwaysStepRunsForAPartlySucceededRunToo(t *testing.T) {
	h := phasedHarness(t, false, harnessOptions{})
	run := h.runningWithPlan("s1", "s2")
	s1 := h.stepLeg(run.ID, "deploy", "s1")
	h.recordOp(s1.ID, "update-service", "done")
	h.setLeg(s1.ID, "succeeded")
	h.failLeg(h.stepLeg(run.ID, "deploy", "s2").ID, "boom")
	h.advance(run.ID)

	h.finishSteps(run.ID, "succeeded", []string{"s1", "s2"}, "undo")
	h.finishSteps(run.ID, "succeeded", []string{"s1", "s2"}, "cron-on", "cron-check")
	final := h.expectState(run.ID, "partially_succeeded")
	if final.EndReason != "some steps did not succeed" {
		t.Errorf("end reason = %q", final.EndReason)
	}
	for _, step := range []string{"tell-team", "tag"} {
		if state := legStateOf(h, run.ID, step, "s1"); state != "skipped" {
			t.Errorf("%s is %s for a partly succeeded run", step, state)
		}
	}
}

func TestAlwaysStepsRunAtOnceWhenTheJobHasNoOutcomeSteps(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: onFailureOrdinarySteps(),
		always: &spec.StepBlock{Steps: []spec.Step{{Name: "cron-on", Use: "ecs-restart", Group: "g", Always: true}}}})
	run := h.runningWithPlan("s1")
	h.succeedDeploy(run.ID, "s1")
	got := h.expectState(run.ID, "running")
	if got.AlwaysStepsStartedAt == nil || legStateOf(h, run.ID, "cron-on", "s1") != "queued" {
		t.Fatalf("always not released: %+v", got)
	}
	h.setLeg(h.stepLeg(run.ID, "cron-on", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.expectState(run.ID, "succeeded")
}

// ---- how the run ends ------------------------------------------------------------

func TestASucceededRunWhoseOnSuccessStepFailedEndsFailedWithoutOnFailureOrRestore(t *testing.T) {
	h := phasedHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	h.succeedDeploy(run.ID, "s1")
	h.failLeg(h.stepLeg(run.ID, "tell-team", "s1").ID, "channel not found")
	h.advance(run.ID)
	h.advance(run.ID)
	// tag was skipped by its need; always still runs.
	if state := legStateOf(h, run.ID, "tag", "s1"); state != "skipped" {
		t.Errorf("tag is %s, want skipped: its need failed", state)
	}
	h.expectState(run.ID, "running")
	h.finishSteps(run.ID, "succeeded", []string{"s1"}, "cron-on", "cron-check")

	final := h.expectState(run.ID, "failed")
	if want := "Failed afterwards: tell-team"; final.EndReason != want {
		t.Errorf("end reason = %q, want %q", final.EndReason, want)
	}
	if got := legStateOf(h, run.ID, "undo", "s1"); got != "skipped" {
		t.Errorf("a failing on_success step started the failure steps: undo is %s", got)
	}
	if final.FailureStepsStartedAt != nil {
		t.Error("the failure steps were released")
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs: a failing on_success step must not restore", n)
	}
	if final.RestoreNote != "" {
		t.Errorf("restore note = %q", final.RestoreNote)
	}
	messages := h.expectKinds(run.ID, "started", "finished")
	text := messages[1].Text
	if !strings.HasPrefix(text, "Failed:") || !strings.Contains(text, "Failed afterwards: tell-team") || strings.Contains(text, "Restore run") {
		t.Errorf("finished message %q", text)
	}
}

func TestASucceededRunWhoseAlwaysStepFailedEndsFailedWithoutOnFailureOrRestore(t *testing.T) {
	h := phasedHarness(t, true, harnessOptions{})
	run := h.runningWithPlan("s1")
	h.succeedDeploy(run.ID, "s1")
	h.finishSteps(run.ID, "succeeded", []string{"s1"}, "tell-team", "tag")
	h.failLeg(h.stepLeg(run.ID, "cron-on", "s1").ID, "rule not found")
	h.advance(run.ID)
	h.advance(run.ID)
	final := h.expectState(run.ID, "failed")
	if want := "Failed afterwards: cron-on"; final.EndReason != want {
		t.Errorf("end reason = %q, want %q", final.EndReason, want)
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs", n)
	}
	if len(h.locks(run.ID)) != 0 {
		t.Error("a finished run holds locks")
	}
}

func TestAFailedRunStaysFailedWhenItsAlwaysStepFailsAndStillRestores(t *testing.T) {
	h := phasedHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	h.failDeploy(run.ID, "s1")
	h.finishSteps(run.ID, "succeeded", []string{"s1"}, "undo")
	h.failLeg(h.stepLeg(run.ID, "cron-on", "s1").ID, "rule not found")
	h.advance(run.ID)
	h.advance(run.ID)
	final := h.expectState(run.ID, "failed")
	if want := "no step succeeded Also failed afterwards: cron-on"; final.EndReason != want {
		t.Errorf("end reason = %q, want %q", final.EndReason, want)
	}
	if n := len(h.restoresOf(run.ID)); n != 1 {
		t.Errorf("%d restore runs, want the restore of the failed deploy", n)
	}
	messages := h.expectKinds(run.ID, "started", "finished")
	if !strings.Contains(messages[1].Text, "Also failed afterwards: cron-on") {
		t.Errorf("finished message %q", messages[1].Text)
	}
}

// ---- exactly once ----------------------------------------------------------------

func TestEachPhaseIsReleasedOnceAcrossRestartsAndConcurrentAdvances(t *testing.T) {
	h := phasedHarness(t, false, harnessOptions{})
	run := h.runningWithPlan("s1")
	leg := h.stepLeg(run.ID, "deploy", "s1")
	h.recordOp(leg.ID, "update-service", "done")
	h.setLeg(leg.ID, "succeeded") // no advance: the racing callers decide

	engines := []*Engine{h.eng, New(Deps{DB: h.pool, Now: h.clock.Now}), New(Deps{DB: h.pool, Now: h.clock.Now})}
	race := func() {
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
	}
	race()
	if n := h.countRunLines(run.ID, FinishedRunStepsText); n != 1 {
		t.Errorf("%d run lines announce the on_success steps, want 1: %v", n, h.runLines(run.ID))
	}
	started := h.run(run.ID).SuccessStepsStartedAt
	queued := func(phase string) int {
		n := 0
		for _, l := range h.phaseLegs(run.ID, phase) {
			if l.State == "queued" {
				n++
			}
		}
		return n
	}
	if queued(store.PhaseOnSuccess) != 1 {
		t.Errorf("%d on_success legs queued, want just tell-team", queued(store.PhaseOnSuccess))
	}
	h.finishSteps(run.ID, "succeeded", []string{"s1"}, "tell-team", "tag")
	race()
	if n := h.countRunLines(run.ID, FinishedRunStepsText); n != 2 {
		t.Errorf("%d run lines announce phases, want 2 (on_success and always): %v", n, h.runLines(run.ID))
	}
	if got := h.run(run.ID); got.SuccessStepsStartedAt == nil || !got.SuccessStepsStartedAt.Equal(*started) || got.AlwaysStepsStartedAt == nil {
		t.Errorf("markers: %+v", got)
	}
	if queued(store.PhaseAlways) != 1 {
		t.Errorf("%d always legs queued, want just cron-on", queued(store.PhaseAlways))
	}
	// A leg that finished is not queued again by a later advance.
	a := h.stepLeg(run.ID, "cron-on", "s1")
	h.setLeg(a.ID, "succeeded")
	for range 3 {
		for _, e := range engines {
			if err := e.Advance(context.Background(), run.ID); err != nil {
				t.Fatalf("Advance: %v", err)
			}
		}
	}
	if got := h.legByID(a.ID); got.State != "succeeded" {
		t.Errorf("cron-on is %s after it succeeded", got.State)
	}
	h.finishSteps(run.ID, "succeeded", []string{"s1"}, "cron-check")
	h.expectState(run.ID, "succeeded")
}

// ---- cancel ----------------------------------------------------------------------

func TestCancellingBeforeTheOrdinaryStepsEndSkipsNoStepAndRunsNone(t *testing.T) {
	h := phasedHarness(t, true, harnessOptions{})
	run := h.runningWithPlan("s1")
	if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	h.advance(run.ID)
	h.setLeg(h.stepLeg(run.ID, "deploy", "s1").ID, "cancelled")
	h.advance(run.ID)
	h.expectState(run.ID, "cancelled")
	for _, phase := range []string{store.PhaseOnFailure, store.PhaseOnSuccess, store.PhaseAlways} {
		for _, l := range h.phaseLegs(run.ID, phase) {
			if l.State == "pending" || l.State == "queued" {
				t.Errorf("%s leg %d is %s after the run was cancelled", phase, l.ID, l.State)
			}
		}
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs for a cancelled run", n)
	}
}

func TestCancellingWhileOnSuccessStepsRunCancelsTheRestAndKeepsTheOutcome(t *testing.T) {
	h := phasedHarness(t, false, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	h.succeedDeploy(run.ID, "s1")
	if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	h.advance(run.ID)
	h.setLeg(h.stepLeg(run.ID, "tell-team", "s1").ID, "cancelled")
	h.advance(run.ID)
	final := h.expectState(run.ID, "succeeded")
	if final.EndReason != AlwaysDidNotRunNote {
		t.Errorf("end reason = %q, want the note that the always steps did not run", final.EndReason)
	}
	messages := h.expectKinds(run.ID, "started", "finished")
	if !strings.Contains(messages[1].Text, AlwaysDidNotRunNote) {
		t.Errorf("finished message %q lacks the note", messages[1].Text)
	}
	for _, phase := range []string{store.PhaseOnFailure, store.PhaseOnSuccess, store.PhaseAlways} {
		for _, l := range h.phaseLegs(run.ID, phase) {
			if l.State == "pending" || l.State == "queued" || l.State == "running" {
				t.Errorf("%s leg %d is %s after the cancel", phase, l.ID, l.State)
			}
		}
	}
	if got := h.run(run.ID); got.AlwaysStepsStartedAt != nil {
		t.Error("the always steps were released after a cancel")
	}
}

// ---- an unknown outcome ----------------------------------------------------------

func TestAnUnknownOnSuccessLegHoldsTheRunAndTheFinalOutcomeIsAnnouncedOnce(t *testing.T) {
	h := phasedHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	h.succeedDeploy(run.ID, "s1")
	tell := h.stepLeg(run.ID, "tell-team", "s1")
	h.setLeg(tell.ID, "unknown")
	h.advance(run.ID)
	h.advance(run.ID) // the first one skips tag, which waited for the unknown leg
	h.expectState(run.ID, "needs_reconciliation")
	h.expectKinds(run.ID, "started", "finished") // the needs-reconciliation message
	if len(h.locks(run.ID)) == 0 {
		t.Error("the run released its locks with an unknown leg")
	}
	if state := legStateOf(h, run.ID, "cron-on", "s1"); state != "pending" {
		t.Errorf("cron-on is %s while an on_success leg is unknown", state)
	}

	if err := h.eng.Reconcile(context.Background(), h.starter, run.ID, tell.ID, "failed"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := h.expectState(run.ID, "running")
	if got.AlwaysStepsStartedAt == nil {
		t.Fatalf("always not released after the unknown leg was settled: %+v", got)
	}
	h.finishSteps(run.ID, "succeeded", []string{"s1"}, "cron-on", "cron-check")
	final := h.expectState(run.ID, "failed")
	if want := "Failed afterwards: tell-team"; final.EndReason != want {
		t.Errorf("end reason = %q, want %q", final.EndReason, want)
	}
	messages := h.expectKinds(run.ID, "started", "finished", notify.KindFinishedFinal)
	if !strings.HasPrefix(messages[1].Text, "Needs reconciliation") || !strings.Contains(messages[2].Text, "Failed afterwards: tell-team") {
		t.Errorf("messages %q, %q", messages[1].Text, messages[2].Text)
	}
	for range 3 {
		h.advance(run.ID)
	}
	h.expectKinds(run.ID, "started", "finished", notify.KindFinishedFinal)
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs", n)
	}
}

// notify.on maps the final message of a failed-afterwards run to its outcome: with
// on: [failed] the first word (needs_reconciliation) is filtered out and the
// outcome goes out once, as a failed event whose reason names the step; with the
// webhook's final and restore_run left to the same code as the on_failure ones.
func TestNotifyOnMapsAFailedAfterwardsRunToTheFailedEvent(t *testing.T) {
	hook := &spec.Webhook{URL: "https://hooks.example.com/y"}
	h := phasedHarness(t, true, harnessOptions{slackChannel: testSlackChannel, notifyOn: []string{"failed"}, webhook: hook})
	run := h.runningWithPlan("s1")
	h.succeedDeploy(run.ID, "s1")
	tell := h.stepLeg(run.ID, "tell-team", "s1")
	h.setLeg(tell.ID, "unknown")
	h.advance(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "needs_reconciliation")
	if err := h.eng.Reconcile(context.Background(), h.starter, run.ID, tell.ID, "failed"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	h.finishSteps(run.ID, "succeeded", []string{"s1"}, "cron-on", "cron-check")
	h.expectState(run.ID, "failed")
	for range 3 {
		h.advance(run.ID)
	}
	h.expectKinds(run.ID, "finished")
	kinds, bodies := h.webhookBodies(run.ID)
	if !reflect.DeepEqual(kinds, []string{"webhook:finished"}) {
		t.Fatalf("webhook kinds = %v", kinds)
	}
	if bodies[0]["event"] != "failed" || bodies[0]["reason"] != "Failed afterwards: tell-team" {
		t.Errorf("webhook body = %v, want event failed with the reason", bodies[0])
	}
	if _, final := bodies[0]["final"]; final {
		t.Errorf("body has final: %v", bodies[0])
	}
}

func TestAnUnknownAlwaysLegSettledAsSucceededEndsTheRun(t *testing.T) {
	h := phasedHarness(t, false, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	h.failDeploy(run.ID, "s1")
	h.finishSteps(run.ID, "succeeded", []string{"s1"}, "undo")
	cron := h.stepLeg(run.ID, "cron-on", "s1")
	h.setLeg(cron.ID, "unknown")
	h.advance(run.ID)
	h.advance(run.ID) // the first one skips cron-check, which waited for the unknown leg
	h.expectState(run.ID, "needs_reconciliation")
	if err := h.eng.Reconcile(context.Background(), h.starter, run.ID, cron.ID, "succeeded"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	// cron-check was skipped while its need was unknown, so nothing is left to run.
	final := h.expectState(run.ID, "failed")
	if want := "no step succeeded"; final.EndReason != want {
		t.Errorf("end reason = %q, want %q", final.EndReason, want)
	}
	h.expectKinds(run.ID, "started", "finished", notify.KindFinishedFinal)
}

func TestReleasingTheLocksByHandSkipsTheStepsOfEveryPhaseNotReleased(t *testing.T) {
	t.Run("an ordinary leg is unknown", func(t *testing.T) {
		h := phasedHarness(t, true, harnessOptions{})
		run := h.runningWithPlan("s1")
		deploy := h.stepLeg(run.ID, "deploy", "s1")
		h.setLeg(deploy.ID, "unknown")
		h.advance(run.ID)
		h.expectState(run.ID, "needs_reconciliation")
		if err := h.eng.ReleaseLocks(context.Background(), h.admin, run.ID); err != nil {
			t.Fatalf("ReleaseLocks: %v", err)
		}
		h.expectState(run.ID, "failed")
		for _, phase := range []string{store.PhaseOnFailure, store.PhaseOnSuccess, store.PhaseAlways} {
			for _, l := range h.phaseLegs(run.ID, phase) {
				if l.State != "skipped" {
					t.Errorf("%s leg %d is %s, want skipped", phase, l.ID, l.State)
				}
			}
		}
		if got := h.run(run.ID); got.RestoreNote != LocksReleasedOtherStepsRestoreNote {
			t.Errorf("restore note = %q", got.RestoreNote)
		}
	})
	t.Run("an on_success leg is unknown", func(t *testing.T) {
		h := phasedHarness(t, false, harnessOptions{})
		run := h.runningWithPlan("s1")
		h.succeedDeploy(run.ID, "s1")
		h.setLeg(h.stepLeg(run.ID, "tell-team", "s1").ID, "unknown")
		h.advance(run.ID)
		h.advance(run.ID)
		h.expectState(run.ID, "needs_reconciliation")
		if err := h.eng.ReleaseLocks(context.Background(), h.admin, run.ID); err != nil {
			t.Fatalf("ReleaseLocks: %v", err)
		}
		h.expectState(run.ID, "failed")
		for _, step := range []string{"tag", "cron-on", "cron-check"} {
			if state := legStateOf(h, run.ID, step, "s1"); state != "skipped" {
				t.Errorf("%s is %s, want skipped", step, state)
			}
		}
		if got := h.run(run.ID); got.RestoreNote != LocksReleasedOtherStepsNote {
			t.Errorf("restore note = %q", got.RestoreNote)
		}
		for range 3 {
			h.advance(run.ID)
		}
		if state := legStateOf(h, run.ID, "cron-on", "s1"); state != "skipped" {
			t.Errorf("cron-on is %s after more advances", state)
		}
	})
}

// ---- the plan, the capacity, the rerun --------------------------------------------

func TestAfterLegsReleasedFromReconciliationRespectEnvironmentCapacity(t *testing.T) {
	h := phasedHarness(t, false, harnessOptions{limits: Limits{PerEnvironment: 1, PerAccount: 20}})
	x := h.runningWithPlan("s1")
	deploy := h.stepLeg(x.ID, "deploy", "s1")
	h.recordOp(deploy.ID, "update-service", "done")
	h.setLeg(deploy.ID, "unknown")
	h.advance(x.ID)
	h.expectState(x.ID, "needs_reconciliation")

	other := h.runningWithPlan("s2") // takes the one place the environment has
	if state := h.stepLeg(other.ID, "deploy", "s2").State; state != "queued" {
		t.Fatalf("the other run's deploy leg is %s, want queued", state)
	}
	if err := h.eng.Reconcile(context.Background(), h.starter, x.ID, deploy.ID, "succeeded"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	h.expectState(x.ID, "running")
	if state := legStateOf(h, x.ID, "tell-team", "s1"); state != "pending" {
		t.Errorf("tell-team is %s: it must wait for room in the environment", state)
	}
}

func TestRerunBuildsOrdinaryStepsOnlyForTheServicesThatDidNotSucceed(t *testing.T) {
	h := phasedHarness(t, false, harnessOptions{})
	source := h.runningWithPlan("s1", "s2")
	s1 := h.stepLeg(source.ID, "deploy", "s1")
	h.recordOp(s1.ID, "update-service", "done")
	h.setLeg(s1.ID, "succeeded")
	h.failLeg(h.stepLeg(source.ID, "deploy", "s2").ID, "boom")
	h.advance(source.ID)
	h.finishSteps(source.ID, "succeeded", []string{"s1", "s2"}, "undo")
	// A failed always step of s1 says nothing about s1's deploy.
	h.failLeg(h.stepLeg(source.ID, "cron-on", "s1").ID, "rule not found")
	h.setLeg(h.stepLeg(source.ID, "cron-on", "s2").ID, "succeeded")
	h.advance(source.ID)
	h.finishSteps(source.ID, "succeeded", []string{"s2"}, "cron-check")
	h.expectState(source.ID, "partially_succeeded")

	_, _, sel, err := h.eng.RerunSelection(context.Background(), h.starter, source.ID)
	if err != nil {
		t.Fatalf("RerunSelection: %v", err)
	}
	if _, ok := sel["g"].Services["s2"]; len(sel["g"].Services) != 1 || !ok {
		t.Fatalf("selection = %v, want only s2: the failed ordinary leg", sel)
	}
	rerun, err := h.eng.CreateRerun(context.Background(), h.starter, source.ID, "web", false)
	if err != nil {
		t.Fatalf("CreateRerun: %v", err)
	}
	// The new run has the three blocks of the job again, held back, for s2 only.
	for _, phase := range []string{store.PhaseOnFailure, store.PhaseOnSuccess, store.PhaseAlways} {
		legs := h.phaseLegs(rerun.ID, phase)
		if len(legs) == 0 {
			t.Errorf("the new run has no %s legs", phase)
		}
		for _, l := range legs {
			if l.State != "pending" || l.Service != "s2" {
				t.Errorf("%s leg of the new run: %s for %s, want pending for s2", phase, l.State, l.Service)
			}
		}
	}
	if got := h.run(rerun.ID); got.SuccessStepsStartedAt != nil || got.AlwaysStepsStartedAt != nil || got.FailureStepsStartedAt != nil {
		t.Errorf("the new run starts with a phase released: %+v", got)
	}
}

func TestRerunRefusesARunWhoseOnlyFailureIsAnAfterStep(t *testing.T) {
	h := phasedHarness(t, false, harnessOptions{})
	run := h.runningWithPlan("s1")
	h.succeedDeploy(run.ID, "s1")
	h.failLeg(h.stepLeg(run.ID, "tell-team", "s1").ID, "channel not found")
	h.advance(run.ID)
	h.finishSteps(run.ID, "succeeded", []string{"s1"}, "cron-on", "cron-check")
	h.expectState(run.ID, "failed")

	_, _, _, err := h.eng.RerunSelection(context.Background(), h.starter, run.ID)
	if !errors.Is(err, ErrWrongState) || !strings.Contains(err.Error(), "on_success") {
		t.Fatalf("RerunSelection error = %v, want a refusal that says only the steps after the run failed", err)
	}
}
