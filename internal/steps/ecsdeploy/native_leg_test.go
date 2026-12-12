package ecsdeploy_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/ecsdeploy"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// withStrategy sets the service's deployment configuration, which Terraform
// owns and the leg only reads.
func (f *fixture) withStrategy(strategy ecstypes.DeploymentStrategy, bakeMinutes int32, breaker bool) {
	cfg := &ecstypes.DeploymentConfiguration{Strategy: strategy}
	if bakeMinutes > 0 {
		cfg.BakeTimeInMinutes = aws.Int32(bakeMinutes)
	}
	if breaker {
		cfg.DeploymentCircuitBreaker = &ecstypes.DeploymentCircuitBreaker{Enable: true, Rollback: true}
	}
	f.ecs.svc.DeploymentConfiguration = cfg
}

// dep is a service deployment as DescribeServiceDeployments answers.
func dep(status ecstypes.ServiceDeploymentStatus, stage ecstypes.ServiceDeploymentLifecycleStage) *ecstypes.ServiceDeployment {
	return &ecstypes.ServiceDeployment{Status: status, LifecycleStage: stage}
}

// scriptDeploy scripts an update to revision 8: ECS lists an older deployment
// of the previous revision and ours, and answers states[n] for our n-th
// describe (the last one repeats).
func (f *fixture) scriptDeploy(states ...*ecstypes.ServiceDeployment) {
	f.ecs.sd = &fakeSD{
		briefs: []ecstypes.ServiceDeploymentBrief{
			{ServiceDeploymentArn: aws.String(sdARN), TargetServiceRevisionArn: aws.String(revNew), CreatedAt: aws.Time(t0.Add(2 * time.Second))},
			{ServiceDeploymentArn: aws.String(sdOld), TargetServiceRevisionArn: aws.String(revOld), CreatedAt: aws.Time(t0.Add(-30 * time.Second))},
		},
		revisions: map[string]string{revNew: tdARN(8), revOld: tdARN(7)},
		state: func(_ *fakeECS, arn string, n int) *ecstypes.ServiceDeployment {
			if arn != sdARN {
				return dep(ecstypes.ServiceDeploymentStatusSuccessful, "")
			}
			d := *states[min(n, len(states)-1)]
			return &d
		},
	}
}

func (f *fixture) rollout(out queue.Outcome) *ecsdeploy.Rollout {
	f.t.Helper()
	r := f.result(out).Rollout
	if r == nil {
		f.t.Fatalf("the result has no rollout block: %s", out.Result)
	}
	return r
}

func TestDeployBlueGreenSucceedsOnSuccessfulDeployment(t *testing.T) {
	f := newFixture(t)
	f.withStrategy(ecstypes.DeploymentStrategyBlueGreen, 5, false)
	f.scriptDeploy(
		dep(ecstypes.ServiceDeploymentStatusInProgress, ecstypes.ServiceDeploymentLifecycleStageScaleUp),
		dep(ecstypes.ServiceDeploymentStatusInProgress, ecstypes.ServiceDeploymentLifecycleStageBakeTime),
		dep(ecstypes.ServiceDeploymentStatusSuccessful, ecstypes.ServiceDeploymentLifecycleStageCleanUp),
	)
	out := f.run()
	f.want(out, "succeeded")

	if got := f.clock.Now().Sub(t0); got >= 15*time.Second {
		t.Errorf("the leg waited %s: no stable window follows a successful native deployment", got)
	}
	if f.countLogged("confirming it stays stable") != 0 {
		t.Errorf("log:\n%s", f.logText())
	}
	r := f.rollout(out)
	if r.Strategy != "BLUE_GREEN" || r.BakeTimeMinutes == nil || *r.BakeTimeMinutes != 5 || r.ServiceDeployment != sdARN ||
		r.Status != "SUCCESSFUL" || r.Stage != "CLEAN_UP" || r.Via != ecsdeploy.ViaUpdate {
		t.Errorf("rollout = %+v", r)
	}
	if len(f.ecs.sd.lists) == 0 {
		t.Fatal("ListServiceDeployments was never called")
	}
	first := f.ecs.sd.lists[0]
	if aws.ToString(first.Cluster) != "c" || aws.ToString(first.Service) != "web" || first.CreatedAt == nil ||
		first.CreatedAt.After == nil || !first.CreatedAt.After.Equal(t0.Add(-time.Minute)) {
		t.Errorf("list input = %+v", first)
	}
	if len(f.ecs.sd.lists) != 1 || len(f.ecs.sd.revisionCalls) != 1 {
		t.Errorf("once found, only DescribeServiceDeployments is called: %d lists, %d revision reads", len(f.ecs.sd.lists), len(f.ecs.sd.revisionCalls))
	}
	if f.ecs.sd.describes[sdARN] != 3 {
		t.Errorf("our deployment was described %d times, want 3", f.ecs.sd.describes[sdARN])
	}
}

