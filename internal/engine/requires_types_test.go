package engine

import (
	"reflect"
	"testing"
)

func TestRequiresErrorLines(t *testing.T) {
	err := &RequiresError{Unmet: []RequiresUnmet{
		{Entry: 0, Header: "This run needs deploy-backends to have succeeded in staging first (requires):", Items: []string{"api 1.4.2: no run of deploy-backends in staging has deployed it", "worker 1.4.2: run #812 in stg-01 did not succeed for it (partially succeeded)"}},
		{Entry: 1, Header: "This run needs a run of backup-db in prod that succeeded in the last 1h (requires): there is none."},
	}}
	want := []string{
		"This run needs deploy-backends to have succeeded in staging first (requires):",
		"api 1.4.2: no run of deploy-backends in staging has deployed it",
		"worker 1.4.2: run #812 in stg-01 did not succeed for it (partially succeeded)",
		"This run needs a run of backup-db in prod that succeeded in the last 1h (requires): there is none.",
	}
	if got := err.Lines(); !reflect.DeepEqual(got, want) {
		t.Errorf("Lines = %q, want %q", got, want)
	}
	if got := err.Error(); got == "" || got != joinSemicolon(want) {
		t.Errorf("Error = %q", got)
	}
}

func joinSemicolon(lines []string) string {
	out := ""
	for i, line := range lines {
		if i > 0 {
			out += "; "
		}
		out += line
	}
	return out
}
