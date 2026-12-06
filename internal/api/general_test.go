package api

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestCheckGeneralSettingsJobDefaults(t *testing.T) {
	base := store.GeneralSettings{WeekStart: store.WeekStartMonday, DefaultTimezone: "UTC"}
	for name, tc := range map[string]struct {
		repo, branch string
		wantProblem  bool
	}{
		"both empty":             {"", "", false},
		"repo and branch":        {"example-org/deploy", "dev", false},
		"repo alone":             {"example-org/deploy", "", false},
		"branch alone":           {"", "release/2.1", false},
		"repo without an owner":  {"deploy", "", true},
		"repo with two slashes":  {"example-org/deploy/jobs", "", true},
		"repo with a space":      {"example org/deploy", "", true},
		"branch with a space":    {"", "my branch", true},
		"branch with a new line": {"", "dev\nmain", true},
	} {
		req := base
		req.DefaultJobRepo, req.DefaultJobBranch = tc.repo, tc.branch
		if problem := checkGeneralSettings(req); (problem != "") != tc.wantProblem {
			t.Errorf("%s: problem = %q, want a problem: %v", name, problem, tc.wantProblem)
		}
	}
}
