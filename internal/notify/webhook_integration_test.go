//go:build integration

package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func enqueueHook(t *testing.T, f *senderFixture, runID int64, url, secret string, kind string) {
	t.Helper()
	e := Event{Kind: kind, Run: store.Run{ID: runID, JobID: "deploy-api", State: "running"}, JobTitle: "Deploy"}
	if err := EnqueueWebhook(context.Background(), f.pool, spec.Webhook{URL: url, Secret: secret}, e, EventName(kind, "running"), "https://yum.example", f.clock.now()); err != nil {
		t.Fatalf("EnqueueWebhook: %v", err)
	}
}

func (f *senderFixture) withHooks(srv *hookServer, secret func(context.Context, string) (string, error)) {
	f.send.WithWebhooks(srv.webhooks(secret))
}

func (f *senderFixture) deliverHooks(t *testing.T) (sent, retried, failed int) {
	t.Helper()
	sent, retried, failed, err := f.send.DeliverDueWebhooks(context.Background())
	if err != nil {
		t.Fatalf("DeliverDueWebhooks: %v", err)
	}
	return sent, retried, failed
}

func TestWebhookRowIsSentSignedAndTheSecretIsNeverStored(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	var got struct {
		sig  string
		body []byte
	}
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) {
		got.sig = r.Header.Get(SignatureHeader)
		got.body, _ = io.ReadAll(r.Body)
	})
	f.withHooks(srv, func(context.Context, string) (string, error) { return hookSecret, nil })
	runID := f.runs.newRun(t)
	enqueueHook(t, f, runID, srv.url("/hook"), "deploy_hook_key", KindStarted)

	var stored string
	if err := f.pool.QueryRow(context.Background(), `SELECT convert_from(payload, 'UTF8') || channel FROM notifications WHERE run_id = $1`, runID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, hookSecret) {
		t.Fatal("the secret's value is stored in the outbox")
	}
	if sent, retried, failed := f.deliverHooks(t); sent != 1 || retried != 0 || failed != 0 {
		t.Fatalf("DeliverDueWebhooks = %d, %d, %d", sent, retried, failed)
	}
	var body map[string]any
	if err := json.Unmarshal(got.body, &body); err != nil || body["event"] != "started" || got.sig == "" {
		t.Fatalf("body %s signature %q (%v)", got.body, got.sig, err)
	}
	if rows := rowsOfRun(t, f.pool, runID); len(rows) != 1 || rows[0].State != "sent" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestADeadWebhookIsRetriedWithBackoffThenGivenUpAndNeverTouchesSlack(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	var calls atomic.Int64
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(http.StatusBadGateway) })
	f.withHooks(srv, nil)
	runID := f.runs.newRun(t)
	enqueue(t, f.pool, runID, "started", f.clock.now())
	enqueueHook(t, f, runID, srv.url("/hook"), "", KindStarted)

	// Slack is delivered although the webhook of the same run is failing.
	if sent, _, failed := f.deliver(t); sent != 1 || failed != 0 {
		t.Fatalf("slack delivery = %d sent, %d failed", sent, failed)
	}
	if _, retried, _ := f.deliverHooks(t); retried != 1 {
		t.Fatalf("first webhook round retried %d, want 1", retried)
	}
	if _, retried, failed := f.deliverHooks(t); retried != 0 || failed != 0 {
		t.Fatalf("a retry is not due yet but a round did %d retries, %d failures", retried, failed)
	}
	for range maxAttempts - 2 {
		f.clock.advance(20 * time.Minute)
		f.deliverHooks(t)
	}
	f.clock.advance(20 * time.Minute)
	if _, _, failed := f.deliverHooks(t); failed != 1 {
		t.Fatalf("the last try did not give the call up")
	}
	if got := calls.Load(); got != maxAttempts {
		t.Errorf("calls = %d, want %d tries", got, maxAttempts)
	}
	reason, found, err := store.WebhookFailure(context.Background(), f.pool, runID)
	if err != nil || !found || reason != "HTTP 502" {
		t.Fatalf("WebhookFailure = %q, %v, %v", reason, found, err)
	}
}

