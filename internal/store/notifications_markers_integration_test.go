//go:build integration

package store

import (
	"context"
	"testing"
	"time"
)

func markerNotif(runID int64, kind string, at time.Time) Notification {
	return Notification{RunID: runID, Kind: "marker:" + kind, Channel: "metric", Payload: []byte(`{"target":"metric"}`), NextAttemptAt: at, CreatedAt: at}
}

func TestSlackAndWebhookClaimsSkipMarkers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "running")
	old := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Microsecond)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := EnqueueNotification(ctx, pool, markerNotif(run.ID, "metric:api", old)); err != nil {
		t.Fatal(err)
	}
	if got, err := ClaimDueNotifications(ctx, pool, now, 10); err != nil || len(got) != 0 {
		t.Fatalf("slack claim = %+v, %v; want none", got, err)
	}
	if got, err := ClaimDueWebhooks(ctx, pool, now, 10); err != nil || len(got) != 0 {
		t.Fatalf("webhook claim = %+v, %v; want none", got, err)
	}
	if n, err := ExpireStaleNotifications(ctx, pool, now.Add(-24*time.Hour), now, "x"); err != nil || n != 0 {
		t.Fatalf("slack expiry = %d, %v; want 0", n, err)
	}
	if n, err := ExpireStaleWebhooks(ctx, pool, now.Add(-24*time.Hour), now, "x"); err != nil || n != 0 {
		t.Fatalf("webhook expiry = %d, %v; want 0", n, err)
	}
	if got, err := ClaimDueMarkers(ctx, pool, now, 10); err != nil || len(got) != 1 {
		t.Fatalf("marker claim = %+v, %v; want the marker", got, err)
	}
}

func TestClaimDueMarkersIgnoresOrderWithinARun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "running")
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, n := range []Notification{
		notif(run.ID, "started", now), // a pending Slack row of the run
		markerNotif(run.ID, "metric:api", now), markerNotif(run.ID, "coralogix:api", now),
	} {
		if err := EnqueueNotification(ctx, pool, n); err != nil {
			t.Fatal(err)
		}
	}
	first, err := ClaimDueMarkers(ctx, pool, now, 1)
	if err != nil || len(first) != 1 || first[0].Kind != "marker:metric:api" {
		t.Fatalf("first claim = %+v, %v", first, err)
	}
	second, err := ClaimDueMarkers(ctx, pool, now, 10)
	if err != nil || len(second) != 1 || second[0].Kind != "marker:coralogix:api" {
		t.Fatalf("second claim = %+v, %v; want the later marker although the first is pending", second, err)
	}
}

func TestExpireStaleMarkers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "running")
	old := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Microsecond)
	now := time.Now().UTC().Truncate(time.Microsecond)
	slackOld := notif(run.ID, "started", old)
	slackOld.CreatedAt = old
	for _, n := range []Notification{markerNotif(run.ID, "metric:api", old), markerNotif(run.ID, "coralogix:api", now), slackOld} {
		if err := EnqueueNotification(ctx, pool, n); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := ExpireStaleMarkers(ctx, pool, now.Add(-24*time.Hour), now, "not delivered in time"); err != nil || n != 1 {
		t.Fatalf("marker expiry = %d, %v; want only the old marker", n, err)
	}
	var state, reason string
	if err := pool.QueryRow(ctx, `SELECT state, last_error FROM notifications WHERE kind = 'marker:metric:api'`).Scan(&state, &reason); err != nil || state != "failed" || reason != "not delivered in time" {
		t.Fatalf("old marker = %q %q, %v", state, reason, err)
	}
	if n, err := ExpireStaleNotifications(ctx, pool, now.Add(-24*time.Hour), now, "slack down"); err != nil || n != 1 {
		t.Fatalf("the Slack row must still be expirable: %d, %v", n, err)
	}
}

func TestPendingMarkerDoesNotHoldBackSlackOrWebhook(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "running")
	now := time.Now().UTC().Truncate(time.Microsecond)
	// The marker is the earliest row of the run and stays pending.
	for _, n := range []Notification{
		markerNotif(run.ID, "metric:api", now.Add(-time.Minute)),
		notif(run.ID, "started", now),
		notif(run.ID, "webhook:started", now),
	} {
		if err := EnqueueNotification(ctx, pool, n); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := ClaimDueNotifications(ctx, pool, now, 10); err != nil || len(got) != 1 || got[0].Kind != "started" {
		t.Fatalf("slack claim = %+v, %v; want the Slack row", got, err)
	}
	if got, err := ClaimDueWebhooks(ctx, pool, now, 10); err != nil || len(got) != 1 || got[0].Kind != "webhook:started" {
		t.Fatalf("webhook claim = %+v, %v; want the webhook row", got, err)
	}
}
