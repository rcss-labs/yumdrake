package main

import (
	"bytes"
	"strings"
	"testing"
)

func runCLI(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestUsageErrorsExit2(t *testing.T) {
	cases := map[string][]string{
		"no arguments":    {},
		"unknown command": {"frobnicate"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, args...)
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
	code, stdout, _ := runCLI(t, "-h")
	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if !strings.Contains(stdout, "usage") {
		t.Errorf("stdout = %q, want usage text", stdout)
	}
}

func TestValidateIsOnlyAPointerToYumdrakeValidate(t *testing.T) {
	for _, args := range [][]string{{"validate"}, {"validate", "inventory", "--job", "jobs/deploy.yaml"}} {
		code, stdout, stderr := runCLI(t, args...)
		if code != 2 {
			t.Errorf("yumdrake %v: exit code = %d, want 2", args, code)
		}
		if stdout != "" {
			t.Errorf("yumdrake %v: stdout = %q, want empty", args, stdout)
		}
		if want := "yumdrake: validate has moved to yumdrake-validate, which is built from the Yumdrake repository (make build)\n"; stderr != want {
			t.Errorf("yumdrake %v: stderr = %q, want %q", args, stderr, want)
		}
	}
}

func TestUsageNoLongerListsValidate(t *testing.T) {
	if strings.Contains(usageText, "validate <inventory-dir>") {
		t.Errorf("usage text still mentions validate:\n%s", usageText)
	}
}
