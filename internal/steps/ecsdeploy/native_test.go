package ecsdeploy_test

import (
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/steps/ecsdeploy"
)

// A service deployment as DescribeServiceDeployments answers for a rollout
// that the circuit breaker stopped.
func breakerRolledBack() *ecstypes.ServiceDeployment {
	return &ecstypes.ServiceDeployment{
		Status:         ecstypes.ServiceDeploymentStatusRollbackSuccessful,
		StatusReason:   aws.String("ECS deployment circuit breaker: tasks failed to start"),
		LifecycleStage: ecstypes.ServiceDeploymentLifecycleStageCleanUp,
		DeploymentCircuitBreaker: &ecstypes.ServiceDeploymentCircuitBreaker{
			Status: ecstypes.ServiceDeploymentRollbackMonitorsStatusTriggered, FailureCount: 3, Threshold: 3,
		},
		Rollback: &ecstypes.Rollback{Reason: aws.String("deployment circuit breaker triggered")},
	}
}

// nativeObs is a blue/green service whose service deployment has the status.
func nativeObs(status ecstypes.ServiceDeploymentStatus) ecsdeploy.Observation {
	o := healthy()
	o.Strategy = ecstypes.DeploymentStrategyBlueGreen
	o.Deployment = &ecstypes.ServiceDeployment{Status: status, LifecycleStage: ecstypes.ServiceDeploymentLifecycleStageBakeTime}
	return o
}

func TestJudgeBreakerRollbackSkipsStoppedTaskRule(t *testing.T) {
	o := healthy()
	o.Service.Deployments[0].RolloutState = ecstypes.DeploymentRolloutStateInProgress
	o.StoppedTasks = []ecstypes.Task{crashed("Essential container in task exited", 1), crashed("Essential container in task exited", 1), crashed("Essential container in task exited", 1)}

	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "failed" || v.Short != "tasks keep stopping" {
		t.Fatalf("without the breaker: %+v", v)
	}
	o.BreakerRollback = true
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "waiting" {
		t.Errorf("with breaker rollback ECS decides: %+v", v)
	}
	o.Elapsed = timeout + time.Second
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "failed" || !strings.HasPrefix(v.Short, "timed out") {
		t.Errorf("the timeout still applies: %+v", v)
	}
}

func TestJudgeRollingRollbackDetailNamesBreaker(t *testing.T) {
	o := healthy()
	o.Service.TaskDefinition = aws.String(previous)
	o.Service.Deployments = []ecstypes.Deployment{
		deployment(previous, "PRIMARY", ecstypes.DeploymentRolloutStateCompleted, ""),
		deployment(ours, "ACTIVE", ecstypes.DeploymentRolloutStateFailed, "tasks failed to start"),
	}
	o.Deployment = breakerRolledBack()
	o.Deployment.Alarms = &ecstypes.ServiceDeploymentAlarms{
		Status: ecstypes.ServiceDeploymentRollbackMonitorsStatusTriggered, TriggeredAlarmNames: []string{"web-5xx", "web-latency"},
	}
	v := ecsdeploy.Judge(o, ours, timeout)
	if v.State != "failed" || v.Short != "ECS rolled back" {
		t.Fatalf("verdict = %+v", v)
	}
	for _, want := range []string{
		"ECS deployment circuit breaker: tasks failed to start", "deployment circuit breaker triggered",
		"circuit breaker TRIGGERED (3 of 3 failed tasks)", "alarms TRIGGERED: web-5xx, web-latency",
	} {
		if !strings.Contains(v.Detail, want) {
			t.Errorf("detail %q lacks %q", v.Detail, want)
		}
	}
}

func TestJudgeRollingServiceDeploymentRolledBackBeforePrimaryFlips(t *testing.T) {
	o := healthy()
	o.Service.Deployments = []ecstypes.Deployment{
		deployment(ours, "PRIMARY", ecstypes.DeploymentRolloutStateInProgress, ""),
		deployment(previous, "ACTIVE", ecstypes.DeploymentRolloutStateCompleted, ""),
	}
	o.Deployment = breakerRolledBack()
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "failed" || v.Short != "ECS rolled back" {
		t.Errorf("rolled back: %+v", v)
	}
	o.Deployment.Status = ecstypes.ServiceDeploymentStatusStopped
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "failed" {
		t.Errorf("stopped: %+v", v)
	}
	o.Deployment.Status = ecstypes.ServiceDeploymentStatusRollbackFailed
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "unknown" {
		t.Errorf("rollback failed must keep the locks: %+v", v)
	}
	o.Deployment.Status = ecstypes.ServiceDeploymentStatusInProgress
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "waiting" {
		t.Errorf("in progress: %+v", v)
	}
}

