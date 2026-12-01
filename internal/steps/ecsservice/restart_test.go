package ecsservice

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
)

func TestRestartForcesANewDeploymentAndSucceedsWhenItIsStable(t *testing.T) {
	f := newFixture(t)
	out := f.run("ecs-restart")
	f.want(out, "succeeded")
	if got := f.aws.order("ecs:UpdateService"); len(got) != 1 || got[0] != "ecs:UpdateService force" {
		t.Errorf("UpdateService calls = %v, want one forced deployment", got)
	}
	if keys := f.env.DoKeys(); len(keys) != 1 || keys[0] != "force-new-deployment:5001" {
		t.Errorf("Do keys = %v", keys)
	}
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil || res.DeploymentID != "ecs-svc/new1" {
		t.Errorf("result = %s (%v), want the new deployment's id", out.Result, err)
	}
	if ops := f.env.OpsSnapshot(); len(ops) != 1 || ops[0].Name != "force-new-deployment" || ops[0].State != "done" {
		t.Errorf("ops = %+v", ops)
	}
}

func TestRestartDoesNotSucceedOnTheOldDeploymentThatStillLooksComplete(t *testing.T) {
	f := newFixture(t)
	f.aws.onCall = nil
	// For the first polls ECS still shows the old COMPLETED PRIMARY deployment of the same task definition.
	polls := 0
	f.aws.onCall = func(api string) {
		if api == "ecs:DescribeServices" {
			polls++
		}
	}
	out := f.run("ecs-restart")
	f.want(out, "succeeded")
	if polls < 4 {
		t.Fatalf("succeeded after %d polls: the wait must see the new deployment complete and then hold for the stable window", polls)
	}
	if f.clock.Now().Sub(t0) < 15*time.Second {
		t.Errorf("finished after %v, before the stable window", f.clock.Now().Sub(t0))
	}
}

func TestRestartOfAServiceAtZeroChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 0, 0
	out := f.run("ecs-restart")
	f.want(out, "succeeded")
	if f.aws.called("ecs:UpdateService") != 0 || len(f.env.DoKeys()) != 0 {
		t.Errorf("a service at 0 must not be updated: %v", f.aws.calls)
	}
	if !strings.Contains(f.log(), "desired count is 0, nothing to restart") {
		t.Errorf("log: %s", f.log())
	}
}

