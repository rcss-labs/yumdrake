package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// errDigestNotImplemented marks the contract stubs; the tasks replace them.
var errDigestNotImplemented = errors.New("digest store: not implemented")

// TeamDigest is when one team gets its weekly digest. A team is a Slack
// channel that jobs name in notify.slack.
type TeamDigest struct {
	Channel      string // "#name"
	Enabled      bool
	Weekday      time.Weekday
	LocalTime    string // HH:MM in Timezone
	Timezone     string // IANA name
	UseAssistant bool
	// WebhookURL is "" for none; WebhookSecret is the name of the job secret
	// that signs the call ("" for unsigned).
	WebhookURL, WebhookSecret string
	UpdatedBy                 *int64
	UpdatedAt                 time.Time
}

const teamDigestColumns = `channel, enabled, weekday, local_time, timezone, use_assistant,
	webhook_url, webhook_secret, updated_by, updated_at`

func scanTeamDigest(row interface{ Scan(...any) error }) (TeamDigest, error) {
	var d TeamDigest
	var weekday int16
	err := row.Scan(&d.Channel, &d.Enabled, &weekday, &d.LocalTime, &d.Timezone, &d.UseAssistant,
		&d.WebhookURL, &d.WebhookSecret, &d.UpdatedBy, &d.UpdatedAt)
	d.Weekday = time.Weekday(weekday)
	return d, err
}

// ListTeamDigests returns every stored team digest, by channel.
func ListTeamDigests(ctx context.Context, db DBTX) ([]TeamDigest, error) {
	rows, err := db.Query(ctx, "SELECT "+teamDigestColumns+" FROM team_digests ORDER BY channel")
	if err != nil {
		return nil, fmt.Errorf("list team digests: %w", mapError(err))
	}
	defer rows.Close()
	digests := []TeamDigest{}
	for rows.Next() {
		d, err := scanTeamDigest(rows)
		if err != nil {
			return nil, fmt.Errorf("scan team digest: %w", mapError(err))
		}
		digests = append(digests, d)
	}
	return digests, rows.Err()
}

// GetTeamDigest returns the digest of a channel, or ErrNotFound.
func GetTeamDigest(ctx context.Context, db DBTX, channel string) (TeamDigest, error) {
	d, err := scanTeamDigest(db.QueryRow(ctx, "SELECT "+teamDigestColumns+" FROM team_digests WHERE channel = $1", channel))
	if err != nil {
		return TeamDigest{}, fmt.Errorf("get team digest: %w", mapError(err))
	}
	return d, nil
}

// UpsertTeamDigest stores or replaces the digest of d.Channel. It does not validate.
func UpsertTeamDigest(ctx context.Context, db DBTX, d TeamDigest) error {
	_, err := db.Exec(ctx,
		`INSERT INTO team_digests (channel, enabled, weekday, local_time, timezone, use_assistant,
		        webhook_url, webhook_secret, updated_by, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 ON CONFLICT (channel) DO UPDATE SET
		        enabled = EXCLUDED.enabled, weekday = EXCLUDED.weekday, local_time = EXCLUDED.local_time,
		        timezone = EXCLUDED.timezone, use_assistant = EXCLUDED.use_assistant,
		        webhook_url = EXCLUDED.webhook_url, webhook_secret = EXCLUDED.webhook_secret,
		        updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`,
		d.Channel, d.Enabled, int(d.Weekday), d.LocalTime, d.Timezone, d.UseAssistant,
		d.WebhookURL, d.WebhookSecret, d.UpdatedBy, dbTime(d.UpdatedAt))
	if err != nil {
		return fmt.Errorf("upsert team digest: %w", mapError(err))
	}
	return nil
}

// DeleteTeamDigest removes the digest of a channel, or returns ErrNotFound.
// Its past sends stay.
func DeleteTeamDigest(ctx context.Context, db DBTX, channel string) error {
	tag, err := db.Exec(ctx, "DELETE FROM team_digests WHERE channel = $1", channel)
	if err != nil {
		return fmt.Errorf("delete team digest: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("delete team digest: %w", ErrNotFound)
	}
	return nil
}

// TeamChannels returns the Slack channels the jobs' last good files name in
// notify.slack, sorted, without duplicates.
func TeamChannels(ctx context.Context, db DBTX) ([]string, error) {
	rows, err := db.Query(ctx,
		`SELECT DISTINCT last_good->>'slack_channel' AS c FROM job_sources
		 WHERE coalesce(last_good->>'slack_channel', '') <> ''
		 ORDER BY c`)
	if err != nil {
		return nil, fmt.Errorf("list team channels: %w", mapError(err))
	}
	defer rows.Close()
	channels := []string{}
	for rows.Next() {
		var channel string
		if err := rows.Scan(&channel); err != nil {
			return nil, fmt.Errorf("scan team channel: %w", mapError(err))
		}
		channels = append(channels, channel)
	}
	return channels, rows.Err()
}

// LatestDigestSends returns the newest send of each channel.
func LatestDigestSends(ctx context.Context, db DBTX) (map[string]DigestSend, error) {
	rows, err := db.Query(ctx,
		`SELECT DISTINCT ON (channel) id, channel, due_at, period_from, period_to, state, summary_by,
		        assistant_request_id::text, fallback_reason, created_at, finished_at
		 FROM team_digest_sends
		 ORDER BY channel, due_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("list latest digest sends: %w", mapError(err))
	}
	defer rows.Close()
	sends := map[string]DigestSend{}
	for rows.Next() {
		var s DigestSend
		err := rows.Scan(&s.ID, &s.Channel, &s.DueAt, &s.PeriodFrom, &s.PeriodTo, &s.State, &s.SummaryBy,
			&s.AssistantRequestID, &s.FallbackReason, &s.CreatedAt, &s.FinishedAt)
		if err != nil {
			return nil, fmt.Errorf("scan digest send: %w", mapError(err))
		}
		sends[s.Channel] = s
	}
	return sends, rows.Err()
}
