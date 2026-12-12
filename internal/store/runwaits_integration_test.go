//go:build integration

package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func setRunState(t *testing.T, runID int64, pool DBTX, state, reason string, at time.Time) {
	t.Helper()
	if err := UpdateRunState(context.Background(), pool, runID, state, reason, at); err != nil {
		t.Fatalf("UpdateRunState(%s, %q): %v", state, reason, err)
	}
}

func waitsOf(t *testing.T, pool DBTX, runID int64) []RunWait {
	t.Helper()
	waits, err := RunWaitsOfRun(context.Background(), pool, runID)
	if err != nil {
		t.Fatalf("RunWaitsOfRun: %v", err)
	}
	return waits
}

func expectWait(t *testing.T, w RunWait, kind, reason string, start time.Time, end *time.Time) {
	t.Helper()
	if w.Kind != kind || w.Reason != reason || !w.StartedAt.Equal(micro(start)) {
		t.Fatalf("wait = %+v, want kind %s reason %q started %v", w, kind, reason, micro(start))
	}
	switch {
	case end == nil && w.EndedAt != nil:
		t.Fatalf("wait %s ended at %v, want open", kind, *w.EndedAt)
	case end != nil && (w.EndedAt == nil || !w.EndedAt.Equal(micro(*end))):
		t.Fatalf("wait %s ended at %v, want %v", kind, w.EndedAt, micro(*end))
	}
}

func TestUpdateRunStateRecordsWaitsInOrder(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	run := newRunFixture(t, pool).insert(t, pool, "planned")
	t0 := nanosecondNow().Add(time.Hour)
	at := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }

	setRunState(t, run.ID, pool, "waiting_approval", "", at(1))
	setRunState(t, run.ID, pool, "queued", "frozen: x", at(2))
	setRunState(t, run.ID, pool, "queued", "waiting for run #5", at(3))
	setRunState(t, run.ID, pool, "running", "", at(4))
	setRunState(t, run.ID, pool, "running", "waiting for capacity in prod", at(5))
	setRunState(t, run.ID, pool, "running", "", at(6))

	waits := waitsOf(t, pool, run.ID)
	if len(waits) != 4 {
		t.Fatalf("got %d waits, want 4: %+v", len(waits), waits)
	}
	expectWait(t, waits[0], WaitApproval, ApprovalWaitReason, at(1), ptr(at(2)))
	expectWait(t, waits[1], WaitFreeze, "frozen: x", at(2), ptr(at(3)))
	expectWait(t, waits[2], WaitLock, "waiting for run #5", at(3), ptr(at(4)))
	expectWait(t, waits[3], WaitCapacity, "waiting for capacity in prod", at(5), ptr(at(6)))
}

func TestUpdateRunStateSameWaitKeepsOneOpenRow(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	run := newRunFixture(t, pool).insert(t, pool, "resolving")
	t1 := nanosecondNow().Add(time.Hour)
	setRunState(t, run.ID, pool, "queued", "frozen: x", t1)
	setRunState(t, run.ID, pool, "queued", "frozen: x", t1.Add(time.Minute))

	waits := waitsOf(t, pool, run.ID)
	if len(waits) != 1 {
		t.Fatalf("got %d waits, want 1: %+v", len(waits), waits)
	}
	expectWait(t, waits[0], WaitFreeze, "frozen: x", t1, nil)
}

func TestUpdateRunStateChangedLockHolderStartsANewWait(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	run := newRunFixture(t, pool).insert(t, pool, "resolving")
	t1 := nanosecondNow().Add(time.Hour)
	t2 := t1.Add(time.Minute)
	setRunState(t, run.ID, pool, "queued", "waiting for run #5", t1)
	setRunState(t, run.ID, pool, "queued", "waiting for run #7", t2)

	waits := waitsOf(t, pool, run.ID)
	if len(waits) != 2 {
		t.Fatalf("got %d waits, want 2: %+v", len(waits), waits)
	}
	expectWait(t, waits[0], WaitLock, "waiting for run #5", t1, ptr(t2))
	expectWait(t, waits[1], WaitLock, "waiting for run #7", t2, nil)
}

func TestUpdateRunStateFinalStateClosesTheOpenWait(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	run := newRunFixture(t, pool).insert(t, pool, "running")
	t1 := nanosecondNow().Add(time.Hour)
	t2 := t1.Add(time.Minute)
	setRunState(t, run.ID, pool, "running", "waiting for capacity in prod", t1)
	setRunState(t, run.ID, pool, "failed", "waiting for capacity in prod", t2)

	waits := waitsOf(t, pool, run.ID)
	if len(waits) != 1 {
		t.Fatalf("got %d waits, want 1: %+v", len(waits), waits)
	}
	expectWait(t, waits[0], WaitCapacity, "waiting for capacity in prod", t1, ptr(t2))
}

func TestUpdateRunStateOnFinalRunRecordsNothing(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	run := newRunFixture(t, pool).insert(t, pool, "failed")
	err := UpdateRunState(context.Background(), pool, run.ID, "queued", "frozen: x", nanosecondNow())
	if !errors.Is(err, ErrRunFinal) {
		t.Fatalf("err = %v, want ErrRunFinal", err)
	}
	if waits := waitsOf(t, pool, run.ID); len(waits) != 0 {
		t.Fatalf("got waits %+v, want none", waits)
	}
}

func TestRunWaitsOfRunIsEmptyListForRunWithoutWaits(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	run := newRunFixture(t, pool).insert(t, pool, "running")
	waits := waitsOf(t, pool, run.ID)
	if waits == nil || len(waits) != 0 {
		t.Fatalf("waits = %#v, want non-nil empty slice", waits)
	}
}
