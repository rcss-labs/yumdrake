package ecsservice

import (
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
)

// ReadFailureLimit is how long reads of the service may fail in a row before a
// step that changed something declares its outcome unknown.
const ReadFailureLimit = 2 * time.Minute

// stoppedTaskLimit is how many tasks of the tracked deployment may stop for a
// reason other than a deployment replacing them before the rollout is failed.
const stoppedTaskLimit = 3

// Target says which deployment a wait is about. A restart cannot tell its
// deployment from the one it replaced by task definition (they share it), so it
// is tracked by the id ECS gave it.
type Target struct {
	// DeploymentID is the tracked deployment; "" means whichever deployment is
	// PRIMARY (a resume changes the count of the current deployment and creates
	// no new one).
	DeploymentID string
	// CreatedAt is when the tracked deployment was created, to tell a newer
	// deployment that replaced it from an older one that has not gone yet. Zero
	// when unknown.
	CreatedAt time.Time
}

// Observation is what one poll saw.
type Observation struct {
	Service ecstypes.Service
	// StoppedTasks are the service's tasks that stopped since the step changed
	// it, newest first, of any deployment.
	StoppedTasks []ecstypes.Task
	Elapsed      time.Duration
	// ReadFailures is how long reads have been failing in a row.
	ReadFailures time.Duration
}

// Verdict is a judge's reading of an observation. State is "waiting",
// "succeeded", "failed" or "unknown".
type Verdict struct{ State, Short, Detail string }

// JudgeRollout decides what an observation means for the tracked deployment.
// The rules run in this order: reads failing; the service gone or at 0; another
// deployment in charge; the rollout failed; its tasks keep stopping; it is the
// only deployment, COMPLETED and every task runs (succeeded, subject to the
// caller's stable window); out of time.
func JudgeRollout(o Observation, t Target, timeout time.Duration) Verdict {
	svc := o.Service
	if o.ReadFailures >= ReadFailureLimit {
		return Verdict{"unknown", "could not read the service for " + ReadFailureLimit.String(), ""}
	}
	if status := aws.ToString(svc.Status); status != "" && status != "ACTIVE" {
		return Verdict{"failed", "the service is no longer active", "its status is " + status}
	}
	if svc.DesiredCount == 0 {
		return Verdict{"failed", "the service's desired count is 0", "nothing runs, so the rollout cannot complete"}
	}

	ours, primary := find(svc, t)
	if replaced(ours, primary, t) {
		return Verdict{"failed", "another deployment replaced this one", "ECS now treats " + aws.ToString(primary.Id) + " as the primary deployment (a rollback or a deploy by someone else)"}
	}
	if ours != nil && ours.RolloutState == ecstypes.DeploymentRolloutStateFailed {
		return Verdict{"failed", "the rollout failed", aws.ToString(ours.RolloutStateReason)}
	}
	if ours != nil {
		if crashing := unreplacedStops(o.StoppedTasks, aws.ToString(ours.Id)); len(crashing) >= stoppedTaskLimit {
			return Verdict{"failed", "tasks keep stopping", describeStop(crashing[0])}
		}
		if ours.RolloutState == ecstypes.DeploymentRolloutStateCompleted && len(svc.Deployments) == 1 && svc.RunningCount == svc.DesiredCount {
			return Verdict{State: "succeeded"}
		}
	}
	if o.Elapsed > timeout {
		detail := fmt.Sprintf("running %d of %d desired", svc.RunningCount, svc.DesiredCount)
		if len(o.StoppedTasks) > 0 {
			detail += "; last stopped task: " + aws.ToString(o.StoppedTasks[0].StoppedReason)
		}
		return Verdict{"failed", "timed out after " + timeout.String(), detail}
	}
	return Verdict{State: "waiting"}
}

// find returns the tracked deployment (nil when it is not in the answer) and
// the primary one.
func find(svc ecstypes.Service, t Target) (ours, primary *ecstypes.Deployment) {
	for i := range svc.Deployments {
		d := &svc.Deployments[i]
		if aws.ToString(d.Status) == "PRIMARY" {
			primary = d
		}
		if t.DeploymentID != "" && aws.ToString(d.Id) == t.DeploymentID {
			ours = d
		}
	}
	if t.DeploymentID == "" {
		ours = primary
	}
	return ours, primary
}

// replaced reports whether a deployment we did not create, and that is newer
// than ours, is in charge. A primary that is older than ours is just the one we
// are replacing, which a read right after the update may still show.
func replaced(ours, primary *ecstypes.Deployment, t Target) bool {
	if primary == nil || t.DeploymentID == "" || aws.ToString(primary.Id) == t.DeploymentID {
		return false
	}
	created := t.CreatedAt
	if ours != nil && ours.CreatedAt != nil {
		created = *ours.CreatedAt
	}
	return created.IsZero() || primary.CreatedAt == nil || primary.CreatedAt.After(created)
}

