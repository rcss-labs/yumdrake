//go:build integration

package db

import (
	"context"
	"io/fs"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
)

// The tokens that exist when token scopes arrive keep acting as their owners;
// tokens made afterwards are limited unless they ask for more.
func TestTokenScopesMigrationMarksExistingTokensFullAccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbURL := testdb.New(t)
	connConfig, err := pgx.ParseConfig(dbURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	sqlDB := stdlib.OpenDB(*connConfig)
	defer func() { _ = sqlDB.Close() }()
	migrations, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("sub: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations)
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	const before = 37 // the last migration before token scopes
	if _, err := provider.UpTo(ctx, before); err != nil {
		t.Fatalf("migrate to %d: %v", before, err)
	}
	var userID int64
	if err := sqlDB.QueryRowContext(ctx, `INSERT INTO users (email, source) VALUES ('old@example.com', 'local') RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	for _, hash := range []string{`\x01`, `\x02`} {
		if _, err := sqlDB.ExecContext(ctx, `INSERT INTO api_tokens (user_id, name, hash) VALUES ($1, 'old', $2)`, userID, hash); err != nil {
			t.Fatalf("insert token: %v", err)
		}
	}
	const tokenScopes = 38 // later migrations are not this test's business
	if _, err := provider.UpTo(ctx, tokenScopes); err != nil {
		t.Fatalf("migrate up: %v", err)
	}

	var full, readOnly int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE full_access), count(*) FILTER (WHERE read_only) FROM api_tokens`).Scan(&full, &readOnly); err != nil {
		t.Fatalf("read tokens: %v", err)
	}
	if full != 2 || readOnly != 0 {
		t.Errorf("after the migration full-access tokens = %d, read-only = %d; want every old token full access and none read-only", full, readOnly)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO api_tokens (user_id, name, hash) VALUES ($1, 'new', '\x03')`, userID); err != nil {
		t.Fatalf("insert new token: %v", err)
	}
	var newIsFull bool
	if err := sqlDB.QueryRowContext(ctx, `SELECT full_access FROM api_tokens WHERE name = 'new'`).Scan(&newIsFull); err != nil || newIsFull {
		t.Errorf("a token made after the migration is full access = %v (%v); want limited by default", newIsFull, err)
	}
	// Grants go with their token, and the same grant is stored once.
	var tokenID int64
	if err := sqlDB.QueryRowContext(ctx, `SELECT id FROM api_tokens WHERE name = 'new'`).Scan(&tokenID); err != nil {
		t.Fatalf("token id: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO api_token_grants (token_id, action, label) VALUES ($1, 'run', 'dev')`, tokenID); err != nil {
		t.Fatalf("insert grant: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO api_token_grants (token_id, action, label) VALUES ($1, 'run', 'dev')`, tokenID); err == nil {
		t.Errorf("the same token grant was stored twice")
	}
	// No list of action names lives in the schema: a build with one more action needs no migration.
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO api_token_grants (token_id, action) VALUES ($1, 'an_action_added_by_a_fork')`, tokenID); err != nil {
		t.Errorf("an action name unknown to this schema was refused: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = $1`, tokenID); err != nil {
		t.Fatalf("delete token: %v", err)
	}
	var left int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM api_token_grants`).Scan(&left); err != nil || left != 0 {
		t.Errorf("grants left after their token was deleted = %d, %v", left, err)
	}
	// And it goes down and up again.
	if _, err := provider.Down(ctx); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
