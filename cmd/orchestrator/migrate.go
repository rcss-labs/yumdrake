package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/rcss-labs/yumdrake/internal/app"
	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
)

// The names of the variables, not credentials.
const (
	orchestratorPasswordVar = "YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD" //nolint:gosec // a variable name
	runnerPasswordVar       = "YUMDRAKE_RUNNER_DATABASE_PASSWORD"       //nolint:gosec // a variable name
)

const migrateUse = `usage: yumdrake-orchestrator migrate

Applies the schema migrations with the owner connection, then gives the service
roles (yumdrake_orchestrator, yumdrake_runner and yumdrake_assistant) their
passwords. Run
it as a one-off task before the services start and again after each upgrade.

The owner connection is YUMDRAKE_MIGRATE_DATABASE_URL with
YUMDRAKE_MIGRATE_DATABASE_PASSWORD, or YUMDRAKE_DATABASE_URL when those are not
set. The passwords come from YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD,
YUMDRAKE_RUNNER_DATABASE_PASSWORD and YUMDRAKE_ASSISTANT_DATABASE_PASSWORD
(optional); they are read here only, and a role whose variable is empty keeps
its current password. The other YUMDRAKE_* variables
are the same as the service's.

Prints "migrated" on success. Exit codes: 0 migrated, 1 failure, 2 usage.
`

// migrate implements the migrate subcommand and returns its exit code.
func migrate(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = io.WriteString(stderr, migrateUse) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return app.ExitOK
		}
		return app.ExitUsage
	}
	if flags.NArg() > 0 {
		_, _ = io.WriteString(stderr, "migrate: no arguments are accepted\n\n"+migrateUse)
		return app.ExitUsage
	}
	cfg, err := config.LoadOrchestratorWithoutValkey(getenv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return app.ExitUsage
	}

	ownerURL := cfg.DatabaseURL
	if cfg.MigrateDatabaseURL != "" {
		if ownerURL, err = db.WithPassword(cfg.MigrateDatabaseURL, cfg.MigrateDatabasePassword); err != nil {
			_, _ = fmt.Fprintln(stderr, "migrate:", err)
			return app.ExitUsage
		}
	}
	scrub := func(err error) string { return config.Scrub(err.Error(), ownerURL) }

	migrateCtx, cancel := context.WithTimeout(ctx, cfg.MigrateTimeout)
	defer cancel()
	if err := db.Migrate(migrateCtx, ownerURL); err != nil {
		_, _ = fmt.Fprintln(stderr, "migrate:", scrub(err))
		return app.ExitFailure
	}
	err = db.SetServicePasswords(migrateCtx, ownerURL,
		config.Secret(getenv(orchestratorPasswordVar)), config.Secret(getenv(runnerPasswordVar)), cfg.AssistantDatabasePassword)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "migrate:", scrub(err))
		return app.ExitFailure
	}
	_, _ = fmt.Fprintln(stdout, "migrated")
	return app.ExitOK
}
