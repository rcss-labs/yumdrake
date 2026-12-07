package resolve

import (
	"fmt"
	"strings"

	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// checkRunTaskReady is the name of the plan check of an ecs-run-task step,
// followed by " <step name>".
const checkRunTaskReady = "run-task ready"

// checkRunTaskConnect is the name of the warning for a service that uses Service Connect.
const checkRunTaskConnect = "run-task service connect"

// planRunTask pins what an ecs-run-task step runs: the service's current task
// definition revision (what the "service exists" check read), the container and
// the command. A service with a version gets a new revision with the version's
// image at run time, so the plan checks that the image can be replaced by the
// rule ecs-deploy uses (a container uses the service's repository). A step with
// an entrypoint also says that a one-off revision is registered for the task.
// The plan fails for a service whose deployment controller the step cannot copy,
// and when the container cannot be told: more than one essential container and
// no container named, or a named one that is not there.
func (s *serviceRun) planRunTask(step spec.Step, plan *manifest.StepPlan) {
	name := checkRunTaskReady + " " + step.Name
	if !s.serviceOK || s.ecsService == nil || s.taskDefinition == nil {
		plan.Unreadable = true // the service's own check says why
		return
	}
	fail := func(detail string) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", detail)
	}
	if controller := s.ecsService.DeploymentController; controller != nil && controller.Type != "" && controller.Type != ecstypes.DeploymentControllerTypeEcs {
		fail(fmt.Sprintf("the service uses the %s deployment controller, which ecs-run-task cannot copy (only ECS)", controller.Type))
		return
	}
	for _, d := range s.ecsService.Deployments {
		if len(d.VolumeConfigurations) > 0 {
			fail(fmt.Sprintf("service %q configures volumes at launch, which ecs-run-task cannot copy", s.t.name))
			return
		}
	}
	definition := taskDefinitionName(s.svc.PreviousTaskDefinition)
	containers := s.taskDefinition.ContainerDefinitions
	chosen := step.Container
	if chosen != "" {
		found := false
		for _, c := range containers {
			found = found || aws.ToString(c.Name) == chosen
		}
		if !found {
			fail(fmt.Sprintf("task definition %q has no container %q", definition, chosen))
			return
		}
	} else {
		var essential []string
		for _, c := range containers {
			if c.Essential == nil || *c.Essential { // ECS: a container is essential unless it says not
				essential = append(essential, aws.ToString(c.Name))
			}
		}
		switch len(essential) {
		case 1:
			chosen = essential[0]
		case 0:
			fail(fmt.Sprintf("task definition %q has no essential container; name one with container", definition))
			return
		default:
			fail(fmt.Sprintf("task definition %q has more than one essential container; name one with container", definition))
			return
		}
	}
	plan.Container = chosen
	plan.TaskDefinition = s.svc.PreviousTaskDefinition

	detail := fmt.Sprintf("runs %s in container %q", definition, chosen)
	if s.svc.Version != "" && s.svc.ImageDigest != "" {
		repository := strings.TrimSuffix(s.t.env.ECRRepository, "/")
		usesRepository := map[string]bool{}
		for _, c := range containers {
			usesRepository[aws.ToString(c.Name)] = awsx.ImageRepository(aws.ToString(c.Image)) == repository
		}
		matched := false
		for _, uses := range usesRepository {
			matched = matched || uses
		}
		switch {
		case !matched:
			fail(fmt.Sprintf("no container of task definition %q uses the service's repository", definition))
			return
		case !usesRepository[chosen]:
			fail(fmt.Sprintf("container %q does not use the service's repository, so the version's image cannot replace its image", chosen))
			return
		}
		plan.NewRevision = true
		plan.Image = repository + "@" + s.svc.ImageDigest
		detail += fmt.Sprintf(", from a new revision with image %s", plan.Image)
	}
	if len(step.Entrypoint) > 0 {
		// ECS cannot override an entrypoint at RunTask, so the leg registers a revision for it.
		detail += fmt.Sprintf("; entrypoint: %s; command: %s; a one-off task definition revision is registered for this task",
			strings.Join(step.Entrypoint, " "), strings.Join(step.Command, " "))
	}
	s.add(&s.core, name, "passed", detail)
	if UsesServiceConnect(s.ecsService) {
		s.add(&s.core, checkRunTaskConnect+" "+step.Name, "not_verified", ServiceConnectNote)
	}
}

// ServiceConnectNote is said in the plan and in the leg log for a service that
// uses Service Connect: RunTask does not make the task a member of it.
const ServiceConnectNote = "the task does not join Service Connect; it cannot reach other services by their Service Connect names"

// UsesServiceConnect reports whether any deployment of the service has Service
// Connect enabled.
func UsesServiceConnect(svc *ecstypes.Service) bool {
	for _, d := range svc.Deployments {
		if d.ServiceConnectConfiguration != nil && d.ServiceConnectConfiguration.Enabled {
			return true
		}
	}
	return false
}

// taskDefinitionName is family:revision of a task definition ARN.
func taskDefinitionName(arn string) string {
	if i := strings.LastIndex(arn, "task-definition/"); i >= 0 {
		return arn[i+len("task-definition/"):]
	}
	return arn
}
