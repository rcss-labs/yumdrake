package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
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
	// The conflict clause only updates a row that is still building with an
	// expired claim; otherwise RETURNING yields no row.
	err = db.QueryRow(ctx, `
		INSERT INTO team_digest_sends (channel, due_at, period_from, period_to, state, claimed_until, created_at)
		VALUES ($1, $2, $3, $4, 'building', $5, $6)
		ON CONFLICT (channel, due_at) DO UPDATE SET claimed_until = EXCLUDED.claimed_until
			WHERE team_digest_sends.state = 'building' AND team_digest_sends.claimed_until < $6
		RETURNING id, channel, due_at, period_from, period_to, state, summary_by, assistant_request_id::text, fallback_reason, created_at, finished_at`,
		channel, dbTime(dueAt), dbTime(from), dbTime(to), dbTime(now.Add(lease)), dbTime(now),
	).Scan(&send.ID, &send.Channel, &send.DueAt, &send.PeriodFrom, &send.PeriodTo, &send.State,
		&send.SummaryBy, &send.AssistantRequestID, &send.FallbackReason, &send.CreatedAt, &send.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return DigestSend{}, false, nil
	}
	if err != nil {
		return DigestSend{}, false, fmt.Errorf("claim digest send: %w", err)
	}
	return send, true, nil
}

// FinishDigestSend ends a building send: state is DigestQueued or
// DigestFailed. requestID is "" when the assistant was not asked.
func FinishDigestSend(ctx context.Context, db DBTX, id int64, state, summaryBy, requestID, fallbackReason string, at time.Time) error {
	if state != DigestQueued && state != DigestFailed {
		return fmt.Errorf("finish digest send: state %q is not a final state: %w", state, ErrInvalid)
	}
	if summaryBy != "" && summaryBy != SummaryByAssistant && summaryBy != SummaryByTemplate {
		return fmt.Errorf("finish digest send: summary by %q is unknown: %w", summaryBy, ErrInvalid)
	}
	tag, err := db.Exec(ctx, `
		UPDATE team_digest_sends
		SET state = $2, summary_by = $3, assistant_request_id = nullif($4, '')::uuid,
			fallback_reason = $5, finished_at = $6, claimed_until = NULL
		WHERE id = $1 AND state = 'building'`,
		id, state, summaryBy, requestID, fallbackReason, dbTime(at))
	if err != nil {
		return fmt.Errorf("finish digest send: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ReleaseDigestSend gives up the claim on a building send at at, so the next
// caller can take it over at once. A send that is not building is ErrNotFound.
func ReleaseDigestSend(ctx context.Context, db DBTX, id int64, at time.Time) error {
	tag, err := db.Exec(ctx, `UPDATE team_digest_sends SET claimed_until = $2 WHERE id = $1 AND state = 'building'`,
		id, dbTime(at))
	if err != nil {
		return fmt.Errorf("release digest send: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
