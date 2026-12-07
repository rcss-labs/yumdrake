//go:build integration || e2e

// Package migrateddb hands each integration test its own fully migrated
// PostgreSQL database without running the migrations per test: the schema is
// migrated once into a template database (named after the migrations'
// fingerprint, shared by every test package on the server) and each test gets a
// CREATE DATABASE ... TEMPLATE copy, which takes milliseconds instead of a
// full goose run.
package migrateddb

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
)

const databaseURLVar = "YUMDRAKE_TEST_DATABASE_URL"

var (
	templateOnce sync.Once
	templateName string
	templateErr  error
)

// New creates a uniquely named database holding the current schema, drops it
// (with FORCE) when the test ends and returns its URL. It is equivalent to
// testdb.New followed by db.Migrate.
func New(t *testing.T) string {
	t.Helper()
	adminURL := os.Getenv(databaseURLVar)
	if adminURL == "" {
		t.Fatalf("%s must be set for integration tests", databaseURLVar)
	}
	templateOnce.Do(func() { templateName, templateErr = ensureTemplate(context.Background(), adminURL) })
	if templateErr != nil {
		t.Fatalf("prepare migrated template database: %v", templateErr)
	}
	return testdb.NewFromTemplate(t, templateName)
}

// ensureTemplate creates the template database for the current migrations
// unless it exists. A cluster-wide advisory lock serialises test packages that
// start at the same time; the template is built under a temporary name and
// renamed only once fully migrated, so a crashed build is never cloned.
func ensureTemplate(ctx context.Context, adminURL string) (string, error) {
	fingerprint := db.MigrationsFingerprint()
	if fingerprint == "" {
		return "", fmt.Errorf("fingerprint the embedded migrations")
	}
	name := "yumdrake_template_" + fingerprint
	building := name + "_building"

	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return "", fmt.Errorf("connect to admin database: %w", err)
	}
	defer func() { _ = admin.Close(ctx) }()

	if _, err := admin.Exec(ctx, "SELECT pg_advisory_lock(hashtext($1))", name); err != nil {
		return "", fmt.Errorf("lock template build: %w", err)
	}
	defer func() { _, _ = admin.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtext($1))", name) }()

	var exists bool
	if err := admin.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists); err != nil {
		return "", fmt.Errorf("look up template database: %w", err)
	}
	if exists {
		return name, nil
	}

	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{building}.Sanitize()+" WITH (FORCE)"); err != nil {
		return "", fmt.Errorf("drop unfinished template database: %w", err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{building}.Sanitize()); err != nil {
		return "", fmt.Errorf("create template database: %w", err)
	}
	buildURL, err := url.Parse(adminURL)
	if err != nil {
		return "", fmt.Errorf("parse admin URL: %w", err)
	}
	buildURL.Path = "/" + building
	if err := db.Migrate(ctx, buildURL.String()); err != nil {
		return "", fmt.Errorf("migrate template database: %w", err)
	}
	if _, err := admin.Exec(ctx, "ALTER DATABASE "+pgx.Identifier{building}.Sanitize()+" RENAME TO "+pgx.Identifier{name}.Sanitize()); err != nil {
		return "", fmt.Errorf("publish template database: %w", err)
	}
	return name, nil
}
