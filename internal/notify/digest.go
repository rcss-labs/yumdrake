package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// KindWeeklyDigest is the kind of a team's weekly digest message. It is not
// about one run. The webhook call of a digest is KindWebhookPrefix + this.
const KindWeeklyDigest = "weekly_digest"

// DigestEvent is the webhook event name of a digest.
const DigestEvent = "weekly_digest"

// DigestWebhook is the JSON a webhook receives for a digest.
type DigestWebhook struct {
	Version   int     `json:"version"` // WebhookBodyVersion
	Event     string  `json:"event"`   // DigestEvent
	Channel   string  `json:"channel"`
	From      string  `json:"from"` // RFC 3339, UTC
	To        string  `json:"to"`
	SummaryBy string  `json:"summary_by"` // "assistant" or "template"
	Text      string  `json:"text"`       // the Slack text, mrkdwn
	RunIDs    []int64 `json:"run_ids"`    // the runs the digest mentions
	At        string  `json:"at"`
}

// EnqueueDigest adds the digest message for channel to the outbox; text is
// posted as it stands (already escaped and linked). An empty channel (a team
// without one) does nothing.
func EnqueueDigest(ctx context.Context, db store.DBTX, channel, text string, at time.Time) error {
	if channel == "" {
		return nil
	}
	payload, err := json.Marshal(Message{Text: text})
	if err != nil {
		return fmt.Errorf("render notification: %w", err)
	}
	return store.EnqueueNotification(ctx, db, store.Notification{
		Kind: KindWeeklyDigest, Channel: channel, Payload: payload, NextAttemptAt: at, CreatedAt: at,
	})
}

// EnqueueDigestWebhook adds the webhook call of a digest to the outbox: the
// row's channel is the address and the secret is stored by name only. An empty
// address does nothing. The body's version and event are set here, and a nil
// RunIDs is sent as an empty array.
func EnqueueDigestWebhook(ctx context.Context, db store.DBTX, address, secretName string, body DigestWebhook, at time.Time) error {
	if address == "" {
		return nil
	}
	body.Version = WebhookBodyVersion
	body.Event = DigestEvent
	if body.RunIDs == nil {
		body.RunIDs = []int64{}
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("render webhook: %w", err)
	}
	payload, err := json.Marshal(webhookRow{SecretName: secretName, Body: rawBody})
	if err != nil {
		return fmt.Errorf("render webhook: %w", err)
	}
	return store.EnqueueNotification(ctx, db, store.Notification{
		Kind: KindWebhookPrefix + KindWeeklyDigest, Channel: address, Payload: payload, NextAttemptAt: at, CreatedAt: at,
	})
}
