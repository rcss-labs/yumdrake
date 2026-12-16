//go:build integration

package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// The job of these tests has one deploy step, so that a run whose deploy leg
// fails ends failed (a run where some leg succeeded ends partially_succeeded),
// and two failure steps: cleanup-b waits for cleanup-a.
func onFailureOrdinarySteps() []spec.Step {
	return []spec.Step{{Name: "deploy", Use: "ecs-deploy", Group: "g"}}
}

func onFailureBlock(restore bool, steps ...spec.Step) *spec.OnFailure {
	if len(steps) == 0 {
		steps = []spec.Step{
			{Name: "cleanup-a", Use: "ecs-restart", Group: "g"},
			{Name: "cleanup-b", Use: "ecs-restart", Group: "g", Needs: []spec.Need{{Step: "cleanup-a", Scope: "service"}}},
		}
	}
	for i := range steps {
		steps[i].OnFailure = true
	}
	return &spec.OnFailure{Steps: steps, Restore: restore}
}

func onFailureHarness(t *testing.T, restore bool, opts harnessOptions) *harness {
	t.Helper()
	opts.steps = onFailureOrdinarySteps()
	opts.onFailure = onFailureBlock(restore)
	return newHarness(t, opts)
}

const failureStepsText = "Running the steps for a run that failed or partly failed"

// startedLegs lists the legs, by step name, of the steps in the phase.
func (h *harness) phaseLegs(runID int64, phase string) []store.Leg {
	h.t.Helper()
	inPhase := map[int64]bool{}
	for _, s := range h.stepsOf(runID) {
		if s.Phase == phase || (phase == store.PhaseRun && s.Phase == "") {
			inPhase[s.ID] = true
		}
	}
	var legs []store.Leg
	for _, l := range h.legs(runID) {
		if l.Kind == "step" && l.StepID != nil && inPhase[*l.StepID] {
			legs = append(legs, l)
		}
	}
	return legs
}

func (h *harness) failureLeg(runID int64, step, service string) store.Leg {
	h.t.Helper()
	return h.stepLeg(runID, step, service)
}

// runningManifest is a manifest of the services as a restore needs it.
func (h *harness) runningWithPlan(services ...string) store.Run {
	h.t.Helper()
	return h.runningWithPlanFor(selection(services...), services...)
}

// runningWithPlanFor is runningWithPlan for a run created from sel.
func (h *harness) runningWithPlanFor(sel Selection, services ...string) store.Run {
	h.t.Helper()
	plan := make([]manifest.Service, len(services))
	for i, name := range services {
		plan[i] = restoreService(name)
	}
	run, err := h.eng.Create(context.Background(), h.starter, h.sourceID, testEnvironment, sel, "web", false)
	if err != nil {
		h.t.Fatalf("Create: %v", err)
	}
	h.advance(run.ID)
	m := manifest.Manifest{
		RunID: run.ID, Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount,
		InventoryCommit: "inv-commit", JobCommit: "job-commit", Services: plan, Checks: []manifest.Check{},
	}
	m.ID = manifest.Identity(m)
	h.settleResolve(run.ID, "succeeded", m)
	h.advance(run.ID)
	h.expectState(run.ID, "planned")
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		h.t.Fatalf("Start: %v", err)
	}
	if h.run(run.ID).State == "waiting_approval" {
		if err := h.eng.Approve(context.Background(), h.approver, run.ID, h.run(run.ID).ManifestID, ""); err != nil {
			h.t.Fatalf("Approve: %v", err)
		}
		h.advance(run.ID)
	}
	h.expectState(run.ID, "running")
	h.pastRevalidation(run.ID)
	return h.run(run.ID)
}

// failDeploy ends the deploy leg of each service failed, after it changed the
// service (so a restore has something to restore), and advances once.
func (h *harness) failDeploy(runID int64, services ...string) {
	h.t.Helper()
	for _, service := range services {
		leg := h.stepLeg(runID, "deploy", service)
		h.recordOp(leg.ID, "update-service", "done")
		h.failLeg(leg.ID, "the service did not become stable")
	}
	h.advance(runID)
}

