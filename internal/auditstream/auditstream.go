// Package auditstream sends every sealed audit event to the targets an
// operator configured (an S3 bucket with Object Lock, a CloudWatch Logs
// stream, a signed webhook). Events reach it through the notifications outbox:
// audit.Seal enqueues one row per event and target in the transaction that
// chains the event, and Service delivers them, retrying with back-off and
// never giving up. Writing an audit event never waits for, or fails because
// of, a delivery.
package auditstream

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// The target names. The outbox kind of a target is store.KindAuditPrefix+name,
// and the metrics label it target="<name>".
const (
	TargetS3         = "s3"
	TargetCloudWatch = "cloudwatch"
	TargetWebhook    = "webhook"
)

// Targets lists every target name, in the order metrics report them.
var Targets = []string{TargetS3, TargetCloudWatch, TargetWebhook}

// Target delivers sealed events to one destination.
type Target interface {
	// Name is one of the Target* constants.
	Name() string
	// BatchSize is the most events one Deliver call is given (at least 1).
	BatchSize() int
	// Deliver sends events (ordered by Seq) and returns nil only when every
	// one of them was accepted. A failure is a *DeliveryError; the whole
	// batch is tried again later. Sending an event twice must be harmless:
	// delivery is at least once.
	Deliver(ctx context.Context, events []audit.ChainedEvent) error
}

// DeliveryError is a failed delivery. Code is short and safe to store and
// show (for example "HTTP 503", "S3 AccessDenied", "unreachable"); it is the
// outbox row's last_error. Err is the cause, for the log only.
type DeliveryError struct {
	Code string
	Err  error
}

func (e *DeliveryError) Error() string {
	if e.Err == nil {
		return e.Code
	}
	return fmt.Sprintf("%s: %v", e.Code, e.Err)
}

func (e *DeliveryError) Unwrap() error { return e.Err }

// ErrorCode is the Code of err's *DeliveryError, or "unreachable".
func ErrorCode(err error) string {
	var d *DeliveryError
	if errors.As(err, &d) && d.Code != "" {
		return d.Code
	}
	return "unreachable"
}

// Outbox is the part of the notifications outbox Service uses. StoreOutbox is
// the real one; tests pass a fake.
type Outbox interface {
	// Claim is store.ClaimDueAudit.
	Claim(ctx context.Context, kind string, now time.Time, limit int) ([]store.Notification, error)
	// MarkSent is store.MarkNotificationSent.
	MarkSent(ctx context.Context, id int64, at time.Time) error
	// MarkRetry is store.MarkNotificationRetry with failed false: one more
	// attempt, tried again at next.
	MarkRetry(ctx context.Context, id int64, code string, next time.Time) error
	// MarkFailed is store.MarkNotificationRetry with failed true and next=at:
	// only for a row whose payload cannot be read.
	MarkFailed(ctx context.Context, id int64, code string, at time.Time) error
	// Release is store.DeferNotification: give a claimed row back, no attempt used.
	Release(ctx context.Context, id int64, next time.Time) error
}

// Sealer chains waiting audit events (audit.Seal bound to a pool and the
// configured targets) and returns how many it sealed.
type Sealer func(ctx context.Context, now time.Time) (int, error)
