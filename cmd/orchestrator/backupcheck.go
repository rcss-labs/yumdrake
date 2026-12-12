package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/app"
	"github.com/rcss-labs/yumdrake/internal/backupcheck"
	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
)

// The names of the variables, not credentials.
const (
	checkDatabaseURLVar      = "YUMDRAKE_BACKUP_CHECK_DATABASE_URL"
	checkDatabasePasswordVar = "YUMDRAKE_BACKUP_CHECK_DATABASE_PASSWORD" //nolint:gosec // a variable name
	checkSlackWebhookVar     = "YUMDRAKE_BACKUP_CHECK_SLACK_WEBHOOK_URL"
	slackPostTimeout         = 30 * time.Second
)

var runBackupCheck = backupcheck.Run

var postBackupFailure = backupcheck.PostFailure

const backupCheckUse = `usage: yumdrake-orchestrator backup-check --dump FILE [flags]

Restores a pg_dump custom-format (-Fc) backup into a new scratch database on the
database server, then checks it: the migration version must be the one this
release knows, the key tables users, runs, legs, run_steps and audit_log must
exist and hold rows, and the audit hash chain must verify. The scratch database
is always dropped afterwards, also when a check fails. It never touches a live
database: a scratch name that is the name of a live database is refused.

Flags:
  --dump FILE              the pg_dump -Fc archive to restore (required)
  --pg-restore PATH        the pg_restore to run (default "pg_restore")
  --scratch-database NAME  the scratch database's name (default: a generated name)
  --allow-empty            accept key tables that exist but have no rows
  --timeout DURATION       time limit for the whole check (default 1h, must be above zero)

pg_restore must be on PATH, or named with --pg-restore, and must be at least
the PostgreSQL major version of the dump.

Variables:
  YUMDRAKE_BACKUP_CHECK_DATABASE_URL       server to create the scratch database on (required)
  YUMDRAKE_BACKUP_CHECK_DATABASE_PASSWORD  password for that server (optional)
  YUMDRAKE_BACKUP_CHECK_SLACK_WEBHOOK_URL  https URL to post a failure to (optional)
  YUMDRAKE_DATABASE_URL                    live database; the scratch name must not match it
  YUMDRAKE_MIGRATE_DATABASE_URL            live database; the scratch name must not match it

Prints the progress and the result on standard output. A failure is also posted
to Slack when the webhook is set.

Exit codes: 0 passed, 1 could not check, 2 usage or refused scratch name,
3 dump missing or restore failed, 4 migration version differs, 5 key table
missing or empty, 6 audit chain broken.
`

// backupCheck implements the backup-check subcommand and returns its exit code.
func backupCheck(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("backup-check", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = io.WriteString(stderr, backupCheckUse) }
	dumpPath := flags.String("dump", "", "the pg_dump -Fc archive to restore")
	pgRestore := flags.String("pg-restore", "pg_restore", "the pg_restore to run")
	scratchName := flags.String("scratch-database", "", "the scratch database's name")
	allowEmpty := flags.Bool("allow-empty", false, "accept key tables with no rows")
	timeout := flags.Duration("timeout", time.Hour, "time limit for the whole check")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return app.ExitOK
		}
		return backupcheck.ExitUsage
	}
	usageError := func(reason string) int {
		_, _ = io.WriteString(stderr, reason+"\n\n"+backupCheckUse)
		return backupcheck.ExitUsage
	}
	if flags.NArg() > 0 {
		return usageError("backup-check: no arguments are accepted")
	}
	if *dumpPath == "" {
		return usageError("backup-check: --dump is required")
	}
	if *timeout <= 0 {
		return usageError("backup-check: --timeout must be above zero")
	}

	rawURL := getenv(checkDatabaseURLVar)
	if rawURL == "" {
		return usageError("backup-check: " + checkDatabaseURLVar + " is required")
	}
	if _, err := pgx.ParseConfig(rawURL); err != nil {
		return usageError("backup-check: " + checkDatabaseURLVar + " is not a valid database URL")
	}
	serverURL, err := db.WithPassword(rawURL, config.Secret(getenv(checkDatabasePasswordVar)))
	if err != nil {
		return usageError("backup-check: " + err.Error())
	}
	webhook := getenv(checkSlackWebhookVar)
	if webhook != "" && !strings.HasPrefix(webhook, "https://") {
		return usageError("backup-check: " + checkSlackWebhookVar + " must be an https URL")
	}

	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	report := runBackupCheck(runCtx, backupcheck.Options{
		DumpPath:    *dumpPath,
		ServerURL:   serverURL,
		LiveURLs:    []string{getenv("YUMDRAKE_DATABASE_URL"), getenv("YUMDRAKE_MIGRATE_DATABASE_URL")},
		ScratchName: *scratchName,
		AllowEmpty:  *allowEmpty,
		WantVersion: db.LatestVersion(),
		Restorer:    backupcheck.PgRestore{Path: *pgRestore},
		Out:         stdout,
	})

	code := report.Code()
	if code == backupcheck.ExitPassed {
		_, _ = fmt.Fprintln(stdout, "backup check passed")
		return code
	}
	for _, failure := range report.Failures {
		_, _ = fmt.Fprintf(stdout, "backup check FAILED: %s\n", failure.Message)
	}
	if webhook == "" {
		_, _ = fmt.Fprintln(stderr, "backup-check: "+checkSlackWebhookVar+" is not set; not posting to Slack")
		return code
	}
	// The check's own deadline may have passed; the alert still has to go out.
	postCtx, cancelPost := context.WithTimeout(context.WithoutCancel(ctx), slackPostTimeout)
	defer cancelPost()
	text := fmt.Sprintf("Yumdrake backup check failed (exit %d): %s", code, slackSummary(report.Failures[0].Message))
	if err := postBackupFailure(postCtx, nil, webhook, text); err != nil {
		_, _ = fmt.Fprintln(stderr, "backup-check: slack:", err)
	}
	return code
}

// slackMessageLimit caps the failure text sent to Slack.
const slackMessageLimit = 300

// slackSummary is the first line of message, cut to slackMessageLimit
// characters: pg_restore's later stderr lines can carry row data.
func slackSummary(message string) string {
	first, _, _ := strings.Cut(message, "\n")
	first = strings.TrimRight(first, "\r")
	if runes := []rune(first); len(runes) > slackMessageLimit {
		return string(runes[:slackMessageLimit]) + "…"
	}
	return first
}
