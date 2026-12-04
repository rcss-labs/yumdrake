package resolve_test

import (
	"context"
	"strings"
	"testing"
	"time"

	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

func withLogCheck(t *testing.T, task queue.Claimed, step spec.Step) queue.Claimed {
	t.Helper()
	step.Name, step.Use, step.Group = "watch", "log-check", "ops"
	job := spec.Job{
		ID:     testJobID,
		Groups: []spec.Group{{ID: "ops", Services: []string{"web", "api"}}},
		Steps:  []spec.Step{step},
	}
	task.Run.JobSnapshot = mustJSON(t, job)
	return task
}

func awslogsContainer(name, group, region string) ecstypes.ContainerDefinition {
	options := map[string]string{"awslogs-group": group, "awslogs-stream-prefix": "app"}
	if region != "" {
		options["awslogs-region"] = region
	}
	c := container(name, webRepoURI+":1.3.0", true)
	c.LogConfiguration = &ecstypes.LogConfiguration{LogDriver: ecstypes.LogDriverAwslogs, Options: options}
	return c
}

func TestLogCheckPlanPinsTheLogsBlockThePatternTheLimitAndTheWatch(t *testing.T) {
	h := newHarness()
	inv := inventory()
	web := inv.Services["web"]
	env := web.Environments["prod-1"]
	env.Logs = &spec.LogsBlock{Group: "/yumdrake/web", Region: "eu-central-1"}
	web.Environments["prod-1"] = env
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }

	step := spec.Step{Pattern: "?ERROR {service}", Max: "5", Watch: 5 * time.Minute, Retry: &spec.Retry{Attempts: 2, Wait: time.Second}, AllowFailure: true}
	out, m := h.run(t, withLogCheck(t, claimed(t, "prod", selectionOf("ops")), step))
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := serviceOf(t, m, "web").Steps[0]
	want := []manifest.LogGroup{{Group: "/yumdrake/web", Region: "eu-central-1"}}
	if plan.Use != "log-check" || plan.Pattern != "?ERROR web" || plan.MaxMatches != 5 || plan.Watch != 5*time.Minute || plan.LogsFromTaskDefinition || plan.Retry == nil || !plan.AllowFailure {
		t.Fatalf("plan = %+v", plan)
	}
	if len(plan.LogGroups) != 1 || plan.LogGroups[0] != want[0] {
		t.Errorf("log groups = %+v, want %+v", plan.LogGroups, want)
	}
	// The step makes no read of its own: the only task definition read is the service check's.
	if h.aws.callCount("ecs:DescribeTaskDefinition") != 1 {
		t.Errorf("calls: %v", h.aws.calls)
	}
}

func TestLogCheckPlanOfAnECSServiceShowsTheLogGroupsOfTheCurrentTaskDefinition(t *testing.T) {
	h := newHarness()
	h.aws.setContainers(webTaskDef, awslogsContainer("app", "/ecs/web", ""), awslogsContainer("proxy", "/ecs/proxy", "eu-central-1"), awslogsContainer("again", "/ecs/web", ""), container("plain", "x/y:1", false))
	both := engine.Selection{"ops": {Services: map[string]string{"web": "", "api": ""}}}
	out, m := h.run(t, withLogCheck(t, claimed(t, "prod", both), spec.Step{Pattern: "ERROR", Watch: time.Minute}))
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	web := serviceOf(t, m, "web").Steps[0]
	if !web.LogsFromTaskDefinition || web.MaxMatches != 0 || len(web.LogGroups) != 2 ||
		web.LogGroups[0] != (manifest.LogGroup{Group: "/ecs/proxy", Region: "eu-central-1"}) ||
		web.LogGroups[1] != (manifest.LogGroup{Group: "/ecs/web", Region: region}) {
		t.Errorf("web plan = %+v", web)
	}
	// api's task definition has no awslogs container: the plan says nothing is found yet and does not fail,
	// because a deploy earlier in the run may change the task definition; the leg reads it when it starts.
	api := serviceOf(t, m, "api").Steps[0]
	if !api.LogsFromTaskDefinition || len(api.LogGroups) != 0 || api.Unreadable {
		t.Errorf("api plan = %+v", api)
	}
}

func TestLogCheckPlanOfSkippedStepLeavesNoStepAndReadsNoLog(t *testing.T) {
	h := newHarness()
	step := spec.Step{Pattern: "ERROR", Watch: time.Minute, When: `{label} == "dev"`}
	out, m := h.run(t, withLogCheck(t, claimed(t, "prod", selectionOf("ops")), step))
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	if web := serviceOf(t, m, "web"); len(web.Steps) != 0 {
		t.Errorf("steps = %+v, want none", web.Steps)
	}
}

func TestAnUnfilledLogCheckPatternFailsThePlan(t *testing.T) {
	h := newHarness()
	out, m := h.run(t, withLogCheck(t, claimed(t, "prod", selectionOf("ops")), spec.Step{Pattern: "{nope}", Watch: time.Minute}))
	_ = m
	if out.State != "failed" || !strings.Contains(out.FailureDetail, "nope") {
		t.Errorf("state %q, detail %q", out.State, out.FailureDetail)
	}
}
