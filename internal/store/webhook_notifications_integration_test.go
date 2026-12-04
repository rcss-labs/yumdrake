//go:build integration

package store

import (
	"context"
	"testing"
	"time"
)

func webhookNotif(runID int64, kind string, at time.Time) Notification {
	return Notification{RunID: runID, Kind: "webhook:" + kind, Channel: "https://hooks.example.com/y", Payload: []byte(`{"body":{}}`), NextAttemptAt: at, CreatedAt: at}
}

// A webhook call and a Slack message of one run do not wait for each other: a
// webhook that keeps failing must not hold back Slack, nor the other way round.
func TestWebhookRowsAndSlackRowsAreClaimedApart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "running")
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, n := range []Notification{
		webhookNotif(run.ID, "started", now), notif(run.ID, "started", now),
		webhookNotif(run.ID, "finished", now), notif(run.ID, "finished", now),
	} {
		if err := EnqueueNotification(ctx, pool, n); err != nil {
			t.Fatal(err)
		}
	}
	slack, err := ClaimDueNotifications(ctx, pool, now, 10)
	if err != nil || len(slack) != 1 || slack[0].Kind != "started" {
		t.Fatalf("slack claim = %+v, %v; want only the Slack row 'started' (the webhook rows are not its)", slack, err)
	}
	hooks, err := ClaimDueWebhooks(ctx, pool, now, 10)
	if err != nil || len(hooks) != 1 || hooks[0].Kind != "webhook:started" {
		t.Fatalf("webhook claim = %+v, %v; want only the first webhook row, although the Slack row of its run is in flight", hooks, err)
	}
	// Each side keeps its own per-run order.
	if again, _ := ClaimDueWebhooks(ctx, pool, now, 10); len(again) != 0 {
		t.Fatalf("second webhook claim = %+v, want none while the first is pending", again)
	}
	if err := MarkNotificationSent(ctx, pool, slack[0].ID, now); err != nil {
		t.Fatal(err)
	}
	if next, err := ClaimDueNotifications(ctx, pool, now, 10); err != nil || len(next) != 1 || next[0].Kind != "finished" {
		t.Fatalf("next slack claim = %+v, %v", next, err)
	}
}

func TestExpireStaleWebhooksLeavesSlackRowsAndTheOtherWayRound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "running")
	old := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Microsecond)
	now := time.Now().UTC().Truncate(time.Microsecond)
	slackOld := notif(run.ID, "started", old)
	slackOld.CreatedAt = old
	for _, n := range []Notification{webhookNotif(run.ID, "started", old), slackOld} {
		if err := EnqueueNotification(ctx, pool, n); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := ExpireStaleNotifications(ctx, pool, now.Add(-24*time.Hour), now, "slack down"); err != nil || n != 1 {
		t.Fatalf("slack expiry = %d, %v; want only the Slack row", n, err)
	}
	if n, err := ExpireStaleWebhooks(ctx, pool, now.Add(-24*time.Hour), now, "not delivered in time"); err != nil || n != 1 {
		t.Fatalf("webhook expiry = %d, %v; want the webhook row", n, err)
	}
}

func TestWebhookFailureOfARunIsTheLastErrorOfAGivenUpCall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "running")
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, found, err := WebhookFailure(ctx, pool, run.ID); err != nil || found {
		t.Fatalf("no calls yet: found %v, %v", found, err)
	}
	if err := EnqueueNotification(ctx, pool, webhookNotif(run.ID, "started", now)); err != nil {
		t.Fatal(err)
	}
	claimed, err := ClaimDueWebhooks(ctx, pool, now, 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	if err := MarkNotificationRetry(ctx, pool, claimed[0].ID, "HTTP 500", now.Add(time.Minute), false); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := WebhookFailure(ctx, pool, run.ID); found {
		t.Fatal("a call that will be tried again is not a failure yet")
	}
	if err := MarkNotificationRetry(ctx, pool, claimed[0].ID, "HTTP 500", now, true); err != nil {
		t.Fatal(err)
	}
	if reason, found, err := WebhookFailure(ctx, pool, run.ID); err != nil || !found || reason != "HTTP 500" {
		t.Fatalf("WebhookFailure = %q, %v, %v", reason, found, err)
	}
	// A Slack row that failed is not a webhook failure.
	other := fx.insert(t, pool, "running")
	if err := EnqueueNotification(ctx, pool, notif(other.ID, "started", now)); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := WebhookFailure(ctx, pool, other.ID); found {
		t.Fatal("a Slack row is not a webhook call")
	}
}
