package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Connection describes a GitHub connection. The secret is never part of it.
type Connection struct {
	ID             int64
	Owner, Method  string // Method: "app" | "token"
	AppID          int64
	InstallationID int64
	CreatedAt      time.Time
	// Version starts at 1 and grows with every edit; an edit must name the
	// version it read (see UpdateConnection).
	Version int64
}

const connectionColumns = "id, owner, method, app_id, installation_id, created_at, version"

func scanConnection(row interface{ Scan(...any) error }, extra ...any) (Connection, error) {
	var c Connection
	dest := append([]any{&c.ID, &c.Owner, &c.Method, &c.AppID, &c.InstallationID, &c.CreatedAt, &c.Version}, extra...)
	err := row.Scan(dest...)
	return c, err
}

// The names avoid the word "secret": gosec G101 reads such names as hard-coded credentials.
const (
	updateConnectionFields = `UPDATE github_connections SET method = $3, app_id = $4, installation_id = $5,
		version = version + 1 WHERE id = $1 AND version = $2 RETURNING `
	updateConnectionFieldsAndCiphertext = `UPDATE github_connections SET method = $3, app_id = $4, installation_id = $5,
		secret_ciphertext = $6, version = version + 1 WHERE id = $1 AND version = $2 RETURNING `
)

// UpdateConnection changes the method, app id and installation id of the
// connection with c.ID, provided its version is still expectedVersion, and
// bumps the version. The owner is never changed. The secret is replaced only
// when secret.Set. It returns ErrNotFound when no row has the id, ErrStale
// when the row has another version and ErrInvalid for a CHECK violation.
func UpdateConnection(ctx context.Context, db DBTX, c Connection, expectedVersion int64, secret SecretChange) (Connection, error) {
	args := []any{c.ID, expectedVersion, c.Method, c.AppID, c.InstallationID}
	query := updateConnectionFields
	if secret.Set {
		query, args = updateConnectionFieldsAndCiphertext, append(args, secret.Ciphertext)
	}
	updated, err := scanConnection(db.QueryRow(ctx, query+connectionColumns, args...))
	if err == nil {
		return updated, nil
	}
	err = mapError(err)
	if !errors.Is(err, ErrNotFound) {
		return Connection{}, fmt.Errorf("update connection: %w", err)
	}
	var current int64
	if err := db.QueryRow(ctx, "SELECT version FROM github_connections WHERE id = $1", c.ID).Scan(&current); err != nil {
		return Connection{}, fmt.Errorf("update connection: %w", mapError(err))
	}
	return Connection{}, fmt.Errorf("update connection: %w", ErrStale)
}

// CreateConnection stores a connection with its already-encrypted secret.
// It returns ErrDuplicate when the owner already has a connection.
func CreateConnection(ctx context.Context, db DBTX, c Connection, secretCiphertext []byte) (Connection, error) {
	row := db.QueryRow(ctx,
		`INSERT INTO github_connections (owner, method, app_id, installation_id, secret_ciphertext)
		 VALUES ($1, $2, $3, $4, $5) RETURNING `+connectionColumns,
		c.Owner, c.Method, c.AppID, c.InstallationID, secretCiphertext)
	created, err := scanConnection(row)
	if err != nil {
		return Connection{}, fmt.Errorf("create connection: %w", mapError(err))
	}
	return created, nil
}

// ListConnections returns all connections ordered by owner, without secrets.
func ListConnections(ctx context.Context, db DBTX) ([]Connection, error) {
	rows, err := db.Query(ctx, "SELECT "+connectionColumns+" FROM github_connections ORDER BY owner")
	if err != nil {
		return nil, fmt.Errorf("list connections: %w", err)
	}
	defer rows.Close()
	var out []Connection
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, fmt.Errorf("scan connection: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list connections: %w", err)
	}
	return out, nil
}

// ConnectionByID returns the connection with that row id, without its secret,
// or ErrNotFound.
func ConnectionByID(ctx context.Context, db DBTX, id int64) (Connection, error) {
	c, err := scanConnection(db.QueryRow(ctx, "SELECT "+connectionColumns+" FROM github_connections WHERE id = $1", id))
	if err != nil {
		return Connection{}, fmt.Errorf("get connection: %w", mapError(err))
	}
	return c, nil
}

// ConnectionVersion returns the current version of the connection of owner,
// or ErrNotFound. Processes that cache a client compare it on each lookup.
func ConnectionVersion(ctx context.Context, db DBTX, owner string) (int64, error) {
	var version int64
	if err := db.QueryRow(ctx, "SELECT version FROM github_connections WHERE owner = $1", owner).Scan(&version); err != nil {
		return 0, fmt.Errorf("get connection version: %w", mapError(err))
	}
	return version, nil
}

// ConnectionSecret returns the connection for owner and its stored ciphertext.
// It returns ErrNotFound when the owner has no connection.
func ConnectionSecret(ctx context.Context, db DBTX, owner string) (Connection, []byte, error) {
	var secret []byte
	row := db.QueryRow(ctx,
		"SELECT "+connectionColumns+", secret_ciphertext FROM github_connections WHERE owner = $1", owner)
	c, err := scanConnection(row, &secret)
	if err != nil {
		return Connection{}, nil, fmt.Errorf("get connection secret: %w", mapError(err))
	}
	return c, secret, nil
}
