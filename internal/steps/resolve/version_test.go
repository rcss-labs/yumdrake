package resolve_test

import (
	"context"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

func TestResolveRefusesAVersionThatCouldReachOutOfItsFolder(t *testing.T) {
	for _, bad := range []string{"1.0/", "../x", "..", `1.2.3\x`} {
		h, task := newFrontendHarness(t, []spec.Step{getStep("s3://builds/{version}/site.zip", "")})
		task.Run.Selection = mustJSONNoT(engine.Selection{"site": {Version: bad, Services: map[string]string{"site": ""}}})
		out, _ := h.run(t, task)
		if out.State != "failed" {
			t.Errorf("version %q: state = %q, want failed", bad, out.State)
		}
		if calls := h.world.callsBy(account); len(calls) != 0 {
			t.Errorf("version %q: S3 was called: %v", bad, calls)
		}
	}
}

// siteWithVersionsFrom gives the site service a versions.from layout read with the build account.
func siteWithVersionsFrom(h *frontendHarness) {
	inv := inventory()
	inv.Services["site"] = spec.Service{
		Name:         "site",
		Versions:     spec.VersionRule{Pattern: spec.DefaultVersionPattern, From: "s3://builds/{version}/site.zip", Account: buildAccount},
		Environments: map[string]spec.ServiceEnv{"prod-1": {Vars: map[string]string{"bucket": "site-bucket"}}},
	}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
}

func TestVersionExistsCheckFailsWhenTheVersionsObjectIsMissing(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{{Name: "check", Use: "verify", Group: "site", URL: "https://{service}.example.com"}})
	siteWithVersionsFrom(h)
	out, m := h.run(t, task)
	c, ok := check(m, "site", "version exists")
	if !ok || c.Status != "failed" || out.State != "failed" {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	if !strings.Contains(c.Detail, "s3://builds/1.2.3/site.zip") {
		t.Errorf("detail = %q", c.Detail)
	}

	h.world.put(buildAccount, "builds/1.2.3/site.zip", []byte("zip"))
	out, m = h.run(t, task)
	if c, _ := check(m, "site", "version exists"); c.Status != "passed" || out.State != "succeeded" {
		t.Errorf("state %q, check %+v", out.State, c)
	}
	if got := strings.Join(h.world.callsBy(buildAccount), ";"); !strings.Contains(got, "HeadObject builds/1.2.3/site.zip") {
		t.Errorf("the versions account did not look: %s", got)
	}
}

func TestVersionExistsCheckOfAVersionFolderLooksForAnyObjectUnderIt(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{{Name: "check", Use: "verify", Group: "site", URL: "https://{service}.example.com"}})
	inv := inventory()
	inv.Services["site"] = spec.Service{
		Name: "site", Versions: spec.VersionRule{Pattern: spec.DefaultVersionPattern, From: "s3://builds/{version}", Account: buildAccount},
		Environments: map[string]spec.ServiceEnv{"prod-1": {}},
	}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	if _, m := h.run(t, task); func() bool { c, _ := check(m, "site", "version exists"); return c.Status != "failed" }() {
		t.Error("an empty version folder passed")
	}
	h.world.put(buildAccount, "builds/1.2.3/anything", []byte("x"))
	if _, m := h.run(t, task); func() bool { c, _ := check(m, "site", "version exists"); return c.Status != "passed" }() {
		t.Error("a version folder with an object failed")
	}
}