func TestSlackWithoutATokenDoesNotHoldBackTheWebhook(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	f.setToken("")
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) {})
	f.withHooks(srv, nil)
	runID := f.runs.newRun(t)
	enqueue(t, f.pool, runID, "started", f.clock.now())
	enqueueHook(t, f, runID, srv.url("/hook"), "", KindStarted)
	f.deliver(t)
	if sent, _, _ := f.deliverHooks(t); sent != 1 {
		t.Fatalf("the webhook was not sent while Slack has no token (sent %d)", sent)
	}
}

func TestStaleWebhooksAreGivenUpWithAReason(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) {})
	f.withHooks(srv, nil)
	runID := f.runs.newRun(t)
	enqueueHook(t, f, runID, srv.url("/hook"), "", KindStarted)
	f.clock.advance(25 * time.Hour)
	if _, _, failed := f.deliverHooks(t); failed != 1 {
		t.Fatalf("failed = %d, want the stale call given up", failed)
	}
	if reason, found, _ := store.WebhookFailure(context.Background(), f.pool, runID); !found || reason != expiredWebhookReason {
		t.Errorf("reason = %q, %v", reason, found)
	}
}

func TestAWebhookToAForbiddenAddressIsGivenUpAtOnceWithoutAConnection(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	f.send.WithWebhooks(&Webhooks{}) // production rules
	runID := f.runs.newRun(t)
	enqueueHook(t, f, runID, "https://127.0.0.1/hook", "", KindStarted)
	// The address passed the read-time rule when it was a name; here it is a literal the send-time check refuses.
	if _, _, failed := f.deliverHooks(t); failed != 1 {
		t.Fatalf("failed = %d, want 1", failed)
	}
	if reason, _, _ := store.WebhookFailure(context.Background(), f.pool, runID); reason != "could not reach the address" {
		t.Errorf("reason = %q", reason)
	}
}

// The loop itself: webhooks that hang must not hold back a Slack message, and
// each hung call holds back only itself.
func TestRunDeliversSlackWhileNineWebhooksHang(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	release := make(chan struct{})
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	hooks := srv.webhooks(nil)
	hooks.Timeout = 5 * time.Second
	f.send.WithWebhooks(hooks)
	for range 9 {
		enqueueHook(t, f, f.runs.newRun(t), srv.url("/hook"), "", KindStarted)
	}
	runID := f.runs.newRun(t)
	enqueue(t, f.pool, runID, "approval_requested", f.clock.now())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.send.Run(ctx, 100*time.Millisecond); close(done) }()
	t.Cleanup(func() { close(release); cancel(); <-done })

	deadline := time.Now().Add(2 * time.Second) // far below the 5 s a hung call takes
	for f.slack.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the Slack message was not delivered within 2s while webhook calls hang (webhook requests so far: %d)", srv.hits.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	for srv.hits.Load() == 0 { // the webhook loop runs too, and its calls hang
		if time.Now().After(deadline.Add(2 * time.Second)) {
			t.Fatal("the webhook loop did not run at all")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestWebhookCallsAreDeliveredAFewAtATime(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	var current, peak atomic.Int64
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) {
		n := current.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
		current.Add(-1)
	})
	f.withHooks(srv, nil)
	for range 8 {
		enqueueHook(t, f, f.runs.newRun(t), srv.url("/hook"), "", KindStarted)
	}
	if sent, _, _ := f.deliverHooks(t); sent != 8 {
		t.Fatalf("sent %d, want 8", sent)
	}
	if p := peak.Load(); p < 2 || p > 4 {
		t.Errorf("peak of simultaneous calls = %d, want 2 to 4", p)
	}
}
