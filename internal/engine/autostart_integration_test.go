//go:build integration

package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// A run asked to start by itself goes through the same gates as a person's
// Start: nobody presses a button, and nothing waits at "planned".

func TestAutoStartDeployQueuesWithoutAStartCall(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	run := h.create(h.starter, true, "s1")
	h.advance(run.ID)
	h.resolved(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "queued")
	h.advance(run.ID)
	h.expectState(run.ID, "running")
}

func TestAutoStartDeployNeedingApprovalWaitsForIt(t *testing.T) {
	h := newHarness(t, harnessOptions{approvalFor: []string{testLabel}})
	run := h.create(h.starter, true, "s1")
	h.advance(run.ID)
	h.resolved(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "waiting_approval")
	if locks := h.locks(run.ID); len(locks) != 0 {
		t.Errorf("a run waiting for approval holds locks %v", locks)
	}
}

func TestAutoStartDeployWithFailedChecksDoesNotStart(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	run := h.create(h.starter, true, "s1")
	h.advance(run.ID)
	m := sampleManifest(run.ID, manifest.Check{Name: "image exists", Service: "s1", Status: "failed", Detail: "no such image"})
	h.settleResolve(run.ID, "failed", m)
	h.advance(run.ID)
	got := h.expectState(run.ID, "failed")
	if got.ManifestID == "" {
		t.Errorf("the failed plan was not kept, so the run page cannot show why it did not start")
	}
	for _, l := range h.legs(run.ID) {
		if l.Kind == "revalidate" || l.Kind == "step" && l.State != "pending" {
			t.Errorf("a run whose checks failed started a leg: %+v", l)
		}
	}
	if locks := h.locks(run.ID); len(locks) != 0 {
		t.Errorf("a run whose checks failed holds locks %v", locks)
	}
}

func TestAutoStartDeployUnderFreezeWaitsWithTheReason(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	f := h.freeze(testEnvironment, nil, "quarter-end change freeze", 2*time.Hour)
	run := h.create(h.starter, true, "s1")
	h.advance(run.ID)
	h.resolved(run.ID)
	h.advance(run.ID)
	h.advance(run.ID)
	h.expectFrozen(run.ID, f)
}

func TestAutoStartCreateNeedsRunPermission(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	_, err := h.eng.Create(context.Background(), h.stranger, h.sourceID, testEnvironment, selection("s1"), "web", true)
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("Create with start by a person without run permission = %v, want ErrForbidden", err)
	}
}

func TestRestoreWithStartQueuesAfterItsPlan(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	source := h.finishedRun("succeeded", []manifest.Service{restoreService("s1")}, map[string]string{"s1": "update-service"})
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "web", true)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	if !h.run(restore.ID).AutoStart {
		t.Fatalf("the restore was not marked to start by itself")
	}
	h.advance(restore.ID)
	h.resolved(restore.ID)
	h.advance(restore.ID)
	h.expectState(restore.ID, "queued")
}

func TestRestoreWithStartStillWaitsForApproval(t *testing.T) {
	h := newHarness(t, harnessOptions{approvalFor: []string{testLabel}})
	source := h.finishedRun("succeeded", []manifest.Service{restoreService("s1")}, map[string]string{"s1": "update-service"})
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "web", true)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	h.advance(restore.ID)
	h.resolved(restore.ID)
	h.advance(restore.ID)
	h.expectState(restore.ID, "waiting_approval")
}

func TestRerunWithStartQueuesAfterItsPlan(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	source := h.finishedRunWithSelection(Selection{"g": {Version: "1.0", Services: map[string]string{"s1": ""}}})
	for _, step := range []string{"config", "deploy"} {
		h.setLeg(h.stepLeg(source.ID, step, "s1").ID, "failed")
	}
	rerun, err := h.eng.CreateRerun(context.Background(), h.starter, source.ID, "web", true)
	if err != nil {
		t.Fatalf("CreateRerun: %v", err)
	}
	h.advance(rerun.ID)
	h.resolved(rerun.ID)
	h.advance(rerun.ID)
	h.expectState(rerun.ID, "queued")
	if !strings.Contains(h.run(rerun.ID).Kind, "deploy") {
		t.Errorf("rerun kind = %q, want deploy", h.run(rerun.ID).Kind)
	}
}
