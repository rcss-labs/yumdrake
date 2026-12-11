package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// assistantTokenActions are the four grants every assistant token carries, all
// without a scope: the token reads what its owner may read, and no more.
var assistantTokenActions = []string{"view_logs", "view_inventory", "view_audit", "use_assistant"}

// validRequestID reports whether id is a UUID, so a malformed id never reaches
// the database as a cast error.
func validRequestID(id string) bool {
	var u pgtype.UUID
	return u.Scan(id) == nil && u.Valid
}

// CreateAssistantToken stores the delegated token of one assistant request:
// name and kind "assistant", read-only, not full-access, with the four grants
// of assistantTokenActions. The token and its grants are written in one
// transaction (a savepoint inside the caller's). ErrInvalid for a requestID
// that is not a UUID, ErrDuplicate for a hash already stored, and
// ErrInvalidReference for an unknown user.
func CreateAssistantToken(ctx context.Context, db DBTX, userID int64, requestID string, hash []byte, expiresAt time.Time) (Token, error) {
	if !validRequestID(requestID) {
		return Token{}, fmt.Errorf("create assistant token: %w: request id is not a UUID", ErrInvalid)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return Token{}, fmt.Errorf("create assistant token: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	t, err := scanToken(tx.QueryRow(ctx,
		`INSERT INTO api_tokens (user_id, name, hash, expires_at, full_access, read_only, kind, assistant_request_id)
		 VALUES ($1, 'assistant', $2, $3, false, true, 'assistant', $4) RETURNING `+tokenColumns,
		userID, hash, dbTime(expiresAt), requestID))
	if err != nil {
		return Token{}, fmt.Errorf("create assistant token: %w", mapError(err))
	}
	grants := make([]Grant, 0, len(assistantTokenActions))
	for _, action := range assistantTokenActions {
		grants = append(grants, Grant{Action: action})
	}
	if err := insertTokenGrants(ctx, tx, t.ID, grants); err != nil {
		return Token{}, fmt.Errorf("create assistant token: %w", err)
	}
	if err := loadTokenGrants(ctx, tx, []*Token{&t}); err != nil {
		return Token{}, fmt.Errorf("create assistant token: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Token{}, fmt.Errorf("create assistant token: %w", err)
	}
	return t, nil
}

// RevokeAssistantTokens revokes the tokens of one assistant request that are
// not revoked yet and returns how many it revoked. A requestID that is not a
// UUID matches nothing.
func RevokeAssistantTokens(ctx context.Context, db DBTX, requestID string, at time.Time) (int64, error) {
	if !validRequestID(requestID) {
		return 0, nil
	}
	tag, err := db.Exec(ctx,
		"UPDATE api_tokens SET revoked_at = $2 WHERE kind = 'assistant' AND assistant_request_id = $1 AND revoked_at IS NULL",
		requestID, dbTime(at))
	if err != nil {
		return 0, fmt.Errorf("revoke assistant tokens: %w", mapError(err))
	}
	return tag.RowsAffected(), nil
}

// PurgeAssistantTokens deletes assistant tokens (and their grants, by cascade)
// that expired before expiredBefore. Personal tokens are never touched.
func PurgeAssistantTokens(ctx context.Context, db DBTX, expiredBefore time.Time) (int64, error) {
	tag, err := db.Exec(ctx, "DELETE FROM api_tokens WHERE kind = 'assistant' AND expires_at < $1", dbTime(expiredBefore))
	if err != nil {
		return 0, fmt.Errorf("purge assistant tokens: %w", mapError(err))
	}
	return tag.RowsAffected(), nil
}
