// Package backupcheck restores a PostgreSQL backup into a scratch database it
// creates, checks the restored schema and data, and always drops the scratch
// database again. It is the engine of `yumdrake-orchestrator backup-check`.
//
// It never writes to a live database: the scratch database is one it created
// itself, with a name no live database has, and it is dropped only when this
// package created it.
package backupcheck

import (
	"context"
	"errors"
	"io"

	"github.com/rcss-labs/yumdrake/internal/audit"
)

// Exit codes of backup-check. Each failure kind has its own code so a cron job
// or CI step can tell them apart; they are documented in the command's usage
// and in "Yumdrake Docs/how-to/check-that-a-backup-restores.md".
const (
	ExitPassed          = 0 // restored, and every check held
	ExitCouldNotCheck   = 1 // the check itself failed: server unreachable, no pg_restore, drop failed
	ExitUsage           = 2 // bad flags or variables, or the scratch database would be a live one
	ExitRestoreFailed   = 3 // the dump is missing or pg_restore could not load it
	ExitVersionMismatch = 4 // the restored migration version is not the one this release knows
	ExitTableProblem    = 5 // a key table is missing, or empty without --allow-empty
	ExitAuditBroken     = 6 // the restored audit hash chain does not verify
)

// KeyTables are the tables a restored backup must hold, in the order they are
// checked and printed. Each must exist and, unless Options.AllowEmpty, have at
// least one row.
var KeyTables = []string{"users", "runs", "legs", "run_steps", "audit_log"}

// ScratchPrefix starts every generated scratch database name. The rest is 12
// random lowercase hex characters, so leftovers from a killed run are easy to
// find and never collide with a live database.
const ScratchPrefix = "yumdrake_backup_check_"

// ErrRestoreFailed marks a Restore error where the restore ran and the dump did
// not load (ExitRestoreFailed). Any other Restore error means the restore could
// not be attempted at all (ExitCouldNotCheck).
var ErrRestoreFailed = errors.New("restore failed")

// Restorer loads a pg_dump custom-format archive into an empty database.
type Restorer interface {
	// Restore loads the archive at dumpPath into the database at targetURL.
	// targetURL may carry a password: an implementation must never put it on
	// a command line, in a log line or in an error.
	Restore(ctx context.Context, dumpPath, targetURL string) error
}

// Options configure one Run.
type Options struct {
	// DumpPath is the pg_dump -Fc archive to restore.
	DumpPath string
	// ServerURL (password included) names the server to restore into. Its
	// database is used only to CREATE and DROP the scratch database.
	ServerURL string
	// LiveURLs are the live databases (YUMDRAKE_DATABASE_URL and
	// YUMDRAKE_MIGRATE_DATABASE_URL when set). The scratch database may never
	// have one of their database names. Empty entries are ignored.
	LiveURLs []string
	// ScratchName is the scratch database's name; "" generates one from
	// ScratchPrefix.
	ScratchName string
	// AllowEmpty accepts key tables that exist but have no rows.
	AllowEmpty bool
	// WantVersion is the migration version the restored database must be at:
	// db.LatestVersion() of this binary.
	WantVersion int64
	// Restorer does the restore (PgRestore in production).
	Restorer Restorer
	// Out receives one progress line per step; nil discards them.
	Out io.Writer
}

// TableCount is what was found for one key table.
type TableCount struct {
	Name   string
	Exists bool
	Rows   int64
}

// Failure is one thing that went wrong, with the exit code of its kind.
// Message is one sentence for people and never contains a password or URL.
type Failure struct {
	Code    int
	Message string
}

// Report is everything one Run found.
type Report struct {
	Scratch     string // the scratch database's name ("" when refused before naming)
	Restored    bool
	Version     int64 // goose version of the restored database (0 when unknown)
	WantVersion int64
	Tables      []TableCount
	Audit       *audit.Report // nil when the chain was not checked
	Dropped     bool          // the scratch database was created and then dropped
	Failures    []Failure     // in the order they were found
}

// Code is the exit code of the report: the code of its first failure, or
// ExitPassed when there is none.
func (r Report) Code() int {
	if len(r.Failures) == 0 {
		return ExitPassed
	}
	return r.Failures[0].Code
}
