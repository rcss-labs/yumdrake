package resolve_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

const (
	appRepo   = "example-org/example-app"
	appCommit = "0123456789abcdef0123456789abcdef01234567"
)

func checkoutStep() spec.Step {
	return spec.Step{Name: "co", Use: "git-checkout", Group: "site", Repo: appRepo, Ref: "{version}", To: "app"}
}

func newCheckoutHarness(t *testing.T) (*frontendHarness, func() (string, string)) {
	t.Helper()
	h, task := newFrontendHarness(t, []spec.Step{checkoutStep()})
	h.gh.refs = map[string]string{appRepo + "@1.2.3": appCommit}
	run := func() (string, string) {
		out, m := h.run(t, task)
		c, _ := check(m, "site", "source readable co")
		return out.State + "|" + m.ID, c.Status + "|" + c.Detail
	}
	return h, run
}

func TestCheckoutPlanPinsTheCommitTheRefResolvesTo(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{checkoutStep()})
	h.gh.refs = map[string]string{appRepo + "@1.2.3": appCommit}
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	step := serviceOf(t, m, "site").Steps[0]
	if step.Use != "git-checkout" || step.Repo != appRepo || step.Ref != "1.2.3" || step.Commit != appCommit || step.To != "app" {
		t.Errorf("step = %+v", step)
	}
	c, ok := check(m, "site", "source readable co")
	if !ok || c.Status != "passed" || c.Detail != appRepo+"@1.2.3 → 0123456789ab" {
		t.Errorf("check = %+v, %v", c, ok)
	}
	if strings.Join(h.gh.resolved, ",") != appRepo+"@1.2.3" {
		t.Errorf("resolved = %v", h.gh.resolved)
	}
}

func TestCheckoutIdentityFollowsTheCommit(t *testing.T) {
	h, run := newCheckoutHarness(t)
	first, _ := run()
	again, _ := run()
	if first != again {
		t.Error("the same commit must give the same identity")
	}
	h.gh.refs[appRepo+"@1.2.3"] = "fedcba9876543210fedcba9876543210fedcba98"
	moved, _ := run()
	if moved == first {
		t.Error("a ref that moved to another commit must change the identity")
	}
}

func TestCheckoutPlanFailsWithAClearTextWhenItCannotResolve(t *testing.T) {
	cases := []struct {
		name  string
		setup func(h *frontendHarness)
		want  string
	}{
		{"no connection for the owner", func(h *frontendHarness) {
			h.deps.GitHub = func(context.Context, string) (resolve.Source, error) {
				return nil, errors.New("no GitHub connection is configured for owner \"example-org\"")
			}
		}, `no GitHub connection for owner "example-org": add one in Admin, GitHub`},
		{"ref not found", func(h *frontendHarness) { h.gh.refs = map[string]string{} },
			`branch or tag "1.2.3" not found in ` + appRepo},
		{"repository not found or not readable", func(h *frontendHarness) {
			h.gh.refErrs = map[string]error{appRepo: fmt.Errorf("github: GET: %w", github.ErrNotFound)}
		}, "repository " + appRepo + " not found, or the GitHub connection of example-org cannot read it"},
		{"rate limited", func(h *frontendHarness) {
			h.gh.refErrs = map[string]error{appRepo: &github.RateLimitError{}}
		}, "GitHub rate limit reached; plan again later"},
		{"other failure", func(h *frontendHarness) {
			h.gh.refErrs = map[string]error{appRepo: errors.New("github: GET /x: unexpected status 502")}
		}, "could not resolve 1.2.3 in " + appRepo + ": github: GET /x: unexpected status 502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newFrontendHarness(t, []spec.Step{checkoutStep()})
			h.gh.refs = map[string]string{appRepo + "@1.2.3": appCommit}
			tc.setup(h)
			out, m := h.run(t, task)
			c, ok := check(m, "site", "source readable co")
			if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != tc.want {
				t.Fatalf("state %q, check %+v (%v), want detail %q", out.State, c, ok, tc.want)
			}
			if step := serviceOf(t, m, "site").Steps[0]; !step.Unreadable || step.Commit != "" {
				t.Errorf("a failed plan must pin nothing: %+v", step)
			}
		})
	}
}

