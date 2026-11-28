//go:build integration

package app

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/testutil/testroles"
)

func TestRequireServiceRoleRefusesAnOwnerConnectionOutsideDev(t *testing.T) {
	ownerURL, orchestratorURL, runnerURL := testroles.New(t)
	ctx := context.Background()
	open := func(url string) (*bytes.Buffer, *slog.Logger, func(env, service string) error) {
		pool, err := db.Open(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		var logs bytes.Buffer
		log := slog.New(slog.NewTextHandler(&logs, nil))
		return &logs, log, func(env, service string) error { return RequireServiceRole(ctx, log, pool, env, service) }
	}

	_, _, check := open(ownerURL)
	err := check("prod", "orchestrator")
	if err == nil {
		t.Fatal("an owner connection was accepted outside dev")
	}
	if !strings.Contains(err.Error(), "orchestrator migrate") {
		t.Errorf("error %q does not name the migrate subcommand", err)
	}

	logs, _, check := open(ownerURL)
	if err := check("dev", "runner"); err != nil {
		t.Errorf("dev refused an owner connection: %v", err)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("dev logged no warning: %q", logs.String())
	}

	_, _, check = open(orchestratorURL)
	if err := check("prod", "orchestrator"); err != nil {
		t.Errorf("orchestrator role refused: %v", err)
	}
	_, _, check = open(runnerURL)
	if err := check("prod", "runner"); err != nil {
		t.Errorf("runner role refused: %v", err)
	}
}
