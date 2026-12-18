//go:build integration

package approval_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/testroles"
)

type waiterFixture struct {
	owner, runner *pgxpool.Pool
	waiter        *approval.DBWaiter
	leg           approval.Leg
	userID        int64
}

func newWaiterFixture(t *testing.T) waiterFixture {
	t.Helper()
	ctx := context.Background()
	ownerURL, _, runnerURL := testroles.New(t)
	owner, err := db.Open(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	runner, err := db.Open(ctx, runnerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)

	user, err := store.CreateLocalUser(ctx, owner, "starter@example.com", "Starter", "local", "")
	if err != nil {
		t.Fatal(err)
	}
	folder, err := store.CreateFolder(ctx, owner, "services")
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.CreateJobSource(ctx, owner, store.JobSource{FolderID: folder.ID, Repo: "acme/jobs", Branch: "main", Path: "deploy.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.ActivateSnapshot(ctx, owner, "inv1", []byte(`{}`), nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	zero := int64(0)
	run, err := store.InsertRun(ctx, owner, store.Run{
		Kind: "deploy", JobSourceID: source.ID, JobID: "deploy-api", JobSnapshot: []byte(`{"id":"deploy-api"}`),
		InventoryCommit: "inv1", JobCommit: "job1", InventorySnapshotID: snapshot.ID, Environment: "prod-eu", Label: "prod",
		AWSAccount: "111122223333", FolderID: folder.ID, Selection: []byte(`{}`), State: "running", RequestedBy: user.ID, Via: "web",
	}, []store.RunStep{{Name: "apply", Use: "terragrunt-apply", Needs: []byte(`[]`)}},
		[]store.Leg{{Kind: "step", StepID: &zero, Service: "ws", State: "running", RunnerID: "r1"}})
	if err != nil {
		t.Fatal(err)
	}
	legs, err := store.LegsOfRun(ctx, owner, run.ID)
	if err != nil || len(legs) != 1 {
		t.Fatalf("legs = %v, %v", legs, err)
	}
	return waiterFixture{
		owner: owner, runner: runner, userID: user.ID,
		waiter: &approval.DBWaiter{DB: runner, Poll: 20 * time.Millisecond},
		leg:    approval.Leg{RunID: run.ID, LegID: legs[0].ID},
	}
}

func (f waiterFixture) request() approval.Request {
	return approval.Request{Key: "apply", From: spec.Approvers{Groups: []string{"Release"}, Users: []string{"a@example.com"}},
		Required: 2, Expires: time.Hour, Title: "Apply 3 changes", Summary: "line one\nline two"}
}

func TestDBWaiterReattachesAndReturnsDecision(t *testing.T) {
	ctx := context.Background()
	f := newWaiterFixture(t)

	first, err := f.waiter.Open(ctx, f.leg, f.request())
	if err != nil {
		t.Fatalf("Open with the runner role: %v", err)
	}
	row, err := store.GetStepApproval(ctx, f.owner, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Required != 2 || row.RequestedBy != f.userID || row.StepName != "apply" || row.Title != "Apply 3 changes" ||
		row.ApproverGroups[0] != "Release" || row.ApproverUsers[0] != "a@example.com" || row.AnnouncedAt != nil {
		t.Errorf("stored request = %+v", row)
	}
	if want := row.RequestedAt.Add(time.Hour); !row.ExpiresAt.Equal(want) {
		t.Errorf("expires %v, want requested+1h %v", row.ExpiresAt, want)
	}

	// The attempt dies; the next attempt of the leg finds the same request.
	again, err := f.waiter.Open(ctx, f.leg, f.request())
	if err != nil || again.ID != first.ID {
		t.Fatalf("second Open = %+v, %v; want request %d", again, err, first.ID)
	}

	// Decided by two people while no attempt was waiting: Wait returns it at once.
	by := []store.StepApprovalPerson{{UserID: 7, Email: "a@example.com", Name: "Ann"}, {UserID: 8, Email: "b@example.com"}}
	if err := store.CloseStepApproval(ctx, f.owner, first.ID, store.StepApprovalApproved, by, "ship it", time.Now()); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	got, err := f.waiter.Wait(waitCtx, again)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if got.Outcome != approval.Approved || got.DecidedBy() != "Ann, b@example.com" || got.Comment != "ship it" || got.At.IsZero() {
		t.Errorf("decision = %+v (%s)", got, got.DecidedBy())
	}
}

func TestDBWaiterWaitSeesADecisionMadeWhileWaitingAndContextEnds(t *testing.T) {
	ctx := context.Background()
	f := newWaiterFixture(t)
	p, err := f.waiter.Open(ctx, f.leg, f.request())
	if err != nil {
		t.Fatal(err)
	}

	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := f.waiter.Wait(short, p); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait with an ending context = %v, want its error", err)
	}
	if row, _ := store.GetStepApproval(ctx, f.owner, p.ID); row.State != store.StepApprovalOpen {
		t.Fatalf("the request is %q after the context ended, want it still open", row.State)
	}

	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = store.CloseStepApproval(ctx, f.owner, p.ID, store.StepApprovalRejected, []store.StepApprovalPerson{{UserID: 7, Email: "a@example.com"}}, "no", time.Now())
	}()
	got, err := f.waiter.Wait(ctx, p)
	if err != nil || got.Outcome != approval.Rejected || got.Comment != "no" {
		t.Errorf("Wait = %+v, %v; want rejected with the comment", got, err)
	}
}

func TestDBWaiterCancelledLegWithdraws(t *testing.T) {
	ctx := context.Background()
	f := newWaiterFixture(t)
	p, err := f.waiter.Open(ctx, f.leg, f.request())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FlagLegCancel(ctx, f.owner, f.leg.LegID); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	got, err := f.waiter.Wait(waitCtx, p)
	if err != nil || got.Outcome != approval.Cancelled {
		t.Fatalf("Wait = %+v, %v; want cancelled", got, err)
	}
	row, _ := store.GetStepApproval(ctx, f.owner, p.ID)
	if row.State != store.StepApprovalCancelled || row.Comment == "" {
		t.Errorf("stored request = %+v, want cancelled with a reason", row)
	}
}

func TestDBWaiterWithdrawOnlyEndsAnOpenRequest(t *testing.T) {
	ctx := context.Background()
	f := newWaiterFixture(t)
	p, _ := f.waiter.Open(ctx, f.leg, f.request())
	if err := f.waiter.Withdraw(ctx, p, "applied outside Yumdrake"); err != nil {
		t.Fatal(err)
	}
	row, _ := store.GetStepApproval(ctx, f.owner, p.ID)
	if row.State != store.StepApprovalCancelled || row.Comment != "applied outside Yumdrake" {
		t.Fatalf("withdrawn request = %+v", row)
	}
	// Withdrawing a request that has ended already does nothing.
	if err := f.waiter.Withdraw(ctx, p, "again"); err != nil {
		t.Errorf("second Withdraw = %v, want nil", err)
	}
	if row, _ = store.GetStepApproval(ctx, f.owner, p.ID); row.Comment != "applied outside Yumdrake" {
		t.Errorf("comment became %q", row.Comment)
	}
}
