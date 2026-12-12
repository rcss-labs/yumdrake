package auditstream

import (
	"context"
	"net/http"

	"github.com/rcss-labs/yumdrake/internal/audit"
)

// WebhookSignatureHeader carries sha256=<hex HMAC-SHA256 of the body>, keyed
// with the configured secret (the header job webhooks use).
const WebhookSignatureHeader = "X-Yumdrake-Signature"

// WebhookBodyVersion is the version field of the body.
const WebhookBodyVersion = 1

// WebhookTarget posts batches of events as signed JSON.
type WebhookTarget struct{}

// NewWebhookTarget builds the target. A nil client means one with a 10 second
// timeout that follows no redirect.
func NewWebhookTarget(client *http.Client, url string, secret []byte) *WebhookTarget {
	return &WebhookTarget{}
}

func (t *WebhookTarget) Name() string   { return TargetWebhook }
func (t *WebhookTarget) BatchSize() int { return 20 }
func (t *WebhookTarget) Deliver(ctx context.Context, events []audit.ChainedEvent) error {
	panic("not implemented")
}
