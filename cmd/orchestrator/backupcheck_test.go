package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/backupcheck"
	"github.com/rcss-labs/yumdrake/internal/db"
)

const (
	fakeCheckURL = "postgres://checker@db.example.test/postgres"
	fakeWebhook  = "https://hooks.example.test/services/fake"
)

type backupCheckStubs struct {
	runCalls    int
	gotOpts     backupcheck.Options
	postCalls   int
	postWebhook string
	postText    string
}

// stubBackupCheck replaces both package hooks for one test and restores them
// when the test ends.
func stubBackupCheck(t *testing.T, report backupcheck.Report, postErr error) *backupCheckStubs {
	t.Helper()
	stubs := &backupCheckStubs{}
	prevRun, prevPost := runBackupCheck, postBackupFailure
	t.Cleanup(func() {
		runBackupCheck = prevRun
		postBackupFailure = prevPost
	})
	runBackupCheck = func(_ context.Context, opts backupcheck.Options) backupcheck.Report {
		stubs.runCalls++
		stubs.gotOpts = opts
		return report
	}
	postBackupFailure = func(_ context.Context, _ *http.Client, webhookURL, text string) error {
		stubs.postCalls++
		stubs.postWebhook = webhookURL
		stubs.postText = text
		return postErr
	}
	return stubs
}

