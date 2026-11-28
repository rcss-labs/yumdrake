//go:build integration || e2e

// Package testroles creates throwaway databases whose services connect as the
// two least-privilege roles, as they do in a deployment.
package testroles

import (
	"net/url"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
)

// Role names the services connect as.
const (
	OrchestratorRole = "yumdrake_orchestrator"
	RunnerRole       = "yumdrake_runner"
)

// Password is the same for every test. The roles belong to the whole
// PostgreSQL cluster, and test packages run in parallel against one cluster, so
// per-test passwords would lock each other out. The value protects nothing: it
// is only for throwaway test clusters.
const Password = "yumdrake-test-service-role"

// New creates a database (dropped when the test ends), migrates it as the
// owner, gives both service roles their password and returns the owner,
// orchestrator and runner URLs.
func New(t *testing.T) (ownerURL, orchestratorURL, runnerURL string) {
	t.Helper()
	ownerURL = testdb.New(t)
	if err := db.Migrate(t.Context(), ownerURL); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.SetServicePasswords(t.Context(), ownerURL, config.Secret(Password), config.Secret(Password)); err != nil {
		t.Fatalf("set service passwords: %v", err)
	}
	return ownerURL, withUser(t, ownerURL, OrchestratorRole), withUser(t, ownerURL, RunnerRole)
}

func withUser(t *testing.T, rawURL, user string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	u.User = url.UserPassword(user, Password)
	return u.String()
}
