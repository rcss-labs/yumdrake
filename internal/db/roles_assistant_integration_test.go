//go:build integration

package db_test

import (
	"context"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/testutil/migrateddb"
)

const assistantTestPassword = "yumdrake-test-assistant-role"

// The assistant role belongs to the whole cluster, so these tests run one at a
// time (no t.Parallel) and the first one puts the role back to NOLOGIN.
func assistantURL(t *testing.T, ownerURL, password string) string {
	t.Helper()
	u, err := url.Parse(ownerURL)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	u.User = url.UserPassword("yumdrake_assistant", password)
	return u.String()
}

func TestAssistantRoleGetsAPassword(t *testing.T) {
	ownerURL := migrateddb.New(t)
	ctx := context.Background()
	t.Cleanup(func() {
		owner := connect(t, ownerURL)
		if _, err := owner.Exec(context.Background(), `ALTER ROLE yumdrake_assistant NOLOGIN PASSWORD NULL`); err != nil {
			t.Errorf("reset the assistant role: %v", err)
		}
	})

	if err := db.SetServicePasswords(ctx, ownerURL, "", "", config.Secret(assistantTestPassword)); err != nil {
		t.Fatalf("SetServicePasswords: %v", err)
	}
	conn, err := pgx.Connect(ctx, assistantURL(t, ownerURL, assistantTestPassword))
	if err != nil {
		t.Fatalf("assistant role cannot log in with its password: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, `CREATE TABLE assistant.probe (x int)`); err != nil {
		t.Errorf("assistant creating assistant.probe: %v", err)
	}
}

func TestEmptyAssistantPasswordLeavesTheRoleAlone(t *testing.T) {
	ownerURL := migrateddb.New(t)
	ctx := context.Background()

	if err := db.SetServicePasswords(ctx, ownerURL, "", "", ""); err != nil {
		t.Fatalf("SetServicePasswords with no secrets: %v", err)
	}
	if conn, err := pgx.Connect(ctx, assistantURL(t, ownerURL, assistantTestPassword)); err == nil {
		_ = conn.Close(context.Background())
		t.Error("assistant role logged in after an empty assistant secret")
	}
}