func (h *harness) restoresOf(runID int64) []store.Run {
	h.t.Helper()
	runs, err := store.ListRuns(context.Background(), h.pool, store.RunFilter{Limit: 500})
	if err != nil {
		h.t.Fatalf("ListRuns: %v", err)
	}
	var restores []store.Run
	for _, r := range runs {
		if r.Kind == "restore" && r.ParentRunID != nil && *r.ParentRunID == runID {
			restores = append(restores, r)
		}
	}
	return restores
}

func (h *harness) countRunLines(runID int64, fragment string) int {
	count := 0
	for _, line := range h.runLines(runID) {
		if strings.Contains(line, fragment) {
			count++
		}
	}
	return count
}

// ---- Review Focus 1: exactly once ----------------------------------------------

func TestOnFailureReleasesTheFailureStepsWhenTheRunWouldEndFailed(t *testing.T) {
	h := onFailureHarness(t, false, harnessOptions{})
	run := h.runningWithPlan("s1", "s2")
	h.failDeploy(run.ID, "s1", "s2")

	got := h.expectState(run.ID, "running") // still open: it holds its locks while the steps run
	if got.WaitReason != failureStepsText {
		t.Errorf("wait reason = %q, want %q", got.WaitReason, failureStepsText)
	}
	if got.FailureStepsStartedAt == nil {
		t.Error("the run does not say when the failure steps started")
	}
	if len(h.locks(run.ID)) == 0 {
		t.Error("the run released its locks while the failure steps still have to run")
	}
	// cleanup-a is ready for both services; cleanup-b waits for it per service.
	for _, service := range []string{"s1", "s2"} {
		if state := h.failureLeg(run.ID, "cleanup-a", service).State; state != "queued" {
			t.Errorf("cleanup-a for %s is %s, want queued", service, state)
		}
		if state := h.failureLeg(run.ID, "cleanup-b", service).State; state != "pending" {
			t.Errorf("cleanup-b for %s is %s, want pending until cleanup-a is done", service, state)
		}
	}
	// They run for every selected service of their group, not only the ones that failed.
	if n := len(h.phaseLegs(run.ID, store.PhaseOnFailure)); n != 4 {
		t.Errorf("%d failure legs, want 4", n)
	}

	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "succeeded")
	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s2").ID, "succeeded")
	h.advance(run.ID)
	for _, service := range []string{"s1", "s2"} {
		h.setLeg(h.failureLeg(run.ID, "cleanup-b", service).ID, "succeeded")
	}
	h.advance(run.ID)
	final := h.expectState(run.ID, "failed")
	if final.EndReason != "no step succeeded" {
		t.Errorf("end reason = %q, want the original reason", final.EndReason)
	}
	if len(h.locks(run.ID)) != 0 {
		t.Error("a finished run holds locks")
	}
}

func TestOnFailureStartsOnceAcrossAdvanceCallsRestartsAndTakeovers(t *testing.T) {
	h := onFailureHarness(t, false, harnessOptions{})
	run := h.runningWithPlan("s1")
	h.failDeploy(run.ID, "s1")
	first := h.legs(run.ID)
	startedAt := h.run(run.ID).FailureStepsStartedAt

	// The same orchestrator again, and orchestrators that start from nothing
	// (a restart, a takeover): none starts the steps a second time.
	others := []*Engine{h.eng, New(Deps{DB: h.pool, Now: h.clock.Now, Publisher: h.pub}), New(Deps{DB: h.pool, Now: h.clock.Now})}
	for round := 0; round < 3; round++ {
		for _, e := range others {
			if err := e.Advance(context.Background(), run.ID); err != nil {
				t.Fatalf("Advance: %v", err)
			}
		}
	}
	if got := h.run(run.ID).FailureStepsStartedAt; got == nil || !got.Equal(*startedAt) {
		t.Errorf("failure steps started at %v, then %v", startedAt, got)
	}
	if n := h.countRunLines(run.ID, "partly failed"); n != 1 {
		t.Errorf("%d run lines announce the failure steps, want 1: %v", n, h.runLines(run.ID))
	}
	now := h.legs(run.ID)
	if len(now) != len(first) {
		t.Fatalf("legs went from %d to %d", len(first), len(now))
	}
	for i := range now {
		if now[i].State != first[i].State || now[i].ID != first[i].ID {
			t.Errorf("leg %d went from %s to %s", now[i].ID, first[i].State, now[i].State)
		}
	}

	// A leg that finished is not queued again by a later advance.
	a := h.failureLeg(run.ID, "cleanup-a", "s1")
	h.setLeg(a.ID, "succeeded")
	for range 3 {
		h.advance(run.ID)
	}
	if got := h.legByID(a.ID); got.State != "succeeded" {
		t.Errorf("cleanup-a is %s after it succeeded", got.State)
	}
}

