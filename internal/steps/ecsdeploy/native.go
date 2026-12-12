package ecsdeploy

import "time"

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