func TestDeployBlueGreenRollbackFailsLegWithReason(t *testing.T) {
	f := newFixture(t)
	f.withStrategy(ecstypes.DeploymentStrategyBlueGreen, 5, false)
	rolledBack := dep(ecstypes.ServiceDeploymentStatusRollbackSuccessful, ecstypes.ServiceDeploymentLifecycleStageCleanUp)
	rolledBack.StatusReason = aws.String("Deployment failed: alarm web-5xx triggered")
	rolledBack.Alarms = &ecstypes.ServiceDeploymentAlarms{Status: ecstypes.ServiceDeploymentRollbackMonitorsStatusTriggered, TriggeredAlarmNames: []string{"web-5xx"}}
	f.scriptDeploy(
		dep(ecstypes.ServiceDeploymentStatusInProgress, ecstypes.ServiceDeploymentLifecycleStageTestTrafficShift),
		dep(ecstypes.ServiceDeploymentStatusRollbackInProgress, ecstypes.ServiceDeploymentLifecycleStageTestTrafficShift),
		rolledBack,
	)
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "ECS rolled back" || !strings.Contains(out.FailureDetail, "alarm web-5xx triggered") || !strings.Contains(out.FailureDetail, "alarms TRIGGERED: web-5xx") {
		t.Errorf("outcome = %q: %s", out.FailureShort, out.FailureDetail)
	}
	if f.ecs.sd.describes[sdARN] != 3 {
		t.Errorf("the leg ended after %d describes: it must wait while ECS rolls back", f.ecs.sd.describes[sdARN])
	}
	if r := f.rollout(out); r.Status != "ROLLBACK_SUCCESSFUL" || r.Alarms == nil || r.Alarms.Status != "TRIGGERED" {
		t.Errorf("rollout = %+v", r)
	}
}

func TestDeployRecordsRolloutBlockAndCheckpointsOnChange(t *testing.T) {
	f := newFixture(t)
	f.withStrategy(ecstypes.DeploymentStrategyRolling, 0, true)
	f.ecs.completeAfter = 5
	breaker := func(failed int32) *ecstypes.ServiceDeployment {
		d := dep(ecstypes.ServiceDeploymentStatusInProgress, ecstypes.ServiceDeploymentLifecycleStageScaleUp)
		d.DeploymentCircuitBreaker = &ecstypes.ServiceDeploymentCircuitBreaker{
			Status: ecstypes.ServiceDeploymentRollbackMonitorsStatusMonitoring, FailureCount: failed, Threshold: 3,
		}
		return d
	}
	gated := breaker(1)
	gated.LifecycleHookDetails = []ecstypes.DeploymentLifecycleHookDetail{{
		HookId: aws.String("gate"), TargetType: ecstypes.DeploymentLifecycleHookTargetTypePause, Status: ecstypes.DeploymentLifecycleHookStatusAwaitingAction,
	}}
	done := dep(ecstypes.ServiceDeploymentStatusSuccessful, ecstypes.ServiceDeploymentLifecycleStageCleanUp)
	done.DeploymentCircuitBreaker = &ecstypes.ServiceDeploymentCircuitBreaker{
		Status: ecstypes.ServiceDeploymentRollbackMonitorsStatusMonitoringComplete, FailureCount: 1, Threshold: 3,
	}
	done.LifecycleHookDetails = []ecstypes.DeploymentLifecycleHookDetail{{
		HookId: aws.String("gate"), TargetType: ecstypes.DeploymentLifecycleHookTargetTypePause, Status: ecstypes.DeploymentLifecycleHookStatusSucceeded,
	}}
	f.scriptDeploy(breaker(0), breaker(1), breaker(1), gated, done)
	out := f.run()
	f.want(out, "succeeded")

	// One checkpoint for the registered revision, then one per change of the
	// block: poll 1, poll 2 (breaker count), poll 4 (hook), poll 5 (done).
	if f.checkpoints != 5 {
		t.Errorf("checkpoints = %d, want 5", f.checkpoints)
	}
	for text, want := range map[string]int{
		"ECS deployment IN_PROGRESS, stage SCALE_UP":                                  1,
		"ECS deployment SUCCESSFUL, stage CLEAN_UP":                                   1,
		"circuit breaker MONITORING: 0 of 3 failed tasks":                             1,
		"circuit breaker MONITORING: 1 of 3 failed tasks":                             1,
		"circuit breaker MONITORING_COMPLETE: 1 of 3 failed tasks":                    1,
		"lifecycle hook gate is waiting: continue or roll back the deployment in ECS": 1,
	} {
		if got := f.countLogged(text); got != want {
			t.Errorf("%q logged %d times, want %d\n%s", text, got, want, f.logText())
		}
	}
	r := f.rollout(out)
	if r.Status != "SUCCESSFUL" || r.CircuitBreaker == nil || r.CircuitBreaker.Failures != 1 || len(r.Hooks) != 1 || r.Hooks[0].Status != "SUCCEEDED" {
		t.Errorf("rollout = %+v", r)
	}
	// The last checkpoint is what a takeover resumes from.
	var saved ecsdeploy.Result
	if err := json.Unmarshal(f.env.Resumed, &saved); err != nil || saved.Rollout == nil || saved.Rollout.Status != "SUCCESSFUL" {
		t.Errorf("last checkpoint = %s (%v)", f.env.Resumed, err)
	}
}

