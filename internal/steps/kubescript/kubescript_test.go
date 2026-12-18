package kubescript

import (
	"os/exec"
	"strings"
	"testing"
)

// runFilter runs yd_errs over err (the content of $yd_tmp/err) and returns
// what it prints to stderr.
func runFilter(t *testing.T, linePattern, err string) string {
	t.Helper()
	var b Builder
	b.ErrorFilter(linePattern)
	script := "yd_tmp=$(mktemp -d); trap 'rm -rf \"$yd_tmp\"' EXIT\nprintf '%s' " + Quote(err) + ` > "$yd_tmp/err"` + "\n" + b.String() + "yd_errs\n"
	out, runErr := exec.Command("/bin/sh", "-e", "-c", script).CombinedOutput() //nolint:gosec // the script under test
	if runErr != nil {
		t.Fatalf("%v: %s", runErr, out)
	}
	return string(out)
}

func TestErrorFilterRedactsEveryQuoteStyle(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"double quotes":              {`error: bad "SECRET-VALUE" here`, `error: bad "***" here`},
		"single quotes":              {`error: bad 'SECRET-VALUE' here`, `error: bad '***' here`},
		"backticks":                  {"error: bad `SECRET-VALUE` here", "error: bad `***` here"},
		"all three":                  {"error: a \"S1\" b 'S2' c `S3` d", "error: a \"***\" b '***' c `***` d"},
		"invalid value":              {`error: spec.x: Invalid value: SECRET-VALUE`, `error: spec.x: Invalid value: ***`},
		"unterminated double quote":  {`error: bad "SECRET-VALUE`, `error: bad "***"`},
		"unterminated backtick":      {"error: bad `SECRET-VALUE", "error: bad `***`"},
		"contraction then quote":     {`error: couldn't find key 'SECRET1' in x`, `error: couldn't find key '***' in x`},
		"contraction unterminated":   {`error: can't parse 'SECRET2`, `error: can't parse '***'`},
		"quote inside another style": {`error: a "it's SECRET-VALUE" b`, `error: a "***" b`},
	} {
		t.Run(name, func(t *testing.T) {
			got := strings.TrimSpace(runFilter(t, `/^error/`, tc.in))
			if got != tc.want || strings.Contains(got, "SECRET") {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("lines that do not match are not shown", func(t *testing.T) {
		if got := runFilter(t, `/^error/`, "note: SECRET-VALUE\n"); got != "" {
			t.Errorf("got %q", got)
		}
	})
}
