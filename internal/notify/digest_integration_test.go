//go:build integration

package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"
)

// digestRows counts the outbox rows of kind and returns the state and run
// flag of the first one.
func digestRows(t *testing.T, f *senderFixture, kind string) (count int, state string, runIsNull bool) {
	t.Helper()
	ctx := context.Background()
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE kind = $1`, kind).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count > 0 {
		if err := f.pool.QueryRow(ctx, `SELECT state, run_id IS NULL FROM notifications WHERE kind = $1 ORDER BY id LIMIT 1`, kind).Scan(&state, &runIsNull); err != nil {
			t.Fatal(err)
		}
	}
	return count, state, runIsNull
}

func TestEnqueueDigestWithoutChannelDoesNothing(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	if err := EnqueueDigest(context.Background(), f.pool, "", "*Weekly digest*", f.clock.now()); err != nil {
		t.Fatalf("EnqueueDigest: %v", err)
	}
	if count, _, _ := digestRows(t, f, KindWeeklyDigest); count != 0 {
		t.Fatalf("rows = %d, want none without a channel", count)
	}
}

func TestEnqueueDigestWebhookWithoutAddressDoesNothing(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	if err := EnqueueDigestWebhook(context.Background(), f.pool, "", "deploy_hook_key", DigestWebhook{Event: DigestEvent}, f.clock.now()); err != nil {
		t.Fatalf("EnqueueDigestWebhook: %v", err)
	}
	if count, _, _ := digestRows(t, f, KindWebhookPrefix+KindWeeklyDigest); count != 0 {
		t.Fatalf("rows = %d, want none without an address", count)
	}
}

func TestDigestIsPostedToItsChannel(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	const text = "*Weekly digest*\n- 2 runs in prod-eu"
	if err := EnqueueDigest(context.Background(), f.pool, "#team-a", text, f.clock.now()); err != nil {
		t.Fatalf("EnqueueDigest: %v", err)
	}
	if sent, retried, failed := f.deliver(t); sent != 1 || retried != 0 || failed != 0 {
		t.Fatalf("DeliverDue = %d sent, %d retried, %d failed; want 1, 0, 0", sent, retried, failed)
	}
	f.slack.mu.Lock()
	posts := append([]post(nil), f.slack.posts...)
	f.slack.mu.Unlock()
	if len(posts) != 1 || posts[0].Channel != "#team-a" || posts[0].Text != text {
		t.Fatalf("posts = %+v, want one post of the digest text to #team-a", posts)
	}
	if count, state, runIsNull := digestRows(t, f, KindWeeklyDigest); count != 1 || state != "sent" || !runIsNull {
		t.Fatalf("digest row: count %d, state %q, run_id NULL %v; want 1, sent, true", count, state, runIsNull)
	}
}

func TestTwoDigestsForTheSameChannelAreBothQueued(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	for _, text := range []string{"first digest", "second digest"} {
		if err := EnqueueDigest(context.Background(), f.pool, "#team-a", text, f.clock.now()); err != nil {
			t.Fatalf("EnqueueDigest: %v", err)
		}
	}
	if count, _, _ := digestRows(t, f, KindWeeklyDigest); count != 2 {
		t.Fatalf("rows = %d, want 2", count)
	}
}

func TestDigestWebhookIsSignedAndSent(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	var (
		mu  sync.Mutex
		sig string
		raw []byte
	)
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		sig, raw = r.Header.Get(SignatureHeader), body
	})
	f.withHooks(srv, func(context.Context, string) (string, error) { return hookSecret, nil })
	at := f.clock.now()
	body := DigestWebhook{
		Channel: "#team-a", From: "2026-12-05T00:00:00Z", To: "2026-12-12T00:00:00Z",
		SummaryBy: "template", Text: "*Weekly digest*", At: at.Format(time.RFC3339),
	}
	if err := EnqueueDigestWebhook(context.Background(), f.pool, srv.url("/hook"), "deploy_hook_key", body, at); err != nil {
		t.Fatalf("EnqueueDigestWebhook: %v", err)
	}

	if sent, _, _ := f.deliver(t); sent != 0 {
		t.Fatalf("the Slack queue sent %d messages for a webhook row", sent)
	}
	if count, state, _ := digestRows(t, f, KindWebhookPrefix+KindWeeklyDigest); count != 1 || state != "pending" {
		t.Fatalf("webhook row: count %d, state %q; want 1 pending after the Slack round", count, state)
	}
	if sent, retried, failed := f.deliverHooks(t); sent != 1 || retried != 0 || failed != 0 {
		t.Fatalf("DeliverDueWebhooks = %d, %d, %d; want 1, 0, 0", sent, retried, failed)
	}

	mu.Lock()
	defer mu.Unlock()
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("body %s: %v", raw, err)
	}
	for _, key := range []string{"version", "event", "channel", "from", "to", "summary_by", "text", "run_ids", "at"} {
		if _, ok := got[key]; !ok {
			t.Errorf("body has no %q: %s", key, raw)
		}
	}
	var event string
	_ = json.Unmarshal(got["event"], &event)
	if event != DigestEvent {
		t.Errorf("event = %q, want %q", event, DigestEvent)
	}
	if string(got["run_ids"]) != "[]" {
		t.Errorf("run_ids = %s, want an empty array", got["run_ids"])
	}
	mac := hmac.New(sha256.New, []byte(hookSecret))
	mac.Write(raw)
	if want := "sha256=" + hex.EncodeToString(mac.Sum(nil)); sig != want {
		t.Errorf("signature = %q, want %q", sig, want)
	}
}
