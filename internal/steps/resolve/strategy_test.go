package resolve

import (
	"strings"
	"testing"
	"time"

	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func int32Ptr(v int32) *int32 { return &v }

func serviceWith(config *ecstypes.DeploymentConfiguration, controller ecstypes.DeploymentControllerType) ecstypes.Service {
	svc := ecstypes.Service{}
	if config != nil {
		svc.DeploymentConfiguration = config
	}
	if controller != "" {
		svc.DeploymentController = &ecstypes.DeploymentController{Type: controller}
	}
	return svc
}

func TestDeploymentStrategyCheck(t *testing.T) {
	pause := ecstypes.DeploymentLifecycleHookTargetTypePause
	lambda := ecstypes.DeploymentLifecycleHookTargetTypeAwsLambda
	blueGreenHooks := []ecstypes.DeploymentLifecycleHook{
		{LifecycleStages: []ecstypes.DeploymentLifecycleHookStage{ecstypes.DeploymentLifecycleHookStagePreScaleUp}, TargetType: lambda},
		{LifecycleStages: []ecstypes.DeploymentLifecycleHookStage{ecstypes.DeploymentLifecycleHookStagePostTestTrafficShift}, TargetType: pause},
		{LifecycleStages: []ecstypes.DeploymentLifecycleHookStage{ecstypes.DeploymentLifecycleHookStagePreScaleUp}, TargetType: lambda},
	}

	cases := []struct {
		name       string
		svc        ecstypes.Service
		asked      string
		timeout    time.Duration
		wantStatus string
		wantDetail string // exact when set
		wantHas    string // substring when wantDetail is empty
	}{
		{
			name: "nil configuration is rolling without breaker", svc: serviceWith(nil, ""), wantStatus: "passed",
			wantDetail: "rolling, without the deployment circuit breaker: the leg judges the rollout itself (three stopped tasks of the new revision fail it)",
		},
		{
			name: "breaker with rollback", asked: "rolling", wantStatus: "passed",
			svc: serviceWith(&ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyRolling,
				DeploymentCircuitBreaker: &ecstypes.DeploymentCircuitBreaker{Enable: true, Rollback: true}}, ""),
			wantDetail: "rolling, with the deployment circuit breaker and rollback: the leg waits for ECS's verdict and fails when ECS rolls back",
		},
		{
			name: "breaker without rollback", wantStatus: "passed",
			svc: serviceWith(&ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyRolling,
				DeploymentCircuitBreaker: &ecstypes.DeploymentCircuitBreaker{Enable: true}}, ""),
			wantDetail: "rolling, with the deployment circuit breaker without rollback: the leg fails when ECS marks the rollout failed",
		},
		{
			name: "alarms with rollback", wantStatus: "passed",
			svc: serviceWith(&ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyRolling,
				Alarms: &ecstypes.DeploymentAlarms{Enable: true, Rollback: true, AlarmNames: []string{"api-5xx", "api-latency"}}}, ""),
			wantDetail: "rolling, without the deployment circuit breaker: the leg judges the rollout itself (three stopped tasks of the new revision fail it); CloudWatch alarms api-5xx, api-latency with rollback",
		},
		{
			name: "blue-green asked on a rolling service", asked: "blue-green", wantStatus: "failed",
			svc:     serviceWith(&ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyRolling}, ""),
			wantHas: "service deploys with ROLLING",
		},
		{
			name: "rolling asked on a blue-green service", asked: "rolling", wantStatus: "failed",
			svc:     serviceWith(&ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyBlueGreen}, ""),
			wantHas: "service deploys with BLUE_GREEN",
		},
		{
			name: "blue-green service follows its configuration", wantStatus: "passed", timeout: 0,
			svc: serviceWith(&ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyBlueGreen,
				BakeTimeInMinutes: int32Ptr(10), LifecycleHooks: blueGreenHooks}, ""),
			wantDetail: "blue/green, bake time 10 minutes, lifecycle hooks at PRE_SCALE_UP, POST_TEST_TRAFFIC_SHIFT (pause); the leg waits for ECS's service deployment to finish, bake time included. ecs-deploy follows the service's deployment configuration and does not change it",
		},
		{
			name: "one-minute bake time", wantStatus: "passed",
			svc: serviceWith(&ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyBlueGreen,
				BakeTimeInMinutes: int32Ptr(1)}, ""),
			wantHas: "blue/green, bake time 1 minute, no lifecycle hooks;",
		},
		{
			name: "bake time not set", wantStatus: "passed",
			svc:     serviceWith(&ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyBlueGreen}, ""),
			wantHas: "blue/green, bake time not set, no lifecycle hooks;",
		},
		{
			name: "linear is named linear", wantStatus: "passed",
			svc:     serviceWith(&ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyLinear}, ""),
			wantHas: "linear, bake time not set, no lifecycle hooks;",
		},
		{
			name: "timeout equal to the bake time warns", timeout: 10 * time.Minute, wantStatus: "warning",
			svc: serviceWith(&ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyBlueGreen,
				BakeTimeInMinutes: int32Ptr(10)}, ""),
			wantHas: "; the step's timeout 10m0s is not longer than the bake time, so the leg would end before ECS finishes",
		},
		{
			name: "timeout longer than the bake time passes", timeout: 11 * time.Minute, wantStatus: "passed",
			svc: serviceWith(&ecstypes.DeploymentConfiguration{Strategy: ecstypes.DeploymentStrategyBlueGreen,
				BakeTimeInMinutes: int32Ptr(10)}, ""),
			wantHas: "blue/green, bake time 10 minutes, no lifecycle hooks;",
		},
		{
			name: "code deploy is not checked when the step does not ask", asked: "", wantStatus: "",
			svc: serviceWith(nil, ecstypes.DeploymentControllerTypeCodeDeploy),
		},
		{
			name: "code deploy with blue-green asked fails", asked: "blue-green", wantStatus: "failed",
			svc:     serviceWith(nil, ecstypes.DeploymentControllerTypeCodeDeploy),
			wantHas: "the service's deployment controller is CODE_DEPLOY",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, detail := DeploymentStrategyCheck(tc.svc, tc.asked, tc.timeout)
			if status != tc.wantStatus {
				t.Fatalf("status = %q, want %q (detail %q)", status, tc.wantStatus, detail)
			}
			if tc.wantDetail != "" && detail != tc.wantDetail {
				t.Errorf("detail = %q\nwant      %q", detail, tc.wantDetail)
			}
			if tc.wantHas != "" && !strings.Contains(detail, tc.wantHas) {
				t.Errorf("detail = %q, want it to contain %q", detail, tc.wantHas)
			}
		})
	}
}

