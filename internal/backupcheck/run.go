package backupcheck

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
)

// dropTimeout bounds the cleanup, which runs even when the caller's context is
// cancelled.
const dropTimeout = 2 * time.Minute

var scratchNamePattern = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

var systemDatabases = map[string]bool{"postgres": true, "template0": true, "template1": true}

// databaseName returns the database a connection URL names. Errors never
// include the URL.
func databaseName(rawURL string) (string, error) {
	cfg, err := pgconn.ParseConfig(rawURL)
	if err != nil {
		return "", errors.New("the connection URL cannot be parsed")
	}
	return cfg.Database, nil
}

// ValidateScratch refuses a scratch database name that is not a plain
// lowercase identifier, that is a PostgreSQL system database (postgres,
// template0, template1), or that equals the database name of serverURL or of
// any live URL. An error here means ExitUsage.
func ValidateScratch(name, serverURL string, liveURLs []string) error {
	if !scratchNamePattern.MatchString(name) {
		return errors.New("the scratch database name must be 1 to 63 characters: lowercase letters, digits and underscores, not starting with a digit")
	}
	if systemDatabases[name] {
		return fmt.Errorf("the scratch database name %q is a PostgreSQL system database", name)
	}
	serverName, err := databaseName(serverURL)
	if err != nil {
		return fmt.Errorf("the server URL: %w", err)
	}
	if name == serverName {
		return errors.New("the scratch database name is the database of the server URL")
	}
	for _, live := range liveURLs {
		if live == "" {
			continue
		}
		liveName, err := databaseName(live)
		if err != nil {
			return fmt.Errorf("a live database URL: %w", err)
		}
		if name == liveName {
			return errors.New("the scratch database name is the name of a live database")
		}
	}
	return nil
}

// scratchURL is serverURL with its database replaced by name.
func scratchURL(serverURL, name string) (string, error) {
	u, err := url.Parse(serverURL)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return "", errors.New("the server URL must be a postgres:// or postgresql:// URL")
	}
	u.Path = "/" + name
	u.RawPath = ""
	return u.String(), nil
}

func generateScratchName() (string, error) {
	random := make([]byte, 6)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("generate a scratch database name: %w", err)
	}
	return ScratchPrefix + hex.EncodeToString(random), nil
}

// runState carries one Run's report and the secrets to scrub from its messages.
type runState struct {
	report  Report
	out     io.Writer
	secrets []string
}

func (s *runState) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(s.out, format+"\n", args...)
}

// fail records a failure; the message never keeps a URL or password.
func (s *runState) fail(code int, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	for _, secret := range s.secrets {
		message = config.Scrub(message, secret)
	}
	s.report.Failures = append(s.report.Failures, Failure{Code: code, Message: message})
}

// Run creates the scratch database, restores the dump into it, checks it and
// drops it again, even when a step fails or ctx is cancelled. Every outcome is
// in the report: it has no separate error.
func Run(ctx context.Context, opts Options) Report {
	s := &runState{out: opts.Out, secrets: []string{opts.ServerURL}}
	if s.out == nil {
		s.out = io.Discard
	}
	s.report.WantVersion = opts.WantVersion

	name := opts.ScratchName
	if name == "" {
		generated, err := generateScratchName()
		if err != nil {
			s.fail(ExitCouldNotCheck, "%v", err)
			return s.report
		}
		name = generated
	}
	s.report.Scratch = name
	if err := ValidateScratch(name, opts.ServerURL, opts.LiveURLs); err != nil {
		s.fail(ExitUsage, "%v", err)
		return s.report
	}
	targetURL, err := scratchURL(opts.ServerURL, name)
	if err != nil {
		s.fail(ExitUsage, "%v", err)
		return s.report
	}
	s.secrets = append(s.secrets, targetURL)

	if info, err := os.Stat(opts.DumpPath); err != nil || !info.Mode().IsRegular() {
		s.fail(ExitRestoreFailed, "the dump %s does not exist or is not a file", opts.DumpPath)
		return s.report
	}

	if err := createDatabase(ctx, opts.ServerURL, name); err != nil {
		s.fail(ExitCouldNotCheck, "create the scratch database: %v", err)
		return s.report
	}
	s.printf("scratch database: %s", name)

	s.restoreAndCheck(ctx, opts, targetURL)

	if err := dropDatabase(ctx, opts.ServerURL, name); err != nil {
		s.fail(ExitCouldNotCheck, "drop the scratch database %s (remove it by hand): %v", name, err)
	} else {
		s.report.Dropped = true
		s.printf("dropped scratch database %s", name)
	}
	return s.report
}