func TestDeployRollingBreakerSkipsStoppedTaskRule(t *testing.T) {
	f := newFixture(t)
	f.withStrategy(ecstypes.DeploymentStrategyRolling, 0, true)
	f.ecs.stall = true
	for _, id := range []string{"a", "b", "c"} {
		f.ecs.stopped = append(f.ecs.stopped, crashedTask(id, t0.Add(10*time.Second), 1))
	}
	f.scriptDeploy(dep(ecstypes.ServiceDeploymentStatusInProgress, ecstypes.ServiceDeploymentLifecycleStageScaleUp))
	f.timeout = time.Minute
	out := f.run()
	f.want(out, "failed")
	if !strings.HasPrefix(out.FailureShort, "timed out") {
		t.Errorf("with the breaker rolling back, three stopped tasks do not end the leg: %q", out.FailureShort)
	}
}

func TestDeployRollingWithoutDeploymentAPIUnchanged(t *testing.T) {
	f := newFixture(t) // the fake answers UnknownOperationException, as Floci's older builds do
	f.ecs.completeAfter = 4
	out := f.run()
	f.want(out, "succeeded")
	if f.countLogged("ECS service deployments could not be read (UnknownOperationException); judging the rollout from the service alone") != 1 {
		t.Errorf("log:\n%s", f.logText())
	}
	if f.ecs.sdCalls["list"] != 1 || f.ecs.sdCalls["describe"] != 0 || f.ecs.sdCalls["revisions"] != 0 {
		t.Errorf("calls = %v: after the refusal the leg stops asking", f.ecs.sdCalls)
	}
	r := f.rollout(out)
	if r.Strategy != "" || r.ServiceDeployment != "" || r.Status != "" || r.Via != ecsdeploy.ViaUpdate {
		t.Errorf("rollout = %+v", r)
	}
}

func TestDeployRollingAccessDeniedOnDeploymentReadsUnchanged(t *testing.T) {
	f := newFixture(t)
	f.scriptDeploy(dep(ecstypes.ServiceDeploymentStatusInProgress, ""))
	f.ecs.sd.err = func(op string) error { return refusal(403, "AccessDeniedException") }
	out := f.run()
	f.want(out, "succeeded")
	if f.countLogged("(AccessDeniedException); judging the rollout from the service alone") != 1 {
		t.Errorf("log:\n%s", f.logText())
	}
	if strings.Contains(f.logText(), "secret detail") {
		t.Errorf("an AWS message was logged:\n%s", f.logText())
	}
}

func TestDeployNativeWithoutDeploymentAPIUnknown(t *testing.T) {
	cases := map[string]struct {
		err  error
		code string
	}{
		"unknown operation": {refusal(400, "UnknownOperationException"), "UnknownOperationException"},
		"access denied":     {refusal(403, "AccessDeniedException"), "AccessDeniedException"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.withStrategy(ecstypes.DeploymentStrategyBlueGreen, 5, false)
			f.scriptDeploy(dep(ecstypes.ServiceDeploymentStatusInProgress, ""))
			f.ecs.sd.err = func(string) error { return tc.err }
			out := f.run()
			f.want(out, "unknown")
			if out.FailureShort != "could not read the ECS service deployment" {
				t.Errorf("short = %q", out.FailureShort)
			}
			for _, want := range []string{tc.code, "ecs:ListServiceDeployments", "ecs:DescribeServiceDeployments", "ecs:DescribeServiceRevisions"} {
				if !strings.Contains(out.FailureDetail, want) {
					t.Errorf("detail %q lacks %q", out.FailureDetail, want)
				}
			}
			if strings.Contains(out.FailureDetail, "secret detail") {
				t.Errorf("detail copies an AWS message: %q", out.FailureDetail)
			}
		})
	}
}

func TestDeploymentReadFailuresCountLikeServiceReadFailures(t *testing.T) {
	for name, err := range map[string]error{
		"connection reset": errors.New("connection reset"),
		"throttled":        refusal(400, "ThrottlingException"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.withStrategy(ecstypes.DeploymentStrategyBlueGreen, 5, false)
			f.scriptDeploy(dep(ecstypes.ServiceDeploymentStatusInProgress, ""))
			f.ecs.sd.err = func(string) error { return err }
			out := f.run()
			f.want(out, "unknown")
			if out.FailureShort != "could not read the service for 2 minutes" || !strings.Contains(out.FailureDetail, "ecs:ListServiceDeployments") {
				t.Errorf("outcome = %q: %s", out.FailureShort, out.FailureDetail)
			}
			if f.clock.Now().Sub(t0) < ecsdeploy.ReadFailureLimit {
				t.Errorf("gave up after %s", f.clock.Now().Sub(t0))
			}
		})
	}
}