func TestDeployStrategyOf(t *testing.T) {
	deploy := func(name, group, strategy string, timeout time.Duration) spec.Step {
		return spec.Step{Name: name, Use: "ecs-deploy", Group: group, Strategy: strategy, Timeout: timeout}
	}
	always := func(spec.Step) bool { return true }

	t.Run("no ecs-deploy step", func(t *testing.T) {
		job := spec.Job{Steps: []spec.Step{{Name: "config", Use: "copy-config", Group: "all"}}}
		deploys, strategy, conflict, timeout := deployStrategyOf(job, "all", always)
		if deploys || strategy != "" || conflict != "" || timeout != 0 {
			t.Errorf("got %v %q %q %v, want nothing", deploys, strategy, conflict, timeout)
		}
	})
	t.Run("blue-green with a timeout", func(t *testing.T) {
		job := spec.Job{Steps: []spec.Step{deploy("shift", "all", "blue-green", 15*time.Minute)}}
		deploys, strategy, conflict, timeout := deployStrategyOf(job, "all", always)
		if !deploys || strategy != "blue-green" || conflict != "" || timeout != 15*time.Minute {
			t.Errorf("got %v %q %q %v, want deploys with blue-green, 15m", deploys, strategy, conflict, timeout)
		}
	})
	t.Run("two different strategies conflict", func(t *testing.T) {
		job := spec.Job{Steps: []spec.Step{deploy("roll", "all", "rolling", 0), deploy("shift", "all", "blue-green", 0)}}
		_, strategy, conflict, _ := deployStrategyOf(job, "all", always)
		want := `steps "roll" and "shift" of group "all" ask for different strategies (rolling, blue-green)`
		if conflict != want {
			t.Errorf("conflict = %q, want %q", conflict, want)
		}
		if strategy != "rolling" {
			t.Errorf("strategy = %q, want the first one", strategy)
		}
	})
	t.Run("a step its when skips does not count", func(t *testing.T) {
		job := spec.Job{Steps: []spec.Step{deploy("roll", "all", "rolling", 0), deploy("shift", "all", "blue-green", 20*time.Minute)}}
		runs := func(step spec.Step) bool { return step.Name != "shift" }
		deploys, strategy, conflict, timeout := deployStrategyOf(job, "all", runs)
		if !deploys || strategy != "rolling" || conflict != "" || timeout != 0 {
			t.Errorf("got %v %q %q %v, want rolling only", deploys, strategy, conflict, timeout)
		}
	})
	t.Run("a step of another group does not count", func(t *testing.T) {
		job := spec.Job{Steps: []spec.Step{deploy("shift", "ops", "blue-green", 0)}}
		deploys, _, _, _ := deployStrategyOf(job, "all", always)
		if deploys {
			t.Errorf("deploys = true for a group without ecs-deploy")
		}
	})
}
