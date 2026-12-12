//go:build integration

package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auditstream"
	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/testutil/migrateddb"
)

// auditWebhookSecret is a fake webhook secret of 32 or more characters.
const auditWebhookSecret = "test-audit-webhook-secret-0123456789abcdef" //nolint:gosec // a fake secret for tests

type auditDelivery struct {
	signature string
	body      []byte
}

// The orchestrator seals audit events and posts them to the configured webhook
// as signed batches, and the chain on the database still verifies.
func TestOrchestratorStreamsAuditEventsToTheWebhook(t *testing.T) {
	ctx := context.Background()
	databaseURL := migrateddb.New(t)
	pool, err := db.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer pool.Close()

	var mu sync.Mutex
	var deliveries []auditDelivery
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		deliveries = append(deliveries, auditDelivery{signature: r.Header.Get(auditstream.WebhookSignatureHeader), body: raw})
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()

	const action = "test.audit_stream"
	if err := audit.Record(ctx, pool, nil, time.Now(), audit.Event{
		Action: action, TargetType: "test", TargetID: "stream-1", Detail: map[string]any{"n": 1},
	}); err != nil {
		t.Fatalf("audit.Record: %v", err)
	}
	var auditID int64
	if err := pool.QueryRow(ctx, "SELECT id FROM audit_log WHERE action = $1", action).Scan(&auditID); err != nil {
		t.Fatalf("read the audit event id: %v", err)
	}

	addr := freeAddr(t)
	env := map[string]string{
		"YUMDRAKE_DATABASE_URL":            databaseURL,
		"YUMDRAKE_VALKEY_ADDR":             os.Getenv("YUMDRAKE_TEST_VALKEY_ADDR"),
		"YUMDRAKE_HTTP_ADDR":               addr,
		"YUMDRAKE_LOCAL_SECRET_KEY":        appSecretKey,
		"YUMDRAKE_ENV":                     "dev", // the keys are public, which only dev accepts
		"YUMDRAKE_PUBLIC_URL":              "http://" + addr,
		"YUMDRAKE_MIGRATE_ON_START":        "false",
		"YUMDRAKE_LOG_LEVEL":               "error",
		"YUMDRAKE_AUDIT_WEBHOOK_URL":       webhook.URL,
		"YUMDRAKE_AUDIT_WEBHOOK_SECRET":    auditWebhookSecret,
		"YUMDRAKE_AUDIT_STREAM_INTERVAL":   "1s",
		"YUMDRAKE_LOCAL_SHARED_SECRET_KEY": config.DemoSharedSecretKey,
		"YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY": config.DemoDeployPublicKey,
	}
	cfg, err := config.LoadOrchestrator(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("LoadOrchestrator: %v", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	exited := make(chan int, 1)
	go func() { exited <- Run(runCtx, NewOrchestratorService(cfg), io.Discard) }()
	defer func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			t.Error("orchestrator did not stop within 30s")
		}
	}()

	deadline := time.Now().Add(15 * time.Second)
	var found bool
	var chained audit.ChainedEvent
	var signed auditDelivery
	for !found {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the webhook to receive the audit event")
		}
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		for _, d := range deliveries {
			if e, ok := decodeAuditBatch(t, d.body, auditID); ok {
				found, chained, signed = true, e, d
				break
			}
		}
		mu.Unlock()
	}

	mac := hmac.New(sha256.New, []byte(auditWebhookSecret))
	mac.Write(signed.body)
	if want := "sha256=" + hex.EncodeToString(mac.Sum(nil)); !hmac.Equal([]byte(signed.signature), []byte(want)) {
		t.Error("signature header does not match the HMAC of the body")
	}
	if chained.Seq < 1 {
		t.Errorf("seq = %d, want at least 1", chained.Seq)
	}
	if hash, err := chained.ComputeHash(); err != nil || hash != chained.Hash {
		t.Errorf("hash %q does not recompute (got %q, err %v)", chained.Hash, hash, err)
	}
	if chained.Action != action {
		t.Errorf("action = %q, want %q", chained.Action, action)
	}

	report, err := audit.Verify(ctx, pool, 1000)
	if err != nil {
		t.Fatalf("audit.Verify: %v", err)
	}
	if report.Break != nil {
		t.Errorf("audit chain is broken: %s", report.Break.Message)
	}
}

// decodeAuditBatch returns the event with id in a webhook body, if the body
// carries it.
func decodeAuditBatch(t *testing.T, body []byte, id int64) (audit.ChainedEvent, bool) {
	t.Helper()
	var batch struct {
		Version int                  `json:"version"`
		Events  []audit.ChainedEvent `json:"events"`
	}
	if err := json.Unmarshal(body, &batch); err != nil {
		t.Fatalf("decode webhook body: %v", err)
	}
	for _, e := range batch.Events {
		if e.ID == id {
			return e, true
		}
	}
	return audit.ChainedEvent{}, false
}
