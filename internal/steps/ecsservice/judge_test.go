package ecsservice

import (
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
)

var base = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

func deployment(id, status string, state ecstypes.DeploymentRolloutState, age time.Duration) ecstypes.Deployment {
	created := base.Add(age)
	return ecstypes.Deployment{Id: aws.String(id), Status: aws.String(status), RolloutState: state, CreatedAt: &created}
}

func service(desired, running int32, deployments ...ecstypes.Deployment) ecstypes.Service {
	return ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: desired, RunningCount: running, Deployments: deployments}
}

func crashed(startedBy, reason string) ecstypes.Task {
	return ecstypes.Task{StartedBy: aws.String(startedBy), StoppedReason: aws.String(reason)}
}

func TestJudgeRollout(t *testing.T) {
	completed, inProgress, failedState := ecstypes.DeploymentRolloutStateCompleted, ecstypes.DeploymentRolloutStateInProgress, ecstypes.DeploymentRolloutStateFailed
	ours := Target{DeploymentID: "ecs-svc/new", CreatedAt: base.Add(time.Minute)}
	cases := []struct {
		name    string
		o       Observation
		target  Target
		timeout time.Duration
		state   string
		short   string
	}{
		{"new deployment completed and alone", Observation{Service: service(2, 2, deployment("ecs-svc/new", "PRIMARY", completed, time.Minute))}, ours, time.Hour, "succeeded", ""},
		{"the old completed deployment is still primary", Observation{Service: service(2, 2, deployment("ecs-svc/old", "PRIMARY", completed, 0))}, ours, time.Hour, "waiting", ""},
		{"the old deployment is still draining", Observation{Service: service(2, 2,
			deployment("ecs-svc/new", "PRIMARY", completed, time.Minute), deployment("ecs-svc/old", "ACTIVE", completed, 0))}, ours, time.Hour, "waiting", ""},
		{"new deployment still starting", Observation{Service: service(2, 1, deployment("ecs-svc/new", "PRIMARY", inProgress, time.Minute))}, ours, time.Hour, "waiting", ""},
		{"completed but not all tasks run", Observation{Service: service(2, 1, deployment("ecs-svc/new", "PRIMARY", completed, time.Minute))}, ours, time.Hour, "waiting", ""},
		{"rollout failed", Observation{Service: service(2, 0, deployment("ecs-svc/new", "PRIMARY", failedState, time.Minute))}, ours, time.Hour, "failed", "the rollout failed"},
		{"ECS put a newer deployment in charge", Observation{Service: service(2, 2,
			deployment("ecs-svc/rollback", "PRIMARY", inProgress, 2*time.Minute), deployment("ecs-svc/new", "ACTIVE", failedState, time.Minute))}, ours, time.Hour, "failed", "another deployment replaced this one"},
		{"our deployment disappeared behind a newer primary", Observation{Service: service(2, 2, deployment("ecs-svc/other", "PRIMARY", completed, 5*time.Minute))}, ours, time.Hour, "failed", "another deployment replaced this one"},
		{"three tasks of it keep stopping", Observation{
			Service:      service(2, 1, deployment("ecs-svc/new", "PRIMARY", inProgress, time.Minute)),
			StoppedTasks: []ecstypes.Task{crashed("ecs-svc/new", "Essential container exited"), crashed("ecs-svc/new", "Essential container exited"), crashed("ecs-svc/new", "Essential container exited")}},
			ours, time.Hour, "failed", "tasks keep stopping"},
		{"stops caused by a deployment do not count", Observation{
			Service:      service(2, 1, deployment("ecs-svc/new", "PRIMARY", inProgress, time.Minute)),
			StoppedTasks: []ecstypes.Task{crashed("ecs-svc/new", "Scaling activity initiated by (deployment ecs-svc/new)"), crashed("ecs-svc/new", "Task replaced by deployment"), crashed("ecs-svc/new", "deployment")}},
			ours, time.Hour, "waiting", ""},
		{"tasks of another deployment do not count", Observation{
			Service:      service(2, 1, deployment("ecs-svc/new", "PRIMARY", inProgress, time.Minute)),
			StoppedTasks: []ecstypes.Task{crashed("ecs-svc/old", "boom"), crashed("ecs-svc/old", "boom"), crashed("ecs-svc/old", "boom")}},
			ours, time.Hour, "waiting", ""},
		{"service gone inactive", Observation{Service: ecstypes.Service{Status: aws.String("INACTIVE")}}, ours, time.Hour, "failed", "the service is no longer active"},
		{"service scaled to zero while waiting", Observation{Service: service(0, 0, deployment("ecs-svc/new", "PRIMARY", completed, time.Minute))}, ours, time.Hour, "failed", "the service's desired count is 0"},
		{"out of time", Observation{Service: service(2, 1, deployment("ecs-svc/new", "PRIMARY", inProgress, time.Minute)), Elapsed: 11 * time.Minute}, ours, 10 * time.Minute, "failed", "timed out after 10m0s"},
		{"not yet visible and the primary is older", Observation{Service: service(2, 2, deployment("ecs-svc/old", "PRIMARY", completed, 0))}, ours, time.Hour, "waiting", ""},
		{"reads failed for two minutes", Observation{ReadFailures: 2 * time.Minute}, ours, time.Hour, "unknown", "could not read the service for 2m0s"},
		{"without an id it follows the primary deployment", Observation{Service: service(3, 3, deployment("ecs-svc/x", "PRIMARY", completed, 0))}, Target{}, time.Hour, "succeeded", ""},
		{"without an id a failed primary fails", Observation{Service: service(3, 0, deployment("ecs-svc/x", "PRIMARY", failedState, 0))}, Target{}, time.Hour, "failed", "the rollout failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := JudgeRollout(c.o, c.target, c.timeout)
			if v.State != c.state || (c.short != "" && !strings.Contains(v.Short, c.short)) {
				t.Fatalf("verdict = %+v, want %s %q", v, c.state, c.short)
			}
		})
	}
}

