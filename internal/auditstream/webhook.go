package auditstream

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/rcss-labs/yumdrake/internal/audit"
)

const (
	webhookTimeout    = 10 * time.Second
	webhookAnswerRead = 1024 // bytes of the answer that are read, and none are kept
)

// WebhookSignatureHeader carries sha256=<hex HMAC-SHA256 of the body>, keyed
// with the configured secret (the header job webhooks use).
const WebhookSignatureHeader = "X-Yumdrake-Signature"

// WebhookBodyVersion is the version field of the body.
const WebhookBodyVersion = 1

// WebhookTarget posts batches of events as signed JSON.
type WebhookTarget struct {
	client *http.Client
	url    string
	secret []byte
}

// webhookBatch is the JSON body of one delivery.
type webhookBatch struct {
	Version int                  `json:"version"`
	Events  []audit.ChainedEvent `json:"events"`
}

// NewWebhookTarget builds the target. A nil client means one with a 10 second
// timeout that follows no redirect.
func NewWebhookTarget(client *http.Client, url string, secret []byte) *WebhookTarget {
	if client == nil {
		client = &http.Client{
			Timeout: webhookTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &WebhookTarget{client: client, url: url, secret: secret}
}

func (t *WebhookTarget) Name() string   { return TargetWebhook }
func (t *WebhookTarget) BatchSize() int { return 20 }

// Deliver posts the events as one signed batch. Any answer other than 2xx is
// an HTTP <status> failure; the answer's body is read and discarded.
func (t *WebhookTarget) Deliver(ctx context.Context, events []audit.ChainedEvent) error {
	body, err := json.Marshal(webhookBatch{Version: WebhookBodyVersion, Events: events})
	if err != nil {
		return &DeliveryError{Code: "encode", Err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(body))
	if err != nil {
		return &DeliveryError{Code: "unreachable", Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "yumdrake-audit-stream")
	mac := hmac.New(sha256.New, t.secret)
	mac.Write(body)
	req.Header.Set(WebhookSignatureHeader, "sha256="+hex.EncodeToString(mac.Sum(nil)))

	resp, err := t.client.Do(req)
	if err != nil {
		return &DeliveryError{Code: "unreachable", Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, webhookAnswerRead))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &DeliveryError{Code: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}
	return nil
}
