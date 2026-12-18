package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// SnykConnection is the row of snyk_connection, without its token. TokenHint
// is the last four characters of the token, for a masked display.
type SnykConnection struct {
	Region    string
	OrgID     string
	TokenHint string
	Version   int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

const snykColumns = `region, org_id, token_hint, version, created_at, updated_at`

func scanSnykConnection(row interface{ Scan(...any) error }, extra ...any) (SnykConnection, error) {
	var c SnykConnection
	dest := append([]any{&c.Region, &c.OrgID, &c.TokenHint, &c.Version, &c.CreatedAt, &c.UpdatedAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		return SnykConnection{}, err
	}
	return c, nil
}

// GetSnykConnection returns the connection without its token, or ErrNotFound.
func GetSnykConnection(ctx context.Context, db DBTX) (SnykConnection, error) {
	c, err := scanSnykConnection(db.QueryRow(ctx, "SELECT "+snykColumns+" FROM snyk_connection WHERE id"))
	if err != nil {
		return SnykConnection{}, fmt.Errorf("get snyk connection: %w", mapError(err))
	}
	return c, nil
}

// GetSnykConnectionWithToken returns the connection and its encrypted token,
// or ErrNotFound.
func GetSnykConnectionWithToken(ctx context.Context, db DBTX) (SnykConnection, []byte, error) {
	var ciphertext []byte
	c, err := scanSnykConnection(db.QueryRow(ctx,
		"SELECT "+snykColumns+", token_ciphertext FROM snyk_connection WHERE id"), &ciphertext)
	if err != nil {
		return SnykConnection{}, nil, fmt.Errorf("get snyk connection: %w", mapError(err))
	}
	return c, ciphertext, nil
}

// SaveSnykConnection creates the connection when expectedVersion is 0, and
// otherwise updates it, provided its version is still expectedVersion. The
// token is stored (with its hint) only when token.Set; creating needs one. It
// returns ErrDuplicate when a connection exists already, ErrStale when the
// version differs, ErrNotFound when there is none, and ErrInvalid for a value
// the table refuses.
func SaveSnykConnection(ctx context.Context, db DBTX, c SnykConnection, expectedVersion int64, token SecretChange) (SnykConnection, error) {
	if expectedVersion == 0 {
		if !token.Set {
			return SnykConnection{}, fmt.Errorf("save snyk connection: a new connection needs a token: %w", ErrInvalid)
		}
		created, err := scanSnykConnection(db.QueryRow(ctx,
			`INSERT INTO snyk_connection (id, region, org_id, token_ciphertext, token_hint)
			 VALUES (true, $1, $2, $3, $4) RETURNING `+snykColumns,
			c.Region, c.OrgID, token.Ciphertext, c.TokenHint))
		if err != nil {
			return SnykConnection{}, fmt.Errorf("create snyk connection: %w", mapError(err))
		}
		return created, nil
	}

	stmt := `UPDATE snyk_connection SET region = $1, org_id = $2, version = version + 1, updated_at = now()
		WHERE id AND version = $3 RETURNING `
	args := []any{c.Region, c.OrgID, expectedVersion}
	if token.Set {
		stmt = `UPDATE snyk_connection SET region = $1, org_id = $2, token_ciphertext = $4, token_hint = $5,
			version = version + 1, updated_at = now() WHERE id AND version = $3 RETURNING `
		args = append(args, token.Ciphertext, c.TokenHint)
	}
	updated, err := scanSnykConnection(db.QueryRow(ctx, stmt+snykColumns, args...))
	if err == nil {
		return updated, nil
	}
	err = mapError(err)
	if !errors.Is(err, ErrNotFound) {
		return SnykConnection{}, fmt.Errorf("update snyk connection: %w", err)
	}
	if _, err := snykVersion(ctx, db); err != nil {
		return SnykConnection{}, fmt.Errorf("update snyk connection: %w", err)
	}
	return SnykConnection{}, fmt.Errorf("update snyk connection: %w", ErrStale)
}

// DeleteSnykConnection removes the connection, provided its version is still
// expectedVersion. It returns ErrNotFound or ErrStale.
func DeleteSnykConnection(ctx context.Context, db DBTX, expectedVersion int64) error {
	tag, err := db.Exec(ctx, "DELETE FROM snyk_connection WHERE id AND version = $1", expectedVersion)
	if err != nil {
		return fmt.Errorf("delete snyk connection: %w", mapError(err))
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	if _, err := snykVersion(ctx, db); err != nil {
		return fmt.Errorf("delete snyk connection: %w", err)
	}
	return fmt.Errorf("delete snyk connection: %w", ErrStale)
}

// snykVersion returns the current version of the connection, or ErrNotFound
// when there is none. It tells a stale write apart from a missing row.
func snykVersion(ctx context.Context, db DBTX) (int64, error) {
	var version int64
	if err := db.QueryRow(ctx, "SELECT version FROM snyk_connection WHERE id").Scan(&version); err != nil {
		return 0, mapError(err)
	}
	return version, nil
}
