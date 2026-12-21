package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func handoffFixture() map[string]any {
	return map[string]any{
		"headline":  "Run 4812 of job roll-backends in dev-01 is failed",
		"prompt":    "# the full inline prompt",
		"truncated": false,
		"files": []map[string]string{
			{"name": "run.md", "content": "# Run\n\n- Run: 4812\n"},
			{"name": "steps.md", "content": "# Steps\n"},
			{"name": "failed-step-log.txt", "content": "billing line 1\n"},
		},
	}
}

func investigateHarness(t *testing.T) (*harness, *fakeAPI) {
	h, api := apiHarness(t)
	api.reply("GET /api/v1/runs/{id}/handoff", 200, handoffFixture())
	h.tempRoot = t.TempDir()
	return h, api
}

func foundDir(t *testing.T, root string) string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		t.Fatalf("want one new folder in %s, got %v (%v)", root, entries, err)
	}
	return filepath.Join(root, entries[0].Name())
}

func TestInvestigateRunWritesFilesAndStartsClaudeCodeWithAPromptThatNamesThem(t *testing.T) {
	h, api := investigateHarness(t)
	h.claudePath = "/usr/local/bin/claude"
	h.claudeExit = 3
	code, _, stderr := h.run("investigate", "run", "4812")
	if code != 3 {
		t.Fatalf("exit %d, want Claude Code's own exit code 3: %s", code, stderr)
	}
	if len(api.requests("GET /api/v1/runs/4812/handoff")) != 1 {
		t.Fatalf("requests = %+v", api.reqs)
	}
	dir := foundDir(t, h.tempRoot)
	got, err := os.ReadFile(filepath.Join(dir, "failed-step-log.txt")) //nolint:gosec // a path in the test's own temp folder
	if err != nil || string(got) != "billing line 1\n" {
		t.Fatalf("log file = %q, %v", got, err)
	}
	info, _ := os.Stat(filepath.Join(dir, "run.md"))
	if info.Mode().Perm() != 0o600 {
		t.Errorf("evidence files hold logs: mode %v, want 0600", info.Mode().Perm())
	}
	if len(h.claudeRuns) != 1 || h.claudeRuns[0].Path != "/usr/local/bin/claude" {
		t.Fatalf("claude runs = %+v", h.claudeRuns)
	}
	prompt := h.claudeRuns[0].Prompt
	contains(t, "prompt", prompt, "Run 4812 of job roll-backends", filepath.Join(dir, "run.md"), filepath.Join(dir, "steps.md"),
		filepath.Join(dir, "failed-step-log.txt"), "root cause", "fix")
	if !strings.Contains(strings.ToLower(prompt), "do not change") {
		t.Errorf("the prompt must say not to change infrastructure:\n%s", prompt)
	}
}

func TestInvestigateRunAcceptsARunURL(t *testing.T) {
	h, api := investigateHarness(t)
	h.claudePath = "/bin/claude"
	if code, _, stderr := h.run("investigate", "run", "https://yumdrake.example.com/runs/4812?tab=log"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if len(api.requests("GET /api/v1/runs/4812/handoff")) != 1 {
		t.Errorf("requests = %+v", api.reqs)
	}
	if code, _, _ := h.run("investigate", "run", "https://yumdrake.example.com/jobs/4812"); code != 2 {
		t.Errorf("a URL that is not a run = %d, want 2", code)
	}
}

func TestInvestigateRunPrintOnlyPrintsThePromptAndStartsNothing(t *testing.T) {
	h, _ := investigateHarness(t)
	h.claudePath = "/bin/claude"
	code, stdout, stderr := h.run("investigate", "run", "4812", "--print")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	dir := foundDir(t, h.tempRoot)
	contains(t, "stdout", stdout, "Run 4812 of job", filepath.Join(dir, "run.md"))
	if len(h.claudeRuns) != 0 {
		t.Error("--print started Claude Code")
	}
	if strings.Contains(stdout, "Evidence folder") {
		t.Errorf("--print prints the prompt and nothing else on standard output:\n%s", stdout)
	}
}

func TestInvestigateRunWithoutClaudeOnPathPrintsPromptFolderAndHowToStartIt(t *testing.T) {
	h, _ := investigateHarness(t)
	code, stdout, stderr := h.run("investigate", "run", "4812")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	dir := foundDir(t, h.tempRoot)
	contains(t, "output", stdout+stderr, "claude", "not found", dir, "Run 4812 of job", "claude \"$(cat")
	if len(h.claudeRuns) != 0 {
		t.Error("claude was started although it is not installed")
	}
	if _, err := os.Stat(filepath.Join(dir, "prompt.md")); err != nil {
		t.Errorf("the prompt is kept in the folder for the fallback: %v", err)
	}
}

func TestInvestigateRunDirChoosesWhereTheFolderGoes(t *testing.T) {
	h, _ := investigateHarness(t)
	parent := filepath.Join(t.TempDir(), "evidence")
	h.claudePath = "/bin/claude"
	if code, _, stderr := h.run("investigate", "run", "4812", "--dir", parent); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	foundDir(t, parent)
	if entries, _ := os.ReadDir(h.tempRoot); len(entries) != 0 {
		t.Errorf("the default temp folder was used too: %v", entries)
	}
}

func TestInvestigateRunRefusesFileNamesThatEscapeTheFolder(t *testing.T) {
	h, api := investigateHarness(t)
	h.claudePath = "/bin/claude"
	bad := handoffFixture()
	bad["files"] = []map[string]string{{"name": "../../evil", "content": "x"}}
	api.reply("GET /api/v1/runs/{id}/handoff", 200, bad)
	if code, _, _ := h.run("investigate", "run", "4812"); code == 0 {
		t.Error("a file name with a path was written")
	}
	if len(h.claudeRuns) != 0 {
		t.Error("claude started")
	}
}

func TestInvestigateRunNeedsOneRunAndAServerAnswer(t *testing.T) {
	h, api := investigateHarness(t)
	if code, _, _ := h.run("investigate", "run"); code != 2 {
		t.Errorf("no run = %d, want 2", code)
	}
	if code, _, _ := h.run("investigate", "run", "abc"); code != 2 {
		t.Errorf("bad run = %d, want 2", code)
	}
	api.reply("GET /api/v1/runs/{id}/handoff", 404, errBody("not_found", "run not found"))
	if code, _, stderr := h.run("investigate", "run", "9"); code == 0 || !strings.Contains(stderr, "not found") {
		t.Errorf("unknown run = %d %q", code, stderr)
	}
}
