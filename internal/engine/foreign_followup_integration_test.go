//go:build integration

package engine

import (
	"context"
	"errors"
	"testing"
)

// clearApprovalFlag stores a run as an older version of the code would have
// when it did not know about foreign accounts: approval_required is false.
func (h *harness) clearApprovalFlag(runID int64) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(), `UPDATE runs SET approval_required = false WHERE id = $1`, runID); err != nil {
		h.t.Fatalf("clear approval_required: %v", err)
	}
}

func TestStartRequiresApprovalWhenTheStoredFlagIsFalseButAForeignAccountNeedsIt(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{approvalFor: []string{"prod"}})
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	h.clearApprovalFlag(run.ID)
	if err := h.eng.Start(context.Background(), both, run.ID); err != nil {
		t.Fatal(err)
	}
	h.expectState(run.ID, "waiting_approval")
}

func TestRejectNeedsOnlyApproveOnTheRunsOwnTarget(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{approvalFor: []string{"prod"}})
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	if err := h.eng.Start(context.Background(), both, run.ID); err != nil {
		t.Fatal(err)
	}
	run = h.expectState(run.ID, "waiting_approval")

	ctx := context.Background()
	devApprover, _ := h.scopedPerson("dev-approver", grant("approve", "dev", ""))
	if err := h.eng.Approve(ctx, devApprover, run.ID, run.ManifestID, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("Approve with approve only on the run's own target = %v, want ErrForbidden", err)
	}
	if err := h.eng.Reject(ctx, devApprover, run.ID, "not now"); err != nil {
		t.Fatalf("Reject with approve only on the run's own target: %v", err)
	}
	h.expectState(run.ID, "rejected")
}

func TestRejectStillNeedsApproveOnTheRunsOwnTarget(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{approvalFor: []string{"prod"}})
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	if err := h.eng.Start(context.Background(), both, run.ID); err != nil {
		t.Fatal(err)
	}
	h.expectState(run.ID, "waiting_approval")
	prodOnly, _ := h.scopedPerson("prod-only", grant("approve", "prod", ""))
	if err := h.eng.Reject(context.Background(), prodOnly, run.ID, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("Reject with approve only in the foreign account = %v, want ErrForbidden", err)
	}
}

func TestAutoStartRequiresApprovalWhenTheStoredFlagIsFalseButAForeignAccountNeedsIt(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{approvalFor: []string{"prod"}})
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run, err := h.eng.Create(context.Background(), both, h.sourceID, testEnvironment, selectionOf("g", "s1"), "web", true)
	if err != nil {
		t.Fatal(err)
	}
	h.clearApprovalFlag(run.ID)
	h.advance(run.ID)
	h.resolved(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "waiting_approval")
	if locks := h.locks(run.ID); len(locks) != 0 {
		t.Errorf("a run waiting for approval holds locks %v", locks)
	}
}
