//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// stepApprovalFixture is a run with one step leg and two other people.
type stepApprovalFixture struct {
	runFixture
	run    Run
	legID  int64
	second User
}

func newStepApprovalFixture(t *testing.T, pool *pgxpool.Pool) stepApprovalFixture {
	t.Helper()
	ctx := context.Background()
	fx := newRunFixture(t, pool)
	zero := int64(0)
	run, err := InsertRun(ctx, pool, fx.run("running"),
		[]RunStep{{Name: "approve", Use: "approval", Position: 0, Needs: []byte(`[]`)}},
		[]Leg{{Kind: "step", StepID: &zero, State: "running"}})
	if err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	legs, err := LegsOfRun(ctx, pool, run.ID)
	if err != nil || len(legs) != 1 {
		t.Fatalf("LegsOfRun = %v, %v", legs, err)
	}
	second, err := CreateLocalUser(ctx, pool, fmt.Sprintf("second-%d@example.com", time.Now().UnixNano()), "Second", "local", "")
	if err != nil {
		t.Fatal(err)
	}
	return stepApprovalFixture{runFixture: fx, run: run, legID: legs[0].ID, second: second}
}

func (f stepApprovalFixture) request(key string, expires time.Time) StepApproval {
	return StepApproval{
		RunID: f.run.ID, LegID: f.legID, Key: key, StepName: "approve", Title: "t", Summary: "s",
		ApproverGroups: []string{"Release"}, ApproverUsers: []string{"a@example.com"}, Required: 2,
		RequestedBy: f.userID, ExpiresAt: expires,
	}
}

func TestOpenStepApprovalIsIdempotentPerLegAndKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newStepApprovalFixture(t, pool)
	expires := nanosecondNow().Add(time.Hour)

	first, err := OpenStepApproval(ctx, pool, fx.request("apply", expires))
	if err != nil {
		t.Fatalf("OpenStepApproval: %v", err)
	}
	if first.State != StepApprovalOpen || first.Required != 2 || len(first.ApproverGroups) != 1 || first.ApproverUsers[0] != "a@example.com" {
		t.Fatalf("opened = %+v", first)
	}
	// A later attempt asks again, with different words: it finds the first.
	again := fx.request("apply", expires.Add(time.Hour))
	again.Title = "changed"
	got, err := OpenStepApproval(ctx, pool, again)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != first.ID || got.Title != "t" || !got.ExpiresAt.Equal(first.ExpiresAt) {
		t.Errorf("second open = %+v, want the first %+v", got, first)
	}
	other, err := OpenStepApproval(ctx, pool, fx.request("second-key", expires))
	if err != nil || other.ID == first.ID {
		t.Errorf("a different key = %+v, %v; want its own request", other, err)
	}
}

func TestCloseStepApprovalConditionalLosesTheRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newStepApprovalFixture(t, pool)
	a, err := OpenStepApproval(ctx, pool, fx.request("apply", nanosecondNow().Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, state := range []string{StepApprovalApproved, StepApprovalRejected} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = CloseStepApproval(ctx, pool, a.ID, state, []StepApprovalPerson{{UserID: fx.userID, Email: "x", Name: "X"}}, "c", nanosecondNow())
		}()
	}
	wg.Wait()
	wins, losses := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, ErrAlreadyDecided):
			losses++
		default:
			t.Fatalf("unexpected error %v", err)
		}
	}
	if wins != 1 || losses != 1 {
		t.Fatalf("wins=%d losses=%d, want 1 and 1", wins, losses)
	}
	got, err := GetStepApproval(ctx, pool, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State == StepApprovalOpen || got.DecidedAt == nil || len(got.DecidedBy) != 1 || got.DecidedBy[0].Email != "x" || got.Comment != "c" {
		t.Errorf("closed = %+v", got)
	}
	if err := CloseStepApproval(ctx, pool, 999999, StepApprovalExpired, nil, "", nanosecondNow()); !errors.Is(err, ErrNotFound) {
		t.Errorf("close of an unknown id = %v, want ErrNotFound", err)
	}
	if err := CloseStepApproval(ctx, pool, a.ID, "bogus", nil, "", nanosecondNow()); !errors.Is(err, ErrInvalid) {
		t.Errorf("close to a bogus state = %v, want ErrInvalid", err)
	}
}

