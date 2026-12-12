package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ErrNoVersionTable means the database has no goose_db_version table: it was
// never migrated, or the restore did not bring the table back.
var ErrNoVersionTable = errors.New("the database has no goose_db_version table")

// RowQuerier is the part of a pool, connection or transaction CurrentVersion needs.
type RowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// CurrentVersion returns the highest migration version recorded in the
// database's goose_db_version table (0 when the table has no applied rows),
// or ErrNoVersionTable.
func CurrentVersion(ctx context.Context, q RowQuerier) (int64, error) {
	var exists bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('public.goose_db_version') IS NOT NULL`).Scan(&exists); err != nil {
		return 0, fmt.Errorf("look for goose_db_version: %w", err)
	}
	if !exists {
		return 0, ErrNoVersionTable
	}
	var version int64
	if err := q.QueryRow(ctx, `SELECT COALESCE(max(version_id), 0) FROM public.goose_db_version WHERE is_applied`).Scan(&version); err != nil {
		return 0, fmt.Errorf("read goose_db_version: %w", err)
	}
	return version, nil
}
