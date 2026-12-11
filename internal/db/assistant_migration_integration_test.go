//go:build integration

package db

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
)

const (
	beforeAssistant = 38 // the last migration before the assistant one
	assistantSchema = 39 // the assistant migration (00039_assistant.sql)
	checkViolation  = "23514"
)

func newMigrationProvider(t *testing.T, dbURL string) *goose.Provider {
	t.Helper()
	connConfig, err := pgx.ParseConfig(dbURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	sqlDB := stdlib.OpenDB(*connConfig)
	t.Cleanup(func() { _ = sqlDB.Close() })
	migrations, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("sub: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations)
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	return provider
}

func openOwnerConn(t *testing.T, dbURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// connectAsRole connects as the database owner and switches to role, so every
// statement runs with that role's privileges.
func connectAsRole(t *testing.T, dbURL, role string) *pgx.Conn {
	t.Helper()
	conn := openOwnerConn(t, dbURL)
	if _, err := conn.Exec(context.Background(), "SET ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatalf("set role %s: %v", role, err)
	}
	return conn
}

func wantSQLState(t *testing.T, err error, code, what string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Errorf("%s: err = %v, want SQLSTATE %s", what, err, code)
	}
}

func TestTokenKindDefaultsToPersonal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbURL := testdb.New(t)
	provider := newMigrationProvider(t, dbURL)
	if _, err := provider.UpTo(ctx, beforeAssistant); err != nil {
		t.Fatalf("migrate to %d: %v", beforeAssistant, err)
	}
	conn := openOwnerConn(t, dbURL)
	var userID int64
	if err := conn.QueryRow(ctx, `INSERT INTO users (email, source) VALUES ('old@example.test', 'local') RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO api_tokens (user_id, name, hash) VALUES ($1, 'old', '\x01')`, userID); err != nil {
		t.Fatalf("insert token before the migration: %v", err)
	}
	if _, err := provider.UpTo(ctx, assistantSchema); err != nil {
		t.Fatalf("migrate to %d: %v", assistantSchema, err)
	}

	var kind string
	if err := conn.QueryRow(ctx, `SELECT kind FROM api_tokens WHERE name = 'old'`).Scan(&kind); err != nil || kind != "personal" {
		t.Errorf("kind of a token made before the migration = %q, %v; want personal", kind, err)
	}
	_, err := conn.Exec(ctx, `INSERT INTO api_tokens (user_id, name, hash, kind) VALUES ($1, 'bad', '\x02', 'other')`, userID)
	wantSQLState(t, err, checkViolation, "token with kind other")
}

func TestRunsViaAcceptsAssistantAndDownMapsItToWeb(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbURL := testdb.New(t)
	if err := Migrate(ctx, dbURL); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	conn := openOwnerConn(t, dbURL)

	var userID, folderID, sourceID, snapshotID int64
	if err := conn.QueryRow(ctx, `INSERT INTO users (email, source) VALUES ('run@example.test', 'local') RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if err := conn.QueryRow(ctx, `INSERT INTO folders (name) VALUES ('assistant') RETURNING id`).Scan(&folderID); err != nil {
		t.Fatalf("insert folder: %v", err)
	}
	if err := conn.QueryRow(ctx, `INSERT INTO job_sources (folder_id, repo, branch, path) VALUES ($1, 'acme/jobs', 'main', 'deploy.yaml') RETURNING id`, folderID).Scan(&sourceID); err != nil {
		t.Fatalf("insert job source: %v", err)
	}
	if err := conn.QueryRow(ctx, `INSERT INTO inventory_snapshots (commit_sha, inventory, active, activated_at) VALUES ('inv1', '{}', true, now()) RETURNING id`).Scan(&snapshotID); err != nil {
		t.Fatalf("insert inventory snapshot: %v", err)
	}
	var runID int64
	if err := conn.QueryRow(ctx, `INSERT INTO runs (kind, job_source_id, job_id, job_snapshot, inventory_snapshot_id, folder_id, selection, state, requested_by, via)
		VALUES ('deploy', $1, 'deploy-api', '{}', $2, $3, '{}', 'running', $4, 'assistant') RETURNING id`,
		sourceID, snapshotID, folderID, userID).Scan(&runID); err != nil {
		t.Fatalf("insert run with via assistant: %v", err)
	}

	provider := newMigrationProvider(t, dbURL)
	if _, err := provider.DownTo(ctx, assistantSchema-1); err != nil {
		t.Fatalf("down past %d: %v", assistantSchema, err)
	}
	var via string
	if err := conn.QueryRow(ctx, `SELECT via FROM runs WHERE id = $1`, runID).Scan(&via); err != nil || via != "web" {
		t.Errorf("via of the assistant run after down = %q, %v; want web", via, err)
	}
}

func TestAssistantRoleCannotTouchPublic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbURL := testdb.New(t)
	if err := Migrate(ctx, dbURL); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	var tables []string
	rows, err := openOwnerConn(t, dbURL).Query(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 {
		t.Fatal("no tables in public")
	}

	assistant := connectAsRole(t, dbURL, "yumdrake_assistant")
	for _, table := range tables {
		var n int
		err := assistant.QueryRow(ctx, `SELECT count(*) FROM public.`+pgx.Identifier{table}.Sanitize()).Scan(&n)
		wantSQLState(t, err, "42501", "assistant selecting from "+table)
	}
	_, err = assistant.Exec(ctx, `INSERT INTO audit_log (at, action) VALUES (now(), 'assistant.test')`)
	wantSQLState(t, err, "42501", "assistant inserting into audit_log")
	if _, err := assistant.Exec(ctx, `CREATE TABLE assistant.probe (x int)`); err != nil {
		t.Errorf("assistant creating assistant.probe: %v", err)
	}
}

func TestOtherRolesCannotTouchTheAssistantSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbURL := testdb.New(t)
	if err := Migrate(ctx, dbURL); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err := connectAsRole(t, dbURL, "yumdrake_assistant").Exec(ctx, `CREATE TABLE assistant.probe (x int)`); err != nil {
		t.Fatalf("assistant creating assistant.probe: %v", err)
	}
	for _, role := range []string{"yumdrake_orchestrator", "yumdrake_runner"} {
		conn := connectAsRole(t, dbURL, role)
		var n int
		err := conn.QueryRow(ctx, `SELECT count(*) FROM assistant.probe`).Scan(&n)
		wantSQLState(t, err, "42501", role+" selecting from assistant.probe")
	}
}

func TestOrchestratorRoleUsesTheNewTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbURL := testdb.New(t)
	if err := Migrate(ctx, dbURL); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	orchestrator := connectAsRole(t, dbURL, "yumdrake_orchestrator")

	var requestID string
	if err := orchestrator.QueryRow(ctx, `INSERT INTO assistant_requests (id, user_id, started_at, task, provider, model)
		VALUES (gen_random_uuid(), 1, now(), 'explain', 'bedrock', 'anthropic.claude-haiku-5-5') RETURNING id::text`).Scan(&requestID); err != nil {
		t.Fatalf("insert assistant request: %v", err)
	}
	var cardID string
	if err := orchestrator.QueryRow(ctx, `INSERT INTO assistant_cards (id, request_id, user_id, kind, created_at)
		VALUES (gen_random_uuid(), $1, 1, 'run', now()) RETURNING id::text`, requestID).Scan(&cardID); err != nil {
		t.Fatalf("insert assistant card: %v", err)
	}
	if tag, err := orchestrator.Exec(ctx, `DELETE FROM assistant_cards WHERE id = $1`, cardID); err != nil || tag.RowsAffected() != 1 {
		t.Errorf("delete assistant card: rows = %d, %v; want 1", tag.RowsAffected(), err)
	}
	if tag, err := orchestrator.Exec(ctx, `DELETE FROM assistant_requests WHERE id = $1`, requestID); err != nil || tag.RowsAffected() != 1 {
		t.Errorf("delete assistant request: rows = %d, %v; want 1", tag.RowsAffected(), err)
	}
}