// unreplacedStops keeps the tasks the deployment started that stopped for a
// reason other than a deployment replacing them.
func unreplacedStops(tasks []ecstypes.Task, deploymentID string) []ecstypes.Task {
	var out []ecstypes.Task
	for _, t := range tasks {
		if aws.ToString(t.StartedBy) != deploymentID || replacedByDeployment(t) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func replacedByDeployment(t ecstypes.Task) bool {
	return strings.Contains(strings.ToLower(aws.ToString(t.StoppedReason)), "deployment")
}

// crashes keeps the stopped tasks of the service's current deployment that
// failed: a container exited, the task could not start, or it failed its health
// checks. A task that a person, a deployment, a scaling or the infrastructure
// stopped did not crash.
func crashes(h Health) []ecstypes.Task {
	_, primary := find(h.Service, Target{})
	if primary == nil {
		return nil
	}
	var out []ecstypes.Task
	for _, t := range h.Stopped {
		if aws.ToString(t.StartedBy) != aws.ToString(primary.Id) {
			continue
		}
		switch t.StopCode {
		case ecstypes.TaskStopCodeEssentialContainerExited, ecstypes.TaskStopCodeTaskFailedToStart:
			out = append(out, t)
		case ecstypes.TaskStopCodeServiceSchedulerInitiated:
			if strings.Contains(strings.ToLower(aws.ToString(t.StoppedReason)), "health checks") {
				out = append(out, t)
			}
		}
	}
	return out
}

// describeStop is "<stopped reason>; container <name> exited with <code>", with
// the container's own reason (such as out of memory) when ECS gives one.
func describeStop(t ecstypes.Task) string {
	text := aws.ToString(t.StoppedReason)
	if c := exitedContainer(t); c != nil {
		text += fmt.Sprintf("; container %s exited with %d", aws.ToString(c.Name), *c.ExitCode)
		if reason := aws.ToString(c.Reason); reason != "" {
			text += " (" + reason + ")"
		}
	}
	return text
}

// exitedContainer returns the container whose exit explains the stop: the
// first with a non-zero exit code, else the first with any exit code.
func exitedContainer(t ecstypes.Task) *ecstypes.Container {
	var first *ecstypes.Container
	for i := range t.Containers {
		c := &t.Containers[i]
		if c.ExitCode == nil {
			continue
		}
		if *c.ExitCode != 0 {
			return c
		}
		if first == nil {
			first = c
		}
	}
	return first
}

// ShutDown reports whether a service has finished shutting down: no desired,
// running or pending task, and no deployment still rolling out.
func ShutDown(svc ecstypes.Service) bool {
	if svc.DesiredCount != 0 || svc.RunningCount != 0 || svc.PendingCount != 0 {
		return false
	}
	for _, d := range svc.Deployments {
		if d.RolloutState == ecstypes.DeploymentRolloutStateInProgress {
			return false
		}
	}
	return true
}

// TargetGroup is the health of the targets of one of the service's load balancer
// target groups.
type TargetGroup struct {
	ARN    string
	States []elbtypes.TargetHealthStateEnum
}

// Health is what one poll of the verify step saw.
type Health struct {
	Service ecstypes.Service
	// Stopped are all the service's stopped tasks ECS still lists.
	Stopped []ecstypes.Task
	// NewStops are the ones not listed at an earlier look; none on the first.
	NewStops []ecstypes.Task
	Targets  []TargetGroup
}

// HealthVerdict is CheckHealth's answer. Fatal means the service cannot become
// healthy by waiting (it is shut down), so the step ends at once.
type HealthVerdict struct {
	Healthy bool
	Fatal   bool
	Reason  string
}

// CheckHealth says whether the service is healthy right now: active with a
// desired count above 0, every task running, one COMPLETED deployment, no task
// stopped since the step began (a deployment replacing a task does not count),
// and behind each load balancer target group no unhealthy or initial target and
// at least as many healthy targets as desired tasks (draining and unused
// targets are ignored).
func CheckHealth(h Health) HealthVerdict {
	svc := h.Service
	unhealthy := func(format string, args ...any) HealthVerdict {
		return HealthVerdict{Reason: fmt.Sprintf(format, args...)}
	}
	if svc.DesiredCount == 0 && aws.ToString(svc.Status) == "ACTIVE" {
		return HealthVerdict{Fatal: true, Reason: "the service is shut down (desired count 0)"}
	}
	if status := aws.ToString(svc.Status); status != "ACTIVE" {
		return unhealthy("service status is %s, not ACTIVE", status)
	}
	if svc.RunningCount != svc.DesiredCount {
		return unhealthy("%d of %d tasks are running", svc.RunningCount, svc.DesiredCount)
	}
	if len(svc.Deployments) != 1 {
		return unhealthy("%d deployments exist, not 1", len(svc.Deployments))
	}
	if state := svc.Deployments[0].RolloutState; state != ecstypes.DeploymentRolloutStateCompleted {
		return unhealthy("the deployment's rollout is %s, not COMPLETED", state)
	}
	for _, t := range h.NewStops {
		if !replacedByDeployment(t) {
			return unhealthy("a task stopped: %s", describeStop(t))
		}
	}
	for _, group := range h.Targets {
		counts := map[elbtypes.TargetHealthStateEnum]int{}
		for _, s := range group.States {
			counts[s]++
		}
		switch {
		case counts[elbtypes.TargetHealthStateEnumUnhealthy] > 0:
			return unhealthy("%d unhealthy targets in a load balancer target group", counts[elbtypes.TargetHealthStateEnumUnhealthy])
		case counts[elbtypes.TargetHealthStateEnumInitial] > 0:
			return unhealthy("%d targets in a load balancer target group are still initial", counts[elbtypes.TargetHealthStateEnumInitial])
		case counts[elbtypes.TargetHealthStateEnumHealthy] < int(svc.DesiredCount):
			return unhealthy("%d of %d targets are healthy in a load balancer target group", counts[elbtypes.TargetHealthStateEnumHealthy], svc.DesiredCount)
		}
	}
	return HealthVerdict{Healthy: true}
}
