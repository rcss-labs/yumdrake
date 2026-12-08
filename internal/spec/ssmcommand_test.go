package spec

import (
	"os/exec"
	"testing"
	"time"
)

func TestSSMScriptShape(t *testing.T) {
	cases := []struct {
		name, command string
		env           map[string]string
		want          string
	}{
		{"the shebang stays first", "#!/bin/bash\necho hi\n", map[string]string{"A": "1"}, "#!/bin/bash\nexport A='1'\necho hi\n"},
		{"a shebang as the only line", "#!/bin/sh", map[string]string{"A": "1"}, "#!/bin/sh\nexport A='1'\n"},
		{"placeholders are never read", "echo {version}", map[string]string{"V": "{version}"}, "export V='{version}'\necho {version}"},
		{"exports are sorted", "run", map[string]string{"B": "2", "A": "1", "C": "3"}, "export A='1'\nexport B='2'\nexport C='3'\nrun"},
		{"no env is the command, nil", "echo hi", nil, "echo hi"},
		{"no env is the command, empty", "echo hi", map[string]string{}, "echo hi"},
		{"no env keeps a shebang script, nil", "#!/bin/bash\necho hi\n", nil, "#!/bin/bash\necho hi\n"},
		{"no env keeps a shebang script, empty", "#!/bin/bash\necho hi\n", map[string]string{}, "#!/bin/bash\necho hi\n"},
		{"no env and no command, nil", "", nil, ""},
		{"no env and no command, empty", "", map[string]string{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SSMScript(tc.command, tc.env); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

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