func mapEnv(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func checkEnv(webhook string) map[string]string {
	env := map[string]string{"YUMDRAKE_BACKUP_CHECK_DATABASE_URL": fakeCheckURL}
	if webhook != "" {
		env["YUMDRAKE_BACKUP_CHECK_SLACK_WEBHOOK_URL"] = webhook
	}
	return env
}

func TestBackupCheckNeedsDump(t *testing.T) {
	stubs := stubBackupCheck(t, backupcheck.Report{}, nil)
	var stderr bytes.Buffer

	code := backupCheck(context.Background(), nil, mapEnv(checkEnv("")), &bytes.Buffer{}, &stderr)

	if code != backupcheck.ExitUsage {
		t.Fatalf("exit = %d, want %d", code, backupcheck.ExitUsage)
	}
	if stubs.runCalls != 0 {
		t.Fatalf("run called %d times, want 0", stubs.runCalls)
	}
	if !strings.Contains(stderr.String(), "--dump") {
		t.Fatalf("stderr does not name --dump:\n%s", stderr.String())
	}
}

func TestBackupCheckNeedsServerURL(t *testing.T) {
	stubs := stubBackupCheck(t, backupcheck.Report{}, nil)
	var stderr bytes.Buffer

	code := backupCheck(context.Background(), []string{"--dump", "dump.fc"}, mapEnv(map[string]string{}), &bytes.Buffer{}, &stderr)

	if code != backupcheck.ExitUsage {
		t.Fatalf("exit = %d, want %d", code, backupcheck.ExitUsage)
	}
	if stubs.runCalls != 0 {
		t.Fatalf("run called %d times, want 0", stubs.runCalls)
	}
	if !strings.Contains(stderr.String(), "YUMDRAKE_BACKUP_CHECK_DATABASE_URL") {
		t.Fatalf("stderr does not name the variable:\n%s", stderr.String())
	}
}

func TestBackupCheckRejectsHTTPWebhook(t *testing.T) {
	stubs := stubBackupCheck(t, backupcheck.Report{}, nil)
	var stderr bytes.Buffer

	code := backupCheck(context.Background(), []string{"--dump", "dump.fc"},
		mapEnv(checkEnv("http://hooks.example.test/services/fake")), &bytes.Buffer{}, &stderr)

	if code != backupcheck.ExitUsage {
		t.Fatalf("exit = %d, want %d", code, backupcheck.ExitUsage)
	}
	if stubs.runCalls != 0 {
		t.Fatalf("run called %d times, want 0", stubs.runCalls)
	}
	if !strings.Contains(stderr.String(), "must be an https URL") {
		t.Fatalf("stderr does not explain the webhook rule:\n%s", stderr.String())
	}
}

func TestBackupCheckHelpExitsZero(t *testing.T) {
	stubs := stubBackupCheck(t, backupcheck.Report{}, nil)

	code := backupCheck(context.Background(), []string{"-h"}, mapEnv(checkEnv("")), &bytes.Buffer{}, &bytes.Buffer{})

	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if stubs.runCalls != 0 {
		t.Fatalf("run called %d times, want 0", stubs.runCalls)
	}
}

func TestBackupCheckPassedPrintsAndSkipsSlack(t *testing.T) {
	stubs := stubBackupCheck(t, backupcheck.Report{}, nil)
	var stdout bytes.Buffer

	code := backupCheck(context.Background(), []string{"--dump", "dump.fc"},
		mapEnv(checkEnv(fakeWebhook)), &stdout, &bytes.Buffer{})

	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.HasSuffix(stdout.String(), "backup check passed\n") {
		t.Fatalf("stdout does not end with the pass line:\n%s", stdout.String())
	}
	if stubs.postCalls != 0 {
		t.Fatalf("Slack posted %d times on a pass, want 0", stubs.postCalls)
	}
}

func TestBackupCheckFailurePostsSlack(t *testing.T) {
	report := backupcheck.Report{Failures: []backupcheck.Failure{{Code: 5, Message: "runs: no rows"}}}
	stubs := stubBackupCheck(t, report, nil)
	var stdout bytes.Buffer

	code := backupCheck(context.Background(), []string{"--dump", "dump.fc"},
		mapEnv(checkEnv(fakeWebhook)), &stdout, &bytes.Buffer{})

	if code != 5 {
		t.Fatalf("exit = %d, want 5", code)
	}
	if !strings.Contains(stdout.String(), "backup check FAILED: runs: no rows") {
		t.Fatalf("stdout does not print the failure:\n%s", stdout.String())
	}
	if stubs.postCalls != 1 {
		t.Fatalf("Slack posted %d times, want 1", stubs.postCalls)
	}
	if stubs.postWebhook != fakeWebhook {
		t.Fatalf("Slack webhook = %q, want the configured one", stubs.postWebhook)
	}
	if want := "Yumdrake backup check failed (exit 5): runs: no rows"; stubs.postText != want {
		t.Fatalf("Slack text = %q, want %q", stubs.postText, want)
	}
}

func TestBackupCheckFailureWithoutWebhookLogs(t *testing.T) {
	report := backupcheck.Report{Failures: []backupcheck.Failure{{Code: 5, Message: "runs: no rows"}}}
	stubs := stubBackupCheck(t, report, nil)
	var stderr bytes.Buffer

	code := backupCheck(context.Background(), []string{"--dump", "dump.fc"},
		mapEnv(checkEnv("")), &bytes.Buffer{}, &stderr)

	if code != 5 {
		t.Fatalf("exit = %d, want 5", code)
	}
	if !strings.Contains(stderr.String(), "not posting to Slack") {
		t.Fatalf("stderr does not say Slack was skipped:\n%s", stderr.String())
	}
	if stubs.postCalls != 0 {
		t.Fatalf("Slack posted %d times without a webhook, want 0", stubs.postCalls)
	}
}

func TestBackupCheckSlackErrorKeepsExitCode(t *testing.T) {
	report := backupcheck.Report{Failures: []backupcheck.Failure{{Code: 5, Message: "runs: no rows"}}}
	stubBackupCheck(t, report, errors.New("slack webhook: HTTP 500"))
	var stderr bytes.Buffer

	code := backupCheck(context.Background(), []string{"--dump", "dump.fc"},
		mapEnv(checkEnv(fakeWebhook)), &bytes.Buffer{}, &stderr)

	if code != 5 {
		t.Fatalf("exit = %d, want 5", code)
	}
	if !strings.Contains(stderr.String(), "backup-check: slack:") {
		t.Fatalf("stderr does not report the Slack error:\n%s", stderr.String())
	}
}

func TestBackupCheckOptions(t *testing.T) {
	stubs := stubBackupCheck(t, backupcheck.Report{}, nil)
	const liveURL = "postgres://app@db.example.test/yumdrake"
	const migrateURL = "postgres://owner@db.example.test/yumdrake"
	env := map[string]string{
		"YUMDRAKE_BACKUP_CHECK_DATABASE_URL":      fakeCheckURL,
		"YUMDRAKE_BACKUP_CHECK_DATABASE_PASSWORD": "fake-pw",
		"YUMDRAKE_DATABASE_URL":                   liveURL,
		"YUMDRAKE_MIGRATE_DATABASE_URL":           migrateURL,
	}
	args := []string{
		"--dump", "/backups/yumdrake.dump",
		"--pg-restore", "/opt/pg/bin/pg_restore",
		"--scratch-database", "yumdrake_check_1",
		"--allow-empty",
	}

	code := backupCheck(context.Background(), args, mapEnv(env), &bytes.Buffer{}, &bytes.Buffer{})

	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	opts := stubs.gotOpts
	if !strings.Contains(opts.ServerURL, "checker:fake-pw@") {
		t.Fatalf("ServerURL does not carry the merged password: %q", opts.ServerURL)
	}
	if want := []string{liveURL, migrateURL}; !slices.Equal(opts.LiveURLs, want) {
		t.Fatalf("LiveURLs = %v, want %v", opts.LiveURLs, want)
	}
	if opts.WantVersion != db.LatestVersion() {
		t.Fatalf("WantVersion = %d, want %d", opts.WantVersion, db.LatestVersion())
	}
	restorer, ok := opts.Restorer.(backupcheck.PgRestore)
	if !ok || restorer.Path != "/opt/pg/bin/pg_restore" {
		t.Fatalf("Restorer = %#v, want PgRestore with the --pg-restore path", opts.Restorer)
	}
	if opts.ScratchName != "yumdrake_check_1" {
		t.Fatalf("ScratchName = %q, want yumdrake_check_1", opts.ScratchName)
	}
	if !opts.AllowEmpty {
		t.Fatal("AllowEmpty = false, want true")
	}
	if opts.DumpPath != "/backups/yumdrake.dump" {
		t.Fatalf("DumpPath = %q, want the --dump path", opts.DumpPath)
	}
}

func TestBackupCheckSlackTextIsFirstLineOnly(t *testing.T) {
	long := strings.Repeat("x", 400)
	report := backupcheck.Report{Failures: []backupcheck.Failure{{
		Code:    3,
		Message: "restore failed: " + long + "\nCONTEXT: COPY users, line 1: \"fake-row-data\"",
	}}}
	stubs := stubBackupCheck(t, report, nil)
	var stdout bytes.Buffer

	backupCheck(context.Background(), []string{"--dump", "dump.fc"},
		mapEnv(checkEnv(fakeWebhook)), &stdout, &bytes.Buffer{})

	if strings.Contains(stubs.postText, "fake-row-data") || strings.Contains(stubs.postText, "\n") {
		t.Fatalf("Slack text carries more than the first line: %q", stubs.postText)
	}
	prefix := "Yumdrake backup check failed (exit 3): "
	message := strings.TrimPrefix(stubs.postText, prefix)
	if !strings.HasSuffix(message, "…") || len([]rune(message)) != 301 {
		t.Fatalf("message = %q (%d runes), want 300 characters and an ellipsis", message, len([]rune(message)))
	}
	if !strings.Contains(stdout.String(), "fake-row-data") {
		t.Fatalf("stdout lost the full message:\n%s", stdout.String())
	}
}

func TestBackupCheckSlackPostsAfterTimeout(t *testing.T) {
	report := backupcheck.Report{Failures: []backupcheck.Failure{{Code: 1, Message: "timed out"}}}
	stubs := stubBackupCheck(t, report, nil)
	runBackupCheck = func(ctx context.Context, _ backupcheck.Options) backupcheck.Report {
		<-ctx.Done()
		return report
	}
	var postErr error
	postBackupFailure = func(ctx context.Context, _ *http.Client, _, _ string) error {
		stubs.postCalls++
		postErr = ctx.Err()
		return nil
	}

	backupCheck(context.Background(), []string{"--dump", "dump.fc", "--timeout", "1ms"},
		mapEnv(checkEnv(fakeWebhook)), &bytes.Buffer{}, &bytes.Buffer{})

	if stubs.postCalls != 1 {
		t.Fatalf("Slack posted %d times, want 1", stubs.postCalls)
	}
	if postErr != nil {
		t.Fatalf("the Slack post context is already done: %v", postErr)
	}
}
