package ecsdeploy

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/engine"
)

func TestRolloutOf(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	deployment := &ecstypes.ServiceDeployment{
		Status: ecstypes.ServiceDeploymentStatusRollbackInProgress, StatusReason: aws.String("circuit breaker"),
		LifecycleStage: ecstypes.ServiceDeploymentLifecycleStageTestTrafficShift,
		DeploymentCircuitBreaker: &ecstypes.ServiceDeploymentCircuitBreaker{
			Status: ecstypes.ServiceDeploymentRollbackMonitorsStatusTriggered, FailureCount: 2, Threshold: 3,
		},
		Alarms: &ecstypes.ServiceDeploymentAlarms{
			Status: ecstypes.ServiceDeploymentRollbackMonitorsStatusTriggered, TriggeredAlarmNames: []string{"a", "b"},
		},
		Rollback: &ecstypes.Rollback{Reason: aws.String("breaker"), ServiceRevisionArn: aws.String("rev/1"), StartedAt: &at},
		LifecycleHookDetails: []ecstypes.DeploymentLifecycleHookDetail{
			{HookId: aws.String("h1"), TargetType: ecstypes.DeploymentLifecycleHookTargetTypeAwsLambda, TargetArn: aws.String("arn:fn"), Status: ecstypes.DeploymentLifecycleHookStatusInProgress},
			{HookId: aws.String("h2"), TargetType: ecstypes.DeploymentLifecycleHookTargetTypePause, Status: ecstypes.DeploymentLifecycleHookStatusAwaitingAction, ExpiresAt: &at},
		},
	}
	blueGreen := ecstypes.Service{DeploymentConfiguration: &ecstypes.DeploymentConfiguration{
		Strategy: ecstypes.DeploymentStrategyBlueGreen, BakeTimeInMinutes: aws.Int32(5),
	}}

	tests := []struct {
		name string
		svc  ecstypes.Service
		dep  *ecstypes.ServiceDeployment
		arn  string
		via  string
		want *Rollout
	}{
		{
			name: "no deployment configuration, deployment not found",
			want: &Rollout{Via: ViaUpdate},
		},
		{
			name: "rolling service, deployment not found yet keeps its ARN",
			svc:  ecstypes.Service{DeploymentConfiguration: &ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyRolling}},
			arn:  "sd/1", via: ViaUpdate,
			want: &Rollout{Strategy: "ROLLING", ServiceDeployment: "sd/1", Via: ViaUpdate},
		},
		{
			name: "blue-green with everything ECS reports",
			svc:  blueGreen, dep: deployment, arn: "sd/2", via: ViaECSRollback,
			want: &Rollout{
				Strategy: "BLUE_GREEN", BakeTimeMinutes: aws.Int32(5), ServiceDeployment: "sd/2", Via: ViaECSRollback,
				Status: "ROLLBACK_IN_PROGRESS", StatusReason: "circuit breaker", Stage: "TEST_TRAFFIC_SHIFT",
				CircuitBreaker: &BreakerState{Status: "TRIGGERED", Failures: 2, Threshold: 3},
				Alarms:         &AlarmState{Status: "TRIGGERED", Triggered: []string{"a", "b"}},
				Rollback:       &RollbackState{Reason: "breaker", ServiceRevision: "rev/1", StartedAt: &at},
				Hooks: []HookState{
					{ID: "h1", Target: "arn:fn", TargetType: "AWS_LAMBDA", Status: "IN_PROGRESS"},
					{ID: "h2", TargetType: "PAUSE", Status: "AWAITING_ACTION", ExpiresAt: &at},
				},
			},
		},
		{
			name: "a plain successful deployment has no optional blocks",
			svc:  blueGreen,
			dep:  &ecstypes.ServiceDeployment{Status: ecstypes.ServiceDeploymentStatusSuccessful},
			arn:  "sd/3",
			want: &Rollout{Strategy: "BLUE_GREEN", BakeTimeMinutes: aws.Int32(5), ServiceDeployment: "sd/3", Via: ViaUpdate, Status: "SUCCESSFUL"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rolloutOf(tt.svc, tt.dep, tt.arn, tt.via)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("rolloutOf =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

// TestRestoreScopeCountsTheOperationsOfTheLeg keeps engine.ECSOperations (what a
// restore of this run puts back) together with the operations the leg records
// when it changes the service.
func TestRestoreScopeCountsTheOperationsOfTheLeg(t *testing.T) {
	for _, op := range []string{updateOp, rollbackOp} {
		if !slices.Contains(engine.ECSOperations, op) {
			t.Errorf("engine.ECSOperations lacks %q", op)
		}
	}
}