func TestDeployNativeTimeoutAddsBakeTime(t *testing.T) {
	stalled := func(t *testing.T, stepTimeout time.Duration) (*fixture, string) {
		f := newFixture(t)
		f.withStrategy(ecstypes.DeploymentStrategyBlueGreen, 10, false)
		f.ecs.stall = true
		f.timeout = stepTimeout
		f.scriptDeploy(dep(ecstypes.ServiceDeploymentStatusInProgress, ecstypes.ServiceDeploymentLifecycleStageBakeTime))
		out := f.run()
		f.want(out, "failed")
		return f, out.FailureShort
	}
	if _, short := stalled(t, 0); short != "timed out after 25m0s" {
		t.Errorf("default timeout plus 10 minutes of bake time: %q", short)
	}
	if _, short := stalled(t, 20*time.Minute); short != "timed out after 20m0s" {
		t.Errorf("a timeout the step sets is used as it is: %q", short)
	}
}

func TestDeployStrategyMismatchFailsBeforeUpdate(t *testing.T) {
	cases := []struct {
		name     string
		service  ecstypes.DeploymentStrategy
		asks     string
		wantFail bool
		detail   string
	}{
		{"rolling asked, blue/green found", ecstypes.DeploymentStrategyBlueGreen, "rolling", true, "the service deploys with BLUE_GREEN; the step asks for rolling; ecs-deploy does not change the deployment configuration"},
		{"blue-green asked, rolling found", ecstypes.DeploymentStrategyRolling, "blue-green", true, "the service deploys with ROLLING; the step asks for blue-green; ecs-deploy does not change the deployment configuration"},
		{"blue-green asked, none reported", "", "blue-green", true, "the service deploys with ROLLING; the step asks for blue-green"},
		{"blue-green asked, linear found", ecstypes.DeploymentStrategyLinear, "blue-green", true, "the service deploys with LINEAR"},
		{"rolling asked, none reported", "", "rolling", false, ""},
		{"rolling asked, rolling found", ecstypes.DeploymentStrategyRolling, "rolling", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.svc.DeployStrategy = tc.asks
			if tc.service != "" {
				f.withStrategy(tc.service, 0, false)
			}
			f.scriptDeploy(dep(ecstypes.ServiceDeploymentStatusSuccessful, ""))
			out := f.run()
			if !tc.wantFail {
				f.want(out, "succeeded")
				return
			}
			f.want(out, "failed")
			if out.FailureShort != "the service's deployment strategy changed since the plan" || !strings.Contains(out.FailureDetail, tc.detail) {
				t.Errorf("outcome = %q: %s", out.FailureShort, out.FailureDetail)
			}
			if len(f.ecs.updates) != 0 {
				t.Errorf("the service was updated: %+v", f.ecs.updates)
			}
			if len(f.ecs.registers) != 1 {
				t.Errorf("registers = %d: the registered revision stays", len(f.ecs.registers))
			}
			for _, u := range f.ecs.updates {
				if u.DeploymentConfiguration != nil {
					t.Error("an update set deploymentConfiguration")
				}
			}
		})
	}
}

func TestDeployStrategyCheckReadFailureFailsBeforeUpdate(t *testing.T) {
	f := newFixture(t)
	f.svc.DeployStrategy = "rolling"
	f.ecs.onPoll = nil
	// DescribeServices fails before the update: the leg has changed nothing.
	f.ecs.describeErr = refusal(403, "AccessDeniedException")
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "AccessDeniedException on ecs:DescribeServices" || len(f.ecs.updates) != 0 {
		t.Errorf("outcome = %q, updates %d", out.FailureShort, len(f.ecs.updates))
	}
}

func TestDeployTakeoverReusesCheckpointedServiceDeployment(t *testing.T) {
	f := newFixture(t)
	f.withStrategy(ecstypes.DeploymentStrategyBlueGreen, 5, false)
	f.ecs.addTD(8, stamp(runID, legID))
	f.ecs.applyUpdate(tdARN(8))
	f.scriptDeploy(dep(ecstypes.ServiceDeploymentStatusSuccessful, ecstypes.ServiceDeploymentLifecycleStageCleanUp))
	f.env.PresetOps = []store.Op{
		{ID: 1, Seq: 1, Name: "register-task-definition", Key: "register-task-definition:77", State: "done"},
		{ID: 2, Seq: 2, Name: "update-service", Key: "update-service:" + tdARN(8), State: "done", At: t0},
	}
	saved, _ := json.Marshal(ecsdeploy.Result{TaskDefinition: tdARN(8), Rollout: &ecsdeploy.Rollout{ServiceDeployment: sdARN, Via: ecsdeploy.ViaUpdate}})
	f.env.Resumed = saved
	out := f.run()
	f.want(out, "succeeded")
	if len(f.ecs.sd.lists) != 0 || len(f.ecs.sd.revisionCalls) != 0 {
		t.Errorf("a takeover that knows the deployment must not look for it: %d lists", len(f.ecs.sd.lists))
	}
}

// --- restore through ECS's own rollback -------------------------------------------

