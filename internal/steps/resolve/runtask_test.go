package resolve_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// withRunTask gives the run a job with an ecs-run-task step on group "migrate"
// (no version) and the same step on group "all", which also deploys a version.
func withRunTask(t *testing.T, task queue.Claimed, command []string, container string) queue.Claimed {
	t.Helper()
	group := func(id string) spec.Group { return spec.Group{ID: id, Services: []string{"web", "api"}} }
	job := spec.Job{
		ID:     testJobID,
		Groups: []spec.Group{group("all"), group("migrate")},
		Steps: []spec.Step{
			{Name: "roll", Use: "ecs-deploy", Group: "all"},
			{Name: "migrate-first", Use: "ecs-run-task", Group: "all", Command: command, Container: container},
			{Name: "migrate", Use: "ecs-run-task", Group: "migrate", Command: command, Container: container},
		},
	}
	task.Run.JobSnapshot = mustJSON(t, job)
	return task
}

// withEntrypoint sets the entrypoint on the ecs-run-task steps of a job made by withRunTask.
func withEntrypoint(t *testing.T, task queue.Claimed, entrypoint []string) queue.Claimed {
	t.Helper()
	var job spec.Job
	if err := json.Unmarshal(task.Run.JobSnapshot, &job); err != nil {
		t.Fatal(err)
	}
	for i := range job.Steps {
		if job.Steps[i].Use == "ecs-run-task" {
			job.Steps[i].Entrypoint = entrypoint
		}
	}
	task.Run.JobSnapshot = mustJSON(t, job)
	return task
}

func (s *stubAWS) setContainers(arn string, containers ...ecstypes.ContainerDefinition) {
	td := s.taskDefs[arn]
	def := *td.TaskDefinition
	def.ContainerDefinitions = containers
	td.TaskDefinition = &def
	s.taskDefs[arn] = td
}

func container(name, image string, essential bool) ecstypes.ContainerDefinition {
	return ecstypes.ContainerDefinition{Name: aws.String(name), Image: aws.String(image), Essential: aws.Bool(essential)}
}

func TestRunTaskPlanPinsTheCurrentRevisionTheContainerAndTheCommand(t *testing.T) {
	h := newHarness()
	command := []string{"./manage", "migrate", "--service={service}", "{{raw}}", "two words"}
	out, m := h.run(t, withRunTask(t, claimed(t, "prod", selectionOf("migrate")), command, ""))
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := serviceOf(t, m, "web").Steps[0]
	if plan.Use != "ecs-run-task" || plan.TaskDefinition != webTaskDef || plan.NewRevision || plan.Container != "app" {
		t.Fatalf("plan = %+v", plan)
	}
	// Review focus 5: each item filled on its own, kept as a list.
	if got := strings.Join(plan.Command, "|"); got != "./manage|migrate|--service=web|{raw}|two words" {
		t.Errorf("command = %q", got)
	}
	if c, ok := check(m, "web", "run-task ready migrate"); !ok || c.Status != "passed" {
		t.Errorf("check = %+v, %v", c, ok)
	}
}

func TestRunTaskPlanOfAGroupWithAVersionRegistersARevisionWithItsImage(t *testing.T) {
	h := newHarness()
	_, m := h.run(t, withRunTask(t, claimed(t, "prod", defaultSelection()), []string{"./manage"}, ""))
	var plan = serviceOf(t, m, "web").Steps[0]
	if plan.Name != "migrate-first" || !plan.NewRevision || plan.TaskDefinition != webTaskDef || plan.Image != webRepoURI+"@"+webDigest {
		t.Errorf("plan = %+v", plan)
	}
}

func TestRunTaskPlanShowsEntrypoint(t *testing.T) {
	h := newHarness()
	task := withEntrypoint(t, withRunTask(t, claimed(t, "prod", selectionOf("migrate")), []string{"run", "migrations"}, ""), []string{"poetry"})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := serviceOf(t, m, "web").Steps[0]
	if strings.Join(plan.Entrypoint, "|") != "poetry" || plan.NewRevision {
		t.Errorf("plan = %+v", plan)
	}
	c, ok := check(m, "web", "run-task ready migrate")
	if !ok || c.Status != "passed" {
		t.Fatalf("check = %+v, %v", c, ok)
	}
	for _, want := range []string{"entrypoint: poetry", "command: run migrations", "a one-off task definition revision is registered for this task"} {
		if !strings.Contains(c.Detail, want) {
			t.Errorf("detail %q lacks %q", c.Detail, want)
		}
	}
}

func TestRunTaskPlanWithoutEntrypointIsUnchanged(t *testing.T) {
	h := newHarness()
	_, m := h.run(t, withRunTask(t, claimed(t, "prod", selectionOf("migrate")), []string{"run", "migrations"}, ""))
	c, _ := check(m, "web", "run-task ready migrate")
	if c.Detail != `runs web:5 in container "app"` {
		t.Errorf("detail = %q", c.Detail)
	}
	if plan := serviceOf(t, m, "web").Steps[0]; plan.Entrypoint != nil {
		t.Errorf("entrypoint = %v", plan.Entrypoint)
	}
}