func TestJudgeNativeSuccessful(t *testing.T) {
	o := nativeObs(ecstypes.ServiceDeploymentStatusSuccessful)
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "succeeded" {
		t.Errorf("successful: %+v", v)
	}
	// ECS baked it: the leg's own rollout state does not matter, only the service deployment.
	o.Service.Deployments[0].RolloutState = ecstypes.DeploymentRolloutStateInProgress
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "succeeded" {
		t.Errorf("successful with the legacy deployment still in progress: %+v", v)
	}
	// Another revision took over after ours succeeded: the service is not on ours.
	o.Service.TaskDefinition = aws.String(previous)
	if v := ecsdeploy.Judge(o, ours, timeout); v.State == "succeeded" {
		t.Errorf("service on another revision: %+v", v)
	}
}

func TestJudgeNativeStillReadsRules1And2(t *testing.T) {
	o := nativeObs(ecstypes.ServiceDeploymentStatusInProgress)
	o.ReadFailures = ecsdeploy.ReadFailureLimit
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "unknown" {
		t.Errorf("read failures: %+v", v)
	}
	o = nativeObs(ecstypes.ServiceDeploymentStatusInProgress)
	o.Service.DesiredCount = 0
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "succeeded" {
		t.Errorf("desired 0: %+v", v)
	}
}

func TestJudgeNativeWaitsDuringRollback(t *testing.T) {
	for _, status := range []ecstypes.ServiceDeploymentStatus{
		ecstypes.ServiceDeploymentStatusPending, ecstypes.ServiceDeploymentStatusInProgress,
		ecstypes.ServiceDeploymentStatusRollbackRequested, ecstypes.ServiceDeploymentStatusRollbackInProgress,
		ecstypes.ServiceDeploymentStatusStopRequested,
	} {
		o := nativeObs(status)
		// While ECS rolls back, the primary deployment already points at the old revision.
		o.Service.TaskDefinition = aws.String(previous)
		o.Service.Deployments = []ecstypes.Deployment{deployment(previous, "PRIMARY", ecstypes.DeploymentRolloutStateCompleted, "")}
		o.StoppedTasks = []ecstypes.Task{crashed("x", 1), crashed("x", 1), crashed("x", 1)}
		if v := ecsdeploy.Judge(o, ours, timeout); v.State != "waiting" {
			t.Errorf("%s: %+v", status, v)
		}
	}
	o := nativeObs(ecstypes.ServiceDeploymentStatusInProgress)
	o.Deployment = nil
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "waiting" {
		t.Errorf("deployment not found yet: %+v", v)
	}
}

func TestJudgeNativeRollbackSuccessfulFails(t *testing.T) {
	o := nativeObs(ecstypes.ServiceDeploymentStatusRollbackSuccessful)
	o.Deployment = breakerRolledBack()
	v := ecsdeploy.Judge(o, ours, timeout)
	if v.State != "failed" || v.Short != "ECS rolled back" {
		t.Fatalf("verdict = %+v", v)
	}
	if !strings.Contains(v.Detail, "circuit breaker TRIGGERED (3 of 3 failed tasks)") || !strings.Contains(v.Detail, "tasks failed to start") {
		t.Errorf("detail = %q", v.Detail)
	}
}

func TestJudgeNativeRollbackFailedUnknown(t *testing.T) {
	v := ecsdeploy.Judge(nativeObs(ecstypes.ServiceDeploymentStatusRollbackFailed), ours, timeout)
	if v.State != "unknown" || v.Short != "ECS could not roll back" {
		t.Errorf("verdict = %+v", v)
	}
}

func TestJudgeNativeStopped(t *testing.T) {
	v := ecsdeploy.Judge(nativeObs(ecstypes.ServiceDeploymentStatusStopped), ours, timeout)
	if v.State != "failed" || v.Short != "the ECS deployment was stopped" {
		t.Errorf("verdict = %+v", v)
	}
}

func TestJudgeNativeTimeoutDuringRollbackUnknown(t *testing.T) {
	for _, status := range []ecstypes.ServiceDeploymentStatus{
		ecstypes.ServiceDeploymentStatusRollbackRequested, ecstypes.ServiceDeploymentStatusRollbackInProgress, ecstypes.ServiceDeploymentStatusStopRequested,
	} {
		o := nativeObs(status)
		o.Elapsed = timeout + time.Second
		v := ecsdeploy.Judge(o, ours, timeout)
		if v.State != "unknown" || !strings.Contains(v.Detail, "BAKE_TIME") || !strings.HasPrefix(v.Short, "timed out") {
			t.Errorf("%s: %+v", status, v)
		}
	}
	o := nativeObs(ecstypes.ServiceDeploymentStatusInProgress)
	o.Elapsed = timeout + time.Second
	v := ecsdeploy.Judge(o, ours, timeout)
	if v.State != "failed" || !strings.HasPrefix(v.Short, "timed out") || !strings.Contains(v.Detail, "BAKE_TIME") {
		t.Errorf("in progress: %+v", v)
	}
	o.Deployment = nil
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "failed" {
		t.Errorf("not found by the timeout: %+v", v)
	}
}

