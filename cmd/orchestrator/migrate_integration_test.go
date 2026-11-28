//go:build integration

package main

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
	"github.com/rcss-labs/yumdrake/internal/testutil/testroles"
)

func runMigrate(t *testing.T, env map[string]string, args ...string) adminRun {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), append([]string{"yumdrake-orchestrator", "migrate"}, args...), envFrom(env), nil, &stdout, &stderr)
	return adminRun{code, stdout.String(), stderr.String()}
}

func connectAs(t *testing.T, rawURL, user, password string) error {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(user, password)
	conn, err := pgx.Connect(context.Background(), u.String())
	if err != nil {
		return err
	}
	return conn.Close(context.Background())
}

func TestMigrateSubcommandAppliesSchemaAndSetsRolePasswords(t *testing.T) {
	ownerURL := testdb.New(t)
	env := baseEnv(t, ownerURL, freeAddr(t))
	env["YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD"] = testroles.Password
	env["YUMDRAKE_RUNNER_DATABASE_PASSWORD"] = testroles.Password

	got := runMigrate(t, env)
	if got.code != 0 {
		t.Fatalf("migrate = %d (stderr %q)", got.code, got.stderr)
	}
	if strings.Contains(got.stdout+got.stderr, testroles.Password) {
		t.Error("the output contains a password")
	}
	pool, err := db.Open(context.Background(), ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if version, err := db.SchemaVersion(context.Background(), pool); err != nil || version != db.LatestVersion() {
		t.Errorf("schema version = %d, %v; want %d", version, err, db.LatestVersion())
	}
	for _, role := range []string{db.OrchestratorRole, db.RunnerRole} {
		if err := connectAs(t, ownerURL, role, testroles.Password); err != nil {
			t.Errorf("role %s cannot log in: %v", role, err)
		}
		if err := connectAs(t, ownerURL, role, "wrong"); err == nil {
			t.Errorf("role %s accepted a wrong password", role)
		}
	}
}

func TestMigrateSubcommandUsesTheMigrateConnection(t *testing.T) {
	ownerURL := testdb.New(t)
	env := baseEnv(t, "postgres://yumdrake_orchestrator:unused@127.0.0.1:1/yumdrake?sslmode=disable", freeAddr(t))
	env["YUMDRAKE_MIGRATE_DATABASE_URL"] = strings.Replace(ownerURL, ":yumdrake@", ":@", 1)
	parsed, err := url.Parse(ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	ownerPassword, _ := parsed.User.Password()
	env["YUMDRAKE_MIGRATE_DATABASE_PASSWORD"] = ownerPassword

	if got := runMigrate(t, env); got.code != 0 {
		t.Fatalf("migrate = %d (stderr %q)", got.code, got.stderr)
	}
	pool, err := db.Open(context.Background(), ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if version, err := db.SchemaVersion(context.Background(), pool); err != nil || version != db.LatestVersion() {
		t.Errorf("schema version = %d, %v; want %d", version, err, db.LatestVersion())
	}
}

func TestMigrateSubcommandRejectsArguments(t *testing.T) {
	got := runMigrate(t, nil, "--now")
	if got.code != 2 || !strings.Contains(got.stderr, "usage: yumdrake-orchestrator migrate") {
		t.Errorf("migrate --now = %d, stderr %q; want exit 2 with the usage text", got.code, got.stderr)
	}
}