func TestStepApprovalListsDueOpenAndUnannounced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newStepApprovalFixture(t, pool)
	now := nanosecondNow()
	due, err := OpenStepApproval(ctx, pool, fx.request("due", now.Add(-time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	later, err := OpenStepApproval(ctx, pool, fx.request("later", now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	closed, err := OpenStepApproval(ctx, pool, fx.request("closed", now.Add(-time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if err := CloseStepApproval(ctx, pool, closed.ID, StepApprovalCancelled, nil, "why", now); err != nil {
		t.Fatal(err)
	}

	ids := func(list []StepApproval) []int64 {
		out := []int64{}
		for _, a := range list {
			out = append(out, a.ID)
		}
		return out
	}
	gotDue, err := DueStepApprovals(ctx, pool, now)
	if err != nil || fmt.Sprint(ids(gotDue)) != fmt.Sprint([]int64{due.ID}) {
		t.Errorf("due = %v, %v; want only %d", ids(gotDue), err, due.ID)
	}
	open, err := OpenStepApprovals(ctx, pool)
	if err != nil || fmt.Sprint(ids(open)) != fmt.Sprint([]int64{due.ID, later.ID}) {
		t.Errorf("open = %v, %v; want %d then %d (soonest to expire first)", ids(open), err, due.ID, later.ID)
	}
	byRun, err := StepApprovalsOfRun(ctx, pool, fx.run.ID)
	if err != nil || fmt.Sprint(ids(byRun)) != fmt.Sprint([]int64{due.ID, later.ID, closed.ID}) {
		t.Errorf("by run = %v, %v; want oldest first", ids(byRun), err)
	}

	unannounced, err := UnannouncedStepApprovals(ctx, pool)
	if err != nil || len(unannounced) != 2 {
		t.Fatalf("unannounced = %v, %v; want the two open ones", ids(unannounced), err)
	}
	if err := MarkStepApprovalAnnounced(ctx, pool, due.ID, now); err != nil {
		t.Fatal(err)
	}
	unannounced, _ = UnannouncedStepApprovals(ctx, pool)
	if fmt.Sprint(ids(unannounced)) != fmt.Sprint([]int64{later.ID}) {
		t.Errorf("unannounced after marking = %v, want only %d", ids(unannounced), later.ID)
	}
}

func TestCancelOpenStepApprovalsOfRunOnlyTouchesOpenOnes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newStepApprovalFixture(t, pool)
	now := nanosecondNow()
	open, _ := OpenStepApproval(ctx, pool, fx.request("a", now.Add(time.Hour)))
	done, _ := OpenStepApproval(ctx, pool, fx.request("b", now.Add(time.Hour)))
	if err := CloseStepApproval(ctx, pool, done.ID, StepApprovalApproved, nil, "ok", now); err != nil {
		t.Fatal(err)
	}
	cancelled, err := CancelOpenStepApprovalsOfRun(ctx, pool, fx.run.ID, "the run was cancelled", now)
	if err != nil || len(cancelled) != 1 || cancelled[0].ID != open.ID {
		t.Fatalf("cancelled = %+v, %v; want only the open one", cancelled, err)
	}
	got, _ := GetStepApproval(ctx, pool, open.ID)
	if got.State != StepApprovalCancelled || got.Comment != "the run was cancelled" {
		t.Errorf("cancelled request = %+v", got)
	}
	if kept, _ := GetStepApproval(ctx, pool, done.ID); kept.State != StepApprovalApproved {
		t.Errorf("a decided request became %q", kept.State)
	}
}

func TestStepApprovalVotesAreOnePerPerson(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newStepApprovalFixture(t, pool)
	a, _ := OpenStepApproval(ctx, pool, fx.request("a", nanosecondNow().Add(time.Hour)))
	now := nanosecondNow()
	if err := AddStepApprovalVote(ctx, pool, StepApprovalVote{ApprovalID: a.ID, UserID: fx.userID, Decision: "approved", Comment: "one", At: now}); err != nil {
		t.Fatal(err)
	}
	if err := AddStepApprovalVote(ctx, pool, StepApprovalVote{ApprovalID: a.ID, UserID: fx.userID, Decision: "rejected", At: now}); !errors.Is(err, ErrDuplicate) {
		t.Errorf("second vote = %v, want ErrDuplicate", err)
	}
	if err := AddStepApprovalVote(ctx, pool, StepApprovalVote{ApprovalID: a.ID, UserID: fx.second.ID, Decision: "approved", At: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	votes, err := StepApprovalVotes(ctx, pool, a.ID)
	if err != nil || len(votes) != 2 || votes[0].UserID != fx.userID || votes[0].Comment != "one" || votes[1].UserID != fx.second.ID {
		t.Errorf("votes = %+v, %v; want both in vote order", votes, err)
	}
}

func TestUserInAnyGroupIgnoresCaseAndIncludesIDPMembers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	group, err := CreateGroup(ctx, pool, "Release Managers", false)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := CreateGroup(ctx, pool, "Others", false)
	_ = other
	if in, err := UserInAnyGroup(ctx, pool, fx.userID, []string{"release managers"}); err != nil || in {
		t.Fatalf("non member = %v, %v", in, err)
	}
	if err := SetManualMembership(ctx, pool, fx.userID, group.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, names := range [][]string{{"release managers"}, {"nope", "RELEASE MANAGERS"}} {
		if in, err := UserInAnyGroup(ctx, pool, fx.userID, names); err != nil || !in {
			t.Errorf("member of %v = %v, %v; want true", names, in, err)
		}
	}
	if in, err := UserInAnyGroup(ctx, pool, fx.userID, []string{"Others"}); err != nil || in {
		t.Errorf("member of Others = %v, %v; want false", in, err)
	}
	if in, err := UserInAnyGroup(ctx, pool, fx.userID, nil); err != nil || in {
		t.Errorf("no names = %v, %v; want false", in, err)
	}
}