func TestOnFailureFinishedNotificationIsSentOnceAfterTheFailureSteps(t *testing.T) {
	h := onFailureHarness(t, false, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	h.expectKinds(run.ID, "started")
	h.failDeploy(run.ID, "s1")
	h.expectKinds(run.ID, "started") // the failure steps are still to run: not finished yet

	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.expectKinds(run.ID, "started")
	h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.expectState(run.ID, "failed")
	finished := h.expectKinds(run.ID, "started", "finished")
	if !strings.Contains(finished[1].Text, "Failed: s1") {
		t.Errorf("finished text %q does not list the failed service", finished[1].Text)
	}
	for range 3 {
		h.advance(run.ID)
	}
	h.expectKinds(run.ID, "started", "finished")
}

func TestOnFailureAutomaticRestoreIsCreatedAtMostOnce(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{})
	run := h.runningWithPlan("s1")
	leg := h.stepLeg(run.ID, "deploy", "s1")
	h.recordOp(leg.ID, "update-service", "done")
	h.failLeg(leg.ID, "boom")
	h.advance(run.ID)
	h.expectState(run.ID, "running")
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Fatalf("%d restore runs before the failure steps are done", n)
	}
	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s1").ID, "succeeded")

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
	for range 3 {
		h.advance(run.ID)
	}
	h.expectState(run.ID, "failed")
	if n := len(h.restoresOf(run.ID)); n != 1 {
		t.Fatalf("%d restore runs, want exactly 1", n)
	}
}

// ---- Review Focus 2: when they do not run ---------------------------------------

func TestOnFailureNeverRunsForASucceededRun(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{})
	run := h.runningWithPlan("s1")
	h.setLeg(h.stepLeg(run.ID, "deploy", "s1").ID, "succeeded")
	h.advance(run.ID)
	got := h.expectState(run.ID, "succeeded")
	if got.FailureStepsStartedAt != nil || got.WaitReason != "" {
		t.Errorf("a succeeded run released failure steps: %+v", got)
	}
	for _, l := range h.phaseLegs(run.ID, store.PhaseOnFailure) {
		if l.State == "queued" || l.State == "claimed" || l.State == "running" || l.State == "succeeded" || l.State == "failed" {
			t.Errorf("failure leg %d is %s on a run that succeeded", l.ID, l.State)
		}
		if l.State == "pending" {
			t.Errorf("failure leg %d is still pending on a final run", l.ID)
		}
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs for a succeeded run", n)
	}
}

func TestOnFailureNeverRunsForACancelledRun(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{})
	run := h.runningWithPlan("s1")
	if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	// The deploy leg is queued (nothing claimed it): cancelling settles it.
	for range 3 {
		h.advance(run.ID)
	}
	got := h.expectState(run.ID, "cancelled")
	if got.FailureStepsStartedAt != nil {
		t.Error("failure steps were released for a cancelled run")
	}
	for _, l := range h.phaseLegs(run.ID, store.PhaseOnFailure) {
		if l.State != "cancelled" {
			t.Errorf("failure leg %d is %s, want cancelled", l.ID, l.State)
		}
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs for a cancelled run", n)
	}
}

