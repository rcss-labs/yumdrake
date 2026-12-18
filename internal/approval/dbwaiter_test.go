package approval

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestDBWaiterRefusesBadRequestsBeforeTouchingTheDatabase(t *testing.T) {
	t.Parallel()
	w := &DBWaiter{} // no database: every case must be refused before one is needed
	named := spec.Approvers{Groups: []string{"release"}}
	cases := map[string]Request{
		"empty key":         {From: named},
		"nobody named":      {Key: "k"},
		"too many required": {Key: "k", From: named, Required: spec.MaxApprovalRequired + 1},
		"negative required": {Key: "k", From: named, Required: -1},
		"expires too long":  {Key: "k", From: named, Expires: spec.MaxApprovalExpires + time.Second},
		"negative expires":  {Key: "k", From: named, Expires: -time.Second},
	}
	for name, req := range cases {
		if _, err := w.Open(context.Background(), Leg{RunID: 1, LegID: 1}, req); err == nil || !strings.Contains(err.Error(), "approval request") {
			t.Errorf("%s: Open = %v, want a refusal", name, err)
		}
	}
}

func TestDBWaiterWaitSurvivesTransientErrors(t *testing.T) {
	t.Parallel()
	calls := 0
	w := &DBWaiter{Poll: time.Millisecond, lookup: func(context.Context, int64) (store.StepApproval, bool, error) {
		calls++
		if calls <= MaxConsecutiveFailures-1 {
			return store.StepApproval{}, false, errors.New("connection reset")
		}
		return store.StepApproval{State: store.StepApprovalApproved, Comment: "ok"}, false, nil
	}}
	d, err := w.Wait(context.Background(), Pending{ID: 1})
	if err != nil || d.Outcome != Approved || d.Comment != "ok" {
		t.Fatalf("Wait = %+v, %v; want approved after the blips", d, err)
	}
}

func TestDBWaiterWaitCountsConsecutiveFailuresOnly(t *testing.T) {
	t.Parallel()
	calls := 0
	w := &DBWaiter{Poll: time.Millisecond, lookup: func(context.Context, int64) (store.StepApproval, bool, error) {
		calls++
		if calls%2 == 0 { // never more than one failure in a row, far more than the limit in all
			return store.StepApproval{}, false, errors.New("blip")
		}
		if calls > 4*MaxConsecutiveFailures {
			return store.StepApproval{State: store.StepApprovalRejected}, false, nil
		}
		return store.StepApproval{State: store.StepApprovalOpen}, false, nil
	}}
	d, err := w.Wait(context.Background(), Pending{ID: 1})
	if err != nil || d.Outcome != Rejected {
		t.Fatalf("Wait = %+v, %v; want rejected", d, err)
	}
}

func TestDBWaiterWaitGivesUpAfterConsecutiveFailures(t *testing.T) {
	t.Parallel()
	calls := 0
	last := errors.New("the database is gone")
	w := &DBWaiter{Poll: time.Millisecond, lookup: func(context.Context, int64) (store.StepApproval, bool, error) {
		calls++
		return store.StepApproval{}, false, last
	}}
	_, err := w.Wait(context.Background(), Pending{ID: 1})
	if !errors.Is(err, last) || calls != MaxConsecutiveFailures {
		t.Fatalf("Wait err = %v after %d looks; want the last error after %d", err, calls, MaxConsecutiveFailures)
	}
}

func TestDBWaiterWaitEndsWithContextDuringErrors(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	w := &DBWaiter{Poll: time.Millisecond, lookup: func(context.Context, int64) (store.StepApproval, bool, error) {
		cancel()
		return store.StepApproval{}, false, errors.New("blip")
	}}
	if _, err := w.Wait(ctx, Pending{ID: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait err = %v, want context.Canceled", err)
	}
}