func TestCheckoutNeedsTheRunWorkspace(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{checkoutStep()})
	h.gh.refs = map[string]string{appRepo + "@1.2.3": appCommit}
	h.deps.WorkspaceBucket = ""
	out, m := h.run(t, task)
	c, ok := check(m, "site", "workspace configured")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "YUMDRAKE_WORKSPACE_BUCKET") {
		t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
	}
}

func TestVersionFromAGitHubRepositoryIsCheckedAsABranch(t *testing.T) {
	for _, tc := range []struct {
		branch string
		want   string
	}{{"1.4.2", "passed"}, {"2.0.0", "failed"}} {
		h, task := newFrontendHarness(t, []spec.Step{{Name: "check", Use: "verify", Group: "site", URL: "https://{service}.example.com"}})
		inv := inventory()
		inv.Services["site"] = spec.Service{Name: "site", Versions: spec.VersionRule{From: "github://" + configRepo, Pattern: ".*", Sort: "semver", Limit: 10},
			Environments: map[string]spec.ServiceEnv{"prod-1": {Vars: map[string]string{"bucket": "site-bucket"}}}}
		h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
		task.Run.Selection = mustJSON(t, map[string]any{"site": map[string]any{"version": tc.branch, "services": map[string]string{"site": ""}}})
		_, m := h.run(t, task)
		c, ok := check(m, "site", "version exists")
		if !ok || c.Status != tc.want {
			t.Errorf("branch %s: check = %+v (%v), want %s", tc.branch, c, ok, tc.want)
		}
		if tc.want == "failed" && !strings.Contains(c.Detail, `branch 2.0.0 does not exist in `+configRepo) {
			t.Errorf("detail = %q", c.Detail)
		}
	}
}

func TestCheckoutFallsBackToTheFallbackRefWhenTheRefIsMissing(t *testing.T) {
	const devCommit = "fedcba9876543210fedcba9876543210fedcba98"
	withFallback := checkoutStep()
	withFallback.FallbackRef = "dev"

	// The ref is missing: the plan pins the fallback, and says so.
	h, task := newFrontendHarness(t, []spec.Step{withFallback})
	h.gh.refs = map[string]string{appRepo + "@dev": devCommit}
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	step := serviceOf(t, m, "site").Steps[0]
	if step.Ref != "dev" || step.Commit != devCommit || step.Unreadable {
		t.Errorf("step = %+v, want the fallback ref and its commit", step)
	}
	c, ok := check(m, "site", "source readable co")
	want := appRepo + `@dev → fedcba987654 (branch or tag "1.2.3" not found, so fallback_ref "dev" is used)`
	if !ok || c.Status != "passed" || c.Detail != want {
		t.Errorf("check = %+v, %v, want detail %q", c, ok, want)
	}

	// The ref exists: the fallback is never asked for.
	h, task = newFrontendHarness(t, []spec.Step{withFallback})
	h.gh.refs = map[string]string{appRepo + "@1.2.3": appCommit, appRepo + "@dev": devCommit}
	_, m = h.run(t, task)
	if step := serviceOf(t, m, "site").Steps[0]; step.Ref != "1.2.3" || step.Commit != appCommit {
		t.Errorf("step = %+v, want the ref itself", step)
	}
	if strings.Join(h.gh.resolved, ",") != appRepo+"@1.2.3" {
		t.Errorf("resolved = %v, want only the ref", h.gh.resolved)
	}

	// Neither exists: the plan fails and names both.
	h, task = newFrontendHarness(t, []spec.Step{withFallback})
	h.gh.refs = map[string]string{}
	out, m = h.run(t, task)
	c, ok = check(m, "site", "source readable co")
	want = `branch or tag "1.2.3" not found in ` + appRepo + `, and neither was fallback_ref "dev"`
	if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != want {
		t.Errorf("state %q, check %+v (%v), want detail %q", out.State, c, ok, want)
	}
}
