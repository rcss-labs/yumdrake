//go:build integration

package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestMigrateAsNonSuperuser migrates the way a managed database (Amazon RDS,
// Cloud SQL) does: as a role with CREATEROLE but not SUPERUSER that owns the
// database. Since PostgreSQL 16 such a role cannot SET ROLE to the roles it
// creates unless it grants itself membership, so a migration that hands an
// object to another role fails there while passing as a superuser.
func TestMigrateAsNonSuperuser(t *testing.T) {
	ctx := context.Background()
	adminURL := os.Getenv("YUMDRAKE_TEST_DATABASE_URL")
	if adminURL == "" {
		t.Fatal("YUMDRAKE_TEST_DATABASE_URL must be set for integration tests")
	}
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect as admin: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })

	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	name := "yumdrake_nonsuper_" + hex.EncodeToString(suffix)
	password := hex.EncodeToString(suffix) + "-pw"
	role := pgx.Identifier{name}.Sanitize()

	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN NOSUPERUSER CREATEROLE PASSWORD '"+password+"'"); err != nil {
		t.Fatalf("create migrating role: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+role+" OWNER "+role); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, adminURL)
		if err != nil {
			t.Errorf("connect to clean up: %v", err)
			return
		}
		defer func() { _ = conn.Close(ctx) }()
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+role+" WITH (FORCE)"); err != nil {
			t.Errorf("drop database: %v", err)
		}
		// Roles the migrations created keep grants from this role; hand them back first.
		if _, err := conn.Exec(ctx, "DROP OWNED BY "+role); err != nil {
			t.Errorf("drop owned: %v", err)
		}
		if _, err := conn.Exec(ctx, "DROP ROLE IF EXISTS "+role); err != nil {
			t.Errorf("drop role: %v", err)
		}
	})

	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(name, password)
	u.Path = "/" + name
	if err := Migrate(ctx, u.String()); err != nil {
		t.Fatalf("Migrate as a non-superuser: %v", err)
	}

	var superuser bool
	if err := admin.QueryRow(ctx, "SELECT rolsuper FROM pg_roles WHERE rolname = $1", name).Scan(&superuser); err != nil || superuser {
		t.Fatalf("the migrating role must not be a superuser (superuser=%v, err=%v)", superuser, err)
	}
}
