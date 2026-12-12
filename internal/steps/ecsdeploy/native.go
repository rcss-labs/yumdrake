package ecsdeploy

import (
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// Rollout is what ECS itself said about the leg's deployment: the service's
// deployment strategy and, when the service deployment was found, its status,
// lifecycle stage, circuit breaker, alarms, rollback and lifecycle hooks. The
// leg saves it with its result whenever it changes, so the run page shows it
// while the leg waits, and it is the "rollout" block of the result.
type Rollout struct {
	// Strategy is the service's deploymentConfiguration.strategy as ECS
	// reports it: ROLLING, BLUE_GREEN, LINEAR or CANARY ("" when the service
	// reports none, which ECS treats as ROLLING).
	Strategy string `json:"strategy"`
	// BakeTimeMinutes is the service's deploymentConfiguration.bakeTimeInMinutes,
	// for a strategy that has one.
	BakeTimeMinutes *int32 `json:"bake_time_minutes,omitempty"`
	// ServiceDeployment is the ARN of the ECS service deployment that puts the
	// service on the leg's revision; "" until the leg has found it.
	ServiceDeployment string `json:"service_deployment,omitempty"`
	// Status is the service deployment's status (PENDING, IN_PROGRESS,
	// SUCCESSFUL, STOPPED, STOP_REQUESTED, ROLLBACK_REQUESTED,
	// ROLLBACK_IN_PROGRESS, ROLLBACK_SUCCESSFUL, ROLLBACK_FAILED).
	Status       string `json:"status,omitempty"`
	StatusReason string `json:"status_reason,omitempty"`
	// Stage is the service deployment's lifecycle stage (RECONCILE_SERVICE ...
	// BAKE_TIME, CLEAN_UP).
	Stage          string         `json:"stage,omitempty"`
	CircuitBreaker *BreakerState  `json:"circuit_breaker,omitempty"`
	Alarms         *AlarmState    `json:"alarms,omitempty"`
	Rollback       *RollbackState `json:"rollback,omitempty"`
	Hooks          []HookState    `json:"hooks,omitempty"`
	// Via is how the leg changed the service: ViaUpdate, or ViaECSRollback for
	// a restore that had ECS roll back a deployment still in progress.
	Via string `json:"via,omitempty"`
}

// The values of Rollout.Via.
const (
	ViaUpdate      = "update"
	ViaECSRollback = "ecs-rollback"
)

// BreakerState is the deployment circuit breaker of a service deployment.
type BreakerState struct {
	// Status is TRIGGERED, MONITORING, MONITORING_COMPLETE or DISABLED.
	Status    string `json:"status"`
	Failures  int32  `json:"failures"`
	Threshold int32  `json:"threshold"`
}

// AlarmState is the CloudWatch alarm monitor of a service deployment.
type AlarmState struct {
	// Status is TRIGGERED, MONITORING, MONITORING_COMPLETE or DISABLED.
	Status    string   `json:"status"`
	Triggered []string `json:"triggered,omitempty"`
}

// RollbackState is the rollback ECS started for a service deployment.
type RollbackState struct {
	Reason string `json:"reason"`
	// ServiceRevision is the ARN of the service revision the rollback deploys.
	ServiceRevision string     `json:"service_revision,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
}

// HookState is one lifecycle hook of a service deployment as ECS reports it.
type HookState struct {
	ID         string     `json:"id"`
	Target     string     `json:"target,omitempty"`      // the Lambda function ARN; "" for a PAUSE hook
	TargetType string     `json:"target_type,omitempty"` // AWS_LAMBDA or PAUSE
	Status     string     `json:"status"`                // as ECS reports it, e.g. IN_PROGRESS, SUCCEEDED, FAILED, AWAITING_ACTION
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

// rollbackOp is the operation name of a restore's StopServiceDeployment with
// stopType ROLLBACK.
const rollbackOp = "rollback-service-deployment"

// isNative reports whether ECS itself runs the deployment steps (shifting
// traffic, baking, rolling back): every strategy but ROLLING.
func isNative(s ecstypes.DeploymentStrategy) bool {
	switch s {
	case ecstypes.DeploymentStrategyBlueGreen, ecstypes.DeploymentStrategyLinear, ecstypes.DeploymentStrategyCanary:
		return true
	}
	return false
}

// judgeNative is Judge for a service ECS deploys with a native strategy, after
// rules 1 and 2: only the service deployment decides.
func judgeNative(o Observation, ourTaskDef string, timeout time.Duration) Verdict {
	dep := o.Deployment
	if dep != nil {
		switch dep.Status {
		case ecstypes.ServiceDeploymentStatusSuccessful:
			if aws.ToString(o.Service.TaskDefinition) == ourTaskDef {
				return Verdict{State: "succeeded"}
			}
			return Verdict{"failed", "another revision replaced this one",
				"the ECS deployment succeeded, but the service now runs " + aws.ToString(o.Service.TaskDefinition)}
		case ecstypes.ServiceDeploymentStatusRollbackSuccessful:
			return Verdict{"failed", "ECS rolled back", withECSWords("ECS rolled the deployment back", dep)}
		case ecstypes.ServiceDeploymentStatusStopped:
			return Verdict{"failed", "the ECS deployment was stopped", withECSWords("the deployment's status is STOPPED", dep)}
		case ecstypes.ServiceDeploymentStatusRollbackFailed:
			return Verdict{"unknown", "ECS could not roll back", withECSWords("the deployment's status is ROLLBACK_FAILED; the service may be on either revision", dep)}
		}
	}
	return waitOrTimeout(o, timeout)
}

// judgeECSRollback is Judge for a restore that had ECS roll back a deployment
// in progress to ourTaskDef (the restore's target).
func judgeECSRollback(o Observation, ourTaskDef string, timeout time.Duration) Verdict {
	dep := o.Deployment
	if dep != nil {
		switch dep.Status {
		case ecstypes.ServiceDeploymentStatusRollbackSuccessful:
			if aws.ToString(o.Service.TaskDefinition) == ourTaskDef {
				return Verdict{State: "succeeded"}
			}
		case ecstypes.ServiceDeploymentStatusRollbackFailed:
			return Verdict{"unknown", "ECS could not roll back", withECSWords("the deployment's status is ROLLBACK_FAILED; the service may be on either revision", dep)}
		case ecstypes.ServiceDeploymentStatusSuccessful, ecstypes.ServiceDeploymentStatusStopped:
			return Verdict{"failed", "ECS did not roll the deployment back",
				"the deployment's status is " + string(dep.Status) + ", not a rollback"}
		}
	}
	return waitOrTimeout(o, timeout)
}

// waitOrTimeout is rule 7 for the verdicts that only the service deployment
// decides: waiting, then out of time. A deployment that ECS is rolling back or
// stopping may still change the service, so its timeout is unknown, not failed.
func waitOrTimeout(o Observation, timeout time.Duration) Verdict {
	if o.Elapsed <= timeout {
		return Verdict{State: "waiting"}
	}
	svc := o.Service
	detail := fmt.Sprintf("running %d of %d desired", svc.RunningCount, svc.DesiredCount)
	state := "failed"
	if dep := o.Deployment; dep != nil {
		detail = fmt.Sprintf("the ECS deployment is %s", dep.Status)
		if dep.LifecycleStage != "" {
			detail += ", stage " + string(dep.LifecycleStage)
		}
		detail += fmt.Sprintf("; running %d of %d desired", svc.RunningCount, svc.DesiredCount)
		switch dep.Status {
		case ecstypes.ServiceDeploymentStatusRollbackRequested, ecstypes.ServiceDeploymentStatusRollbackInProgress,
			ecstypes.ServiceDeploymentStatusStopRequested:
			state = "unknown"
		}
		detail = withECSWords(detail, dep)
	} else {
		detail = "the ECS service deployment was not found; " + detail
	}
	return Verdict{state, "timed out after " + timeout.String(), detail}
}

// judgeEndedDeployment reads a rolling service's deployment that ECS rolled
// back or stopped before the primary deployment flipped.
func judgeEndedDeployment(dep *ecstypes.ServiceDeployment) (Verdict, bool) {
	if dep == nil {
		return Verdict{}, false
	}
	switch dep.Status {
	case ecstypes.ServiceDeploymentStatusRollbackRequested, ecstypes.ServiceDeploymentStatusRollbackInProgress,
		ecstypes.ServiceDeploymentStatusRollbackSuccessful, ecstypes.ServiceDeploymentStatusStopped:
		return Verdict{"failed", "ECS rolled back", withECSWords("the ECS deployment's status is "+string(dep.Status), dep)}, true
	case ecstypes.ServiceDeploymentStatusRollbackFailed:
		return Verdict{"unknown", "ECS could not roll back", withECSWords("the deployment's status is ROLLBACK_FAILED; the service may be on either revision", dep)}, true
	}
	return Verdict{}, false
}

// withECSWords appends what ECS said about why: the status reason, the
// rollback reason, a triggered circuit breaker and triggered alarms.
func withECSWords(detail string, dep *ecstypes.ServiceDeployment) string {
	if dep == nil {
		return detail
	}
	var parts []string
	if detail != "" {
		parts = append(parts, detail)
	}
	if r := aws.ToString(dep.StatusReason); r != "" {
		parts = append(parts, r)
	}
	if dep.Rollback != nil && aws.ToString(dep.Rollback.Reason) != "" {
		parts = append(parts, "rollback reason: "+aws.ToString(dep.Rollback.Reason))
	}
	if cb := dep.DeploymentCircuitBreaker; cb != nil && cb.Status == ecstypes.ServiceDeploymentRollbackMonitorsStatusTriggered {
		parts = append(parts, fmt.Sprintf("circuit breaker TRIGGERED (%d of %d failed tasks)", cb.FailureCount, cb.Threshold))
	}
	if al := dep.Alarms; al != nil && al.Status == ecstypes.ServiceDeploymentRollbackMonitorsStatusTriggered {
		text := "alarms TRIGGERED"
		if len(al.TriggeredAlarmNames) > 0 {
			text += ": " + strings.Join(al.TriggeredAlarmNames, ", ")
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "; ")
}

// rolloutOf builds the leg's Rollout block from the service and the service
// deployment (nil when not found). deploymentARN is the deployment's ARN as far
// as the leg knows it; via is how the leg changed the service ("" means update).
func rolloutOf(svc ecstypes.Service, dep *ecstypes.ServiceDeployment, deploymentARN, via string) *Rollout {
	if via == "" {
		via = ViaUpdate
	}
	r := &Rollout{ServiceDeployment: deploymentARN, Via: via}
	if cfg := svc.DeploymentConfiguration; cfg != nil {
		r.Strategy = string(cfg.Strategy)
		r.BakeTimeMinutes = cfg.BakeTimeInMinutes
	}
	if dep == nil {
		return r
	}
	r.Status, r.StatusReason, r.Stage = string(dep.Status), aws.ToString(dep.StatusReason), string(dep.LifecycleStage)
	if cb := dep.DeploymentCircuitBreaker; cb != nil {
		r.CircuitBreaker = &BreakerState{Status: string(cb.Status), Failures: cb.FailureCount, Threshold: cb.Threshold}
	}
	if al := dep.Alarms; al != nil {
		r.Alarms = &AlarmState{Status: string(al.Status), Triggered: al.TriggeredAlarmNames}
	}
	if rb := dep.Rollback; rb != nil {
		r.Rollback = &RollbackState{Reason: aws.ToString(rb.Reason), ServiceRevision: aws.ToString(rb.ServiceRevisionArn), StartedAt: rb.StartedAt}
	}
	for _, h := range dep.LifecycleHookDetails {
		r.Hooks = append(r.Hooks, HookState{
			ID: aws.ToString(h.HookId), Target: aws.ToString(h.TargetArn), TargetType: string(h.TargetType),
			Status: string(h.Status), ExpiresAt: h.ExpiresAt,
		})
	}
	return r
}
