package backupcheck

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const fakePgRestoreScript = `#!/bin/sh
printf '%s\n' "$@" > "$FAKE_ARGS"
printf '%s' "${PGPASSWORD-unset}" > "$FAKE_PW"
echo "fake stderr line" >&2
if [ -n "${FAKE_ECHO_PW-}" ]; then echo "pw=$PGPASSWORD" >&2; fi
exit "${FAKE_EXIT:-0}"
`

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake pg_restore is a shell script")
	}
}

// writeFakePgRestore writes an executable fake pg_restore into t.TempDir()
// and points the FAKE_* variables at files in that same directory.
func writeFakePgRestore(t *testing.T) (path, argsFile, pwFile string) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "pg_restore")
	if err := os.WriteFile(path, []byte(fakePgRestoreScript), 0o755); err != nil { //nolint:gosec // the fake must be executable
		t.Fatal(err)
	}
	argsFile = filepath.Join(dir, "args.txt")
	pwFile = filepath.Join(dir, "pw.txt")
	t.Setenv("FAKE_ARGS", argsFile)
	t.Setenv("FAKE_PW", pwFile)
	t.Setenv("FAKE_EXIT", "0")
	return path, argsFile, pwFile
}

func readFileLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestPgRestorePassesFlagsAndPasswordInEnv(t *testing.T) {
	skipOnWindows(t)
	path, argsFile, pwFile := writeFakePgRestore(t)
	const password = "fake-pw-123"
	targetURL := "postgres://checker:" + password + "@db.example.test:5432/yumdrake_backup_check_abc?sslmode=disable"

	err := PgRestore{Path: path}.Restore(context.Background(), "/tmp/x.dump", targetURL)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}

	wantArgs := []string{
		"--no-owner",
		"--no-privileges",
		"--exit-on-error",
		"--dbname=postgres://checker@db.example.test:5432/yumdrake_backup_check_abc?sslmode=disable",
		"/tmp/x.dump",
	}
	gotArgs := readFileLines(t, argsFile)
	if strings.Join(gotArgs, "\n") != strings.Join(wantArgs, "\n") {
		t.Fatalf("args = %q, want %q", gotArgs, wantArgs)
	}
	for _, arg := range gotArgs {
		if strings.Contains(arg, password) {
			t.Fatalf("password found in argv element %q", arg)
		}
	}
	if got := readFileString(t, pwFile); got != password {
		t.Fatalf("PGPASSWORD in child = %q, want %q", got, password)
	}
}

func TestPgRestoreNoPasswordLeavesEnv(t *testing.T) {
	skipOnWindows(t)
	path, _, pwFile := writeFakePgRestore(t)
	t.Setenv("PGPASSWORD", "from-env-fake")

	err := PgRestore{Path: path}.Restore(context.Background(), "/tmp/x.dump",
		"postgres://checker@db.example.test:5432/yumdrake_backup_check_abc?sslmode=disable")
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := readFileString(t, pwFile); got != "from-env-fake" {
		t.Fatalf("PGPASSWORD in child = %q, want %q", got, "from-env-fake")
	}
}

func TestPgRestoreFailureWrapsErrRestoreFailed(t *testing.T) {
	skipOnWindows(t)
	path, _, _ := writeFakePgRestore(t)
	t.Setenv("FAKE_EXIT", "1")
	t.Setenv("FAKE_ECHO_PW", "1")
	const password = "fake-pw-123"
	targetURL := "postgres://checker:" + password + "@db.example.test:5432/yumdrake_backup_check_abc?sslmode=disable"

	err := PgRestore{Path: path}.Restore(context.Background(), "/tmp/x.dump", targetURL)
	if err == nil {
		t.Fatal("Restore: want error, got nil")
	}
	if !errors.Is(err, ErrRestoreFailed) {
		t.Fatalf("error %v does not wrap ErrRestoreFailed", err)
	}
	msg := err.Error()
	for _, want := range []string{"pg_restore exit 1", "fake stderr line", "pw=xxxxx"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q does not contain %q", msg, want)
		}
	}
	if strings.Contains(msg, password) {
		t.Fatalf("error %q contains the password", msg)
	}
}

func TestPgRestoreMissingProgram(t *testing.T) {
	skipOnWindows(t)
	missing := filepath.Join(t.TempDir(), "nope")

	err := PgRestore{Path: missing}.Restore(context.Background(), "/tmp/x.dump",
		"postgres://checker:fake-pw-123@db.example.test:5432/yumdrake_backup_check_abc")
	if err == nil {
		t.Fatal("Restore: want error, got nil")
	}
	if errors.Is(err, ErrRestoreFailed) {
		t.Fatalf("error %v wraps ErrRestoreFailed; a missing program is not a failed restore", err)
	}
	if strings.Contains(err.Error(), "fake-pw-123") {
		t.Fatalf("error %q contains the password", err)
	}
}

func TestPgRestoreCancelledIsNotRestoreFailed(t *testing.T) {
	skipOnWindows(t)
	path := filepath.Join(t.TempDir(), "pg_restore")
	// exec, so the kill reaches the sleep and not only its shell.
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 5\n"), 0o755); err != nil { //nolint:gosec // the fake must be executable
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	err := PgRestore{Path: path}.Restore(ctx, "/tmp/x.dump",
		"postgres://checker@db.example.test:5432/yumdrake_backup_check_abc")
	if err == nil {
		t.Fatal("Restore: want error, got nil")
	}
	if errors.Is(err, ErrRestoreFailed) {
		t.Fatalf("error %v wraps ErrRestoreFailed; a timeout is not a failed restore", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error %v does not wrap context.DeadlineExceeded", err)
	}
}

func TestPgRestoreKeepsOnlyLibpqParams(t *testing.T) {
	skipOnWindows(t)
	path, argsFile, _ := writeFakePgRestore(t)
	targetURL := "postgres://checker@db.example.test:5432/yumdrake_backup_check_abc" +
		"?sslmode=require&pool_max_conns=4&search_path=public&application_name=x&sslpassword=fake-key-pw&default_query_exec_mode=simple_protocol"

	if err := (PgRestore{Path: path}).Restore(context.Background(), "/tmp/x.dump", targetURL); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	want := "--dbname=postgres://checker@db.example.test:5432/yumdrake_backup_check_abc?application_name=x&sslmode=require"
	gotArgs := readFileLines(t, argsFile)
	if !slices.Contains(gotArgs, want) {
		t.Fatalf("args = %q, want one to be %q", gotArgs, want)
	}
}

func TestPgRestorePasswordQueryParamMovesToEnv(t *testing.T) {
	skipOnWindows(t)
	path, argsFile, pwFile := writeFakePgRestore(t)
	const password = "fake-query-pw"

	err := PgRestore{Path: path}.Restore(context.Background(), "/tmp/x.dump",
		"postgres://checker@db.example.test:5432/yumdrake_backup_check_abc?sslmode=disable&password="+password)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	for _, arg := range readFileLines(t, argsFile) {
		if strings.Contains(arg, password) {
			t.Fatalf("password found in argv element %q", arg)
		}
	}
	if got := readFileString(t, pwFile); got != password {
		t.Fatalf("PGPASSWORD in child = %q, want %q", got, password)
	}

	// The userinfo password wins over the query parameter.
	err = PgRestore{Path: path}.Restore(context.Background(), "/tmp/x.dump",
		"postgres://checker:fake-user-pw@db.example.test:5432/yumdrake_backup_check_abc?password="+password)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := readFileString(t, pwFile); got != "fake-user-pw" {
		t.Fatalf("PGPASSWORD in child = %q, want the userinfo password", got)
	}
}
