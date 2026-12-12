package store

import (
	"context"
	"fmt"
	"time"
)

// CalendarFeed is a person's calendar feed link, without its token (only the
// token's hash is stored, and it is never read back out).
type CalendarFeed struct {
	UserID     int64
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

const calendarFeedColumns = "user_id, created_at, last_used_at"

func scanCalendarFeed(r rowScanner) (CalendarFeed, error) {
	var feed CalendarFeed
	if err := r.Scan(&feed.UserID, &feed.CreatedAt, &feed.LastUsedAt); err != nil {
		return CalendarFeed{}, err
	}
	return feed, nil
}

// PutCalendarFeed stores the hash of the user's feed token, replacing any
// earlier one (which stops working): created_at becomes now and last_used_at
// is cleared.
func PutCalendarFeed(ctx context.Context, db DBTX, userID int64, hash []byte, now time.Time) (CalendarFeed, error) {
	feed, err := scanCalendarFeed(db.QueryRow(ctx, `
INSERT INTO calendar_feeds (user_id, token_hash, created_at, last_used_at)
VALUES ($1, $2, $3, NULL)
ON CONFLICT (user_id) DO UPDATE
SET token_hash = EXCLUDED.token_hash, created_at = EXCLUDED.created_at, last_used_at = NULL
RETURNING `+calendarFeedColumns, userID, hash, dbTime(now)))
	if err != nil {
		return CalendarFeed{}, fmt.Errorf("put calendar feed: %w", mapError(err))
	}
	return feed, nil
}

// CalendarFeedOf returns the user's feed; ErrNotFound when they have none.
func CalendarFeedOf(ctx context.Context, db DBTX, userID int64) (CalendarFeed, error) {
	feed, err := scanCalendarFeed(db.QueryRow(ctx,
		`SELECT `+calendarFeedColumns+` FROM calendar_feeds WHERE user_id = $1`, userID))
	if err != nil {
		return CalendarFeed{}, fmt.Errorf("get calendar feed: %w", mapError(err))
	}
	return feed, nil
}

// CalendarFeedByHash returns the feed whose token hashes to hash; ErrNotFound
// when none does.
func CalendarFeedByHash(ctx context.Context, db DBTX, hash []byte) (CalendarFeed, error) {
	feed, err := scanCalendarFeed(db.QueryRow(ctx,
		`SELECT `+calendarFeedColumns+` FROM calendar_feeds WHERE token_hash = $1`, hash))
	if err != nil {
		return CalendarFeed{}, fmt.Errorf("get calendar feed by hash: %w", mapError(err))
	}
	return feed, nil
}

// DeleteCalendarFeed removes the user's feed, so its link stops working;
// ErrNotFound when they have none.
func DeleteCalendarFeed(ctx context.Context, db DBTX, userID int64) error {
	tag, err := db.Exec(ctx, `DELETE FROM calendar_feeds WHERE user_id = $1`, userID)
	if err != nil {
		return fmt.Errorf("delete calendar feed: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("delete calendar feed: %w", ErrNotFound)
	}
	return nil
}

// TouchCalendarFeed records a fetch at now, but writes only when the last
// recorded use is older than every (or there is none), so a busy client does
// not turn every fetch into a write.
func TouchCalendarFeed(ctx context.Context, db DBTX, userID int64, now time.Time, every time.Duration) error {
	_, err := db.Exec(ctx, `
UPDATE calendar_feeds SET last_used_at = $2
WHERE user_id = $1 AND (last_used_at IS NULL OR last_used_at < $3)`,
		userID, dbTime(now), dbTime(now.Add(-every)))
	if err != nil {
		return fmt.Errorf("touch calendar feed: %w", mapError(err))
	}
	return nil
}
