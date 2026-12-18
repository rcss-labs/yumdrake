//go:build integration

package db_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/testroles"
)

const insufficientPrivilege = "42501"

func connect(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func wantPrivilegeError(t *testing.T, err error, what string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != insufficientPrivilege {
		t.Errorf("%s: err = %v, want SQLSTATE %s", what, err, insufficientPrivilege)
	}
}

func TestRunnerRoleCannotForgeTokens(t *testing.T) {
	t.Parallel()
	ownerURL, _, runnerURL := testroles.New(t)
	owner, runner := connect(t, ownerURL), connect(t, runnerURL)
	ctx := context.Background()

	var userID int64
	if err := owner.QueryRow(ctx, `INSERT INTO users (email, source) VALUES ('admin@example.test', 'local') RETURNING id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	// Control: the owner can still mint a token, so a refusal below is about the role.
	if _, _, err := auth.NewToken(ctx, owner, userID, "control", time.Hour, time.Now(), store.TokenPermissions{FullAccess: true}); err != nil {
		t.Fatalf("control: owner token: %v", err)
	}

	_, _, err := auth.NewToken(ctx, runner, userID, "forged", time.Hour, time.Now(), store.TokenPermissions{FullAccess: true})
	wantPrivilegeError(t, err, "runner minting a token")
	// A plain insert too: one that returns nothing is refused by INSERT alone.
	_, err = runner.Exec(ctx, `INSERT INTO api_tokens (user_id, name, hash) VALUES ($1, 'forged', '\x01')`, userID)
	wantPrivilegeError(t, err, "runner inserting a token hash")
	_, err = runner.Exec(ctx, `INSERT INTO users (email, source) VALUES ('second@example.test', 'local')`)
	wantPrivilegeError(t, err, "runner inserting a user")
}

func TestServiceRolesCannotDisableAuditTrigger(t *testing.T) {
	t.Parallel()
	ownerURL, orchestratorURL, runnerURL := testroles.New(t)
	ctx := context.Background()
	if _, err := connect(t, ownerURL).Exec(ctx, `INSERT INTO audit_log (at, action) VALUES (now(), 'run.approve')`); err != nil {
		t.Fatal(err)
	}

	for name, url := range map[string]string{"orchestrator": orchestratorURL, "runner": runnerURL} {
		conn := connect(t, url)
		for _, statement := range []string{
			`ALTER TABLE audit_log DISABLE TRIGGER audit_log_no_row_change`,
			`TRUNCATE audit_log`,
			`DELETE FROM audit_log`,
			`UPDATE audit_log SET action = 'x'`,
		} {
			_, err := conn.Exec(ctx, statement)
			wantPrivilegeError(t, err, name+": "+statement)
		}
	}

	// The trigger also answers 42501, so check the privileges themselves: neither
	// role may hold anything on audit_log that would let it change or hide a row.
	owner := connect(t, ownerURL)
	for _, role := range []string{testroles.OrchestratorRole, testroles.RunnerRole} {
		for _, privilege := range []string{"UPDATE", "DELETE", "TRUNCATE", "TRIGGER", "REFERENCES"} {
			if hasPrivilege(t, owner, role, "audit_log", privilege) {
				t.Errorf("%s has %s on audit_log", role, privilege)
			}
		}
	}

	orchestrator := connect(t, orchestratorURL)
	if _, err := orchestrator.Exec(ctx, `INSERT INTO audit_log (at, action) VALUES (now(), 'run.cancel')`); err != nil {
		t.Errorf("orchestrator insert into audit_log: %v", err)
	}
	var n int
	if err := orchestrator.QueryRow(ctx, `SELECT count(*) FROM audit_log`).Scan(&n); err != nil || n != 2 {
		t.Errorf("orchestrator select from audit_log = %d, %v; want 2 rows", n, err)
	}
}

// neverRunner lists the tables the runner must have no privilege on at all.
var neverRunner = []string{
	"users", "groups", "group_members", "idp_group_mappings", "grants", "api_tokens", "api_token_grants", "approvals",
	"audit_log", "instance_settings", "freezes", "notifications", "job_sources", "folders",
	"password_resets", "schedules", "schedule_firings", "triggers", "trigger_firings", "trigger_webhook_seen",
	"assistant_requests", "assistant_cards", "metric_totals", "audit_chain", "audit_unsealed", "calendar_feeds",
	"team_digests", "team_digest_sends",
	"change_windows", "emergency_starts",
	"step_approval_votes",
}

var tablePrivileges = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"}

func hasPrivilege(t *testing.T, conn *pgx.Conn, role, table, privilege string) bool {
	t.Helper()
	var ok bool
	err := conn.QueryRow(context.Background(), `SELECT has_table_privilege($1, $2, $3)`, role, "public."+table, privilege).Scan(&ok)
	if err != nil {
		t.Fatalf("has_table_privilege(%s, %s, %s): %v", role, table, privilege, err)
	}
	return ok
}

func TestRunnerRoleNeverListIsClosed(t *testing.T) {
	t.Parallel()
	ownerURL, _, _ := testroles.New(t)
	conn := connect(t, ownerURL)
	for _, table := range neverRunner {
		for _, privilege := range tablePrivileges {
			if hasPrivilege(t, conn, testroles.RunnerRole, table, privilege) {
				t.Errorf("runner has %s on %s", privilege, table)
			}
		}
		var anyColumn bool
		if err := conn.QueryRow(context.Background(),
			`SELECT has_any_column_privilege($1, $2, 'SELECT, INSERT, UPDATE, REFERENCES')`, testroles.RunnerRole, "public."+table).Scan(&anyColumn); err != nil {
			t.Fatal(err)
		}
		if anyColumn {
			t.Errorf("runner has a column privilege on %s", table)
		}
	}
	// The runner never writes runs.
	for _, privilege := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
		if hasPrivilege(t, conn, testroles.RunnerRole, "runs", privilege) {
			t.Errorf("runner has %s on runs", privilege)
		}
	}
}

// expectedPrivileges is the privilege matrix: for every table in public, what
// each service role may do. A table that is not listed here fails the test, so a
// new table needs a deliberate decision about both roles.
var expectedPrivileges = map[string]struct{ orchestrator, runner string }{
	"api_tokens":         {"SELECT INSERT UPDATE DELETE", ""},
	"assistant_cards":    {"SELECT INSERT UPDATE DELETE", ""},
	"assistant_requests": {"SELECT INSERT UPDATE DELETE", ""},
	"metric_totals":      {"SELECT INSERT UPDATE", ""},
	// The chain is append-only for the orchestrator too; the queue is emptied as events are sealed.
	"audit_chain":         {"SELECT INSERT", ""},
	"audit_unsealed":      {"SELECT INSERT DELETE", ""},
	"change_windows":      {"SELECT INSERT UPDATE DELETE", ""},
	"emergency_starts":    {"SELECT INSERT UPDATE DELETE", ""},
	"api_token_grants":    {"SELECT INSERT UPDATE DELETE", ""},
	"approvals":           {"SELECT INSERT UPDATE DELETE", ""},
	"audit_log":           {"SELECT INSERT", ""},
	"calendar_feeds":      {"SELECT INSERT UPDATE DELETE", ""},
	"aws_accounts":        {"SELECT INSERT UPDATE DELETE", ""}, // runner: columns only, checked below
	"connection_checks":   {"SELECT INSERT UPDATE DELETE", ""},
	"folders":             {"SELECT INSERT UPDATE DELETE", ""},
	"freezes":             {"SELECT INSERT UPDATE DELETE", ""},
	"github_connections":  {"SELECT INSERT UPDATE DELETE", "SELECT"},
	"goose_db_version":    {"SELECT", "SELECT"},
	"grants":              {"SELECT INSERT UPDATE DELETE", ""},
	"group_members":       {"SELECT INSERT UPDATE DELETE", ""},
	"groups":              {"SELECT INSERT UPDATE DELETE", ""},
	"idp_group_mappings":  {"SELECT INSERT UPDATE DELETE", ""},
	"instance_settings":   {"SELECT INSERT UPDATE DELETE", ""},
	"inventory_snapshots": {"SELECT INSERT UPDATE DELETE", "SELECT"},
	"inventory_status":    {"SELECT INSERT UPDATE DELETE", ""},
	"job_sources":         {"SELECT INSERT UPDATE DELETE", ""},
	"legs":                {"SELECT INSERT UPDATE DELETE", "SELECT UPDATE"},
	"log_archives":        {"SELECT INSERT UPDATE DELETE", "SELECT"},
	"log_lines":           {"SELECT INSERT UPDATE DELETE", "SELECT INSERT"},
	"notifications":       {"SELECT INSERT UPDATE DELETE", ""},
	"operations":          {"SELECT INSERT UPDATE DELETE", "SELECT INSERT UPDATE"},
	"password_resets":     {"SELECT INSERT UPDATE DELETE", ""},
	"run_locks":           {"SELECT INSERT UPDATE DELETE", ""},
	"run_steps":           {"SELECT INSERT UPDATE DELETE", "SELECT"},
	"run_waits":           {"SELECT INSERT UPDATE", ""},
	"runners":             {"SELECT INSERT UPDATE DELETE", "SELECT INSERT UPDATE"},
	"runs":                {"SELECT INSERT UPDATE DELETE", "SELECT"},
	"schedule_firings":    {"SELECT INSERT UPDATE DELETE", ""},
	"schedules":           {"SELECT INSERT UPDATE DELETE", ""},
	// The runner reads the connection and its encrypted token to call Snyk.
	"snyk_connection": {"SELECT INSERT UPDATE DELETE", "SELECT"},
	// The runner opens its leg's mid-run approvals and cancels them. Its UPDATE is a
	// column grant (state, comment, decided_at) that has_table_privilege does not
	// report, like aws_accounts' columns; TestRunnerRoleCannotForgeStepApprovals
	// checks what it may write.
	"step_approvals":      {"SELECT INSERT UPDATE DELETE", "SELECT INSERT"},
	"step_approval_votes": {"SELECT INSERT UPDATE DELETE", ""},
	"secrets":             {"SELECT INSERT UPDATE DELETE", "SELECT"}, // the plan pins a secret's ARN
	"system_events":       {"SELECT INSERT UPDATE DELETE", "INSERT"},
	"team_digest_sends":   {"SELECT INSERT UPDATE DELETE", ""},
	"team_digests":        {"SELECT INSERT UPDATE DELETE", ""},
	// The runner plans helm steps from Admin, Helm and decrypts a repository's password for the task.
	"helm_settings":       {"SELECT INSERT UPDATE DELETE", "SELECT"},
	"helm_clusters":       {"SELECT INSERT UPDATE DELETE", "SELECT"},
	"helm_repositories":   {"SELECT INSERT UPDATE DELETE", "SELECT"},
	"terragrunt_settings": {"SELECT INSERT UPDATE DELETE", "SELECT"}, // the plan reads Admin, Terragrunt
	// The runner reads the connection and its encrypted key to call TerraDuckTel.
	"terraducktel_connections": {"SELECT INSERT UPDATE DELETE", "SELECT"},
	"trigger_firings":          {"SELECT INSERT UPDATE DELETE", ""},
	"trigger_webhook_seen":     {"SELECT INSERT UPDATE DELETE", ""},
	"triggers":                 {"SELECT INSERT UPDATE DELETE", ""},
	"users":                    {"SELECT INSERT UPDATE DELETE", ""},
}

func grantedPrivileges(t *testing.T, conn *pgx.Conn, role, table string) string {
	t.Helper()
	var granted []string
	for _, privilege := range tablePrivileges {
		if hasPrivilege(t, conn, role, table, privilege) {
			granted = append(granted, privilege)
		}
	}
	return strings.Join(granted, " ")
}

func TestPrivilegeMatrixCoversEveryTable(t *testing.T) {
	t.Parallel()
	ownerURL, _, _ := testroles.New(t)
	conn := connect(t, ownerURL)

	rows, err := conn.Query(context.Background(), `SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, table := range tables {
		seen[table] = true
		want, ok := expectedPrivileges[table]
		if !ok {
			t.Errorf("table %s has no entry in the privilege matrix; decide what each service role may do with it", table)
			continue
		}
		if got := grantedPrivileges(t, conn, testroles.OrchestratorRole, table); got != want.orchestrator {
			t.Errorf("orchestrator on %s: %q, want %q", table, got, want.orchestrator)
		}
		if got := grantedPrivileges(t, conn, testroles.RunnerRole, table); got != want.runner && table != "aws_accounts" {
			t.Errorf("runner on %s: %q, want %q", table, got, want.runner)
		}
	}
	for table := range expectedPrivileges {
		if !seen[table] {
			t.Errorf("the matrix lists %s, which does not exist", table)
		}
	}

	// aws_accounts: the runner reads every column but the discovery secret.
	for _, column := range []string{"discovery_secret_ciphertext"} {
		var ok bool
		if err := conn.QueryRow(context.Background(),
			`SELECT has_column_privilege($1, 'public.aws_accounts', $2, 'SELECT')`, testroles.RunnerRole, column).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		if ok {
			t.Errorf("runner can read aws_accounts.%s", column)
		}
	}
	var name bool
	if err := conn.QueryRow(context.Background(),
		`SELECT has_column_privilege($1, 'public.aws_accounts', 'deploy_secret_ciphertext', 'SELECT')`, testroles.RunnerRole).Scan(&name); err != nil || !name {
		t.Errorf("runner cannot read aws_accounts.deploy_secret_ciphertext: %v", err)
	}
}

func TestSetServicePasswordsLetsTheRoleLogIn(t *testing.T) {
	t.Parallel()
	ownerURL, _, runnerURL := testroles.New(t)
	// Control: the role works with the password the harness set.
	conn := connect(t, runnerURL)
	var who string
	if err := conn.QueryRow(context.Background(), `SELECT current_user`).Scan(&who); err != nil || who != testroles.RunnerRole {
		t.Fatalf("current_user = %q, %v; want %s", who, err, testroles.RunnerRole)
	}

	// An empty secret leaves that role alone; a new one is stored as a SCRAM verifier.
	if err := db.SetServicePasswords(context.Background(), ownerURL, "", "", ""); err != nil {
		t.Fatalf("SetServicePasswords with no secrets: %v", err)
	}
	var verifier string
	if err := connect(t, ownerURL).QueryRow(context.Background(), `SELECT rolpassword FROM pg_authid WHERE rolname = $1`, testroles.RunnerRole).Scan(&verifier); err != nil {
		t.Fatalf("read verifier: %v", err)
	}
	if !strings.HasPrefix(verifier, "SCRAM-SHA-256$4096:") {
		t.Errorf("stored verifier = %.20q..., want a SCRAM-SHA-256 verifier with 4096 iterations", verifier)
	}
	if strings.Contains(verifier, "yumdrake-test-service-role") {
		t.Error("the stored password is in plain text")
	}
}

func TestCheckServiceRole(t *testing.T) {
	t.Parallel()
	ownerURL, orchestratorURL, runnerURL := testroles.New(t)
	ctx := context.Background()
	check := func(t *testing.T, url, service string) error {
		t.Helper()
		pool, err := db.Open(ctx, url)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(pool.Close)
		return db.CheckServiceRole(ctx, pool, service)
	}

	for _, service := range []string{"orchestrator", "runner"} {
		if err := check(t, ownerURL, service); err == nil {
			t.Errorf("the owner connection was accepted as the %s", service)
		}
	}
	if err := check(t, orchestratorURL, "orchestrator"); err != nil {
		t.Errorf("orchestrator role refused: %v", err)
	}
	if err := check(t, runnerURL, "runner"); err != nil {
		t.Errorf("runner role refused: %v", err)
	}

	t.Run("runner with a stray grant", func(t *testing.T) {
		owner := connect(t, ownerURL)
		for _, grant := range []string{
			`GRANT INSERT ON api_tokens TO ` + testroles.RunnerRole,
			`GRANT SELECT ON users TO ` + testroles.RunnerRole,
			`GRANT SELECT (email) ON users TO ` + testroles.RunnerRole,
			`GRANT INSERT (user_id, name, hash) ON api_tokens TO ` + testroles.RunnerRole,
		} {
			if _, err := owner.Exec(ctx, grant); err != nil {
				t.Fatal(err)
			}
			if err := check(t, runnerURL, "runner"); err == nil {
				t.Errorf("runner accepted after %q", grant)
			}
			if _, err := owner.Exec(ctx, strings.Replace(strings.Replace(grant, "GRANT", "REVOKE", 1), " TO ", " FROM ", 1)); err != nil {
				t.Fatal(err)
			}
		}
		if err := check(t, runnerURL, "runner"); err != nil {
			t.Errorf("runner refused after the grants were revoked: %v", err)
		}
	})

	t.Run("superuser and member of the owner", func(t *testing.T) {
		owner := connect(t, ownerURL)
		var ownerRole string
		if err := owner.QueryRow(ctx, `SELECT tableowner FROM pg_tables WHERE tablename = 'audit_log'`).Scan(&ownerRole); err != nil {
			t.Fatal(err)
		}
		parsedOwner, err := url.Parse(ownerURL)
		if err != nil {
			t.Fatal(err)
		}
		suffix := strings.TrimPrefix(parsedOwner.Path, "/yumdrake_test_")
		super, member, noinherit := "check_super_"+suffix, "check_member_"+suffix, "check_noinherit_"+suffix
		for _, statement := range []string{
			fmt.Sprintf(`CREATE ROLE %s LOGIN SUPERUSER PASSWORD 'x'`, super),
			fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD 'x'`, member),
			fmt.Sprintf(`GRANT %s TO %s`, pgx.Identifier{ownerRole}.Sanitize(), member),
			// A member that does not inherit can still SET ROLE to the owner.
			fmt.Sprintf(`CREATE ROLE %s LOGIN NOINHERIT PASSWORD 'x'`, noinherit),
			fmt.Sprintf(`GRANT %s TO %s`, pgx.Identifier{ownerRole}.Sanitize(), noinherit),
		} {
			if _, err := owner.Exec(ctx, statement); err != nil {
				t.Skipf("cannot set up the extra roles (%v)", err)
			}
		}
		t.Cleanup(func() {
			_, _ = owner.Exec(ctx, `DROP ROLE IF EXISTS `+super)
			_, _ = owner.Exec(ctx, `DROP ROLE IF EXISTS `+member)
			_, _ = owner.Exec(ctx, `DROP ROLE IF EXISTS `+noinherit)
		})
		for _, role := range []string{super, member, noinherit} {
			parsed, err := url.Parse(ownerURL)
			if err != nil {
				t.Fatal(err)
			}
			parsed.User = url.UserPassword(role, "x")
			u := parsed.String()
			if err := check(t, u, "orchestrator"); err == nil {
				t.Errorf("role %s was accepted", role)
			}
		}
	})
}

// The runner reads the account row, version included, on every credential
// lookup; the column grant must cover it or deployments stop working.
func TestRunnerCanReadAWSAccountVersion(t *testing.T) {
	t.Parallel()
	ownerURL, _, runnerURL := testroles.New(t)
	owner, runner := connect(t, ownerURL), connect(t, runnerURL)
	ctx := context.Background()
	if _, err := owner.Exec(ctx, `INSERT INTO aws_accounts (name, account_id, discovery_method, discovery_role_arn, deploy_method, deploy_role_arn)
		VALUES ('prod', '123456789012', 'role', 'arn:aws:iam::123456789012:role/read', 'role', 'arn:aws:iam::123456789012:role/deploy')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	account, err := store.AWSAccountByAccountID(ctx, runner, "123456789012")
	if err != nil {
		t.Fatalf("runner reading the account: %v", err)
	}
	if account.Version != 1 {
		t.Fatalf("version = %d, want 1", account.Version)
	}
}

// seedStepApprovalLeg creates the user, run and leg a step approval hangs on, as the owner.
func seedStepApprovalLeg(t *testing.T, ownerURL string) (runID, legID, userID int64) {
	t.Helper()
	ctx := context.Background()
	owner, err := db.Open(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	user, err := store.CreateLocalUser(ctx, owner, "starter@example.test", "Starter", "local", "")
	if err != nil {
		t.Fatal(err)
	}
	folder, err := store.CreateFolder(ctx, owner, "services")
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.CreateJobSource(ctx, owner, store.JobSource{FolderID: folder.ID, Repo: "acme/jobs", Branch: "main", Path: "deploy.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.ActivateSnapshot(ctx, owner, "inv1", []byte(`{}`), nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	zero := int64(0)
	run, err := store.InsertRun(ctx, owner, store.Run{
		Kind: "deploy", JobSourceID: source.ID, JobID: "deploy-api", JobSnapshot: []byte(`{"id":"deploy-api"}`),
		InventoryCommit: "inv1", JobCommit: "job1", InventorySnapshotID: snapshot.ID, Environment: "prod-eu", Label: "prod",
		AWSAccount: "111122223333", FolderID: folder.ID, Selection: []byte(`{}`), State: "running", RequestedBy: user.ID, Via: "web",
	}, []store.RunStep{{Name: "apply", Use: "terragrunt-apply", Needs: []byte(`[]`)}},
		[]store.Leg{{Kind: "step", StepID: &zero, Service: "ws", State: "running", RunnerID: "r1"}})
	if err != nil {
		t.Fatal(err)
	}
	legs, err := store.LegsOfRun(ctx, owner, run.ID)
	if err != nil || len(legs) != 1 {
		t.Fatalf("legs = %v, %v", legs, err)
	}
	return run.ID, legs[0].ID, user.ID
}

const insertStepApproval = `INSERT INTO step_approvals (run_id, leg_id, key, step_name, requested_by, expires_at, state, decided_by, decided_at, announced_at)
	VALUES ($1, $2, $3, 'apply', $4, now() + interval '1 hour', $5, $6::jsonb, $7, $8)`

func TestRunnerRoleCannotForgeStepApprovals(t *testing.T) {
	t.Parallel()
	ownerURL, orchestratorURL, runnerURL := testroles.New(t)
	owner, orchestrator, runner := connect(t, ownerURL), connect(t, orchestratorURL), connect(t, runnerURL)
	ctx := context.Background()
	runID, legID, userID := seedStepApprovalLeg(t, ownerURL)
	now := time.Now()

	// Rows that are decided or announced cannot be inserted by the runner.
	person := `[{"user_id":1,"email":"a@example.test","name":"A"}]`
	for name, args := range map[string][]any{
		"approved":     {"approved", "[]", nil, nil},
		"cancelled":    {"cancelled", "[]", nil, nil},
		"with voters":  {"open", person, nil, nil},
		"with decided": {"open", "[]", now, nil},
		"announced":    {"open", "[]", nil, now},
	} {
		_, err := runner.Exec(ctx, insertStepApproval, append([]any{runID, legID, "forged-" + strings.ReplaceAll(name, " ", "-"), userID}, args...)...)
		wantPrivilegeError(t, err, "runner inserting a request "+name)
	}

	// An open request is what the runner may insert.
	if _, err := runner.Exec(ctx, insertStepApproval, runID, legID, "apply", userID, "open", "[]", nil, nil); err != nil {
		t.Fatalf("runner inserting an open request: %v", err)
	}
	var id int64
	if err := runner.QueryRow(ctx, `SELECT id FROM step_approvals WHERE leg_id = $1 AND key = 'apply'`, legID).Scan(&id); err != nil {
		t.Fatal(err)
	}

	for name, update := range map[string]string{
		"approving":          `UPDATE step_approvals SET state = 'approved', decided_at = now() WHERE id = $1`,
		"rejecting":          `UPDATE step_approvals SET state = 'rejected' WHERE id = $1`,
		"expiring":           `UPDATE step_approvals SET state = 'expired' WHERE id = $1`,
		"writing decided_by": `UPDATE step_approvals SET decided_by = '[{"user_id":1}]' WHERE id = $1`,
		"writing required":   `UPDATE step_approvals SET required = 1 WHERE id = $1`,
		"announcing":         `UPDATE step_approvals SET announced_at = now() WHERE id = $1`,
		"moving expiry":      `UPDATE step_approvals SET expires_at = now() + interval '1 year' WHERE id = $1`,
	} {
		_, err := runner.Exec(ctx, update, id)
		wantPrivilegeError(t, err, "runner "+name)
	}
	var state string
	if err := owner.QueryRow(ctx, `SELECT state FROM step_approvals WHERE id = $1`, id).Scan(&state); err != nil || state != "open" {
		t.Fatalf("state after refused updates = %q, %v; want open", state, err)
	}

	// The orchestrator is not limited by the guard.
	if _, err := orchestrator.Exec(ctx,
		`UPDATE step_approvals SET state = 'approved', decided_by = '[{"user_id":1}]', decided_at = now(), announced_at = now() WHERE id = $1`, id); err != nil {
		t.Fatalf("orchestrator deciding: %v", err)
	}
	// A decided request cannot be cancelled by the runner.
	_, err := runner.Exec(ctx, `UPDATE step_approvals SET state = 'cancelled' WHERE id = $1`, id)
	wantPrivilegeError(t, err, "runner cancelling a decided request")

	// Cancelling an open one works.
	if _, err := runner.Exec(ctx, insertStepApproval, runID, legID, "second", userID, "open", "[]", nil, nil); err != nil {
		t.Fatal(err)
	}
	tag, err := runner.Exec(ctx, `UPDATE step_approvals SET state = 'cancelled', comment = 'the leg was cancelled', decided_at = now() WHERE leg_id = $1 AND key = 'second' AND state = 'open'`, legID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("runner cancelling an open request: %v, rows %d", err, tag.RowsAffected())
	}
}
