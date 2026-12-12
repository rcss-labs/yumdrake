package store

import (
	"context"
	"time"
)

// ClaimDueAudit returns up to limit pending outbox rows of exactly kind (for
// example "audit:s3") whose NextAttemptAt is not after now and whose claim has
// run out or was never taken, lowest id first, and claims them for
// notificationLease in the same statement (FOR UPDATE SKIP LOCKED, as
// claimDue). Rows of other kinds are never returned. limit < 1 returns none.
func ClaimDueAudit(ctx context.Context, db DBTX, kind string, now time.Time, limit int) ([]Notification, error) {
	return nil, errNotImplemented
}
