//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// allowSteps is a verify step that may fail, and a deploy that needs it for
// the same service. With a block, the job has a failure step and restores.
func allowSteps(retry *spec.Retry) []spec.Step {
	return []spec.Step{
		{Name: "warm", Use: "verify", Group: "g", URL: "https://example.test/{version}", AllowFailure: true, Retry: retry},
		{Name: "deploy", Use: "ecs-deploy", Group: "g", Needs: []spec.Need{{Step: "warm", Scope: "service"}}},
	}
}

func allowHarness(t *testing.T, retry *spec.Retry, opts harnessOptions) *harness {
	t.Helper()
	opts.steps = allowSteps(retry)
	opts.onFailure = onFailureBlock(true, spec.Step{Name: "cleanup", Use: "ecs-restart", Group: "g"})
	return newHarness(t, opts)
}

func (h *harness) finishDeploys(runID int64, services ...string) {
	h.t.Helper()
	for _, service := range services {
		leg := h.stepLeg(runID, "deploy", service)
		h.recordOp(leg.ID, "update-service", "done")
		h.setLeg(leg.ID, "succeeded")
	}
	h.advance(runID)
}

func TestAllowFailureARunWhoseOnlyFailureIsAllowedEndsSucceededAndSaysSo(t *testing.T) {
	h := allowHarness(t, nil, harnessOptions{slackChannel: testSlackChannel})
	run := h.runningWithPlan("s1", "s2")
	h.failLeg(h.stepLeg(run.ID, "warm", "s1").ID, "the function is gone")
	h.setLeg(h.stepLeg(run.ID, "warm", "s2").ID, "succeeded")
	h.advance(run.ID)

	// The deploy for s1 goes ahead as after a success, and no failure step starts.
	for _, service := range []string{"s1", "s2"} {
		if state := h.stepLeg(run.ID, "deploy", service).State; state != "queued" {
			t.Fatalf("deploy for %s is %s, want queued: an allowed failure must not block what needs it", service, state)
		}
	}
	if got := h.run(run.ID); got.State != "running" || got.FailureStepsStartedAt != nil {
		t.Fatalf("run = %s, failure steps started %v", got.State, got.FailureStepsStartedAt)
	}
	h.finishDeploys(run.ID, "s1", "s2")

	final := h.expectState(run.ID, "succeeded")
	if want := "Succeeded with warnings: warm failed for s1"; final.EndReason != want {
		t.Errorf("end reason = %q, want %q", final.EndReason, want)
	}
	if final.FailureStepsStartedAt != nil {
		t.Error("an allowed failure started the failure steps")
	}
	if n := len(h.restoresOf(run.ID)); n != 0 {
		t.Errorf("%d restore runs after an allowed failure, want none", n)
	}
	for _, l := range h.phaseLegs(run.ID, store.PhaseOnFailure) {
		if l.State != "skipped" {
			t.Errorf("a failure leg is %s, want skipped", l.State)
		}
	}
	if len(h.locks(run.ID)) != 0 {
		t.Error("the finished run holds locks")
	}
	finished := h.expectKinds(run.ID, "started", "finished")
	for _, want := range []string{"Succeeded with warnings", "2 of 2 services updated", "warm failed for s1 (the function is gone)"} {
		if !strings.Contains(finished[1].Text, want) {
			t.Errorf("finished message %q lacks %q", finished[1].Text, want)
		}
	}
	// A run that only succeeded with warnings offers nothing to run again.
	if _, _, _, err := h.eng.RerunSelection(context.Background(), h.starter, run.ID); !errors.Is(err, ErrWrongState) {
		t.Errorf("RerunSelection error = %v, want ErrWrongState: no service failed", err)
	}
}