// scriptRestore scripts a service on revision 7 with deployment d1 still in
// progress, coming from revision 6, which the restore asks for. After a
// accepted stop ECS rolls back: ROLLBACK_IN_PROGRESS, then ROLLBACK_SUCCESSFUL
// with the service on revision 6.
func (f *fixture) scriptRestore(sources ...string) {
	f.ecs.addTD(6, nil)
	f.svc.TargetTaskDefinition = tdARN(6)
	stopped, afterStop := false, 0
	var summaries []ecstypes.ServiceRevisionSummary
	for _, s := range sources {
		summaries = append(summaries, ecstypes.ServiceRevisionSummary{Arn: aws.String(s)})
	}
	f.ecs.sd = &fakeSD{
		briefs:    []ecstypes.ServiceDeploymentBrief{{ServiceDeploymentArn: aws.String(sdARN), TargetServiceRevisionArn: aws.String(revNew), CreatedAt: aws.Time(t0.Add(-time.Minute))}},
		revisions: map[string]string{revNew: tdARN(7), revOld: tdARN(6), "arn:rev/other": tdARN(5)},
		onStop:    func(*fakeECS) { stopped = true },
		state: func(e *fakeECS, _ string, _ int) *ecstypes.ServiceDeployment {
			d := dep(ecstypes.ServiceDeploymentStatusInProgress, ecstypes.ServiceDeploymentLifecycleStageScaleUp)
			d.SourceServiceRevisions = summaries
			if stopped {
				afterStop++
				if afterStop == 1 {
					d.Status = ecstypes.ServiceDeploymentStatusRollbackInProgress
				} else {
					d.Status = ecstypes.ServiceDeploymentStatusRollbackSuccessful
					e.svc.TaskDefinition = aws.String(tdARN(6))
				}
			}
			return d
		},
	}
	f.ecs.svc.TaskDefinition = aws.String(tdARN(7))
}

func TestRestoreUsesECSRollbackForInProgressDeployment(t *testing.T) {
	f := newFixture(t)
	f.scriptRestore(revOld)
	out := f.run()
	f.want(out, "succeeded")

	if len(f.ecs.updates) != 0 {
		t.Errorf("UpdateService was called: %+v", f.ecs.updates)
	}
	if len(f.ecs.sd.stops) != 1 || aws.ToString(f.ecs.sd.stops[0].ServiceDeploymentArn) != sdARN || f.ecs.sd.stops[0].StopType != ecstypes.StopServiceDeploymentStopTypeRollback {
		t.Fatalf("stops = %+v", f.ecs.sd.stops)
	}
	if st := f.ecs.sd.lists[0].Status; !slices.Equal(st, []ecstypes.ServiceDeploymentStatus{ecstypes.ServiceDeploymentStatusPending, ecstypes.ServiceDeploymentStatusInProgress}) {
		t.Errorf("list status = %v", st)
	}
	key := "rollback-service-deployment:" + sdARN
	if opState(f, key) != "done" || !slices.Contains(f.env.DoKeys(), key) {
		t.Errorf("ops = %+v", f.env.OpsSnapshot())
	}
	var intent map[string]string
	for _, op := range f.env.OpsSnapshot() {
		if op.Key == key {
			_ = json.Unmarshal(op.Intent, &intent)
		}
	}
	if intent["cluster"] != "c" || intent["service"] != "web" || intent["service_deployment"] != sdARN {
		t.Errorf("intent = %v", intent)
	}
	r := f.rollout(out)
	if r.Via != ecsdeploy.ViaECSRollback || r.ServiceDeployment != sdARN || r.Status != "ROLLBACK_SUCCESSFUL" {
		t.Errorf("rollout = %+v", r)
	}
	if f.countLogged("ECS is still deploying web; having ECS roll it back to "+tdARN(6)) != 1 {
		t.Errorf("log:\n%s", f.logText())
	}
	if res := f.result(out); res.TaskDefinition != tdARN(6) {
		t.Errorf("result = %+v", res)
	}
}

func TestRestoreRollbackFailedIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.scriptRestore(revOld)
	inner := f.ecs.sd.state
	f.ecs.sd.state = func(e *fakeECS, arn string, n int) *ecstypes.ServiceDeployment {
		d := inner(e, arn, n)
		if d.Status == ecstypes.ServiceDeploymentStatusRollbackSuccessful {
			d.Status = ecstypes.ServiceDeploymentStatusRollbackFailed
		}
		return d
	}
	out := f.run()
	f.want(out, "unknown")
	if out.FailureShort != "ECS could not roll back" {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestRestoreFallsBackToUpdateWhenNothingInProgress(t *testing.T) {
	cases := map[string]func(f *fixture){
		"no deployment in progress": func(f *fixture) {
			f.scriptRestore(revOld)
			f.ecs.sd.briefs = nil
		},
		"the deployment does not come from the target": func(f *fixture) { f.scriptRestore("arn:rev/other") },
		"the deployment already finished": func(f *fixture) {
			f.scriptRestore(revOld)
			f.ecs.sd.state = func(*fakeECS, string, int) *ecstypes.ServiceDeployment {
				return dep(ecstypes.ServiceDeploymentStatusSuccessful, "")
			}
		},
		"the lookup fails": func(f *fixture) {
			f.scriptRestore(revOld)
			failed := false // only the lookup before the update fails
			f.ecs.sd.err = func(op string) error {
				if op == "list" && !failed {
					failed = true
					return errors.New("connection reset")
				}
				return nil
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			setup(f)
			out := f.run()
			f.want(out, "succeeded")
			if len(f.ecs.sd.stops) != 0 || f.ecs.sdCalls["stop"] != 0 {
				t.Errorf("stops = %+v", f.ecs.sd.stops)
			}
			if len(f.ecs.updates) != 1 || aws.ToString(f.ecs.updates[0].TaskDefinition) != tdARN(6) {
				t.Errorf("updates = %+v", f.ecs.updates)
			}
			if r := f.rollout(out); r.Via != ecsdeploy.ViaUpdate {
				t.Errorf("via = %q", r.Via)
			}
		})
	}
}

func TestRestoreFallsBackWhenStopRefused(t *testing.T) {
	f := newFixture(t)
	f.scriptRestore(revOld)
	f.ecs.sd.err = func(op string) error {
		if op == "stop" {
			return refusal(400, "ClientException") // it finished meanwhile
		}
		return nil
	}
	out := f.run()
	f.want(out, "succeeded")
	if f.ecs.sdCalls["stop"] != 1 || len(f.ecs.updates) != 1 {
		t.Errorf("stop calls %d, updates %d", f.ecs.sdCalls["stop"], len(f.ecs.updates))
	}
	if f.countLogged("ClientException") == 0 || strings.Contains(f.logText(), "secret detail") {
		t.Errorf("log:\n%s", f.logText())
	}
	if r := f.rollout(out); r.Via != ecsdeploy.ViaUpdate {
		t.Errorf("via = %q", r.Via)
	}
}

func TestRestoreRollbackAmbiguousDoChecksDeployment(t *testing.T) {
	key := "rollback-service-deployment:" + sdARN
	intended := store.Op{
		ID: 1, Seq: 1, Name: "rollback-service-deployment", Key: key, State: "intended", At: t0,
		Intent: json.RawMessage(`{"cluster":"c","service":"web","service_deployment":"` + sdARN + `"}`),
	}
	t.Run("the rollback went through", func(t *testing.T) {
		f := newFixture(t)
		f.scriptRestore(revOld)
		f.ecs.sd.state = func(e *fakeECS, _ string, n int) *ecstypes.ServiceDeployment {
			if n == 0 {
				return dep(ecstypes.ServiceDeploymentStatusRollbackInProgress, "")
			}
			e.svc.TaskDefinition = aws.String(tdARN(6))
			return dep(ecstypes.ServiceDeploymentStatusRollbackSuccessful, "")
		}
		f.env.PresetOps = []store.Op{intended}
		out := f.run()
		f.want(out, "succeeded")
		if len(f.ecs.sd.stops) != 0 || len(f.ecs.updates) != 0 {
			t.Errorf("stops %d, updates %d: the rollback must not be repeated", len(f.ecs.sd.stops), len(f.ecs.updates))
		}
		if f.ecs.sdCalls["list"] != 0 {
			t.Errorf("a leg that knows its rollback must not look for a deployment")
		}
	})
	t.Run("the rollback did not happen", func(t *testing.T) {
		f := newFixture(t)
		f.scriptRestore(revOld)
		// still IN_PROGRESS before our retry; the base script moves on after the stop
		f.env.PresetOps = []store.Op{intended}
		out := f.run()
		f.want(out, "succeeded")
		if len(f.ecs.sd.stops) != 1 || !slices.Contains(f.env.DoKeys(), key+":retry-2") {
			t.Errorf("stops %d, keys %v", len(f.ecs.sd.stops), f.env.DoKeys())
		}
		if len(f.ecs.updates) != 0 {
			t.Errorf("updates = %+v", f.ecs.updates)
		}
	})
}

// --- the hard rule --------------------------------------------------------------

// TestUpdateServiceNeverSetsDeploymentConfiguration: Terraform owns the
// service's deployment configuration and the task definitions; every
// UpdateService the leg makes carries the cluster, the service and the task
// definition and nothing else.
func TestUpdateServiceNeverSetsDeploymentConfiguration(t *testing.T) {
	scenarios := map[string]func(f *fixture){
		"rolling deploy": func(f *fixture) { f.withStrategy(ecstypes.DeploymentStrategyRolling, 0, true) },
		"blue/green deploy": func(f *fixture) {
			f.withStrategy(ecstypes.DeploymentStrategyBlueGreen, 5, false)
			f.svc.DeployStrategy = "blue-green"
			f.scriptDeploy(dep(ecstypes.ServiceDeploymentStatusSuccessful, ""))
		},
		"restore by update": func(f *fixture) { f.ecs.addTD(6, nil); f.svc.TargetTaskDefinition = tdARN(6) },
		"restore that falls back from a refused rollback": func(f *fixture) {
			f.scriptRestore(revOld)
			f.ecs.sd.err = func(op string) error {
				if op == "stop" {
					return refusal(400, "ClientException")
				}
				return nil
			}
		},
	}
	for name, setup := range scenarios {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			setup(f)
			f.want(f.run(), "succeeded")
			if len(f.ecs.updates) != 1 {
				t.Fatalf("updates = %d", len(f.ecs.updates))
			}
			u := f.ecs.updates[0]
			v := reflect.ValueOf(*u)
			for i := 0; i < v.NumField(); i++ {
				field := v.Type().Field(i)
				if !field.IsExported() || slices.Contains([]string{"Cluster", "Service", "TaskDefinition"}, field.Name) {
					continue
				}
				if !v.Field(i).IsZero() {
					t.Errorf("UpdateService set %s = %v", field.Name, v.Field(i).Interface())
				}
			}
			if aws.ToString(u.Cluster) == "" || aws.ToString(u.Service) == "" || aws.ToString(u.TaskDefinition) == "" {
				t.Errorf("update = %+v", u)
			}
			for _, reg := range f.ecs.registers {
				if reg.Family == nil || aws.ToString(reg.Family) != "web" {
					t.Errorf("register = %+v", reg)
				}
			}
		})
	}
}