func TestRestartFailsWhenTheRolloutFails(t *testing.T) {
	f := newFixture(t)
	f.aws.onCall = func(api string) {
		if api == "ecs:DescribeServices" && f.aws.called("ecs:UpdateService") > 0 {
			for i := range f.aws.svc.Deployments {
				if aws.ToString(f.aws.svc.Deployments[i].Id) == "ecs-svc/new1" {
					f.aws.svc.Deployments[i].RolloutState = ecstypes.DeploymentRolloutStateFailed
					f.aws.svc.Deployments[i].RolloutStateReason = aws.String("tasks failed to start")
				}
			}
		}
	}
	out := f.run("ecs-restart")
	f.want(out, "failed")
	if out.FailureShort != "the rollout failed" {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestRestartFailsWhenAnotherDeploymentTakesOver(t *testing.T) {
	f := newFixture(t)
	f.aws.settle = nil
	f.aws.onCall = func(api string) {
		if api == "ecs:UpdateService" {
			return
		}
		if api == "ecs:DescribeServices" && f.aws.called("ecs:UpdateService") > 0 && f.clock.Now().Sub(t0) > 4*time.Second {
			f.aws.settle = nil
			created := f.clock.Now().Add(time.Second)
			f.aws.svc.Deployments = []ecstypes.Deployment{{Id: aws.String("ecs-svc/other"), Status: aws.String("PRIMARY"), RolloutState: ecstypes.DeploymentRolloutStateInProgress, CreatedAt: &created}}
			f.aws.hidden = nil
		}
	}
	out := f.run("ecs-restart")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "another deployment replaced this one") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestRestartRefusalIsFailedAndSaysNothingOfTheAWSMessage(t *testing.T) {
	f := newFixture(t)
	f.aws.failNext["ecs:UpdateService"] = []error{refusal(400, "InvalidParameterException")}
	out := f.run("ecs-restart")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "InvalidParameterException on ecs:UpdateService") {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noRawAWSText(out)
}

func TestRestartDroppedReplyIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.aws.applyThenErr["ecs:UpdateService"] = errDropped
	out := f.run("ecs-restart")
	f.want(out, "unknown")
	if ops := f.env.OpsSnapshot(); len(ops) != 1 || ops[0].State != "intended" {
		t.Errorf("the operation must stay intended for the next attempt: %+v", ops)
	}
}

func TestRestartTakeoverAdoptsTheDeploymentCreatedAfterTheIntendedTime(t *testing.T) {
	f := newFixture(t)
	// An earlier attempt forced a deployment and lost the answer: the deployment exists.
	intended := t0.Add(-30 * time.Second)
	f.presetOp("force-new-deployment", "force-new-deployment:5001", "intended", intended)
	f.env.Attempt = 2
	created := intended.Add(2 * time.Second)
	f.aws.svc.Deployments = []ecstypes.Deployment{
		{Id: aws.String("ecs-svc/adopt"), Status: aws.String("PRIMARY"), TaskDefinition: aws.String(taskDef), RolloutState: ecstypes.DeploymentRolloutStateInProgress, CreatedAt: &created},
		f.aws.svc.Deployments[0],
	}
	f.aws.svc.Deployments[1].Status = aws.String("ACTIVE")
	f.aws.settleIn = 1
	f.aws.settle = func(f *fakeAWS) {
		d := f.svc.Deployments[0]
		d.RolloutState = ecstypes.DeploymentRolloutStateCompleted
		f.svc.Deployments = []ecstypes.Deployment{d}
	}
	out := f.run("ecs-restart")
	f.want(out, "succeeded")
	if f.aws.called("ecs:UpdateService") != 0 {
		t.Errorf("the adopted deployment must not be forced a second time: %v", f.aws.calls)
	}
	var res Result
	_ = json.Unmarshal(out.Result, &res)
	if res.DeploymentID != "ecs-svc/adopt" || !res.Adopted {
		t.Errorf("result = %s", out.Result)
	}
}

func TestRestartTakeoverForcesAgainWhenNoDeploymentFollowedTheIntent(t *testing.T) {
	f := newFixture(t)
	f.presetOp("force-new-deployment", "force-new-deployment:5001", "intended", t0.Add(-30*time.Second))
	f.env.Attempt = 2
	out := f.run("ecs-restart")
	f.want(out, "succeeded")
	if keys := f.env.DoKeys(); len(keys) != 2 || keys[1] != "force-new-deployment:5001:retry-2" {
		t.Errorf("Do keys = %v, want a second try under a retry key", keys)
	}
}

func TestRestartTakeoverDoesNotAdoptTheDeploymentThatExistedBeforeTheIntent(t *testing.T) {
	f := newFixture(t)
	intended := t0.Add(-30 * time.Second)
	f.presetOp("force-new-deployment", "force-new-deployment:5001", "intended", intended)
	f.env.PresetOps[0].Intent = []byte(`{"cluster":"prod","service":"web","previous_deployment":"ecs-svc/old"}`)
	f.env.Attempt = 2
	// The earlier attempt crashed before UpdateService applied; the only deployment
	// is the one that finished 30s before the intent, inside the clock-skew margin.
	before := intended.Add(-30 * time.Second)
	f.aws.svc.Deployments[0].CreatedAt = &before
	out := f.run("ecs-restart")
	f.want(out, "succeeded")
	if f.aws.called("ecs:UpdateService") != 1 {
		t.Errorf("the pre-existing deployment must not be adopted; calls = %v", f.aws.calls)
	}
	var res Result
	_ = json.Unmarshal(out.Result, &res)
	if res.Adopted || res.DeploymentID != "ecs-svc/new1" {
		t.Errorf("result = %s, want the newly forced deployment", out.Result)
	}
}

func TestRestartFailsAtTheTimeout(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	f.aws.onCall = func(api string) {
		if api == "ecs:DescribeServices" {
			f.aws.settle = nil // never completes
		}
	}
	out := f.run("ecs-restart")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "timed out after 1m0s") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestRestartCancelledBeforeTheFirstChangeChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.env.SetCancel(true)
	out := f.run("ecs-restart")
	f.want(out, "cancelled")
	if f.aws.called("ecs:UpdateService") != 0 {
		t.Errorf("calls = %v", f.aws.calls)
	}
}

func TestRestartKeepsWaitingAfterACancelOnceItChangedTheService(t *testing.T) {
	f := newFixture(t)
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	out := f.run("ecs-restart")
	f.want(out, "succeeded")
	if !strings.Contains(f.log(), "a cancel was requested") {
		t.Errorf("log: %s", f.log())
	}
}

func TestRestartReadErrorsForTwoMinutesAreUnknown(t *testing.T) {
	f := newFixture(t)
	f.aws.onCall = func(api string) {
		if api == "ecs:DescribeServices" && f.aws.called("ecs:UpdateService") > 0 {
			f.aws.failAlways["ecs:DescribeServices"] = errors.New("503")
		}
	}
	// The first describe (before the update) works; afterwards every read fails.
	out := f.run("ecs-restart")
	f.want(out, "unknown")
}