func TestOnFailureWaitsWhileALegIsUnknownAndRunsOnceItIsSettledAsFailed(t *testing.T) {
	h := onFailureHarness(t, false, harnessOptions{})
	run := h.runningWithPlan("s1")
	deploy := h.stepLeg(run.ID, "deploy", "s1")
	h.setLeg(deploy.ID, "unknown")
	h.advance(run.ID)
	h.advance(run.ID)
	got := h.expectState(run.ID, "needs_reconciliation")
	if got.FailureStepsStartedAt != nil {
		t.Error("failure steps were released while a leg is unknown")
	}
	for _, l := range h.phaseLegs(run.ID, store.PhaseOnFailure) {
		if l.State != "pending" {
			t.Errorf("failure leg %d is %s while a leg is unknown, want pending", l.ID, l.State)
		}
	}

	if err := h.eng.Reconcile(context.Background(), h.starter, run.ID, deploy.ID, "failed"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got = h.expectState(run.ID, "running")
	if got.WaitReason != failureStepsText || got.FailureStepsStartedAt == nil {
		t.Errorf("after settling the leg as failed: wait reason %q, started %v", got.WaitReason, got.FailureStepsStartedAt)
	}
	if state := h.failureLeg(run.ID, "cleanup-a", "s1").State; state != "queued" {
		t.Errorf("cleanup-a is %s, want queued", state)
	}
	if len(h.locks(run.ID)) == 0 {
		t.Error("the run released its locks before the failure steps ran")
	}
	// Entering running again for the failure steps is not a second start.
	for _, m := range h.notifications(run.ID) {
		if m.Kind == "started" {
			t.Errorf("unexpected started notification after reconciling: %+v", h.notifications(run.ID))
		}
	}
	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.expectState(run.ID, "failed")
}

func TestOnFailureDoesNotRunWhenAnUnknownLegIsSettledAsSucceeded(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1")
	deploy := h.stepLeg(run.ID, "deploy", "s1")
	h.setLeg(deploy.ID, "unknown")
	h.advance(run.ID)
	h.expectState(run.ID, "needs_reconciliation")
	if err := h.eng.Reconcile(context.Background(), h.starter, run.ID, deploy.ID, "succeeded"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	h.expectState(run.ID, "succeeded")
	for _, l := range h.phaseLegs(run.ID, store.PhaseOnFailure) {
		if l.State != "skipped" {
			t.Errorf("failure leg %d is %s, want skipped", l.ID, l.State)
		}
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs", n)
	}
	// Settling the unknown leg announces the end once, not a second time.
	h.expectKinds(run.ID, "started", "finished")
}

func TestOnFailureCanBeCancelledAndTheRunStillEndsWithItsOwnOutcome(t *testing.T) {
	cases := []struct {
		name string
		// setup returns a run that is running its failure steps.
		setup           func(t *testing.T, h *harness) store.Run
		checkQueuedLegs bool // the queued and waiting failure legs of s2 are cancelled too
		wantState       string
		wantReason      string // prefix of the end reason
		wantRestores    int    // -1: not checked
	}{
		{
			name: "a failed run still ends failed",
			setup: func(t *testing.T, h *harness) store.Run {
				run := h.runningWithPlan("s1", "s2")
				h.failDeploy(run.ID, "s1", "s2")
				return run
			},
			checkQueuedLegs: true,
			wantState:       "failed",
			wantReason:      "no step succeeded",
			wantRestores:    -1,
		},
		{
			name:         "a partly failed run still ends partially succeeded",
			setup:        partlyFailed,
			wantState:    "partially_succeeded",
			wantReason:   "some steps did not succeed",
			wantRestores: 1, // the automatic restore still runs after a person cancelled the failure steps
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := onFailureHarness(t, true, harnessOptions{})
			run := tc.setup(t, h)
			h.expectState(run.ID, "running")
			// One failure leg is on a runner, the other one waits in the queue.
			h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "running")

			if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
				t.Fatalf("Cancel: %v", err)
			}
			if tc.checkQueuedLegs {
				if state := h.failureLeg(run.ID, "cleanup-a", "s2").State; state != "cancelled" {
					t.Errorf("the queued failure leg is %s, want cancelled", state)
				}
				if state := h.failureLeg(run.ID, "cleanup-b", "s2").State; state != "cancelled" {
					t.Errorf("the waiting failure leg is %s, want cancelled", state)
				}
				if !h.failureLeg(run.ID, "cleanup-a", "s1").CancelRequested {
					t.Error("the running failure leg was not asked to stop")
				}
			}
			h.expectState(run.ID, "cancelling")
			h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "failed")
			h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s1").ID, "cancelled")
			h.advance(run.ID)
			got := h.expectState(run.ID, tc.wantState)
			if !strings.HasPrefix(got.EndReason, tc.wantReason) {
				t.Errorf("end reason = %q", got.EndReason)
			}
			if tc.wantRestores >= 0 {
				if n := len(h.restoresOf(run.ID)); n != tc.wantRestores {
					t.Errorf("%d restore runs, want %d", n, tc.wantRestores)
				}
			}
		})
	}
}

