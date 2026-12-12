//go:build integration

package backupcheck

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
)

// fakeRestorer stands in for pg_restore: it migrates the target, as a restored
// dump would be, and then runs an optional seed or fail hook.
type fakeRestorer struct {
	skipMigrate bool
	seed        func(t *testing.T, targetURL string)
	err         error
	onRestore   func()
	called      bool
}

func (f *fakeRestorer) Restore(ctx context.Context, _, targetURL string) error {
	f.called = true
	if f.onRestore != nil {
		f.onRestore()
	}
	if f.err != nil {
		return f.err
	}
	if !f.skipMigrate {
		if err := db.Migrate(ctx, targetURL); err != nil {
			return fmt.Errorf("%w: migrate: %w", ErrRestoreFailed, err)
		}
	}
	if f.seed != nil {
		f.seed(nil, targetURL)
	}
	return nil
}

func randomName(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "yumdrake_bc_test_" + hex.EncodeToString(b)
}

func databaseExists(t *testing.T, serverURL, name string) bool {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, serverURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&exists); err != nil {
		t.Fatalf("pg_database: %v", err)
	}
	return exists
}

func dropAtEnd(t *testing.T, serverURL, name string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, serverURL)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(ctx) }()
		_, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
}

func withDatabase(t *testing.T, rawURL, name string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// seedAll inserts one user, run, step and leg (foreign keys relaxed: this is a
// check of counts, not of the planner's data) and chains n audit events.
func seedAll(auditEvents int) func(*testing.T, string) {
	return func(_ *testing.T, targetURL string) {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, targetURL)
		if err != nil {
			panic(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		for _, sql := range []string{
			`SET session_replication_role = replica`,
			`INSERT INTO users (email, name, source) VALUES ('a@example.test', 'A', 'local')`,
			`INSERT INTO runs (kind, job_source_id, job_id, job_snapshot, inventory_snapshot_id, folder_id, selection, state, requested_by, via)
			 VALUES ('deploy', 1, 'job', '{}', 1, 1, '{}', 'succeeded', 1, 'web')`,
			`INSERT INTO run_steps (run_id, name, use, position) VALUES (1, 'step', 'x', 0)`,
			`INSERT INTO legs (run_id, step_id, kind, state) VALUES (1, 1, 'step', 'succeeded')`,
		} {
			if _, err := conn.Exec(ctx, sql); err != nil {
				panic(fmt.Sprintf("seed %q: %v", sql, err))
			}
		}
		chainEvents(ctx, conn, auditEvents)
	}
}

// chainEvents writes n audit events and chains them from seq 1, as the sealer
// does (as chainAuditEvents in cmd/orchestrator does).
func chainEvents(ctx context.Context, conn store.DBTX, n int) {
	for i := 0; i < n; i++ {
		e := store.AuditEntry{At: time.Now().UTC(), Actor: "system", Action: "test.event", Detail: json.RawMessage(fmt.Sprintf(`{"n": %d}`, i))}
		if err := store.InsertAudit(ctx, conn, e); err != nil {
			panic(err)
		}
	}
	list, err := store.ListAudit(ctx, conn, store.AuditFilter{Limit: 100})
	if err != nil {
		panic(err)
	}
	prev := audit.GenesisHash
	seq := int64(0)
	for i := len(list) - 1; i >= 0; i-- {
		e := list[i]
		seq++
		chained, err := audit.NewChainedEvent(seq, prev, e)
		if err != nil {
			panic(err)
		}
		if _, err := conn.Exec(ctx, `INSERT INTO audit_chain (seq, audit_id, prev_hash, hash, sealed_at) VALUES ($1, $2, $3, $4, now())`,
			seq, e.ID, prev, chained.Hash); err != nil {
			panic(err)
		}
		if _, err := conn.Exec(ctx, `DELETE FROM audit_unsealed WHERE audit_id = $1`, e.ID); err != nil {
			panic(err)
		}
		prev = chained.Hash
	}
}

type fixture struct {
	serverURL string
	scratch   string
	dump      string
	out       *bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	serverURL := testdb.New(t) // a throwaway server database, never the shared one
	scratch := randomName(t)
	dropAtEnd(t, serverURL, scratch)
	dump := filepath.Join(t.TempDir(), "backup.dump")
	if err := os.WriteFile(dump, []byte("not a real dump"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &fixture{serverURL: serverURL, scratch: scratch, dump: dump, out: &bytes.Buffer{}}
}

func (f *fixture) options(r Restorer) Options {
	return Options{
		DumpPath:    f.dump,
		ServerURL:   f.serverURL,
		ScratchName: f.scratch,
		WantVersion: db.LatestVersion(),
		Restorer:    r,
		Out:         f.out,
	}
}

func (f *fixture) requireGone(t *testing.T) {
	t.Helper()
	if databaseExists(t, f.serverURL, f.scratch) {
		t.Errorf("scratch database %s still exists", f.scratch)
	}
}

func requireCode(t *testing.T, r Report, want int) {
	t.Helper()
	if got := r.Code(); got != want {
		t.Fatalf("Code() = %d, want %d; failures %+v", got, want, r.Failures)
	}
	for _, failure := range r.Failures {
		if strings.Contains(failure.Message, "postgres://") || strings.Contains(failure.Message, "yumdrake:yumdrake") {
			t.Errorf("failure message leaks a URL or password: %q", failure.Message)
		}
	}
}

func TestRunPasses(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := Run(context.Background(), f.options(&fakeRestorer{seed: seedAll(3)}))
	requireCode(t, r, ExitPassed)
	f.requireGone(t)

	if r.Scratch != f.scratch || !r.Restored || !r.Dropped || r.Version != db.LatestVersion() || r.WantVersion != db.LatestVersion() {
		t.Errorf("report = %+v", r)
	}
	if len(r.Tables) != len(KeyTables) {
		t.Fatalf("Tables = %+v", r.Tables)
	}
	for i, tc := range r.Tables {
		if tc.Name != KeyTables[i] || !tc.Exists || tc.Rows < 1 {
			t.Errorf("table %d = %+v", i, tc)
		}
	}
	if r.Audit == nil || r.Audit.Break != nil || r.Audit.Checked != 3 {
		t.Errorf("Audit = %+v", r.Audit)
	}
	lines := strings.Split(strings.TrimSuffix(f.out.String(), "\n"), "\n")
	prefixes := []string{
		"scratch database: " + f.scratch,
		"restored " + f.dump + " in ",
		fmt.Sprintf("migration version: %d (this release: %d)", db.LatestVersion(), db.LatestVersion()),
		"users: 1 rows", "runs: 1 rows", "legs: 1 rows", "run_steps: 1 rows", "audit_log: 3 rows",
		"audit chain intact: 3 events, head seq 3",
		"dropped scratch database " + f.scratch,
	}
	if len(lines) != len(prefixes) {
		t.Fatalf("output = %q, want %d lines", f.out.String(), len(prefixes))
	}
	for i, p := range prefixes {
		if !strings.HasPrefix(lines[i], p) {
			t.Errorf("line %d = %q, want prefix %q", i, lines[i], p)
		}
	}
}

func TestRunGeneratedName(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	opts := f.options(&fakeRestorer{seed: seedAll(1)})
	opts.ScratchName = ""
	r := Run(context.Background(), opts)
	requireCode(t, r, ExitPassed)
	if !strings.HasPrefix(r.Scratch, ScratchPrefix) || len(r.Scratch) != len(ScratchPrefix)+12 {
		t.Errorf("generated name %q", r.Scratch)
	}
	if databaseExists(t, f.serverURL, r.Scratch) {
		t.Errorf("generated scratch database %s still exists", r.Scratch)
	}
}

func TestRunVersionMismatch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	opts := f.options(&fakeRestorer{seed: seedAll(1)})
	opts.WantVersion = db.LatestVersion() + 1
	r := Run(context.Background(), opts)
	requireCode(t, r, ExitVersionMismatch)
	f.requireGone(t)
	if len(r.Tables) != len(KeyTables) || r.Audit == nil {
		t.Errorf("the other checks must still run: tables %+v, audit %v", r.Tables, r.Audit)
	}
}

func TestRunNoVersionTable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := Run(context.Background(), f.options(&fakeRestorer{skipMigrate: true}))
	requireCode(t, r, ExitVersionMismatch)
	f.requireGone(t)
}

func TestRunEmptyTables(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := Run(context.Background(), f.options(&fakeRestorer{}))
	requireCode(t, r, ExitTableProblem)
	f.requireGone(t)
	if !strings.Contains(f.out.String(), "users: 0 rows") {
		t.Errorf("output = %q", f.out.String())
	}

	f2 := newFixture(t)
	opts := f2.options(&fakeRestorer{})
	opts.AllowEmpty = true
	r = Run(context.Background(), opts)
	requireCode(t, r, ExitPassed)
	f2.requireGone(t)
	if !strings.Contains(f2.out.String(), "audit chain intact: no events chained yet") {
		t.Errorf("output = %q", f2.out.String())
	}
}

func TestRunMissingTable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := &fakeRestorer{seed: func(_ *testing.T, targetURL string) {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, targetURL)
		if err != nil {
			panic(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		if _, err := conn.Exec(ctx, `DROP TABLE legs CASCADE`); err != nil {
			panic(err)
		}
	}}
	opts := f.options(r)
	opts.AllowEmpty = true
	report := Run(context.Background(), opts)
	requireCode(t, report, ExitTableProblem)
	f.requireGone(t)
	if !strings.Contains(f.out.String(), "legs: missing\n") {
		t.Errorf("output = %q", f.out.String())
	}
}

func TestRunAuditBroken(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	seed := seedAll(3)
	r := &fakeRestorer{seed: func(t *testing.T, targetURL string) {
		seed(t, targetURL)
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, targetURL)
		if err != nil {
			panic(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		for _, sql := range []string{`ALTER TABLE audit_log DISABLE TRIGGER USER`,
			`UPDATE audit_log SET detail = '{"n": 999}'::jsonb WHERE id = (SELECT audit_id FROM audit_chain WHERE seq = 2)`,
			`ALTER TABLE audit_log ENABLE TRIGGER USER`} {
			if _, err := conn.Exec(ctx, sql); err != nil {
				panic(fmt.Sprintf("%s: %v", sql, err))
			}
		}
	}}
	report := Run(context.Background(), f.options(r))
	requireCode(t, report, ExitAuditBroken)
	f.requireGone(t)
	if !strings.Contains(f.out.String(), "audit chain BROKEN: seq 2:") {
		t.Errorf("output = %q", f.out.String())
	}
}

func TestRunRestoreFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := Run(context.Background(), f.options(&fakeRestorer{err: fmt.Errorf("%w: boom", ErrRestoreFailed)}))
	requireCode(t, r, ExitRestoreFailed)
	f.requireGone(t)
	if r.Restored || r.Audit != nil || len(r.Tables) != 0 || !r.Dropped || len(r.Failures) != 1 {
		t.Errorf("report = %+v", r)
	}
}

func TestRunRestoreCannotStart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := Run(context.Background(), f.options(&fakeRestorer{err: errors.New("pg_restore not found")}))
	requireCode(t, r, ExitCouldNotCheck)
	f.requireGone(t)
}

func TestRunMissingDump(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	restorer := &fakeRestorer{}
	opts := f.options(restorer)
	opts.DumpPath = filepath.Join(t.TempDir(), "nope.dump")
	r := Run(context.Background(), opts)
	requireCode(t, r, ExitRestoreFailed)
	if restorer.called || r.Dropped || databaseExists(t, f.serverURL, f.scratch) {
		t.Errorf("no database must be created for a missing dump: %+v", r)
	}
	if !strings.Contains(r.Failures[0].Message, "does not exist or is not a file") {
		t.Errorf("message = %q", r.Failures[0].Message)
	}

	opts.DumpPath = t.TempDir() // a directory is not a dump
	if r := Run(context.Background(), opts); r.Code() != ExitRestoreFailed {
		t.Errorf("directory as dump: code %d", r.Code())
	}
}

func TestRunRefusesLiveName(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	restorer := &fakeRestorer{}
	opts := f.options(restorer)
	opts.LiveURLs = []string{"", withDatabase(t, "postgres://u:fake-pw@elsewhere:5432/x", f.scratch)}
	r := Run(context.Background(), opts)
	requireCode(t, r, ExitUsage)
	if restorer.called || r.Dropped || databaseExists(t, f.serverURL, f.scratch) {
		t.Errorf("nothing may be created: %+v", r)
	}
}

func TestRunExistingScratchNotDropped(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, f.serverURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{f.scratch}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	restorer := &fakeRestorer{}
	r := Run(ctx, f.options(restorer))
	requireCode(t, r, ExitCouldNotCheck)
	if restorer.called || r.Dropped {
		t.Errorf("report = %+v", r)
	}
	if !databaseExists(t, f.serverURL, f.scratch) {
		t.Fatal("a database this run did not create was dropped")
	}
}

func TestRunDropsOnCancel(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := Run(ctx, f.options(&fakeRestorer{onRestore: cancel, err: context.Canceled}))
	requireCode(t, r, ExitCouldNotCheck)
	f.requireGone(t)
	if !r.Dropped {
		t.Errorf("Dropped = false: %+v", r)
	}
}

func TestRunScrubsURLFromFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	parsed, err := url.Parse(f.serverURL)
	if err != nil {
		t.Fatal(err)
	}
	password, _ := parsed.User.Password()
	if password == "" {
		t.Fatal("the test server URL has no password to scrub")
	}
	restorer := &leakyRestorer{}

	r := Run(context.Background(), f.options(restorer))

	if r.Code() != ExitRestoreFailed || len(r.Failures) == 0 {
		t.Fatalf("report = %+v", r)
	}
	for _, failure := range r.Failures {
		// Scrub keeps the scheme and host but redacts the user, password and database.
		if strings.Contains(failure.Message, password) || strings.Contains(failure.Message, parsed.User.String()+"@") {
			t.Errorf("failure message leaks the URL or password: %q", failure.Message)
		}
	}
}

// leakyRestorer fails with the target URL in its error, as a careless
// restorer could.
type leakyRestorer struct{}

func (leakyRestorer) Restore(_ context.Context, _, targetURL string) error {
	return fmt.Errorf("%w: %s", ErrRestoreFailed, targetURL)
}

func TestRunCreatesPlainDatabase(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var isTemplate, exists bool
	restorer := &fakeRestorer{
		seed: seedAll(1),
		onRestore: func() {
			conn, err := pgx.Connect(context.Background(), f.serverURL)
			if err != nil {
				t.Errorf("connect: %v", err)
				return
			}
			defer func() { _ = conn.Close(context.Background()) }()
			err = conn.QueryRow(context.Background(),
				`SELECT true, datistemplate FROM pg_database WHERE datname = $1`, f.scratch).Scan(&exists, &isTemplate)
			if err != nil {
				t.Errorf("pg_database: %v", err)
			}
		},
	}

	requireCode(t, Run(context.Background(), f.options(restorer)), ExitPassed)

	if !exists || isTemplate {
		t.Errorf("scratch database exists=%v datistemplate=%v, want true and false", exists, isTemplate)
	}
}
