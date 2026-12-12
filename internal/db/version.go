package db

import (
	"context"
	"errors"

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
	panic("not implemented: task T1")
}