func TestAllowFailureNeverStartsOnFailureOrARestoreButARealFailureStillDoes(t *testing.T) {
	h := allowHarness(t, nil, harnessOptions{})
	run := h.runningWithPlan("s1", "s2")
	h.failLeg(h.stepLeg(run.ID, "warm", "s1").ID, "allowed")
	h.setLeg(h.stepLeg(run.ID, "warm", "s2").ID, "succeeded")
	h.advance(run.ID)
	// s2's deploy really fails (after it changed the service); s1's succeeds.
	d2 := h.stepLeg(run.ID, "deploy", "s2")
	h.recordOp(d2.ID, "update-service", "done")
	h.failLeg(d2.ID, "the service did not become stable")
	d1 := h.stepLeg(run.ID, "deploy", "s1")
	h.recordOp(d1.ID, "update-service", "done")
	h.setLeg(d1.ID, "succeeded")
	h.advance(run.ID)

	got := h.expectState(run.ID, "running")
	if got.WaitReason != failureStepsText || got.FailureStepsStartedAt == nil {
		t.Fatalf("a real failure must release the failure steps: wait reason %q, started %v", got.WaitReason, got.FailureStepsStartedAt)
	}
	h.setLeg(h.failureLeg(run.ID, "cleanup", "s1").ID, "succeeded")
	h.setLeg(h.failureLeg(run.ID, "cleanup", "s2").ID, "succeeded")
	h.advance(run.ID)
	final := h.expectState(run.ID, "partially_succeeded")
	if final.EndReason != "some steps did not succeed" {
		t.Errorf("end reason = %q", final.EndReason)
	}
	if n := len(h.restoresOf(run.ID)); n != 1 {
		t.Errorf("%d restore runs, want 1 for the real failure", n)
	}

	// Run the failed services again: s2 only; s1 failed only its allowed step.
	_, _, selection, err := h.eng.RerunSelection(context.Background(), h.starter, run.ID)
	if err != nil {
		t.Fatalf("RerunSelection: %v", err)
	}
	var services []string
	for _, group := range selection {
		for name := range group.Services {
			services = append(services, name)
		}
	}
	if len(services) != 1 || services[0] != "s2" {
		t.Errorf("run again covers %v, want only s2", services)
	}
}

func TestAllowFailureAnUnknownLegIsNeverAllowed(t *testing.T) {
	h := allowHarness(t, nil, harnessOptions{})
	run := h.runningWithPlan("s1")
	h.setLeg(h.stepLeg(run.ID, "warm", "s1").ID, "unknown")
	h.advance(run.ID) // skips what needed it
	h.advance(run.ID)
	h.expectState(run.ID, "needs_reconciliation")
	if len(h.locks(run.ID)) == 0 {
		t.Error("an unknown outcome released the run's locks")
	}
	if state := h.stepLeg(run.ID, "deploy", "s1").State; state != "skipped" {
		t.Errorf("deploy is %s, want skipped after an unknown outcome", state)
	}
}

func TestAllowFailureARunCancelIsStillACancel(t *testing.T) {
	h := allowHarness(t, nil, harnessOptions{})
	run := h.runningWithPlan("s1")
	h.failLeg(h.stepLeg(run.ID, "warm", "s1").ID, "allowed")
	if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	h.advance(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "cancelled")
}

func TestAllowFailureAppliesAfterTheLastTryOnly(t *testing.T) {
	h := allowHarness(t, &spec.Retry{Attempts: 2, Wait: retryWait}, harnessOptions{})
	run := h.runningWithPlan("s1")
	warm := h.stepLeg(run.ID, "warm", "s1")
	h.failLeg(warm.ID, "first try")
	h.advance(run.ID)
	waiting := h.legByID(warm.ID)
	if waiting.State != "pending" || waiting.Try != 2 {
		t.Fatalf("after the first failure the leg is %s on try %d, want pending on try 2: the allowance is for the final failure", waiting.State, waiting.Try)
	}
	if state := h.stepLeg(run.ID, "deploy", "s1").State; state != "pending" {
		t.Fatalf("deploy is %s while the retry waits, want pending", state)
	}
	h.clock.Advance(retryWait)
	h.advance(run.ID)
	h.failLeg(warm.ID, "second try")
	h.advance(run.ID)
	if state := h.stepLeg(run.ID, "deploy", "s1").State; state != "queued" {
		t.Fatalf("deploy is %s after the last try failed (allowed), want queued", state)
	}
	if got := h.legByID(warm.ID); !strings.HasPrefix(got.FailureShort, "after 2 tries: ") {
		t.Errorf("the allowed leg's reason = %q, want it to say it used its tries", got.FailureShort)
	}
}