// restoreAndCheck restores into the scratch database and runs every check; a
// failed restore skips the checks.
func (s *runState) restoreAndCheck(ctx context.Context, opts Options, targetURL string) {
	start := time.Now()
	if err := opts.Restorer.Restore(ctx, opts.DumpPath, targetURL); err != nil {
		if errors.Is(err, ErrRestoreFailed) {
			s.fail(ExitRestoreFailed, "%v", err)
		} else {
			s.fail(ExitCouldNotCheck, "the restore could not be run: %v", err)
		}
		return
	}
	s.report.Restored = true
	s.printf("restored %s in %s", opts.DumpPath, time.Since(start).Round(100*time.Millisecond))

	pool, err := db.Open(ctx, targetURL)
	if err != nil {
		s.fail(ExitCouldNotCheck, "open the restored database: %v", err)
		return
	}
	defer pool.Close()

	s.checkVersion(ctx, pool, opts.WantVersion)
	s.checkTables(ctx, pool, opts.AllowEmpty)
	s.checkAudit(ctx, pool)
}

func (s *runState) checkVersion(ctx context.Context, pool *pgxpool.Pool, want int64) {
	version, err := db.CurrentVersion(ctx, pool)
	switch {
	case errors.Is(err, db.ErrNoVersionTable):
		s.fail(ExitVersionMismatch, "the restored database has no goose_db_version table: it is not a Yumdrake database")
		return
	case err != nil:
		s.fail(ExitCouldNotCheck, "read the migration version: %v", err)
		return
	}
	s.report.Version = version
	s.printf("migration version: %d (this release: %d)", version, want)
	if version != want {
		s.fail(ExitVersionMismatch, "the restored migration version is %d but this release is at %d", version, want)
	}
}

func (s *runState) checkTables(ctx context.Context, pool *pgxpool.Pool, allowEmpty bool) {
	for _, table := range KeyTables {
		quoted := pgx.Identifier{table}.Sanitize()
		count := TableCount{Name: table}
		if err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, "public."+quoted).Scan(&count.Exists); err != nil {
			s.fail(ExitCouldNotCheck, "look for table %s: %v", table, err)
			continue
		}
		if count.Exists {
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.`+quoted).Scan(&count.Rows); err != nil {
				s.fail(ExitCouldNotCheck, "count the rows of table %s: %v", table, err)
				continue
			}
		}
		s.report.Tables = append(s.report.Tables, count)
		switch {
		case !count.Exists:
			s.printf("%s: missing", table)
			s.fail(ExitTableProblem, "the key table %s is missing", table)
		default:
			s.printf("%s: %d rows", table, count.Rows)
			if count.Rows == 0 && !allowEmpty {
				s.fail(ExitTableProblem, "the key table %s has no rows (--allow-empty accepts that)", table)
			}
		}
	}
}

func (s *runState) checkAudit(ctx context.Context, pool *pgxpool.Pool) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.fail(ExitCouldNotCheck, "begin the audit check: %v", err)
		return
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	report, err := audit.Verify(ctx, tx, 1000)
	if err != nil {
		s.fail(ExitCouldNotCheck, "check the audit chain: %v", err)
		return
	}
	s.report.Audit = &report
	switch {
	case report.Break != nil:
		s.printf("audit chain BROKEN: %s", report.Break.Message)
		s.fail(ExitAuditBroken, "the audit chain is broken: %s", report.Break.Message)
	case report.HeadSeq == 0:
		s.printf("audit chain intact: no events chained yet")
	default:
		s.printf("audit chain intact: %d events, head seq %d", report.Checked, report.HeadSeq)
	}
}

func createDatabase(ctx context.Context, serverURL, name string) error {
	conn, err := pgx.Connect(ctx, serverURL)
	if err != nil {
		return fmt.Errorf("connect to the server: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	_, err = conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+" TEMPLATE template0")
	return err
}

// dropDatabase runs detached from ctx's cancellation so a cancelled run still
// cleans up. Callers call it only for a database this run created.
func dropDatabase(ctx context.Context, serverURL, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, serverURL)
	if err != nil {
		return fmt.Errorf("connect to the server: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	return err
}
