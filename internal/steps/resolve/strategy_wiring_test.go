package resolve_test

import (
	"strings"
	"testing"

	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// withDeployStrategy gives the run a job whose group "all" has one ecs-deploy
// step that asks for the strategy.
func withDeployStrategy(t *testing.T, task queue.Claimed, strategy string) queue.Claimed {
	t.Helper()
	job := spec.Job{
		ID:     testJobID,
		Groups: []spec.Group{{ID: "all", Services: []string{"web", "api"}}},
		Steps:  []spec.Step{{Name: "roll", Use: "ecs-deploy", Group: "all", Strategy: strategy}},
	}
	task.Run.JobSnapshot = mustJSON(t, job)
	return task
}

func onlyWeb() engine.Selection {
	return engine.Selection{"all": {Version: "1.4.2", Services: map[string]string{"web": ""}}}
}

func TestBlueGreenServiceWithAskedStrategyPassesAndIsPinned(t *testing.T) {
	h := newHarness()
	svc := h.aws.services["web"]
	svc.DeploymentConfiguration = &ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyBlueGreen}
	h.aws.services["web"] = svc

	out, m := h.run(t, withDeployStrategy(t, claimed(t, "prod", onlyWeb()), "blue-green"))
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s), want succeeded", out.State, out.FailureShort, out.FailureDetail)
	}
	c, ok := check(m, "web", "deployment strategy")
	if !ok || c.Status != "passed" {
		t.Errorf("deployment strategy check = %+v (found %v), want passed", c, ok)
	}
	if got := serviceOf(t, m, "web").DeployStrategy; got != "blue-green" {
		t.Errorf("DeployStrategy = %q, want blue-green", got)
	}
}

func TestRollingServiceAskedForBlueGreenFailsTheCheck(t *testing.T) {
	h := newHarness()
	svc := h.aws.services["web"]
	svc.DeploymentConfiguration = &ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyRolling}
	h.aws.services["web"] = svc

	_, m := h.run(t, withDeployStrategy(t, claimed(t, "prod", onlyWeb()), "blue-green"))
	c, ok := check(m, "web", "deployment strategy")
	if !ok || c.Status != "failed" {
		t.Errorf("deployment strategy check = %+v (found %v), want failed", c, ok)
	}
}

func TestNoStrategyAskedAddsNoStrategyCheckFailure(t *testing.T) {
	h := newHarness()
	_, m := h.run(t, withDeployStrategy(t, claimed(t, "prod", onlyWeb()), ""))
	c, ok := check(m, "web", "deployment strategy")
	if !ok || c.Status != "passed" {
		t.Errorf("deployment strategy check = %+v (found %v), want passed with the service's rolling strategy", c, ok)
	}
	if got := serviceOf(t, m, "web").DeployStrategy; got != "" {
		t.Errorf("DeployStrategy = %q, want none", got)
	}
}

// deployInTwoGroups gives the run a job whose groups "all" and "ops" both select
// the service "web", with the given steps.
func deployInTwoGroups(t *testing.T, task queue.Claimed, steps []spec.Step) queue.Claimed {
	t.Helper()
	job := spec.Job{
		ID:     testJobID,
		Groups: []spec.Group{{ID: "all", Services: []string{"web"}}, {ID: "ops", Services: []string{"web"}}},
		Steps:  steps,
	}
	task.Run.JobSnapshot = mustJSON(t, job)
	return task
}

func webInBothGroups() engine.Selection {
	return engine.Selection{
		"all": {Version: "1.4.2", Services: map[string]string{"web": ""}},
		"ops": {Version: "1.4.2", Services: map[string]string{"web": ""}},
	}
}

func TestServiceDeployedByTwoGroupsWithDifferentStrategiesFailsTheCheck(t *testing.T) {
	h := newHarness()
	steps := []spec.Step{
		{Name: "roll", Use: "ecs-deploy", Group: "all", Strategy: "rolling"},
		{Name: "shift", Use: "ecs-deploy", Group: "ops", Strategy: "blue-green"},
	}
	_, m := h.run(t, deployInTwoGroups(t, claimed(t, "prod", webInBothGroups()), steps))
	c, ok := check(m, "web", "deployment strategy")
	if !ok || c.Status != "failed" || !strings.Contains(c.Detail, "with different strategies") {
		t.Errorf("deployment strategy check = %+v (found %v), want failed with a different strategies conflict", c, ok)
	}
}

func TestServiceDeployedByOneGroupIsPinnedWhenAnotherGroupHasNoDeploy(t *testing.T) {
	h := newHarness()
	svc := h.aws.services["web"]
	svc.DeploymentConfiguration = &ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyBlueGreen}
	h.aws.services["web"] = svc
	steps := []spec.Step{{Name: "shift", Use: "ecs-deploy", Group: "all", Strategy: "blue-green"}}

	_, m := h.run(t, deployInTwoGroups(t, claimed(t, "prod", webInBothGroups()), steps))
	c, ok := check(m, "web", "deployment strategy")
	if !ok || c.Status != "passed" {
		t.Errorf("deployment strategy check = %+v (found %v), want passed", c, ok)
	}
	if got := serviceOf(t, m, "web").DeployStrategy; got != "blue-green" {
		t.Errorf("DeployStrategy = %q, want blue-green", got)
	}
}