func TestAllowFailureTakeoverBetweenTheFailureAndTheNextStepQueuesItOnce(t *testing.T) {
	h := allowHarness(t, nil, harnessOptions{})
	run := h.runningWithPlan("s1")
	h.failLeg(h.stepLeg(run.ID, "warm", "s1").ID, "allowed")
	engines := []*Engine{h.eng, New(Deps{DB: h.pool, Now: h.clock.Now}), New(Deps{DB: h.pool, Now: h.clock.Now, Publisher: h.pub})}
	for round := 0; round < 3; round++ {
		for _, e := range engines {
			if err := e.Advance(context.Background(), run.ID); err != nil {
				t.Fatalf("Advance: %v", err)
			}
		}
	}
	deploys := 0
	for _, l := range h.legs(run.ID) {
		if l.StepID != nil && l.Service == "s1" && l.State == "queued" {
			deploys++
		}
	}
	if deploys != 1 {
		t.Errorf("%d queued legs for s1, want just the deploy", deploys)
	}
	h.finishDeploys(run.ID, "s1")
	final := h.expectState(run.ID, "succeeded")
	if !strings.Contains(final.EndReason, "warm failed for s1") {
		t.Errorf("end reason = %q", final.EndReason)
	}
}

func TestAllowFailureOnAFailureStepKeepsTheRunFailedAndNamesItApart(t *testing.T) {
	h := newHarness(t, harnessOptions{
		steps: onFailureOrdinarySteps(),
		onFailure: onFailureBlock(false,
			spec.Step{Name: "tell", Use: "verify", Group: "g", URL: "https://example.test/{version}", AllowFailure: true},
			spec.Step{Name: "tidy", Use: "ecs-restart", Group: "g"}),
	})
	run := h.runningWithPlan("s1")
	h.failDeploy(run.ID, "s1")
	h.failLeg(h.failureLeg(run.ID, "tell", "s1").ID, "slack is down")
	h.setLeg(h.failureLeg(run.ID, "tidy", "s1").ID, "succeeded")
	h.advance(run.ID)
	final := h.expectState(run.ID, "failed")
	if want := "no step succeeded" + AllowedToFailAfterwards + "tell"; final.EndReason != want {
		t.Errorf("end reason = %q, want %q: the allowed failure is named apart, not as a failure", final.EndReason, want)
	}
}

func TestTheConfigBranchOfAGroupSurvivesTheStoredSelectionAndARerun(t *testing.T) {
	h := allowHarness(t, nil, harnessOptions{})
	h.withEnvFiles()
	sel := selection("s1", "s2")
	group := sel["g"]
	group.ConfigBranch = "hotfix/env"
	sel["g"] = group
	run := h.runningWithPlanFor(sel, "s1", "s2")

	var stored Selection
	if err := json.Unmarshal(run.Selection, &stored); err != nil {
		t.Fatal(err)
	}
	if stored["g"].ConfigBranch != "hotfix/env" {
		t.Fatalf("stored selection = %s, want the config branch kept", run.Selection)
	}

	h.setLeg(h.stepLeg(run.ID, "warm", "s1").ID, "succeeded")
	h.setLeg(h.stepLeg(run.ID, "warm", "s2").ID, "succeeded")
	h.advance(run.ID)
	h.failDeploy(run.ID, "s2")
	h.finishDeploys(run.ID, "s1")
	h.setLeg(h.failureLeg(run.ID, "cleanup", "s1").ID, "succeeded")
	h.setLeg(h.failureLeg(run.ID, "cleanup", "s2").ID, "succeeded")
	h.advance(run.ID)
	h.expectState(run.ID, "partially_succeeded")
	_, _, rerun, err := h.eng.RerunSelection(context.Background(), h.starter, run.ID)
	if err != nil {
		t.Fatalf("RerunSelection: %v", err)
	}
	if rerun["g"].ConfigBranch != "hotfix/env" {
		t.Errorf("re-run selection = %+v, want config branch hotfix/env", rerun["g"])
	}
}
