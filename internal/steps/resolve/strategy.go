package resolve

import (
	"fmt"
	"strings"
	"time"

	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// checkDeploymentStrategy is the plan check that compares the strategy an
// ecs-deploy step asks for with the one the service is configured with.
const checkDeploymentStrategy = "deployment strategy"

// DeploymentStrategyCheck says what the service's deployment configuration
// does and whether it matches the strategy the step asks for ("" when it asks
// for none). ecs-deploy never changes the configuration, so a mismatch fails.
func DeploymentStrategyCheck(svc ecstypes.Service, asked string, timeout time.Duration) (status, detail string) {
	var config *ecstypes.DeploymentConfiguration
	strategy := string(ecstypes.DeploymentStrategyRolling)
	if svc.DeploymentConfiguration != nil {
		config = svc.DeploymentConfiguration
		if config.Strategy != "" {
			strategy = string(config.Strategy)
		}
	}
	controller := string(ecstypes.DeploymentControllerTypeEcs)
	if svc.DeploymentController != nil && svc.DeploymentController.Type != "" {
		controller = string(svc.DeploymentController.Type)
	}

	if controller != string(ecstypes.DeploymentControllerTypeEcs) {
		if asked == spec.StrategyBlueGreen {
			return "failed", fmt.Sprintf("the service's deployment controller is %s; strategy blue-green needs the ECS deployment controller (ECS native blue/green), set where the service is managed, such as Terraform", controller)
		}
		return "", ""
	}
	if asked == spec.StrategyBlueGreen && strategy != string(ecstypes.DeploymentStrategyBlueGreen) {
		return "failed", fmt.Sprintf("the step asks for strategy blue-green, but the service deploys with %s; ecs-deploy does not change the service's deployment configuration: set strategy BLUE_GREEN, the bake time and any lifecycle hooks where the service is managed, such as Terraform", strategy)
	}
	if asked == spec.StrategyRolling && strategy != string(ecstypes.DeploymentStrategyRolling) {
		return "failed", fmt.Sprintf("the step asks for strategy rolling, but the service deploys with %s; ecs-deploy does not change the service's deployment configuration: change it where the service is managed, such as Terraform, or remove strategy from the step to follow the service", strategy)
	}

	if strategy == string(ecstypes.DeploymentStrategyRolling) {
		return "passed", rollingDetail(config)
	}
	return blueGreenOrOtherDetail(config, strategy, timeout)
}

// rollingDetail describes how a rolling rollout is judged: by ECS's circuit
// breaker when it is on, else by the leg itself.
func rollingDetail(config *ecstypes.DeploymentConfiguration) string {
	var breaker *ecstypes.DeploymentCircuitBreaker
	if config != nil {
		breaker = config.DeploymentCircuitBreaker
	}
	var detail string
	switch {
	case breaker != nil && breaker.Enable && breaker.Rollback:
		detail = "rolling, with the deployment circuit breaker and rollback: the leg waits for ECS's verdict and fails when ECS rolls back"
	case breaker != nil && breaker.Enable:
		detail = "rolling, with the deployment circuit breaker without rollback: the leg fails when ECS marks the rollout failed"
	default:
		detail = "rolling, without the deployment circuit breaker: the leg judges the rollout itself (three stopped tasks of the new revision fail it)"
	}
	if config != nil && config.Alarms != nil && config.Alarms.Enable {
		detail += fmt.Sprintf("; CloudWatch alarms %s", strings.Join(config.Alarms.AlarmNames, ", "))
		if config.Alarms.Rollback {
			detail += " with rollback"
		}
	}
	return detail
}

// blueGreenOrOtherDetail describes a blue/green, linear or canary deployment:
// its bake time and lifecycle hooks, and a warning when the step's timeout
// would end the leg before the bake time is over.
func blueGreenOrOtherDetail(config *ecstypes.DeploymentConfiguration, strategy string, timeout time.Duration) (status, detail string) {
	name := strings.ToLower(strategy)
	if strategy == string(ecstypes.DeploymentStrategyBlueGreen) {
		name = "blue/green"
	}

	var bake *int32
	var hooks []ecstypes.DeploymentLifecycleHook
	if config != nil {
		bake = config.BakeTimeInMinutes
		hooks = config.LifecycleHooks
	}
	bakeText := "bake time not set"
	if bake != nil {
		bakeText = fmt.Sprintf("bake time %d minutes", *bake)
		if *bake == 1 {
			bakeText = "bake time 1 minute"
		}
	}

	paused := map[ecstypes.DeploymentLifecycleHookStage]bool{}
	var stages []ecstypes.DeploymentLifecycleHookStage
	seen := map[ecstypes.DeploymentLifecycleHookStage]bool{}
	for _, hook := range hooks {
		for _, stage := range hook.LifecycleStages {
			if !seen[stage] {
				seen[stage] = true
				stages = append(stages, stage)
			}
			if hook.TargetType == ecstypes.DeploymentLifecycleHookTargetTypePause {
				paused[stage] = true
			}
		}
	}
	hooksText := "no lifecycle hooks"
	if len(stages) > 0 {
		names := make([]string, 0, len(stages))
		for _, stage := range stages {
			label := string(stage)
			if paused[stage] {
				label += " (pause)"
			}
			names = append(names, label)
		}
		hooksText = "lifecycle hooks at " + strings.Join(names, ", ")
	}

	detail = name + ", " + bakeText + ", " + hooksText +
		"; the leg waits for ECS's service deployment to finish, bake time included. ecs-deploy follows the service's deployment configuration and does not change it"
	if timeout > 0 && bake != nil && timeout <= time.Duration(*bake)*time.Minute {
		return "warning", detail + fmt.Sprintf("; the step's timeout %s is not longer than the bake time, so the leg would end before ECS finishes", timeout)
	}
	return "passed", detail
}

// checkDeploymentStrategy compares the strategy the group's ecs-deploy steps
// ask for with the service's configuration, and pins the strategy in the manifest.
func (s *serviceRun) checkDeploymentStrategy() {
	if !s.t.deploys || !s.serviceOK || s.ecsService == nil {
		return
	}
	if s.t.deployConflict != "" {
		s.add(&s.core, checkDeploymentStrategy, "failed", s.t.deployConflict)
		return
	}
	if status, detail := DeploymentStrategyCheck(*s.ecsService, s.t.deployStrategy, s.t.deployTimeout); status != "" {
		s.add(&s.core, checkDeploymentStrategy, status, detail)
	}
	s.svc.DeployStrategy = s.t.deployStrategy
}

// deployStrategyOf reads the ecs-deploy steps of the group that run for the
// service: whether there are any, the strategy they ask for (the first non-empty
// one), a conflict when a later one asks for a different strategy, and the
// largest timeout among them.
func deployStrategyOf(job spec.Job, group string, runs func(spec.Step) bool) (deploys bool, strategy, conflict string, timeout time.Duration) {
	var first spec.Step
	for _, step := range job.AllSteps() {
		if step.Group != group || step.Use != "ecs-deploy" || !runs(step) {
			continue
		}
		deploys = true
		timeout = max(timeout, step.Timeout)
		if step.Strategy == "" {
			continue
		}
		if strategy == "" {
			strategy, first = step.Strategy, step
			continue
		}
		if step.Strategy != strategy && conflict == "" {
			conflict = fmt.Sprintf("steps %q and %q of group %q ask for different strategies (%s, %s)", first.Name, step.Name, group, strategy, step.Strategy)
		}
	}
	return deploys, strategy, conflict, timeout
}
