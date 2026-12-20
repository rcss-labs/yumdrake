package resolve_test

import (
	"context"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

const slashBranch = "danny/node-26-nit"

// useGitHubVersions makes the services of the harness take their versions
// from the branches of configRepo, and selects slashBranch for them.
func useGitHubVersions(t *testing.T, h *frontendHarness, task *queue.Claimed, group string, services ...string) {
	t.Helper()
	inv, err := h.deps.Inventory(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range services {
		service := inv.Services[name]
		service.Versions = spec.VersionRule{Pattern: ".+", From: "github://" + configRepo}
		inv.Services[name] = service
	}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	chosen := map[string]string{}
	for _, name := range services {
		chosen[name] = ""
	}
	task.Run.Selection = mustJSON(t, engine.Selection{group: {Version: slashBranch, Services: chosen}})
	h.gh.branches[slashBranch] = branchHead
	h.gh.refs = map[string]string{appRepo + "@" + slashBranch: appCommit}
}

func TestResolveBranchVersionWithSlash(t *testing.T) {
	steps := []spec.Step{
		{Name: "co", Use: "git-checkout", Group: "fns", Repo: appRepo, Ref: "{version}", To: "app"},
		{Name: "deploy-fn", Use: "lambda-deploy", Group: "fns", From: "app/dist"},
	}
	h, task := newLambdaHarness(t, steps)
	useGitHubVersions(t, h.frontendHarness, &task, "fns", "orders")
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if c, ok := check(m, "orders", "version exists"); !ok || c.Status != "passed" {
		t.Errorf("version exists check = %+v (%v)", c, ok)
	}
	checkout := serviceOf(t, m, "orders").Steps[0]
	if checkout.Ref != slashBranch || checkout.Commit != appCommit {
		t.Errorf("git-checkout step = %+v, want ref %q pinned to %s", checkout, slashBranch, appCommit)
	}
	if n := h.aws.callCount("ecr:DescribeImages"); n != 0 {
		t.Errorf("ecr:DescribeImages was called %d times for a zip Lambda", n)
	}
}

func TestResolveRefusesABranchVersionForAnECSTarget(t *testing.T) {
	h, task := newHarness(), claimed(t, "prod", engine.Selection{"g": {Version: slashBranch, Services: map[string]string{"web": ""}}})
	task.Run.JobSnapshot = mustJSON(t, spec.Job{
		ID: testJobID, Groups: []spec.Group{{ID: "g", Services: []string{"web"}}},
		Steps: []spec.Step{{Name: "ship", Use: "ecs-deploy", Group: "g"}},
	})
	inv := inventory()
	web := inv.Services["web"]
	web.Versions = spec.VersionRule{Pattern: ".+", From: "github://" + configRepo}
	inv.Services["web"] = web
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	out, _ := h.run(t, task)
	if out.State != "failed" || !strings.Contains(out.FailureDetail, `step "ship"`) || !strings.Contains(out.FailureDetail, `image tags cannot hold "/"`) {
		t.Errorf("outcome = %s: %s, want a failure naming step ship and the image tag", out.State, out.FailureDetail)
	}
	if n := h.aws.callCount("ecr:DescribeImages"); n != 0 {
		t.Errorf("ecr:DescribeImages was called %d times", n)
	}
}
