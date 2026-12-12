package auditstream

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const testWebhookSecret = "test-audit-webhook-secret-0123456789abcdef" //nolint:gosec // an obvious fake

// webhookTestEvents returns n events chained from the genesis hash.
func webhookTestEvents(t *testing.T, n int) []audit.ChainedEvent {
	t.Helper()
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	events := make([]audit.ChainedEvent, 0, n)
	prev := audit.GenesisHash
	for i := 1; i <= n; i++ {
		e, err := audit.NewChainedEvent(int64(i), prev, store.AuditEntry{
			ID: int64(100 + i), At: at.Add(time.Duration(i) * time.Second),
			Actor: "tester", Action: "run.start", TargetType: "run", TargetID: "7",
			Detail: json.RawMessage(`{"n":1}`),
		})
		if err != nil {
			t.Fatalf("NewChainedEvent: %v", err)
		}
		events = append(events, e)
		prev = e.Hash
	}
	return events
}

func signBody(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestWebhookPostsSignedBatch(t *testing.T) {
	events := webhookTestEvents(t, 2)
	var gotCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCalls++
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q", ct)
		}
		if ua := r.Header.Get("User-Agent"); ua != "yumdrake-audit-stream" {
			t.Errorf("User-Agent = %q", ua)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		want := signBody([]byte(testWebhookSecret), body)
		if !hmac.Equal([]byte(r.Header.Get(WebhookSignatureHeader)), []byte(want)) {
			t.Errorf("signature header = %q, want %q", r.Header.Get(WebhookSignatureHeader), want)
		}
		var got struct {
			Version int                  `json:"version"`
			Events  []audit.ChainedEvent `json:"events"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if got.Version != 1 || len(got.Events) != 2 {
			t.Fatalf("body version=%d events=%d, want 1 and 2", got.Version, len(got.Events))
		}
		for i, e := range got.Events {
			h, err := e.ComputeHash()
			if err != nil || h != e.Hash {
				t.Errorf("event %d: hash %q does not recompute (got %q, err %v)", i, e.Hash, h, err)
			}
		}
		if got.Events[1].PrevHash != got.Events[0].Hash {
			t.Errorf("event 2 prev_hash does not link to event 1")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	target := NewWebhookTarget(nil, srv.URL, []byte(testWebhookSecret))
	if err := target.Deliver(context.Background(), events); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if gotCalls != 1 {
		t.Fatalf("server called %d times, want 1", gotCalls)
	}
}

func TestWebhookNon2xxFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	target := NewWebhookTarget(nil, srv.URL, []byte(testWebhookSecret))
	err := target.Deliver(context.Background(), webhookTestEvents(t, 1))
	if err == nil {
		t.Fatal("Deliver returned nil for a 503")
	}
	if code := ErrorCode(err); code != "HTTP 503" {
		t.Errorf("code = %q, want %q", code, "HTTP 503")
	}
}

func TestWebhookDoesNotFollowRedirects(t *testing.T) {
	calledTarget := false
	second := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calledTarget = true
	}))
	defer second.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL, http.StatusFound)
	}))
	defer first.Close()

	target := NewWebhookTarget(nil, first.URL, []byte(testWebhookSecret))
	err := target.Deliver(context.Background(), webhookTestEvents(t, 1))
	if err == nil {
		t.Fatal("Deliver returned nil for a 302")
	}
	if code := ErrorCode(err); code != "HTTP 302" {
		t.Errorf("code = %q, want %q", code, "HTTP 302")
	}
	if calledTarget {
		t.Error("the redirect target was called")
	}
}

func TestWebhookUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()

	target := NewWebhookTarget(nil, url, []byte(testWebhookSecret))
	err := target.Deliver(context.Background(), webhookTestEvents(t, 1))
	if err == nil {
		t.Fatal("Deliver returned nil for a closed server")
	}
	if code := ErrorCode(err); code != "unreachable" {
		t.Errorf("code = %q, want %q", code, "unreachable")
	}
}

func TestWebhookSignatureChangesWithSecret(t *testing.T) {
	events := webhookTestEvents(t, 1)
	var signatures []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signatures = append(signatures, r.Header.Get(WebhookSignatureHeader))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	for _, secret := range []string{testWebhookSecret, testWebhookSecret + "-other"} {
		if err := NewWebhookTarget(nil, srv.URL, []byte(secret)).Deliver(context.Background(), events); err != nil {
			t.Fatalf("Deliver with secret: %v", err)
		}
	}
	if len(signatures) != 2 {
		t.Fatalf("server received %d requests, want 2", len(signatures))
	}
	if signatures[0] == signatures[1] {
		t.Errorf("signature did not change with the secret: %q", signatures[0])
	}
}
