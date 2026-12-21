package main

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/cli/internal/cli"
)

const investigateUsage = `usage: yumdrake investigate <command>

Commands:
  run RUN [--print] [--dir DIR]

Example:
  yumdrake investigate run 4812
`

const investigateRunHelp = `usage: yumdrake investigate run RUN [--print] [--dir DIR] [-o json]

Hand a run to Claude Code. RUN is a run number or the address of a run in the
web application. The server's account of the run (its summary, steps and errors,
the tail of the failed steps' logs, the plan, the job definition and the
services) is written as files into a new folder, and Claude Code is started
in the current directory, so your repository is in reach, with a prompt that
names the files and asks for the root cause and a fix. It is told not to change
infrastructure. What you may see is what you may see in the web application:
logs need view_logs, and the data policy of the environment's label applies.

  --print   write the files and print the prompt; do not start Claude Code
  --dir DIR make the new folder inside DIR instead of the system's temp folder

Without claude on PATH the prompt and the folder are printed with the command
that starts Claude Code from them. For a copy of the prompt with everything
inline, use "Copy full prompt" under "Investigate in Claude Code" on the run page.

Example:
  yumdrake investigate run 4812
`

// evidenceNotes say what each file of the bundle holds.
var evidenceNotes = map[string]string{
	"run.md":              "the run: job, environment, state, who started it, when, commits, notes about what was left out",
	"steps.md":            "the steps and services with their states and error messages",
	"failed-step-log.txt": "the last lines of the log of each failed step",
	"plan.txt":            "the plan the run was made from",
	"job.yaml":            "the job definition as it was when the run was made",
	"services.md":         "the inventory definition of the services involved",
}

func investigateCmd(args []string, stdout, stderr io.Writer, e env) int {
	return subcommands{"run": investigateRun}.dispatch("investigate", investigateUsage, args, stdout, stderr, e)
}

type handoffAnswer struct {
	Headline  string `json:"headline"`
	Prompt    string `json:"prompt"`
	Truncated bool   `json:"truncated"`
	Files     []struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	} `json:"files"`
}

func investigateRun(args []string, stdout, stderr io.Writer, e env) int {
	flags := newAPIFlags("investigate run", investigateRunHelp)
	var printOnly bool
	var dir string
	flags.BoolVar(&printOnly, "print", false, "print the prompt; do not start Claude Code")
	flags.StringVar(&dir, "dir", "", "make the folder inside this directory")
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return code
	}
	if code, ok := needArgs(flags.commandFlags, positional, stderr, 1, "investigate run needs one RUN"); !ok {
		return code
	}
	id, err := parseRunRef(positional[0])
	if err != nil {
		return fail(stderr, err)
	}
	s, err := e.openSession(flags, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	var answer handoffAnswer
	if err := s.client.Do(s.ctx, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/handoff", id), nil, &answer); err != nil {
		return fail(stderr, err)
	}
	root := dir
	if root == "" {
		root = e.TempRoot
	}
	if root == "" {
		root = os.TempDir()
	}
	folder, err := writeEvidence(root, id, answer)
	if err != nil {
		return fail(stderr, err)
	}
	prompt := cliPrompt(answer, folder)
	if err := os.WriteFile(filepath.Join(folder, "prompt.md"), []byte(prompt), 0o600); err != nil {
		return fail(stderr, &cli.ExitError{Code: cli.ExitServer, Message: fmt.Sprintf("could not write the prompt: %v", err)})
	}
	if s.json() {
		_ = cli.WriteJSON(stdout, map[string]any{"directory": folder, "prompt": prompt})
		return exitOK
	}
	if printOnly {
		s.progressf("Evidence folder: %s\n", folder)
		_, _ = fmt.Fprintln(stdout, prompt)
		return exitOK
	}
	path, err := e.LookPath("claude")
	if err != nil || path == "" {
		_, _ = fmt.Fprintf(stdout, "claude (Claude Code) was not found on PATH, so it was not started.\n\nEvidence folder: %s\n\nTo start it yourself, from your repository:\n  claude \"$(cat %s)\"\n\nThe prompt:\n\n%s\n",
			folder, shellQuote(filepath.Join(folder, "prompt.md")), prompt)
		return exitOK
	}
	s.progressf("Evidence folder: %s\nStarting Claude Code in %s\n", folder, currentDir())
	exit, err := e.RunClaude(s.ctx, path, prompt, e.Stdin, stdout, stderr)
	if err != nil {
		return fail(stderr, &cli.ExitError{Code: cli.ExitServer, Message: fmt.Sprintf("could not start claude: %v", err)})
	}
	return exit
}

