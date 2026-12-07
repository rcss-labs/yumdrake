package spec

import (
	"os/exec"
	"testing"
	"time"
)

func TestSSMScriptQuotesValues(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not available")
	}
	for name, value := range map[string]string{
		"plain":     "hello",
		"quote":     "it's",
		"only":      "'",
		"newline":   "a\nb",
		"dollar":    "$HOME",
		"backtick":  "`id`",
		"subshell":  "$(id)",
		"empty":     "",
		"backslash": `a\nb`,
	} {
		t.Run(name, func(t *testing.T) {
			script := SSMScript(`printf %s "$NAME"`, map[string]string{"NAME": value})
			out, err := exec.Command("bash", "-c", script).Output() //nolint:gosec // the script is the unit under test
			if err != nil {
				t.Fatalf("bash: %v\nscript:\n%s", err, script)
			}
			if string(out) != value {
				t.Errorf("printed %q, want %q\nscript:\n%s", out, value, script)
			}
		})
	}
}

func TestSSMScriptKeepsShebangFirst(t *testing.T) {
	got := SSMScript("#!/bin/bash\necho hi\n", map[string]string{"A": "1"})
	want := "#!/bin/bash\nexport A='1'\necho hi\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// A shebang as the only line keeps working too.
	if got, want := SSMScript("#!/bin/sh", map[string]string{"A": "1"}), "#!/bin/sh\nexport A='1'\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSSMScriptWithoutEnvIsCommand(t *testing.T) {
	for _, command := range []string{"echo hi", "#!/bin/bash\necho hi\n", ""} {
		if got := SSMScript(command, nil); got != command {
			t.Errorf("nil env: got %q, want %q", got, command)
		}
		if got := SSMScript(command, map[string]string{}); got != command {
			t.Errorf("empty env: got %q, want %q", got, command)
		}
	}
}

func TestSSMScriptSortsExports(t *testing.T) {
	got := SSMScript("run", map[string]string{"B": "2", "A": "1", "C": "3"})
	want := "export A='1'\nexport B='2'\nexport C='3'\nrun"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSSMScriptNeverReadsPlaceholders(t *testing.T) {
	got := SSMScript("echo {version}", map[string]string{"V": "{version}"})
	want := "export V='{version}'\necho {version}"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSSMLongestTime(t *testing.T) {
	for _, c := range []struct {
		instances, concurrency int
		timeout, want          time.Duration
	}{
		{3, 1, 10 * time.Minute, 33 * time.Minute},
		{3, 2, 10 * time.Minute, 22 * time.Minute},
		{1, 1, 30 * time.Second, 90 * time.Second},
		{50, 50, time.Hour, 61 * time.Minute},
	} {
		if got := SSMLongestTime(c.instances, c.concurrency, c.timeout); got != c.want {
			t.Errorf("SSMLongestTime(%d, %d, %v) = %v, want %v", c.instances, c.concurrency, c.timeout, got, c.want)
		}
	}
}

func TestSSMCommandJoinsTheEC2Selector(t *testing.T) {
	step := Step{Use: "ssm-command"}
	if got := step.SelectorKind(); got != "ec2" {
		t.Errorf("SelectorKind = %q, want ec2", got)
	}
	if !contains(Actions, "ssm-command") {
		t.Error("Actions lacks ssm-command")
	}
}
