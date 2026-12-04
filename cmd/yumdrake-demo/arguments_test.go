package main

import (
	"bytes"
	"strings"
	"testing"
)

// The demo images run `<binary> idle`, and the local AWS appends a task's command to that entrypoint, so an
// ecs-run-task step reaches the binary as `idle <word>`.
func TestAWordAfterIdleActsAsATasksCommand(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string // a part of it
	}{
		{"ok succeeds and says so", []string{"idle", "ok"}, 0, "the task ran"},
		{"crash exits with its code", []string{"idle", "crash", "7"}, 7, ""},
		{"crash alone keeps working for the crashing image", []string{"crash", "7"}, 7, ""},
		{"an unknown word is refused", []string{"idle", "bogus"}, 2, ""},
		{"crash without a code is refused", []string{"idle", "crash"}, 2, ""},
		{"crash with code 0 is refused", []string{"idle", "crash", "0"}, 2, ""},
		{"crash with a code that is not a number is refused", []string{"idle", "crash", "x"}, 2, ""},
		{"crash with more words is refused", []string{"idle", "crash", "7", "extra"}, 2, ""},
		{"ok with more words is refused", []string{"idle", "ok", "now"}, 2, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(c.args, func(string) string { return "" }, &stdout, &stderr)
			if code != c.wantCode {
				t.Errorf("run(%v) = %d, want %d (stderr %q)", c.args, code, c.wantCode, stderr.String())
			}
			if !strings.Contains(stdout.String(), c.wantStdout) {
				t.Errorf("stdout = %q, want it to contain %q", stdout.String(), c.wantStdout)
			}
		})
	}
}