func currentDir() string {
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

// shellQuote wraps a path for a POSIX shell when it needs it.
func shellQuote(path string) string {
	if !strings.ContainsAny(path, " \t'\"$`\\&;|<>()*?[]{}!#~") {
		return path
	}
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

// parseRunRef reads a run number, or the run in the address of a run page.
func parseRunRef(arg string) (int64, error) {
	if !strings.Contains(arg, "://") {
		return parseRunID(arg)
	}
	u, err := url.Parse(arg)
	if err != nil {
		return 0, usageError("%q is not a run number or the address of a run", arg)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "runs" {
			if id, err := strconv.ParseInt(parts[i+1], 10, 64); err == nil && id > 0 {
				return id, nil
			}
		}
	}
	return 0, usageError("%q is not a run number or the address of a run (expected .../runs/NUMBER)", arg)
}

// writeEvidence makes a new private folder in root and writes the bundle's files into it.
func writeEvidence(root string, runID int64, a handoffAnswer) (string, error) {
	for _, f := range a.Files {
		if f.Name == "" || f.Name != filepath.Base(f.Name) || f.Name == "." || f.Name == ".." || strings.ContainsAny(f.Name, `/\`) {
			return "", &cli.ExitError{Code: cli.ExitServer, Message: fmt.Sprintf("the server sent a file name that is not a plain name: %q", f.Name)}
		}
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", &cli.ExitError{Code: cli.ExitUsage, Message: fmt.Sprintf("cannot use %s: %v", root, err)}
	}
	folder, err := os.MkdirTemp(root, fmt.Sprintf("yumdrake-run-%d-", runID))
	if err != nil {
		return "", &cli.ExitError{Code: cli.ExitUsage, Message: fmt.Sprintf("cannot make a folder in %s: %v", root, err)}
	}
	if abs, err := filepath.Abs(folder); err == nil {
		folder = abs
	}
	for _, f := range a.Files {
		if err := os.WriteFile(filepath.Join(folder, f.Name), []byte(f.Content), 0o600); err != nil {
			return "", &cli.ExitError{Code: cli.ExitServer, Message: fmt.Sprintf("could not write %s: %v", f.Name, err)}
		}
	}
	return folder, nil
}

// cliPrompt is the first message for Claude Code: what happened, the files, and the task.
func cliPrompt(a handoffAnswer, folder string) string {
	var b strings.Builder
	headline := a.Headline
	if headline == "" {
		headline = "A Yumdrake run needs investigating"
	}
	fmt.Fprintf(&b, "%s.\n\nYumdrake wrote what it knows about the run into files in %s:\n", headline, folder)
	for _, f := range a.Files {
		note := evidenceNotes[f.Name]
		if note == "" {
			note = "more detail"
		}
		fmt.Fprintf(&b, "- %s: %s\n", filepath.Join(folder, f.Name), note)
	}
	b.WriteString("\nRead them first. Then find the root cause of the problem and propose a fix. ")
	b.WriteString("The current directory is the person's own checkout: look there for the code, configuration or job definition that explains it. ")
	b.WriteString("Do not change infrastructure or any deployment: no apply, deploy, restart, delete, rerun or other write to a live system. ")
	b.WriteString("Reading, searching and reasoning are fine; show me a command before I run it. If the evidence is not enough, say what is missing.\n")
	if a.Truncated {
		b.WriteString("\nSome of the evidence was cut to fit.\n")
	}
	return b.String()
}