// ---- Review Focus 4: a failure step that fails keeps the original reason -----------

func TestOnFailureEndReasonNamesTheFailedFailureSteps(t *testing.T) {
	cases := []struct {
		name string
		// fail takes a run to the end with failure steps that failed.
		fail         func(t *testing.T) (*harness, store.Run)
		wantState    string
		wantReason   string
		wantMessages []string // texts the finished message must contain; nil when no channel is set up
	}{
		{
			name: "a failed run keeps the original reason and says so",
			fail: func(t *testing.T) (*harness, store.Run) {
				h := onFailureHarness(t, false, harnessOptions{slackChannel: testSlackChannel})
				run := h.runningWithPlan("s1")
				h.failDeploy(run.ID, "s1")
				h.failLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "the rule is gone")
				h.advance(run.ID) // cleanup-b is skipped: it needed cleanup-a
				h.advance(run.ID)
				return h, run
			},
			wantState:    "failed",
			wantReason:   "no step succeeded Also failed afterwards: cleanup-a",
			wantMessages: []string{"Also failed afterwards", "cleanup-a", "Failed: s1"},
		},
		{
			name: "a partly failed run keeps the original reason and says so",
			fail: func(t *testing.T) (*harness, store.Run) {
				h := onFailureHarness(t, false, harnessOptions{slackChannel: testSlackChannel})
				run := partlyFailed(t, h)
				h.failLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "the rule is gone")
				h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s2").ID, "succeeded")
				h.advance(run.ID)
				h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s2").ID, "succeeded")
				h.advance(run.ID)
				return h, run
			},
			wantState:    "partially_succeeded",
			wantReason:   "some steps did not succeed Also failed afterwards: cleanup-a",
			wantMessages: []string{"Also failed afterwards", "Partly succeeded"},
		},
		{
			name: "every failed failure step is named once",
			fail: func(t *testing.T) (*harness, store.Run) {
				h := newHarness(t, harnessOptions{steps: onFailureOrdinarySteps(), onFailure: onFailureBlock(false,
					spec.Step{Name: "one", Use: "ecs-restart", Group: "g"},
					spec.Step{Name: "two", Use: "ecs-restart", Group: "g"})})
				run := h.runningWithPlan("s1", "s2")
				h.failDeploy(run.ID, "s1", "s2")
				for _, step := range []string{"one", "two"} {
					for _, service := range []string{"s1", "s2"} {
						h.failLeg(h.failureLeg(run.ID, step, service).ID, "no")
					}
				}
				h.advance(run.ID)
				return h, run
			},
			wantState:  "failed",
			wantReason: "no step succeeded Also failed afterwards: one, two",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, run := tc.fail(t)
			got := h.expectState(run.ID, tc.wantState)
			if got.EndReason != tc.wantReason {
				t.Errorf("end reason = %q, want %q", got.EndReason, tc.wantReason)
			}
			if tc.wantMessages == nil {
				return
			}
			finished := h.expectKinds(run.ID, "started", "finished")
			for _, want := range tc.wantMessages {
				if !strings.Contains(finished[1].Text, want) {
					t.Errorf("the finished message %q lacks %q", finished[1].Text, want)
				}
			}
		})
	}
}

