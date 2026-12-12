package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/app"
	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
)

// exitChainBroken is the exit code of verify-audit when the chain does not hold.
// It is not one of app's codes: those mean the command itself failed or was misused.
const exitChainBroken = 3

const verifyAuditUse = `usage: yumdrake-orchestrator verify-audit

Walks the audit hash chain from its first event and checks every link: that
the sequence has no gap, that each link follows the one before, and that each
event still hashes to what its link says. Events not yet chained are reported,
not treated as a break. It only reads the database, in one repeatable-read
snapshot.

The database is configured through the same YUMDRAKE_* variables as the
service. Prints the result on standard output. Exit codes: 0 intact, 1 could
not check, 2 usage, 3 the chain is broken.
`

// verifyAudit implements the verify-audit subcommand and returns its exit code.
func verifyAudit(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("verify-audit", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = io.WriteString(stderr, verifyAuditUse) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return app.ExitOK
		}
		return app.ExitUsage
	}
	if flags.NArg() > 0 {
		_, _ = io.WriteString(stderr, "verify-audit: no arguments are accepted\n\n"+verifyAuditUse)
		return app.ExitUsage
	}
	cfg, err := config.LoadOrchestratorWithoutValkey(getenv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return app.ExitUsage
	}
	scrub := func(err error) string { return config.Scrub(err.Error(), cfg.DatabaseURL) }

	openCtx, cancel := context.WithTimeout(ctx, cfg.StartupTimeout)
	defer cancel()
	pool, err := db.Open(openCtx, cfg.DatabaseURL)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "verify-audit: open database:", scrub(err))
		return app.ExitFailure
	}
	defer pool.Close()

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "verify-audit: begin:", scrub(err))
		return app.ExitFailure
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	report, err := audit.Verify(ctx, tx, 1000)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "verify-audit:", scrub(err))
		return app.ExitFailure
	}
	if report.Break != nil {
		_, _ = fmt.Fprintf(stdout, "audit chain BROKEN: %s\n", report.Break.Message)
		_, _ = fmt.Fprintf(stdout, "checked %d events before the break\n", report.Checked)
		return exitChainBroken
	}
	if report.HeadSeq == 0 {
		_, _ = fmt.Fprintln(stdout, "audit chain intact: no events chained yet")
	} else {
		_, _ = fmt.Fprintf(stdout, "audit chain intact: %d events, head seq %d %s\n", report.Checked, report.HeadSeq, report.HeadHash)
	}
	if report.Unsealed > 0 {
		_, _ = fmt.Fprintf(stdout, "waiting to be chained: %d, oldest from %s\n",
			report.Unsealed, report.OldestUnsealed.UTC().Format(time.RFC3339))
	}
	return app.ExitOK
}
