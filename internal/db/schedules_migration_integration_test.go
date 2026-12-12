//go:build integration

package db

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
)

// metricTotalsVersion is the version of 00040_metric_totals.sql.
const metricTotalsVersion = 40

func TestSchedulesMigrationGoesDownAndUpAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbURL := testdb.New(t)
	if err := Migrate(ctx, dbURL); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	pool, err := Open(ctx, dbURL)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer pool.Close()
	var groupID int64
	if err := pool.QueryRow(ctx, "INSERT INTO groups (name) VALUES ('g') RETURNING id").Scan(&groupID); err != nil {
		t.Fatalf("insert group: %v", err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action, label) VALUES ($1, 'manage_schedules', 'dev')", groupID); err != nil {
		t.Fatalf("a manage_schedules grant scoped by label: %v", err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action) VALUES ($1, 'manage_schedules')", groupID); err != nil {
		t.Fatalf("an unscoped manage_schedules grant: %v", err)
	}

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
	var columnLeft bool
	if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action) VALUES ($1, 'view_inventory')", groupID); err != nil {
		t.Fatalf("a view_inventory grant: %v", err)
	}
	// Down to the metric totals schema first, so a newer migration needs no step here.
	if _, err := provider.DownTo(ctx, metricTotalsVersion); err != nil {
		t.Fatalf("down to metric totals: %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the metric totals migration
		t.Fatalf("down (metric totals): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the assistant migration
		t.Fatalf("down (assistant): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the token scopes migration
		t.Fatalf("down (token scopes): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the step batch migration
		t.Fatalf("down (step batch): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the requires_met migration
		t.Fatalf("down (requires_met): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the run-job migration
		t.Fatalf("down (run-job): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the step allow_failure migration
		t.Fatalf("down (step allow_failure): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the on_success migration
		t.Fatalf("down (on_success): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the triggers migration
		t.Fatalf("down (triggers): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the on_failure migration
		t.Fatalf("down (on_failure): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the leg outputs migration
		t.Fatalf("down (leg outputs): %v", err)
	}
	if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'legs' AND column_name = 'outputs')").Scan(&columnLeft); err != nil || columnLeft {
		t.Fatalf("legs.outputs after down: exists=%v err=%v", columnLeft, err)
	}
	if _, err := provider.Down(ctx); err != nil { // the run inputs migration
		t.Fatalf("down (run inputs): %v", err)
	}
	if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE column_name = 'inputs' AND table_name IN ('runs', 'schedules'))").Scan(&columnLeft); err != nil || columnLeft {
		t.Fatalf("inputs columns after down: exists=%v err=%v", columnLeft, err)
	}
	if _, err := provider.Down(ctx); err != nil { // the step retry migration
		t.Fatalf("down (step retry): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the skipped steps of a run
		t.Fatalf("down (skipped steps): %v", err)
	}
	if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'runs' AND column_name = 'skipped_steps')").Scan(&columnLeft); err != nil || columnLeft {
		t.Fatalf("runs.skipped_steps after down: exists=%v err=%v", columnLeft, err)
	}
	if _, err := provider.Down(ctx); err != nil { // the inventory and secrets grants migration
		t.Fatalf("down (inventory and secrets grants): %v", err)
	}
	var viewGrantsLeft int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM grants WHERE action = 'view_inventory'").Scan(&viewGrantsLeft); err != nil || viewGrantsLeft != 0 {
		t.Fatalf("view_inventory grants after down = %d, %v", viewGrantsLeft, err)
	}
	if _, err := provider.Down(ctx); err != nil { // the schedules one
		t.Fatalf("down: %v", err)
	}
	var tableLeft bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass('public.schedules') IS NOT NULL").Scan(&tableLeft); err != nil || tableLeft {
		t.Fatalf("schedules table after down: exists=%v err=%v", tableLeft, err)
	}
	var grantsLeft int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM grants WHERE action = 'manage_schedules'").Scan(&grantsLeft); err != nil || grantsLeft != 0 {
		t.Fatalf("manage_schedules grants after down = %d, %v", grantsLeft, err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action) VALUES ($1, 'manage_schedules')", groupID); err != nil {
		t.Fatalf("grant after up again: %v", err)
	}
}

// The triggers migration adds its value next to on_failure's and, going down,
// takes only its own away: runs started by on_failure stay valid.
func TestTriggersMigrationKeepsOnFailureInTheViaConstraint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbURL := testdb.New(t)
	if err := Migrate(ctx, dbURL); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	pool, err := Open(ctx, dbURL)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer pool.Close()
	via := func() string {
		var def string
		if err := pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'runs_via_check' AND conrelid = 'runs'::regclass`).Scan(&def); err != nil {
			t.Fatalf("read constraint: %v", err)
		}
		return def
	}
	for _, want := range []string{"'web'", "'cli'", "'schedule'", "'on_failure'", "'trigger'", "'run-job'"} {
		if !strings.Contains(via(), want) {
			t.Errorf("runs_via_check = %s, lacks %s", via(), want)
		}
	}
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
	// Down to the metric totals schema first, so a newer migration needs no step here.
	if _, err := provider.DownTo(ctx, metricTotalsVersion); err != nil {
		t.Fatalf("down to metric totals: %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the metric totals migration
		t.Fatalf("down (metric totals): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the assistant migration
		t.Fatalf("down (assistant): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the token scopes migration
		t.Fatalf("down (token scopes): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the step batch migration
		t.Fatalf("down (step batch): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the requires_met migration
		t.Fatalf("down (requires_met): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the run-job migration
		t.Fatalf("down (run-job): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the step allow_failure migration
		t.Fatalf("down (step allow_failure): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the on_success migration
		t.Fatalf("down (on_success): %v", err)
	}
	if _, err := provider.Down(ctx); err != nil { // the triggers migration
		t.Fatalf("down: %v", err)
	}
	if got := via(); !strings.Contains(got, "'on_failure'") || strings.Contains(got, "'trigger'") {
		t.Errorf("after the triggers migration went down, runs_via_check = %s; want on_failure kept and trigger gone", got)
	}
}