// ---- Review Focus 5: restore runs and re-runs -----------------------------------

func TestOnFailureRestoreRunHasNoFailureStepsAndNeverRestoresItself(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{})
	source := h.runningWithPlan("s1")
	h.failDeploy(source.ID, "s1")
	h.setLeg(h.failureLeg(source.ID, "cleanup-a", "s1").ID, "succeeded")
	h.advance(source.ID)
	h.setLeg(h.failureLeg(source.ID, "cleanup-b", "s1").ID, "succeeded")
	h.advance(source.ID)
	h.expectState(source.ID, "failed")
	restores := h.restoresOf(source.ID)
	if len(restores) != 1 {
		t.Fatalf("%d restore runs, want 1", len(restores))
	}
	restore := restores[0]
	for _, s := range h.stepsOf(restore.ID) {
		if s.Phase == store.PhaseOnFailure {
			t.Errorf("the restore run has the failure step %s", s.Name)
		}
	}

	// Run it and fail it: the restore does not restore itself, nor run the job's failure steps.
	h.resolved(restore.ID)
	h.advance(restore.ID)
	h.expectState(restore.ID, "queued")
	h.advance(restore.ID)
	h.expectState(restore.ID, "running")
	h.pastRevalidation(restore.ID)
	// The restore changed the service before it failed, so there is something a
	// restore of the restore could put back: it still does not make one.
	h.recordOp(h.stepLeg(restore.ID, "restore-deploy", "s1").ID, "update-service", "done")
	for _, l := range h.phaseLegs(restore.ID, store.PhaseRun) {
		h.failLeg(l.ID, "restore failed")
	}
	h.advance(restore.ID)
	h.advance(restore.ID)
	h.expectState(restore.ID, "failed")
	if n := len(h.restoresOf(restore.ID)); n != 0 {
		t.Errorf("the failed restore run restored itself %d times", n)
	}
	if got := h.run(restore.ID); got.FailureStepsStartedAt != nil || got.RestoreNote != "" {
		t.Errorf("the restore run went through the failure phase: %+v", got)
	}
}

func TestOnFailureRerunBuildsAFreshRunWithItsOwnFailureSteps(t *testing.T) {
	h := onFailureHarness(t, false, harnessOptions{})
	source := h.runningWithPlan("s1")
	h.failDeploy(source.ID, "s1")
	h.setLeg(h.failureLeg(source.ID, "cleanup-a", "s1").ID, "succeeded")
	h.advance(source.ID)
	h.setLeg(h.failureLeg(source.ID, "cleanup-b", "s1").ID, "succeeded")
	h.advance(source.ID)
	h.expectState(source.ID, "failed")

	rerun, err := h.eng.CreateRerun(context.Background(), h.starter, source.ID, "web", false)
	if err != nil {
		t.Fatalf("CreateRerun: %v", err)
	}
	if rerun.FailureStepsStartedAt != nil {
		t.Error("the new run starts with its failure steps released")
	}
	steps := h.stepsOf(rerun.ID)
	var held []string
	for _, s := range steps {
		if s.Phase == store.PhaseOnFailure {
			held = append(held, s.Name)
		}
	}
	if !slices.Equal(held, []string{"cleanup-a", "cleanup-b"}) {
		t.Errorf("the new run has failure steps %v", held)
	}
	for _, l := range h.phaseLegs(rerun.ID, store.PhaseOnFailure) {
		if l.State != "pending" {
			t.Errorf("failure leg %d of the new run is %s, want pending", l.ID, l.State)
		}
	}
}

// ---- Review Focus 3: the automatic restore ----------------------------------------

// failedWithRestore takes a run of s1 through the failure steps (none to run)
// to its end, so the automatic restore is decided.
func failedWithRestore(t *testing.T, h *harness) store.Run {
	t.Helper()
	run := h.runningWithPlan("s1")
	h.failDeploy(run.ID, "s1")
	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s1").ID, "succeeded")
	h.advance(run.ID)
	return h.expectState(run.ID, "failed")
}

