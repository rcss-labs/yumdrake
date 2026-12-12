package store

import (
	"context"
	"time"
)

// States of a digest send.
const (
	DigestBuilding = "building"
	DigestQueued   = "queued"
	DigestFailed   = "failed"
)

// Who wrote the text of a digest.
const (
	SummaryByAssistant = "assistant"
	SummaryByTemplate  = "template"
)

// DigestSend is one digest that was due: built, queued in the outbox, or
// given up.
type DigestSend struct {
	ID                   int64
	Channel              string
	DueAt                time.Time
	PeriodFrom, PeriodTo time.Time
	State                string
	SummaryBy            string // "" while building
	AssistantRequestID   *string
	FallbackReason       string
	CreatedAt            time.Time
	FinishedAt           *time.Time
}

// ClaimDigestSend books the digest of channel due at dueAt for this caller
// until now+lease. It inserts a building row, or takes over a building row
// whose claim has run out. ok is false when the digest is already queued or
// failed, or another caller holds it.
func ClaimDigestSend(ctx context.Context, db DBTX, channel string, dueAt, from, to, now time.Time, lease time.Duration) (send DigestSend, ok bool, err error) {
	return DigestSend{}, false, errDigestNotImplemented
}

// FinishDigestSend ends a building send: state is DigestQueued or
// DigestFailed. requestID is "" when the assistant was not asked.
func FinishDigestSend(ctx context.Context, db DBTX, id int64, state, summaryBy, requestID, fallbackReason string, at time.Time) error {
	return errDigestNotImplemented
}