// --- review fixes ---------------------------------------------------------------------

func TestRollingDeployIgnoresDeploymentReadFailures(t *testing.T) {
	for name, err := range map[string]error{
		"server error":    refusal(503, "ServiceUnavailable"),
		"connection":      errors.New("connection reset"),
		"throttled":       refusal(400, "ThrottlingException"),
		"gateway timeout": refusal(504, "GatewayTimeout"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.withStrategy(ecstypes.DeploymentStrategyRolling, 0, true)
			f.ecs.completeAfter = 45 // more than three minutes of polls
			f.scriptDeploy(dep(ecstypes.ServiceDeploymentStatusInProgress, ""))
			f.ecs.sd.err = func(string) error { return err }
			out := f.run()
			f.want(out, "succeeded")
			if f.clock.Now().Sub(t0) < 3*time.Minute {
				t.Errorf("only %s passed", f.clock.Now().Sub(t0))
			}
			if got := f.countLogged("ecs:ListServiceDeployments"); got != 1 {
				t.Errorf("the failed read is logged once per streak, got %d:\n%s", got, f.logText())
			}
			if f.countLogged("The service could not be read") != 0 {
				t.Errorf("the service was readable:\n%s", f.logText())
			}
		})
	}
}

func TestRestoreRollbackNeedsEverySourceToBeTheTarget(t *testing.T) {
	f := newFixture(t)
	f.scriptRestore(revOld, "arn:rev/other")
	f.want(f.run(), "succeeded")
	if len(f.ecs.sd.stops) != 0 || len(f.ecs.updates) != 1 {
		t.Errorf("stops %d, updates %d: a deployment with another source is not rolled back to the target", len(f.ecs.sd.stops), len(f.ecs.updates))
	}
}

func TestRestoreRollbackNoAnswerIsUnknown(t *testing.T) {
	for name, err := range map[string]error{
		"connection reset": errors.New("connection reset"),
		"server error":     refusal(503, "ServiceUnavailable"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.scriptRestore(revOld)
			f.ecs.sd.err = func(op string) error {
				if op == "stop" {
					return err
				}
				return nil
			}
			out := f.run()
			f.want(out, "unknown")
			if len(f.ecs.updates) != 0 {
				t.Errorf("the service was updated after an unanswered rollback: %+v", f.ecs.updates)
			}
		})
	}
}

func TestRestoreAmbiguousRollbackWithUnreadableDeploymentIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.scriptRestore(revOld)
	f.ecs.sd.err = func(op string) error {
		if op == "describe" {
			return errors.New("connection reset")
		}
		return nil
	}
	f.env.PresetOps = []store.Op{{
		ID: 1, Seq: 1, Name: "rollback-service-deployment", Key: "rollback-service-deployment:" + sdARN, State: "intended", At: t0,
		Intent: json.RawMessage(`{"cluster":"c","service":"web","service_deployment":"` + sdARN + `"}`),
	}}
	out := f.run()
	f.want(out, "unknown")
	if out.FailureShort != "could not check an interrupted rollback" || len(f.ecs.updates) != 0 || len(f.ecs.sd.stops) != 0 {
		t.Errorf("outcome %q, updates %d, stops %d", out.FailureShort, len(f.ecs.updates), len(f.ecs.sd.stops))
	}
}

func TestRestoreByECSRollbackHasNoStableWindow(t *testing.T) {
	f := newFixture(t)
	f.scriptRestore(revOld)
	f.want(f.run(), "succeeded")
	if got := f.clock.Now().Sub(t0); got >= 15*time.Second {
		t.Errorf("waited %s: ECS already finished the rollback", got)
	}
	if f.countLogged("confirming it stays stable") != 0 {
		t.Errorf("log:\n%s", f.logText())
	}
}

