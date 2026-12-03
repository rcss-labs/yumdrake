package ecsservice

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"

	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
)

func TestVerifySucceedsAfterTheServiceStaysHealthyForTheWholeWindowAndNeverCallsDo(t *testing.T) {
	f := newFixture(t)
	f.step.StableFor = time.Minute
	out := f.run("verify")
	f.want(out, "succeeded")
	if keys := f.env.DoKeys(); len(keys) != 0 {
		t.Errorf("verify only reads, but called Do with %v", keys)
	}
	if elapsed := f.clock.Now().Sub(t0); elapsed < time.Minute {
		t.Errorf("succeeded after %v, before the 1m window", elapsed)
	}
	for _, c := range f.aws.calls {
		if strings.HasPrefix(c, "ecs:UpdateService") || strings.HasPrefix(c, "ecs:TagResource") || strings.HasPrefix(c, "aas:Register") {
			t.Errorf("verify changed something: %s", c)
		}
	}
}

func TestVerifyWindowDefaultsToThirtySeconds(t *testing.T) {
	f := newFixture(t)
	out := f.run("verify")
	f.want(out, "succeeded")
	if elapsed := f.clock.Now().Sub(t0); elapsed < 30*time.Second || elapsed >= 45*time.Second {
		t.Errorf("finished after %v, want about the default 30s window", elapsed)
	}
}

func TestVerifyABlipRestartsTheWindow(t *testing.T) {
	f := newFixture(t)
	f.step.StableFor = 30 * time.Second
	polls := 0
	f.aws.onCall = func(api string) {
		if api != "ecs:DescribeServices" {
			return
		}
		polls++
		f.aws.svc.RunningCount = 2
		if polls == 4 { // 15s into the window
			f.aws.svc.RunningCount = 1
		}
	}
	out := f.run("verify")
	f.want(out, "succeeded")
	// The blip is at the 4th poll (t=15s); the window starts again at the 5th (t=20s) and needs 30s.
	if elapsed := f.clock.Now().Sub(t0); elapsed < 50*time.Second {
		t.Errorf("finished after %v: the blip did not restart the 30s window", elapsed)
	}
	if !strings.Contains(f.log(), "1 of 2 tasks are running") {
		t.Errorf("the log does not say why health broke:\n%s", f.log())
	}
}

func TestARetriedVerifyChecksTheServiceAgainWithAFreshWindow(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 0, 0
	f.want(f.run("verify"), "failed")
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 1, 1
	f.env, f.try = &runnertest.Env{Attempt: 1}, 2
	begin := f.clock.Now()
	f.step.StableFor = time.Minute
	f.want(f.run("verify"), "succeeded")
	if f.clock.Now().Sub(begin) < time.Minute {
		t.Errorf("the second try was healthy for only %v, want the whole 1m window", f.clock.Now().Sub(begin))
	}
}

func TestVerifyAServiceAtZeroFailsAtOnce(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 0, 0
	out := f.run("verify")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "the service is shut down (desired count 0)") {
		t.Errorf("short = %q", out.FailureShort)
	}
	if f.clock.Now() != t0 {
		t.Errorf("it waited %v", f.clock.Now().Sub(t0))
	}
}

func TestVerifyAnUnhealthyLoadBalancerTargetFailsAtTheTimeout(t *testing.T) {
	for _, bad := range []elbtypes.TargetHealthStateEnum{elbtypes.TargetHealthStateEnumUnhealthy, elbtypes.TargetHealthStateEnumInitial} {
		t.Run(string(bad), func(t *testing.T) {
			f := newFixture(t)
			f.timeout = 2 * time.Minute
			f.aws.svc.LoadBalancers = []ecstypes.LoadBalancer{{TargetGroupArn: aws.String("tg-1")}}
			f.aws.groups["tg-1"] = []elbtypes.TargetHealthStateEnum{elbtypes.TargetHealthStateEnumHealthy, bad}
			out := f.run("verify")
			f.want(out, "failed")
			if !strings.Contains(out.FailureShort, "2m0s") || !strings.Contains(out.FailureDetail, "target") {
				t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
			}
		})
	}
}

func TestVerifyIsHealthyBehindALoadBalancerWhenEnoughTargetsAreHealthy(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.LoadBalancers = []ecstypes.LoadBalancer{{TargetGroupArn: aws.String("tg-1")}}
	f.aws.groups["tg-1"] = []elbtypes.TargetHealthStateEnum{elbtypes.TargetHealthStateEnumHealthy, elbtypes.TargetHealthStateEnumHealthy, elbtypes.TargetHealthStateEnumDraining}
	f.want(f.run("verify"), "succeeded")
	if f.aws.called("elb:DescribeTargetHealth") == 0 {
		t.Error("the target group was never asked")
	}
}

