package notify

import (
	"context"
	"errors"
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
// posted as it stands (already escaped and linked).
func EnqueueDigest(ctx context.Context, db store.DBTX, channel, text string, at time.Time) error {
	return errors.New("notify: EnqueueDigest not implemented")
}

// EnqueueDigestWebhook adds the webhook call of a digest to the outbox: the
// row's channel is the address and the secret is stored by name only.
func EnqueueDigestWebhook(ctx context.Context, db store.DBTX, address, secretName string, body DigestWebhook, at time.Time) error {
	return errors.New("notify: EnqueueDigestWebhook not implemented")
}