func TestOnFailureRestoreIsCreatedAsTheRequesterAfterTheFailureSteps(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{})
	run := failedWithRestore(t, h)
	restores := h.restoresOf(run.ID)
	if len(restores) != 1 {
		t.Fatalf("%d restore runs, want 1", len(restores))
	}
	got := restores[0]
	if got.RequestedBy != h.starter.UserID || got.Via != "on_failure" || !got.AutoStart || got.State != "resolving" || got.Kind != "restore" {
		t.Errorf("restore run = requested by %d via %q auto-start %v state %q kind %q", got.RequestedBy, got.Via, got.AutoStart, got.State, got.Kind)
	}
	if note := h.run(run.ID).RestoreNote; note != "" {
		t.Errorf("restore note = %q on a run whose restore was created", note)
	}
	entries := h.audits("run.restore")
	if len(entries) != 1 {
		t.Fatalf("%d run.restore audit entries, want 1", len(entries))
	}
	detail := fmt.Sprint(entries[0].Detail)
	for _, want := range []string{"on_failure", fmt.Sprint(run.ID)} {
		if !strings.Contains(detail, want) {
			t.Errorf("audit detail %s lacks %q", detail, want)
		}
	}
	if n := h.countRunLines(run.ID, "Restore run #"); n != 1 {
		t.Errorf("the failed run's page has %d lines about the restore run: %v", n, h.runLines(run.ID))
	}
}

func TestOnFailureRestoreWithoutFailureStepsHappensAtOnce(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: onFailureOrdinarySteps(), onFailure: &spec.OnFailure{Restore: true}})
	run := h.runningWithPlan("s1")
	h.failDeploy(run.ID, "s1")
	h.expectState(run.ID, "failed")
	if n := len(h.restoresOf(run.ID)); n != 1 {
		t.Fatalf("%d restore runs, want 1", n)
	}
}

func TestOnFailureWithoutRestoreCreatesNoRestore(t *testing.T) {
	h := onFailureHarness(t, false, harnessOptions{})
	run := failedWithRestore(t, h)
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs although restore is off", n)
	}
}

func TestOnFailureRestoreWaitsForApprovalWhereRestoringNeedsIt(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{approvalFor: []string{testLabel}})
	run := failedWithRestore(t, h)
	restore := h.restoresOf(run.ID)[0]
	if !restore.ApprovalRequired {
		t.Fatal("the restore does not require approval")
	}
	h.resolved(restore.ID)
	h.advance(restore.ID)
	h.expectState(restore.ID, "waiting_approval")
}

func TestOnFailureRestoreIsRefusedWhenTheRequesterMayNotRestore(t *testing.T) {
	cases := []struct {
		name string
		opts harnessOptions
		// revoke takes away the requester's right to restore.
		revoke func(t *testing.T, h *harness)
		// announced: the restore note is long and the finished message says the restore was refused.
		announced bool
	}{
		{
			name: "the requester lost the restore permission",
			opts: harnessOptions{slackChannel: testSlackChannel},
			revoke: func(t *testing.T, h *harness) {
				// The permission is checked when the restore is made, not when the run started.
				grants, err := store.GrantsOfUser(context.Background(), h.pool, h.starter.UserID)
				if err != nil {
					t.Fatal(err)
				}
				for _, g := range grants {
					if g.Action == "restore" {
						if err := store.DeleteGrant(context.Background(), h.pool, g.ID); err != nil {
							t.Fatal(err)
						}
					}
				}
			},
			announced: true,
		},
		{
			name: "the requester is disabled",
			revoke: func(t *testing.T, h *harness) {
				if err := store.SetDisabled(context.Background(), h.pool, h.starter.UserID, true); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := onFailureHarness(t, true, tc.opts)
			run := h.runningWithPlan("s1")
			h.failDeploy(run.ID, "s1")
			tc.revoke(t, h)
			h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "succeeded")
			h.advance(run.ID)
			h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s1").ID, "succeeded")
			h.advance(run.ID)
			got := h.expectState(run.ID, "failed")
			if n := len(h.restoresOf(run.ID)); n != 0 {
				t.Fatalf("a restore was made for a requester who may not restore (%d restore runs)", n)
			}
			if !strings.HasPrefix(got.RestoreNote, "Could not restore automatically: ") {
				t.Errorf("restore note = %q", got.RestoreNote)
			}
			if !tc.announced {
				return
			}
			if len(got.RestoreNote) < 40 {
				t.Errorf("restore note = %q", got.RestoreNote)
			}
			finished := h.notifications(run.ID)
			if text := finished[len(finished)-1].Text; !strings.Contains(text, "Could not restore automatically") {
				t.Errorf("the finished message %q does not say the restore was refused", text)
			}
		})
	}
}