func TestVerifyWithoutALoadBalancerNeverCallsELB(t *testing.T) {
	f := newFixture(t)
	f.want(f.run("verify"), "succeeded")
	if n := f.aws.called("elb:"); n != 0 {
		t.Errorf("%d ELB calls for a service without a load balancer", n)
	}
}

func TestVerifyPersistentReadErrorsFailAndAreNeverUnknown(t *testing.T) {
	f := newFixture(t)
	f.timeout = 3 * time.Minute
	f.aws.failAlways["ecs:DescribeServices"] = errDropped
	out := f.run("verify")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "could not read the service's health") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestVerifyARefusedReadFailsWithoutWaitingForTheTimeout(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.LoadBalancers = []ecstypes.LoadBalancer{{TargetGroupArn: aws.String("tg-1")}}
	f.aws.failAlways["elb:DescribeTargetHealth"] = refusal(403, "AccessDenied")
	out := f.run("verify")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "AccessDenied") {
		t.Errorf("short = %q", out.FailureShort)
	}
	if f.clock.Now().Sub(t0) > 10*time.Second {
		t.Errorf("waited %v for a permission error", f.clock.Now().Sub(t0))
	}
	f.noRawAWSText(out)
}

func TestVerifyAReadErrorBetweenGoodReadsBreaksTheWindowButIsRetried(t *testing.T) {
	f := newFixture(t)
	f.aws.failNext["ecs:DescribeServices"] = []error{nil, errDropped}
	out := f.run("verify")
	f.want(out, "succeeded")
	if elapsed := f.clock.Now().Sub(t0); elapsed < 40*time.Second {
		t.Errorf("finished after %v: the failed read must restart the window", elapsed)
	}
}

func TestVerifyANewlyStoppedTaskBreaksTheWindow(t *testing.T) {
	f := newFixture(t)
	f.step.StableFor = 20 * time.Second
	// A task that stopped before the step began is not a break.
	f.aws.stopped = []ecstypes.Task{{TaskArn: aws.String("t-old"), StartedBy: aws.String("ecs-svc/old"), StoppedReason: aws.String("Essential container exited")}}
	polls := 0
	f.aws.onCall = func(api string) {
		if api != "ecs:DescribeServices" {
			return
		}
		polls++
		if polls == 3 {
			f.aws.stopped = append(f.aws.stopped, ecstypes.Task{TaskArn: aws.String("t-new"), StartedBy: aws.String("ecs-svc/old"), StoppedReason: aws.String("Essential container exited")})
		}
	}
	out := f.run("verify")
	f.want(out, "succeeded")
	if elapsed := f.clock.Now().Sub(t0); elapsed < 30*time.Second {
		t.Errorf("finished after %v: the stopped task did not restart the 20s window", elapsed)
	}
}

func TestVerifyDoesNotNeedTheOperationsAndNeverEndsUnknownBecauseOfThem(t *testing.T) {
	f := newFixture(t)
	f.env.OpsErr = errors.New("database unavailable")
	out := f.run("verify")
	if out.State == "unknown" {
		t.Fatalf("verify changes nothing and must never be unknown; outcome = %q %q", out.State, out.FailureShort)
	}
	f.want(out, "succeeded")
}

func TestVerifyThrottledReadsAreRetriedLikeServerErrors(t *testing.T) {
	for _, code := range []string{"ThrottlingException", "Throttling", "RequestLimitExceeded", "TooManyRequestsException", "ThrottledException"} {
		t.Run(code, func(t *testing.T) {
			f := newFixture(t)
			f.aws.failNext["ecs:DescribeServices"] = []error{refusal(400, code), refusal(400, code)}
			f.aws.failNext["ecs:ListTasks"] = []error{refusal(400, code)}
			f.want(f.run("verify"), "succeeded")
		})
	}
}

func TestVerifyARefusedTasksReadFailsAtOnceWithTheRealCode(t *testing.T) {
	f := newFixture(t)
	f.aws.failAlways["ecs:ListTasks"] = refusal(403, "AccessDenied")
	out := f.run("verify")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "AccessDenied") {
		t.Errorf("short = %q", out.FailureShort)
	}
	if f.clock.Now().Sub(t0) > 10*time.Second {
		t.Errorf("waited %v for a permission error", f.clock.Now().Sub(t0))
	}
	f.noRawAWSText(out)
}

func TestVerifyCancelledBeforeAnyChangeEndsCancelled(t *testing.T) {
	f := newFixture(t)
	f.env.SetCancel(true)
	f.want(f.run("verify"), "cancelled")
}