func TestTakeoverWithCheckpointOfAnotherRevisionLooksTheDeploymentUpAgain(t *testing.T) {
	f := newFixture(t)
	f.withStrategy(ecstypes.DeploymentStrategyBlueGreen, 5, false)
	f.ecs.addTD(8, stamp(runID, legID))
	f.ecs.applyUpdate(tdARN(8))
	f.scriptDeploy(dep(ecstypes.ServiceDeploymentStatusSuccessful, ecstypes.ServiceDeploymentLifecycleStageCleanUp))
	f.env.PresetOps = []store.Op{
		{ID: 1, Seq: 1, Name: "register-task-definition", Key: "register-task-definition:77", State: "done"},
		{ID: 2, Seq: 2, Name: "update-service", Key: "update-service:" + tdARN(8), State: "done", At: t0},
	}
	saved, _ := json.Marshal(ecsdeploy.Result{TaskDefinition: tdARN(9), Rollout: &ecsdeploy.Rollout{ServiceDeployment: "arn:another-deployment", Via: ecsdeploy.ViaUpdate}})
	f.env.Resumed = saved
	f.want(f.run(), "succeeded")
	if len(f.ecs.sd.lists) == 0 || f.ecs.sd.describes["arn:another-deployment"] != 0 {
		t.Errorf("lists %d, describes of the stale ARN %d", len(f.ecs.sd.lists), f.ecs.sd.describes["arn:another-deployment"])
	}
}

func TestRestoreAfterAnUpdateWasRecordedDoesNotAskForARollback(t *testing.T) {
	f := newFixture(t)
	f.scriptRestore(revOld)
	f.ecs.applyUpdate(tdARN(6))
	f.env.PresetOps = []store.Op{{ID: 1, Seq: 1, Name: "update-service", Key: "update-service:" + tdARN(6), State: "done", At: t0}}
	f.want(f.run(), "succeeded")
	if len(f.ecs.sd.stops) != 0 || slices.Contains(f.env.DoKeys(), "rollback-service-deployment:"+sdARN) {
		t.Errorf("stops %d, keys %v", len(f.ecs.sd.stops), f.env.DoKeys())
	}
}

func TestRestoreRollsBackTheNewestInProgressDeployment(t *testing.T) {
	// d1 is the newest and d0 older; which of them comes from the target decides.
	for name, tc := range map[string]struct {
		newestFromTarget bool
		wantStops        int
	}{
		"newest comes from the target":    {true, 1},
		"only an older one comes from it": {false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.scriptRestore(revOld)
			inner := f.ecs.sd.state
			f.ecs.sd.briefs = []ecstypes.ServiceDeploymentBrief{ // oldest first on purpose
				{ServiceDeploymentArn: aws.String(sdOld), TargetServiceRevisionArn: aws.String(revNew), CreatedAt: aws.Time(t0.Add(-2 * time.Minute))},
				{ServiceDeploymentArn: aws.String(sdARN), TargetServiceRevisionArn: aws.String(revNew), CreatedAt: aws.Time(t0.Add(-time.Minute))},
			}
			f.ecs.sd.state = func(e *fakeECS, arn string, n int) *ecstypes.ServiceDeployment {
				d := inner(e, arn, n)
				fromTarget := (arn == sdARN) == tc.newestFromTarget
				if !fromTarget {
					d.SourceServiceRevisions = []ecstypes.ServiceRevisionSummary{{Arn: aws.String("arn:rev/other")}}
				}
				return d
			}
			f.want(f.run(), "succeeded")
			if len(f.ecs.sd.stops) != tc.wantStops {
				t.Fatalf("stops = %d, want %d", len(f.ecs.sd.stops), tc.wantStops)
			}
			if tc.wantStops == 1 && aws.ToString(f.ecs.sd.stops[0].ServiceDeploymentArn) != sdARN {
				t.Errorf("stopped %s", aws.ToString(f.ecs.sd.stops[0].ServiceDeploymentArn))
			}
		})
	}
}

func TestRefusedReadsNeverLogAnAWSMessage(t *testing.T) {
	t.Run("restore lookup refused", func(t *testing.T) {
		f := newFixture(t)
		f.scriptRestore(revOld)
		f.ecs.sd.err = func(op string) error {
			if op == "list" {
				return refusal(403, "AccessDeniedException")
			}
			return nil
		}
		f.want(f.run(), "succeeded")
		if strings.Contains(f.logText(), "secret detail") || f.countLogged("AccessDeniedException") == 0 {
			t.Errorf("log:\n%s", f.logText())
		}
	})
	t.Run("native without the API", func(t *testing.T) {
		f := newFixture(t)
		f.withStrategy(ecstypes.DeploymentStrategyBlueGreen, 5, false)
		f.scriptDeploy(dep(ecstypes.ServiceDeploymentStatusInProgress, ""))
		f.ecs.sd.err = func(string) error { return refusal(403, "AccessDeniedException") }
		f.want(f.run(), "unknown")
		if strings.Contains(f.logText(), "secret detail") || f.countLogged("AccessDeniedException") == 0 {
			t.Errorf("log:\n%s", f.logText())
		}
	})
}