func TestJudgeECSRollbackRestore(t *testing.T) {
	// A restore asked ECS to roll back; ours is the target revision.
	o := ecsdeploy.Observation{
		Service: ecstypes.Service{TaskDefinition: aws.String(previous), DesiredCount: 2, RunningCount: 2,
			Deployments: []ecstypes.Deployment{deployment(previous, "PRIMARY", ecstypes.DeploymentRolloutStateCompleted, "")}},
		ECSRollback: true,
		Deployment:  &ecstypes.ServiceDeployment{Status: ecstypes.ServiceDeploymentStatusRollbackInProgress},
	}
	if v := ecsdeploy.Judge(o, previous, timeout); v.State != "waiting" {
		t.Errorf("rolling back: %+v", v)
	}
	o.Deployment.Status = ecstypes.ServiceDeploymentStatusRollbackSuccessful
	if v := ecsdeploy.Judge(o, previous, timeout); v.State != "succeeded" {
		t.Errorf("rolled back: %+v", v)
	}
	o.Service.TaskDefinition = aws.String(ours)
	if v := ecsdeploy.Judge(o, previous, timeout); v.State == "succeeded" {
		t.Errorf("the service is not on the target: %+v", v)
	}
	o.Service.TaskDefinition = aws.String(previous)
	o.Deployment.Status = ecstypes.ServiceDeploymentStatusRollbackFailed
	if v := ecsdeploy.Judge(o, previous, timeout); v.State != "unknown" {
		t.Errorf("rollback failed: %+v", v)
	}
	for _, status := range []ecstypes.ServiceDeploymentStatus{ecstypes.ServiceDeploymentStatusSuccessful, ecstypes.ServiceDeploymentStatusStopped} {
		o.Deployment.Status = status
		if v := ecsdeploy.Judge(o, previous, timeout); v.State != "failed" {
			t.Errorf("%s: %+v", status, v)
		}
	}
}

func TestJudgeECSRollbackToAnotherRevisionFailsAtOnce(t *testing.T) {
	o := ecsdeploy.Observation{
		Service:     ecstypes.Service{TaskDefinition: aws.String(previous), DesiredCount: 2, RunningCount: 2},
		ECSRollback: true,
		Deployment: &ecstypes.ServiceDeployment{
			Status:   ecstypes.ServiceDeploymentStatusRollbackSuccessful,
			Rollback: &ecstypes.Rollback{ServiceRevisionArn: aws.String("arn:service-revision/other")},
		},
	}
	v := ecsdeploy.Judge(o, ours, timeout) // the restore's target is ours, the service is on previous
	if v.State != "failed" || v.Short != "ECS rolled back to another revision" || !strings.Contains(v.Detail, "arn:service-revision/other") {
		t.Errorf("verdict = %+v", v)
	}
}

func TestJudgeRollingRollbackFailedIsUnknownEvenAfterThePrimaryFlipped(t *testing.T) {
	o := healthy()
	o.Service.TaskDefinition = aws.String(previous)
	o.Service.Deployments = []ecstypes.Deployment{deployment(previous, "PRIMARY", ecstypes.DeploymentRolloutStateCompleted, "")}
	o.Deployment = &ecstypes.ServiceDeployment{Status: ecstypes.ServiceDeploymentStatusRollbackFailed}
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "unknown" || v.Short != "ECS could not roll back" {
		t.Errorf("verdict = %+v", v)
	}
}

func TestJudgeRollingStoppedDeploymentSaysItWasStopped(t *testing.T) {
	o := healthy()
	o.Service.Deployments = []ecstypes.Deployment{
		deployment(ours, "PRIMARY", ecstypes.DeploymentRolloutStateInProgress, ""),
		deployment(previous, "ACTIVE", ecstypes.DeploymentRolloutStateCompleted, ""),
	}
	o.Deployment = &ecstypes.ServiceDeployment{Status: ecstypes.ServiceDeploymentStatusStopped}
	if v := ecsdeploy.Judge(o, ours, timeout); v.State != "failed" || v.Short != "the ECS deployment was stopped" {
		t.Errorf("verdict = %+v", v)
	}
}
