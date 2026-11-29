package store

import (
	"context"
	"fmt"
	"time"
)

// PutPasswordReset stores the hash of a reset token for the user, replacing any
// earlier one: a user has at most one link that works. createdBy is the admin
// who made it, or nil for the command line.
func PutPasswordReset(ctx context.Context, db DBTX, userID int64, hash []byte, createdBy *int64, createdAt, expiresAt time.Time) error {
	_, err := db.Exec(ctx, `
INSERT INTO password_resets (user_id, token_hash, created_by, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id) DO UPDATE
SET token_hash = EXCLUDED.token_hash, created_by = EXCLUDED.created_by,
    created_at = EXCLUDED.created_at, expires_at = EXCLUDED.expires_at`,
		userID, hash, createdBy, dbTime(createdAt), dbTime(expiresAt))
	if err != nil {
		return fmt.Errorf("put password reset: %w", mapError(err))
	}
	return nil
}

// ConsumePasswordReset deletes the reset that matches hash and has not expired
// and returns its user. It is one statement, so of two concurrent redeems of
// one token exactly one gets the row. No match is ErrNotFound.
func ConsumePasswordReset(ctx context.Context, db DBTX, hash []byte, now time.Time) (userID int64, err error) {
	err = db.QueryRow(ctx,
		`DELETE FROM password_resets WHERE token_hash = $1 AND expires_at > $2 RETURNING user_id`,
		hash, dbTime(now)).Scan(&userID)
	if err != nil {
		return 0, fmt.Errorf("consume password reset: %w", mapError(err))
	}
	return userID, nil
}