func TestOnFailureRestoreCountsAgainstTheRequestersOpenRunQuota(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{quotas: RunQuotas{PerUser: 1}})
	run := h.runningWithPlan("s1")
	h.planned(h.starter, "s2") // the requester's one open run
	h.failDeploy(run.ID, "s1")
	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s1").ID, "succeeded")
	h.advance(run.ID)
	got := h.expectState(run.ID, "failed")
	if len(h.restoresOf(run.ID)) != 0 {
		t.Fatal("the quota was bypassed")
	}
	if !strings.HasPrefix(got.RestoreNote, "Could not restore automatically: ") || !strings.Contains(got.RestoreNote, "too many open runs") {
		t.Errorf("restore note = %q", got.RestoreNote)
	}
}

func TestOnFailureRestoreRespectsAFreeze(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{})
	run := h.runningWithPlan("s1")
	h.failDeploy(run.ID, "s1")
	f := h.freeze(testEnvironment, nil, "holiday", time.Hour)
	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.expectState(run.ID, "failed")
	restores := h.restoresOf(run.ID)
	if len(restores) != 1 {
		t.Fatalf("%d restore runs, want the restore to be made and wait for the freeze", len(restores))
	}
	h.resolved(restores[0].ID)
	h.advance(restores[0].ID)
	h.advance(restores[0].ID)
	h.expectFrozen(restores[0].ID, f)
}

func TestOnFailureRunWithNothingToRestoreSaysNothing(t *testing.T) {
	h := onFailureHarness(t, true, harnessOptions{})
	run := h.runningWithPlan("s1")
	h.failLeg(h.stepLeg(run.ID, "deploy", "s1").ID, "boom") // nothing was changed: no operation recorded
	h.advance(run.ID)
	h.setLeg(h.failureLeg(run.ID, "cleanup-a", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.setLeg(h.failureLeg(run.ID, "cleanup-b", "s1").ID, "succeeded")
	h.advance(run.ID)
	got := h.expectState(run.ID, "failed")
	if len(h.restoresOf(run.ID)) != 0 || got.RestoreNote != "" {
		t.Errorf("restores %d, note %q: a run with nothing to restore says nothing", len(h.restoresOf(run.ID)), got.RestoreNote)
	}
}

// A service that only a failure step covers did not fail: running the failed
// services again leaves it out, because the new run has failure steps of its own.
func TestOnFailureRerunSelectsOnlyServicesWhoseOrdinaryLegsDidNotSucceed(t *testing.T) {
	h := newHarness(t, harnessOptions{
		steps:     []spec.Step{{Name: "deploy", Use: "ecs-deploy", Group: "g", When: `{service} == "s1"`}},
		onFailure: onFailureBlock(false, spec.Step{Name: "cleanup", Use: "ecs-restart", Group: "g"}),
	})
	run := h.runningWithPlan("s1", "s2")
	h.failDeploy(run.ID, "s1")
	h.failLeg(h.failureLeg(run.ID, "cleanup", "s1").ID, "no")
	h.failLeg(h.failureLeg(run.ID, "cleanup", "s2").ID, "no")
	h.advance(run.ID)
	h.expectState(run.ID, "failed")

	_, _, sel, err := h.eng.RerunSelection(context.Background(), h.starter, run.ID)
	if err != nil {
		t.Fatalf("RerunSelection: %v", err)
	}
	if _, ok := sel["g"].Services["s2"]; ok || len(sel["g"].Services) != 1 {
		t.Errorf("selection = %+v, want only s1", sel)
	}
}