func TestShutDown(t *testing.T) {
	completed, inProgress := ecstypes.DeploymentRolloutStateCompleted, ecstypes.DeploymentRolloutStateInProgress
	pending := service(0, 0, deployment("d", "PRIMARY", completed, 0))
	pending.PendingCount = 1
	cases := []struct {
		name string
		svc  ecstypes.Service
		want bool
	}{
		{"nothing runs and the deployment is complete", service(0, 0, deployment("d", "PRIMARY", completed, 0)), true},
		{"a task is still running", service(0, 1, deployment("d", "PRIMARY", completed, 0)), false},
		{"a task is still pending", pending, false},
		{"desired is not 0", service(1, 0, deployment("d", "PRIMARY", completed, 0)), false},
		{"nothing runs but a deployment is IN_PROGRESS", service(0, 0, deployment("d", "PRIMARY", inProgress, 0)), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ShutDown(c.svc); got != c.want {
				t.Fatalf("ShutDown = %v, want %v", got, c.want)
			}
		})
	}
}

func TestCheckHealth(t *testing.T) {
	completed := ecstypes.DeploymentRolloutStateCompleted
	healthy := service(2, 2, deployment("d", "PRIMARY", completed, 0))
	group := func(states ...elbtypes.TargetHealthStateEnum) TargetGroup {
		return TargetGroup{ARN: "tg", States: states}
	}
	h, u, i, d := elbtypes.TargetHealthStateEnumHealthy, elbtypes.TargetHealthStateEnumUnhealthy, elbtypes.TargetHealthStateEnumInitial, elbtypes.TargetHealthStateEnumDraining
	cases := []struct {
		name   string
		in     Health
		ok     bool
		fatal  bool
		reason string
	}{
		{"healthy with no load balancer", Health{Service: healthy}, true, false, ""},
		{"healthy behind a load balancer", Health{Service: healthy, Targets: []TargetGroup{group(h, h)}}, true, false, ""},
		{"draining and unused targets are ignored", Health{Service: healthy, Targets: []TargetGroup{group(h, h, d, elbtypes.TargetHealthStateEnumUnused)}}, true, false, ""},
		{"scaled to zero ends the check", Health{Service: service(0, 0, deployment("d", "PRIMARY", completed, 0))}, false, true, "the service is shut down (desired count 0)"},
		{"inactive service", Health{Service: ecstypes.Service{Status: aws.String("DRAINING"), DesiredCount: 2, RunningCount: 2}}, false, false, "service status is DRAINING"},
		{"fewer tasks than wanted", Health{Service: service(2, 1, deployment("d", "PRIMARY", completed, 0))}, false, false, "1 of 2 tasks are running"},
		{"two deployments", Health{Service: service(2, 2, deployment("d", "PRIMARY", completed, 0), deployment("e", "ACTIVE", completed, 0))}, false, false, "2 deployments"},
		{"deployment still in progress", Health{Service: service(2, 2, deployment("d", "PRIMARY", ecstypes.DeploymentRolloutStateInProgress, 0))}, false, false, "rollout is IN_PROGRESS"},
		{"a task stopped", Health{Service: healthy, NewStops: []ecstypes.Task{crashed("d", "Essential container exited")}}, false, false, "a task stopped"},
		{"stop caused by a deployment is ignored", Health{Service: healthy, NewStops: []ecstypes.Task{crashed("d", "Task replaced by deployment")}}, true, false, ""},
		{"an unhealthy target", Health{Service: healthy, Targets: []TargetGroup{group(h, u)}}, false, false, "1 unhealthy"},
		{"an initial target", Health{Service: healthy, Targets: []TargetGroup{group(h, h, i)}}, false, false, "are still initial"},
		{"too few healthy targets", Health{Service: healthy, Targets: []TargetGroup{group(h)}}, false, false, "1 of 2 targets are healthy"},
		{"second group unhealthy", Health{Service: healthy, Targets: []TargetGroup{group(h, h), group(h, u)}}, false, false, "unhealthy"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := CheckHealth(c.in)
			if got.Healthy != c.ok || got.Fatal != c.fatal || (c.reason != "" && !strings.Contains(got.Reason, c.reason)) {
				t.Fatalf("CheckHealth = %+v, want ok=%v fatal=%v reason containing %q", got, c.ok, c.fatal, c.reason)
			}
		})
	}
}
