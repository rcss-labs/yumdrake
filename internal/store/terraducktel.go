package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// TerraDuckTelConnection is one row of terraducktel_connections, without its
// key. KeyHint is the last four characters of the key, for a masked display.
type TerraDuckTelConnection struct {
	ID              int64
	Name            string
	URL             string
	KeyHint         string
	AllowedLabels   []string
	PlanTimeout     time.Duration // whole seconds
	ApprovalTimeout time.Duration
	ApplyTimeout    time.Duration
	Version         int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

const terraDuckTelColumns = `id, name, url, key_hint, allowed_labels, plan_timeout_seconds,
	approval_timeout_seconds, apply_timeout_seconds, version, created_at, updated_at`

func scanTerraDuckTelConnection(row interface{ Scan(...any) error }, extra ...any) (TerraDuckTelConnection, error) {
	var (
		c                         TerraDuckTelConnection
		plan, approval, applyWait int32
	)
	dest := append([]any{&c.ID, &c.Name, &c.URL, &c.KeyHint, &c.AllowedLabels, &plan, &approval, &applyWait,
		&c.Version, &c.CreatedAt, &c.UpdatedAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		return TerraDuckTelConnection{}, err
	}
	c.PlanTimeout = time.Duration(plan) * time.Second
	c.ApprovalTimeout = time.Duration(approval) * time.Second
	c.ApplyTimeout = time.Duration(applyWait) * time.Second
	if c.AllowedLabels == nil {
		c.AllowedLabels = []string{}
	}
	return c, nil
}

func seconds(d time.Duration) int64 { return int64(d / time.Second) }

// CreateTerraDuckTelConnection stores a connection with its already-encrypted
// key; c.KeyHint is the masked tail shown to administrators. It returns
// ErrDuplicate when the name is taken.
func CreateTerraDuckTelConnection(ctx context.Context, db DBTX, c TerraDuckTelConnection, keyCiphertext []byte) (TerraDuckTelConnection, error) {
	labels := c.AllowedLabels
	if labels == nil {
		labels = []string{}
	}
	row := db.QueryRow(ctx,
		`INSERT INTO terraducktel_connections (name, url, key_ciphertext, key_hint, allowed_labels,
			plan_timeout_seconds, approval_timeout_seconds, apply_timeout_seconds)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING `+terraDuckTelColumns,
		c.Name, c.URL, keyCiphertext, c.KeyHint, labels, seconds(c.PlanTimeout), seconds(c.ApprovalTimeout), seconds(c.ApplyTimeout))
	created, err := scanTerraDuckTelConnection(row)
	if err != nil {
		return TerraDuckTelConnection{}, fmt.Errorf("create terraducktel connection: %w", mapError(err))
	}
	return created, nil
}

const (
	updateTerraDuckTelFields = `UPDATE terraducktel_connections SET url = $3, allowed_labels = $4,
		plan_timeout_seconds = $5, approval_timeout_seconds = $6, apply_timeout_seconds = $7,
		version = version + 1, updated_at = now() WHERE id = $1 AND version = $2 RETURNING `
	updateTerraDuckTelFieldsAndKey = `UPDATE terraducktel_connections SET url = $3, allowed_labels = $4,
		plan_timeout_seconds = $5, approval_timeout_seconds = $6, apply_timeout_seconds = $7,
		key_ciphertext = $8, key_hint = $9, version = version + 1, updated_at = now()
		WHERE id = $1 AND version = $2 RETURNING `
)

// UpdateTerraDuckTelConnection changes the url, labels and timeouts of the
// connection with c.ID, provided its version is still expectedVersion, and
// bumps the version. The name never changes. The key (and c.KeyHint) is
// replaced only when key.Set. It returns ErrNotFound, ErrStale or ErrInvalid.
func UpdateTerraDuckTelConnection(ctx context.Context, db DBTX, c TerraDuckTelConnection, expectedVersion int64, key SecretChange) (TerraDuckTelConnection, error) {
	labels := c.AllowedLabels
	if labels == nil {
		labels = []string{}
	}
	args := []any{c.ID, expectedVersion, c.URL, labels, seconds(c.PlanTimeout), seconds(c.ApprovalTimeout), seconds(c.ApplyTimeout)}
	query := updateTerraDuckTelFields
	if key.Set {
		query, args = updateTerraDuckTelFieldsAndKey, append(args, key.Ciphertext, c.KeyHint)
	}
	updated, err := scanTerraDuckTelConnection(db.QueryRow(ctx, query+terraDuckTelColumns, args...))
	if err == nil {
		return updated, nil
	}
	err = mapError(err)
	if !errors.Is(err, ErrNotFound) {
		return TerraDuckTelConnection{}, fmt.Errorf("update terraducktel connection: %w", err)
	}
	var current int64
	if err := db.QueryRow(ctx, "SELECT version FROM terraducktel_connections WHERE id = $1", c.ID).Scan(&current); err != nil {
		return TerraDuckTelConnection{}, fmt.Errorf("update terraducktel connection: %w", mapError(err))
	}
	return TerraDuckTelConnection{}, fmt.Errorf("update terraducktel connection: %w", ErrStale)
}

// DeleteTerraDuckTelConnection removes the connection, provided its version is
// still expectedVersion. It returns ErrNotFound or ErrStale.
func DeleteTerraDuckTelConnection(ctx context.Context, db DBTX, id, expectedVersion int64) error {
	tag, err := db.Exec(ctx, "DELETE FROM terraducktel_connections WHERE id = $1 AND version = $2", id, expectedVersion)
	if err != nil {
		return fmt.Errorf("delete terraducktel connection: %w", mapError(err))
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var current int64
	if err := db.QueryRow(ctx, "SELECT version FROM terraducktel_connections WHERE id = $1", id).Scan(&current); err != nil {
		return fmt.Errorf("delete terraducktel connection: %w", mapError(err))
	}
	return fmt.Errorf("delete terraducktel connection: %w", ErrStale)
}

// ListTerraDuckTelConnections returns all connections by name, without keys.
func ListTerraDuckTelConnections(ctx context.Context, db DBTX) ([]TerraDuckTelConnection, error) {
	rows, err := db.Query(ctx, "SELECT "+terraDuckTelColumns+" FROM terraducktel_connections ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("list terraducktel connections: %w", err)
	}
	defer rows.Close()
	out := []TerraDuckTelConnection{}
	for rows.Next() {
		c, err := scanTerraDuckTelConnection(rows)
		if err != nil {
			return nil, fmt.Errorf("scan terraducktel connection: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list terraducktel connections: %w", err)
	}
	return out, nil
}

// TerraDuckTelConnectionByID returns the connection, without its key, or ErrNotFound.
func TerraDuckTelConnectionByID(ctx context.Context, db DBTX, id int64) (TerraDuckTelConnection, error) {
	c, err := scanTerraDuckTelConnection(db.QueryRow(ctx,
		"SELECT "+terraDuckTelColumns+" FROM terraducktel_connections WHERE id = $1", id))
	if err != nil {
		return TerraDuckTelConnection{}, fmt.Errorf("get terraducktel connection: %w", mapError(err))
	}
	return c, nil
}

// TerraDuckTelConnectionByName returns the connection and its encrypted key,
// or ErrNotFound.
func TerraDuckTelConnectionByName(ctx context.Context, db DBTX, name string) (TerraDuckTelConnection, []byte, error) {
	var ciphertext []byte
	c, err := scanTerraDuckTelConnection(db.QueryRow(ctx,
		"SELECT "+terraDuckTelColumns+", key_ciphertext FROM terraducktel_connections WHERE name = $1", name), &ciphertext)
	if err != nil {
		return TerraDuckTelConnection{}, nil, fmt.Errorf("get terraducktel connection: %w", mapError(err))
	}
	return c, ciphertext, nil
}

// TerraDuckTelConnectionKeyByID returns the encrypted key of the connection,
// or ErrNotFound. The admin test button uses it.
func TerraDuckTelConnectionKeyByID(ctx context.Context, db DBTX, id int64) ([]byte, error) {
	var ciphertext []byte
	if err := db.QueryRow(ctx, "SELECT key_ciphertext FROM terraducktel_connections WHERE id = $1", id).Scan(&ciphertext); err != nil {
		return nil, fmt.Errorf("get terraducktel connection key: %w", mapError(err))
	}
	return ciphertext, nil
}