func TestRunTaskPlanChecks(t *testing.T) {
	two := []ecstypes.ContainerDefinition{container("app", webRepoURI+":1.3.0", true), container("sidecar", "other/img:1", true)}
	oneEssential := []ecstypes.ContainerDefinition{container("app", webRepoURI+":1.3.0", true), container("sidecar", "other/img:1", false)}
	cases := []struct {
		name       string
		group      engine.Selection
		containers []ecstypes.ContainerDefinition
		controller ecstypes.DeploymentControllerType
		container  string
		fail       string // "" means the check passes
	}{
		{"one container", selectionOf("migrate"), nil, "", "", ""},
		{"the only essential container of two", selectionOf("migrate"), oneEssential, "", "", ""},
		{"more than one essential container", selectionOf("migrate"), two, "", "", `task definition "web:5" has more than one essential container; name one with container`},
		{"a named container among several", selectionOf("migrate"), two, "", "sidecar", ""},
		{"a named container that is not there", selectionOf("migrate"), two, "", "worker", `task definition "web:5" has no container "worker"`},
		{"a deployment controller it cannot copy", selectionOf("migrate"), nil, ecstypes.DeploymentControllerTypeCodeDeploy, "", `the service uses the CODE_DEPLOY deployment controller, which ecs-run-task cannot copy (only ECS)`},
		{"an image swap with no container on the repository", defaultSelection(), []ecstypes.ContainerDefinition{container("app", "other/img:1", true)}, "", "", "no container of task definition \"web:5\" uses the service's repository"},
		{"an image swap whose named container is not on the repository", defaultSelection(), two, "", "sidecar", `container "sidecar" does not use the service's repository, so the version's image cannot replace its image`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness()
			if tc.containers != nil {
				h.aws.setContainers(webTaskDef, tc.containers...)
			}
			if tc.controller != "" {
				svc := h.aws.services["web"]
				svc.DeploymentController = &ecstypes.DeploymentController{Type: tc.controller}
				h.aws.services["web"] = svc
			}
			out, m := h.run(t, withRunTask(t, claimed(t, "prod", tc.group), []string{"./manage"}, tc.container))
			name := "run-task ready migrate"
			if _, versioned := tc.group["all"]; versioned {
				name = "run-task ready migrate-first"
			}
			c, ok := check(m, "web", name)
			switch {
			case tc.fail == "" && (!ok || c.Status != "passed"):
				t.Fatalf("check = %+v (%v)", c, ok)
			case tc.fail != "" && (!ok || c.Status != "failed" || c.Detail != tc.fail):
				t.Fatalf("check = %+v (%v), want failed %q", c, ok, tc.fail)
			}
			if (tc.fail != "") != (out.State == "failed") {
				t.Errorf("State = %q", out.State)
			}
		})
	}
}

func TestRunTaskPlanReadsNothingForAJobWithoutIt(t *testing.T) {
	h := newHarness()
	h.run(t, withSteps(t, claimed(t, "prod", selectionOf("ops")), 0))
	if h.aws.callCount("ecs:DescribeTaskDefinition") != 1 { // only the service check's own read
		t.Errorf("calls: %v", h.aws.calls)
	}
}

// A service whose volumes are configured at launch cannot be copied; one that
// uses Service Connect can, with a warning in the plan.
func TestRunTaskPlanRefusesServiceVolumesAndWarnsAboutServiceConnect(t *testing.T) {
	volumes := ecstypes.Deployment{Status: aws.String("PRIMARY"), VolumeConfigurations: []ecstypes.ServiceVolumeConfiguration{{Name: aws.String("data")}}}
	connect := ecstypes.Deployment{Status: aws.String("PRIMARY"), ServiceConnectConfiguration: &ecstypes.ServiceConnectConfiguration{Enabled: true}}

	h := newHarness()
	svc := h.aws.services["web"]
	svc.Deployments = []ecstypes.Deployment{volumes}
	h.aws.services["web"] = svc
	out, m := h.run(t, withRunTask(t, claimed(t, "prod", selectionOf("migrate")), []string{"./manage"}, ""))
	c, ok := check(m, "web", "run-task ready migrate")
	if !ok || c.Status != "failed" || c.Detail != `service "web" configures volumes at launch, which ecs-run-task cannot copy` || out.State != "failed" {
		t.Errorf("check = %+v (%v), state %q", c, ok, out.State)
	}

	h = newHarness()
	svc = h.aws.services["web"]
	svc.Deployments = []ecstypes.Deployment{connect}
	h.aws.services["web"] = svc
	out, m = h.run(t, withRunTask(t, claimed(t, "prod", selectionOf("migrate")), []string{"./manage"}, ""))
	if out.State != "succeeded" {
		t.Fatalf("state %q (%s)", out.State, out.FailureShort)
	}
	if c, ok := check(m, "web", "run-task service connect migrate"); !ok || c.Status != "not_verified" || c.Detail != resolve.ServiceConnectNote {
		t.Errorf("check = %+v (%v)", c, ok)
	}
}
