//go:build integration

package store

import (
	"context"
	"testing"
	"time"
)

func TestClaimDueAuditReturnsOnlyItsKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "running")
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := EnqueueAuditDelivery(ctx, pool, "s3", []byte(`{"seq":1}`), now); err != nil {
		t.Fatal(err)
	}
	if err := EnqueueAuditDelivery(ctx, pool, "webhook", []byte(`{"seq":1}`), now); err != nil {
		t.Fatal(err)
	}
	if err := EnqueueNotification(ctx, pool, webhookNotif(run.ID, "started", now)); err != nil {
		t.Fatal(err)
	}
	if err := EnqueueNotification(ctx, pool, notif(run.ID, "started", now)); err != nil {
		t.Fatal(err)
	}

	claimed, err := ClaimDueAudit(ctx, pool, KindAuditPrefix+"s3", now, 10)
	if err != nil || len(claimed) != 1 || claimed[0].Kind != "audit:s3" {
		t.Fatalf("ClaimDueAudit(audit:s3) = %+v, %v; want only the audit:s3 row", claimed, err)
	}
}

func TestClaimDueAuditSkipsNotDueAndClaimed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := EnqueueAuditDelivery(ctx, pool, "s3", []byte(`{"seq":1}`), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err := ClaimDueAudit(ctx, pool, "audit:s3", now, 10); err != nil || len(got) != 0 {
		t.Fatalf("not yet due: claim = %+v, %v; want none", got, err)
	}

	due := now.Add(2 * time.Hour)
	first, err := ClaimDueAudit(ctx, pool, "audit:s3", due, 10)
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim = %+v, %v; want the row", first, err)
	}
	if again, err := ClaimDueAudit(ctx, pool, "audit:s3", due, 10); err != nil || len(again) != 0 {
		t.Fatalf("second claim during the lease = %+v, %v; want none", again, err)
	}
	if later, err := ClaimDueAudit(ctx, pool, "audit:s3", due.Add(3*time.Minute), 10); err != nil || len(later) != 1 {
		t.Fatalf("claim after the lease = %+v, %v; want the row again", later, err)
	}
}

func TestClaimDueAuditOrderAndLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	for i := 0; i < 3; i++ {
		if err := EnqueueAuditDelivery(ctx, pool, "s3", []byte(`{"seq":1}`), now); err != nil {
			t.Fatal(err)
		}
	}
	if none, err := ClaimDueAudit(ctx, pool, "audit:s3", now, 0); err != nil || len(none) != 0 {
		t.Fatalf("limit 0: claim = %+v, %v; want none", none, err)
	}
	got, err := ClaimDueAudit(ctx, pool, "audit:s3", now, 2)
	if err != nil || len(got) != 2 {
		t.Fatalf("limit 2: claim = %+v, %v; want 2 rows", got, err)
	}
	if got[0].ID >= got[1].ID {
		t.Fatalf("rows not in id order: %d, %d", got[0].ID, got[1].ID)
	}
	rest, err := ClaimDueAudit(ctx, pool, "audit:s3", now, 10)
	if err != nil || len(rest) != 1 || rest[0].ID <= got[1].ID {
		t.Fatalf("rest = %+v, %v; want the third row", rest, err)
	}
}

// Audit rows have no run, so no Slack or webhook claim may pick them up.
func TestSlackAndWebhookClaimsSkipAuditRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := EnqueueAuditDelivery(ctx, pool, "s3", []byte(`{"seq":1}`), now); err != nil {
		t.Fatal(err)
	}
	if err := EnqueueAuditDelivery(ctx, pool, "webhook", []byte(`{"seq":1}`), now); err != nil {
		t.Fatal(err)
	}
	if slack, err := ClaimDueNotifications(ctx, pool, now, 10); err != nil || len(slack) != 0 {
		t.Fatalf("Slack claim = %+v, %v; want no audit rows", slack, err)
	}
	if hooks, err := ClaimDueWebhooks(ctx, pool, now, 10); err != nil || len(hooks) != 0 {
		t.Fatalf("webhook claim = %+v, %v; want no audit rows", hooks, err)
	}
}

func TestExpireStaleNeverExpiresAuditRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := now.Add(-48 * time.Hour)
	if err := EnqueueAuditDelivery(ctx, pool, "s3", []byte(`{"seq":1}`), old); err != nil {
		t.Fatal(err)
	}
	cutoff := now.Add(-24 * time.Hour)
	if n, err := ExpireStaleNotifications(ctx, pool, cutoff, now, "slack down"); err != nil || n != 0 {
		t.Fatalf("Slack expiry = %d, %v; want 0 for an audit row", n, err)
	}
	if n, err := ExpireStaleWebhooks(ctx, pool, cutoff, now, "not delivered in time"); err != nil || n != 0 {
		t.Fatalf("webhook expiry = %d, %v; want 0 for an audit row", n, err)
	}
	if got, err := ClaimDueAudit(ctx, pool, "audit:s3", now, 10); err != nil || len(got) != 1 {
		t.Fatalf("after expiry the audit row must still be pending: claim = %+v, %v", got, err)
	}
}

func TestNotificationStatsIgnoresAuditRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	before, failedBefore, oldestBefore, err := NotificationStats(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Microsecond)
	if err := EnqueueAuditDelivery(ctx, pool, "s3", []byte(`{"seq":1}`), old); err != nil {
		t.Fatal(err)
	}
	pending, failed, oldest, err := NotificationStats(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if pending != before || failed != failedBefore || (oldest == nil) != (oldestBefore == nil) {
		t.Fatalf("stats with an audit row = %d pending, %d failed, oldest %v; want %d, %d, oldest %v",
			pending, failed, oldest, before, failedBefore, oldestBefore)
	}
}

func TestMarkFunctionsWorkOnAuditRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := EnqueueAuditDelivery(ctx, pool, "s3", []byte(`{"seq":1}`), now); err != nil {
		t.Fatal(err)
	}
	claimed, err := ClaimDueAudit(ctx, pool, "audit:s3", now, 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	id := claimed[0].ID

	if err := MarkNotificationRetry(ctx, pool, id, "S3 unreachable", now.Add(time.Minute), false); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if early, err := ClaimDueAudit(ctx, pool, "audit:s3", now, 10); err != nil || len(early) != 0 {
		t.Fatalf("claim before the retry time = %+v, %v; want none", early, err)
	}
	retried, err := ClaimDueAudit(ctx, pool, "audit:s3", now.Add(time.Minute), 10)
	if err != nil || len(retried) != 1 || retried[0].Attempts != 1 || retried[0].LastError != "S3 unreachable" {
		t.Fatalf("claim after the retry = %+v, %v; want the row with Attempts 1", retried, err)
	}

	if err := DeferNotification(ctx, pool, id, now.Add(10*time.Minute)); err != nil {
		t.Fatalf("defer: %v", err)
	}
	if early, err := ClaimDueAudit(ctx, pool, "audit:s3", now.Add(time.Minute), 10); err != nil || len(early) != 0 {
		t.Fatalf("claim after the defer, before its time = %+v, %v; want none", early, err)
	}
	if err := MarkNotificationSent(ctx, pool, id, now.Add(10*time.Minute)); err != nil {
		t.Fatalf("sent: %v", err)
	}
	if after, err := ClaimDueAudit(ctx, pool, "audit:s3", now.Add(time.Hour), 10); err != nil || len(after) != 0 {
		t.Fatalf("claim after sent = %+v, %v; want none", after, err)
	}
}
