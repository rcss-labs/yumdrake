package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const validTree = "../../internal/spec/testdata/valid"

func runValidate(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestValidTreeExits0(t *testing.T) {
	code, stdout, stderr := runValidate(t, validTree, "--job", validTree+"/jobs/deploy-backend.yaml")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr)
	}
	if got, want := strings.TrimSpace(stdout), "OK: 5 environments, 2 services, 1 jobs"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
}

func TestInvalidTreeExits1AndPrintsFileLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "inventory")
	if err := os.CopyFS(dir, os.DirFS(validTree)); err != nil {
		t.Fatal(err)
	}
	broken := "apiVersion: yumdrake/v1\nkind: Service\nname: orders\nbogus: 1\nenvironments:\n  dev-02:\n    ecs_service: x\n"
	if err := os.WriteFile(filepath.Join(dir, "services", "orders.yaml"), []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runValidate(t, dir)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !regexp.MustCompile(`(?m)^.*services/orders\.yaml:\d+: `).MatchString(stderr) {
		t.Errorf("stderr has no services/*.yaml:<line>: problem line:\n%s", stderr)
	}
	if !strings.HasPrefix(stdout, "FAILED: ") {
		t.Errorf("stdout = %q, want prefix %q", stdout, "FAILED: ")
	}
}

func TestMissingDirectoryExits1(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	code, stdout, stderr := runValidate(t, missing)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr, "accounts.yaml") {
		t.Errorf("stderr = %q, want it to name accounts.yaml", stderr)
	}
	if !strings.HasPrefix(stdout, "FAILED: ") {
		t.Errorf("stdout = %q, want prefix %q", stdout, "FAILED: ")
	}
}

func TestUsageErrorsExit2(t *testing.T) {
	cases := map[string][]string{
		"no arguments":            {},
		"bad flag":                {"--bogus", "dir"},
		"job flag without a file": {"dir", "--job"},
		"two directories":         {"one", "two"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := runValidate(t, args...)
			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, "usage") {
				t.Errorf("stderr = %q, want usage text", stderr)
			}
		})
	}
}

func TestHelpExits0WithUsageOnStdout(t *testing.T) {
	code, stdout, _ := runValidate(t, "-h")
	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if !strings.Contains(stdout, "usage") {
		t.Errorf("stdout = %q, want usage text", stdout)
	}
}

func TestFollowsAnIncludeInTheJobsFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "inventory")
	if err := os.CopyFS(dir, os.DirFS(validTree)); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(validTree, "jobs", "deploy-backend.yaml")) //nolint:gosec // fixed fixture path
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(string(original), "\nsteps:\n")
	job := head + "\nsteps:\n  - include: steps/roll.yaml\n    as: roll\n"
	steps := "apiVersion: yumdrake/v1\nkind: Steps\nsteps:\n  - name: config\n    use: copy-config\n    group: backends\n"
	jobFile := filepath.Join(dir, "jobs", "with-include.yaml")
	if err := os.MkdirAll(filepath.Join(dir, "jobs", "steps"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jobFile, []byte(job), 0o600); err != nil { //nolint:gosec // a file in the test's temporary folder
		t.Fatal(err)
	}
	stepsFile := filepath.Join(dir, "jobs", "steps", "roll.yaml")
	if err := os.WriteFile(stepsFile, []byte(steps), 0o600); err != nil {
		t.Fatal(err)
	}

	if code, _, stderr := runValidate(t, dir, "--job", jobFile); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr)
	}

	// A problem in the steps file is reported against the job that includes it.
	if err := os.WriteFile(stepsFile, []byte(strings.Replace(steps, "backends", "nowhere", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runValidate(t, dir, "--job", jobFile)
	if code != 1 || !strings.Contains(stderr, `include "steps/roll.yaml", step "config": step "roll-config" uses group "nowhere"`) {
		t.Fatalf("exit code = %d, stderr: %s", code, stderr)
	}
}

func TestJobFilesThatSpellAFolderDifferentlyAreReportedButStillPass(t *testing.T) {
	dir := t.TempDir()
	original, err := os.ReadFile(filepath.Join(validTree, "jobs", "deploy-backend.yaml")) //nolint:gosec // fixed fixture path
	if err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(dir, "first.yaml")
	second := filepath.Join(dir, "second.yaml")
	text := string(original)
	if err := os.WriteFile(first, []byte(strings.Replace(text, "folder: Backend", "folder: Backend/Preprod", 1)), 0o600); err != nil { //nolint:gosec // temporary folder
		t.Fatal(err)
	}
	other := strings.Replace(text, "job: deploy-backend", "job: other", 1)
	if err := os.WriteFile(second, []byte(strings.Replace(other, "folder: Backend", "folder: backend/PreProd", 1)), 0o600); err != nil { //nolint:gosec // temporary folder
		t.Fatal(err)
	}

	code, stdout, stderr := runValidate(t, validTree, "--job", first, "--job", second)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (a warning does not fail); stderr: %s", code, stderr)
	}
	for _, want := range []string{"warning", "Backend", "backend", "Preprod", "PreProd", first, second} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr does not mention %q:\n%s", want, stderr)
		}
	}
	if !strings.HasPrefix(stdout, "OK: ") || !strings.Contains(stdout, "warning") {
		t.Errorf("stdout = %q, want OK with a warning count", stdout)
	}

	// One file alone, or files that agree, say nothing.
	if code, _, stderr := runValidate(t, validTree, "--job", first); code != 0 || stderr != "" {
		t.Errorf("one file: exit %d, stderr %q", code, stderr)
	}
}
