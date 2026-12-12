//go:build integration

package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestPruneNotificationsDeletesOnlySettledMessagesOfFinishedRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	cutoff := now.Add(-30 * 24 * time.Hour)
	old := cutoff.Add(-time.Hour)
	recent := now.Add(-time.Hour)
	failures := func() float64 { return totalValue(t, pool, TotalNotificationFailures, "", "", "", 0) }

	fx := newRunFixture(t, pool)
	// insertRun makes a run in state; a zero finishedAt leaves finished_at NULL.
	// Each run locks its own resource so that active runs do not collide.
	insertRun := func(t *testing.T, state string, finishedAt time.Time) int64 {
		t.Helper()
		r := fx.run(state)
		r.LockResources = []string{fmt.Sprintf("arn:svc/prune-%d", time.Now().UnixNano())}
		run, err := InsertRun(ctx, pool, r, nil, nil)
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		if !finishedAt.IsZero() {
			if _, err := pool.Exec(ctx, `UPDATE runs SET finished_at = $2 WHERE id = $1`, run.ID, finishedAt); err != nil {
				t.Fatalf("set finished_at: %v", err)
			}
		}
		return run.ID
	}
	// enqueue adds the run's one message as pending, created and due at at.
	enqueue := func(t *testing.T, runID int64, at time.Time) {
		t.Helper()
		if err := EnqueueNotification(ctx, pool, Notification{RunID: runID, Kind: "finished", Channel: "#deploys", Payload: []byte(`{"text":"hi"}`), NextAttemptAt: at, CreatedAt: at}); err != nil {
			t.Fatalf("EnqueueNotification: %v", err)
		}
	}
	// settle moves the run's message to sent or pending, stamping sent_at with at.
	settle := func(t *testing.T, runID int64, state string, at time.Time) {
		t.Helper()
		enqueue(t, runID, at)
		if _, err := pool.Exec(ctx,
			`UPDATE notifications SET state = $2, sent_at = CASE WHEN $2::text = 'sent' THEN $3::timestamptz END
			 WHERE run_id = $1 AND kind = 'finished'`, runID, state, at); err != nil {
			t.Fatalf("settle notification: %v", err)
		}
	}
	exists := func(t *testing.T, runID int64) bool {
		t.Helper()
		var found bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM notifications WHERE run_id = $1 AND kind = 'finished')`, runID).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}

	oldSentFinished := insertRun(t, "succeeded", old)
	settle(t, oldSentFinished, "sent", old)

	// A given-up message goes through MarkNotificationRetry so the failure counter moves.
	oldFailedFinished := insertRun(t, "failed", old)
	enqueue(t, oldFailedFinished, old)
	var failedID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM notifications WHERE run_id = $1 AND kind = 'finished'`, oldFailedFinished).Scan(&failedID); err != nil {
		t.Fatal(err)
	}
	if err := MarkNotificationRetry(ctx, pool, failedID, "HTTP 500", old, true); err != nil {
		t.Fatal(err)
	}

	oldPendingFinished := insertRun(t, "succeeded", old)
	settle(t, oldPendingFinished, "pending", old)
	recentSentFinished := insertRun(t, "succeeded", recent)
	settle(t, recentSentFinished, "sent", recent)
	// created long before the cutoff but sent after it: the sent time decides the age
	oldCreatedRecentlySentFinished := insertRun(t, "succeeded", old)
	enqueue(t, oldCreatedRecentlySentFinished, old)
	if _, err := pool.Exec(ctx,
		`UPDATE notifications SET state = 'sent', sent_at = $2 WHERE run_id = $1 AND kind = 'finished'`,
		oldCreatedRecentlySentFinished, recent); err != nil {
		t.Fatalf("settle notification: %v", err)
	}
	oldSentRunning := insertRun(t, "running", time.Time{})
	settle(t, oldSentRunning, "sent", old)
	oldSentReconciling := insertRun(t, "needs_reconciliation", old)
	settle(t, oldSentReconciling, "sent", old)

	before := failures()
	n, err := PruneNotifications(ctx, pool, cutoff)
	if err != nil || n != 2 {
		t.Fatalf("PruneNotifications = %d, %v; want 2 (the old sent and the old failed message of the finished runs)", n, err)
	}
	if failures() != before {
		t.Fatalf("notification_failures moved from %v to %v; pruning must not change it", before, failures())
	}
	for name, c := range map[string]struct {
		runID int64
		kept  bool
	}{
		"old sent message of a finished run":                  {oldSentFinished, false},
		"old failed message of a finished run":                {oldFailedFinished, false},
		"old pending message of a finished run":               {oldPendingFinished, true},
		"recent sent message of a finished run":               {recentSentFinished, true},
		"message created before the cutoff but sent after it": {oldCreatedRecentlySentFinished, true},
		"old sent message of an unfinished run":               {oldSentRunning, true},
		"old sent message of a needs_reconciliation run":      {oldSentReconciling, true},
	} {
		if got := exists(t, c.runID); got != c.kept {
			t.Errorf("%s: kept = %v, want %v", name, got, c.kept)
		}
	}
}
