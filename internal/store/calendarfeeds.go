package store

import (
	"context"
	"errors"
	"time"
)

// CalendarFeed is a person's calendar feed link, without its token (only the
// token's hash is stored, and it is never read back out).
type CalendarFeed struct {
	UserID     int64
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

var errCalendarFeedsNotImplemented = errors.New("calendar feeds: not implemented")

// PutCalendarFeed stores the hash of the user's feed token, replacing any
// earlier one (which stops working): created_at becomes now and last_used_at
// is cleared.
func PutCalendarFeed(ctx context.Context, db DBTX, userID int64, hash []byte, now time.Time) (CalendarFeed, error) {
	_, _, _, _, _ = ctx, db, userID, hash, now
	return CalendarFeed{}, errCalendarFeedsNotImplemented
}

// CalendarFeedOf returns the user's feed; ErrNotFound when they have none.
func CalendarFeedOf(ctx context.Context, db DBTX, userID int64) (CalendarFeed, error) {
	_, _, _ = ctx, db, userID
	return CalendarFeed{}, errCalendarFeedsNotImplemented
}

// CalendarFeedByHash returns the feed whose token hashes to hash; ErrNotFound
// when none does.
func CalendarFeedByHash(ctx context.Context, db DBTX, hash []byte) (CalendarFeed, error) {
	_, _, _ = ctx, db, hash
	return CalendarFeed{}, errCalendarFeedsNotImplemented
}

// DeleteCalendarFeed removes the user's feed, so its link stops working;
// ErrNotFound when they have none.
func DeleteCalendarFeed(ctx context.Context, db DBTX, userID int64) error {
	_, _, _ = ctx, db, userID
	return errCalendarFeedsNotImplemented
}

// TouchCalendarFeed records a fetch at now, but writes only when the last
// recorded use is older than every (or there is none), so a busy client does
// not turn every fetch into a write.
func TouchCalendarFeed(ctx context.Context, db DBTX, userID int64, now time.Time, every time.Duration) error {
	_, _, _, _, _ = ctx, db, userID, now, every
	return errCalendarFeedsNotImplemented
}
