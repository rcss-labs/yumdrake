package store

import (
	"context"
	"errors"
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

// ListTeamDigests returns every stored team digest, by channel.
func ListTeamDigests(ctx context.Context, db DBTX) ([]TeamDigest, error) {
	return nil, errDigestNotImplemented
}

// GetTeamDigest returns the digest of a channel, or ErrNotFound.
func GetTeamDigest(ctx context.Context, db DBTX, channel string) (TeamDigest, error) {
	return TeamDigest{}, errDigestNotImplemented
}

// UpsertTeamDigest stores or replaces the digest of d.Channel. It does not validate.
func UpsertTeamDigest(ctx context.Context, db DBTX, d TeamDigest) error {
	return errDigestNotImplemented
}

// DeleteTeamDigest removes the digest of a channel, or returns ErrNotFound.
// Its past sends stay.
func DeleteTeamDigest(ctx context.Context, db DBTX, channel string) error {
	return errDigestNotImplemented
}

// TeamChannels returns the Slack channels the jobs' last good files name in
// notify.slack, sorted, without duplicates.
func TeamChannels(ctx context.Context, db DBTX) ([]string, error) {
	return nil, errDigestNotImplemented
}

// LatestDigestSends returns the newest send of each channel.
func LatestDigestSends(ctx context.Context, db DBTX) (map[string]DigestSend, error) {
	return nil, errDigestNotImplemented
}
