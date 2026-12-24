package ecsservice

import (
	"errors"
	"fmt"
	"slices"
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

func TestVerifyAReadErrorBetweenGoodReadsBreaksTheWindowButIsRetried(t *testing.T) {
	f := newFixture(t)
	f.aws.failNext["ecs:DescribeServices"] = []error{nil, errDropped}
	out := f.run("verify")
	f.want(out, "succeeded")
	if elapsed := f.clock.Now().Sub(t0); elapsed < 40*time.Second {
		t.Errorf("finished after %v: the failed read must restart the window", elapsed)
	}
}

// stopTaskAt makes a task of the service stop at each of the given looks of
// verify, and a replacement run again from the look after it.
func stopTaskAt(f *fixture, task ecstypes.Task, at ...int) {
	looks := 0
	f.aws.onCall = func(api string) {
		if api != "ecs:DescribeServices" {
			return
		}
		looks++
		f.aws.svc.RunningCount = f.aws.svc.DesiredCount
		if slices.Contains(at, looks) {
			f.aws.svc.RunningCount--
			f.aws.stopped = append(f.aws.stopped, named(task, looks))
		}
	}
}

// named gives a stopped task its own ARN.
func named(task ecstypes.Task, n int) ecstypes.Task {
	task.TaskArn = aws.String(fmt.Sprintf("t-%d", n))
	return task
}

func stoppedTask(startedBy string, code ecstypes.TaskStopCode, reason string) ecstypes.Task {
	return ecstypes.Task{StartedBy: aws.String(startedBy), StopCode: code, StoppedReason: aws.String(reason)}
}

var exited = stoppedTask("ecs-svc/old", ecstypes.TaskStopCodeEssentialContainerExited, "Essential container in task exited")

func TestVerifyFailsWhenANewCrashIsTheThirdOfTheDeployment(t *testing.T) {
	killed := exited
	killed.Containers = []ecstypes.Container{{Name: aws.String("app"), ExitCode: aws.Int32(137), Reason: aws.String("OutOfMemoryError: Container killed due to memory usage")}}
	cases := []struct {
		name   string
		task   ecstypes.Task
		before int   // crashes of the deployment before verify began
		at     []int // the looks that see a new crash
		want   string
	}{
		{"all while verify looks", killed, 0, []int{3, 6, 9}, "container app exited with 137 (OutOfMemoryError: Container killed due to memory usage)"},
		{"two during the rollout", killed, 2, []int{9}, "exited with 137"},
		{"could not start", stoppedTask("ecs-svc/old", ecstypes.TaskStopCodeTaskFailedToStart, "ResourceInitializationError"), 2, []int{9}, "ResourceInitializationError"},
		{"failed health checks", stoppedTask("ecs-svc/old", ecstypes.TaskStopCodeServiceSchedulerInitiated, "Task failed ELB health checks in (target-group tg-1)"), 2, []int{9}, "failed ELB health checks"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.step.StableFor = time.Minute
			for i := range tc.before {
				f.aws.stopped = append(f.aws.stopped, named(tc.task, -i-1))
			}
			stopTaskAt(f, tc.task, tc.at...)
			out := f.run("verify")
			f.want(out, "failed")
			if out.FailureShort != "tasks keep stopping (3 crashed)" || !strings.Contains(out.FailureDetail, tc.want) {
				t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
			}
			if elapsed := f.clock.Now().Sub(t0); elapsed != 40*time.Second {
				t.Errorf("failed after %v, want at the look that saw the third crash (40s)", elapsed)
			}
		})
	}
}

func TestVerifyDoesNotLoseACrashWhenTheLoadBalancerReadFails(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.LoadBalancers = []ecstypes.LoadBalancer{{TargetGroupArn: aws.String("tg-1")}}
	f.aws.groups["tg-1"] = []elbtypes.TargetHealthStateEnum{elbtypes.TargetHealthStateEnumHealthy, elbtypes.TargetHealthStateEnumHealthy}
	f.aws.failNext["elb:DescribeTargetHealth"] = []error{nil, errDropped}
	f.aws.stopped = []ecstypes.Task{named(exited, -1), named(exited, -2)}
	stopTaskAt(f, exited, 2)
	f.want(f.run("verify"), "failed")
}

func TestVerifyCountsACrashWhoseReasonECSGivesLater(t *testing.T) {
	f := newFixture(t)
	f.aws.stopped = []ecstypes.Task{named(exited, -1), named(exited, -2)}
	stopTaskAt(f, stoppedTask("ecs-svc/old", "", ""), 2)
	inner := f.aws.onCall
	looks := 0
	f.aws.onCall = func(api string) {
		inner(api)
		if api != "ecs:DescribeServices" {
			return
		}
		if looks++; looks == 3 {
			f.aws.stopped[2] = named(exited, 2)
		}
	}
	f.want(f.run("verify"), "failed")
}

func TestVerifyCountsAHealthCheckCrashWhateverTheTargetGroupIsCalled(t *testing.T) {
	f := newFixture(t)
	f.aws.stopped = []ecstypes.Task{named(exited, -1), named(exited, -2)}
	stopTaskAt(f, stoppedTask("ecs-svc/old", ecstypes.TaskStopCodeServiceSchedulerInitiated, "Task failed ELB health checks in (target-group api-deployment)"), 2)
	f.want(f.run("verify"), "failed")
}

func TestVerifyCountsOnlyTheCrashesOfTheCurrentDeployment(t *testing.T) {
	f := newFixture(t)
	f.aws.stopped = []ecstypes.Task{named(exited, -1), named(exited, -2)}
	ofNew := exited
	ofNew.StartedBy = aws.String("ecs-svc/new")
	stopTaskAt(f, ofNew, 4)
	inner, looks := f.aws.onCall, 0
	f.aws.onCall = func(api string) {
		inner(api)
		if api != "ecs:DescribeServices" {
			return
		}
		if looks++; looks == 3 {
			f.aws.svc.Deployments[0].Id = aws.String("ecs-svc/new")
		}
	}
	f.want(f.run("verify"), "succeeded")
}

func TestVerifySeesACrashAfterAFirstLookWhoseLoadBalancerReadFailed(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.LoadBalancers = []ecstypes.LoadBalancer{{TargetGroupArn: aws.String("tg-1")}}
	f.aws.groups["tg-1"] = []elbtypes.TargetHealthStateEnum{elbtypes.TargetHealthStateEnumHealthy, elbtypes.TargetHealthStateEnumHealthy}
	f.aws.failNext["elb:DescribeTargetHealth"] = []error{errDropped}
	f.aws.stopped = []ecstypes.Task{named(exited, -1), named(exited, -2)}
	stopTaskAt(f, exited, 2)
	f.want(f.run("verify"), "failed")
}

func TestVerifyAnOldCrashWhoseReasonComesLateIsNotNew(t *testing.T) {
	f := newFixture(t)
	f.aws.stopped = []ecstypes.Task{named(exited, -1), named(exited, -2), named(stoppedTask("ecs-svc/old", "", ""), -3)}
	looks := 0
	f.aws.onCall = func(api string) {
		if api != "ecs:DescribeServices" {
			return
		}
		if looks++; looks == 2 {
			f.aws.stopped[2] = named(exited, -3)
		}
	}
	f.want(f.run("verify"), "succeeded")
}

func TestVerifyNamesTheLastOfSeveralNewCrashes(t *testing.T) {
	f := newFixture(t)
	f.aws.stopped = []ecstypes.Task{named(exited, -1)}
	crash := func(n int, at time.Duration, reason string) ecstypes.Task {
		task := named(stoppedTask("ecs-svc/old", ecstypes.TaskStopCodeEssentialContainerExited, reason), n)
		task.StoppedAt = aws.Time(t0.Add(at))
		return task
	}
	looks := 0
	f.aws.onCall = func(api string) {
		if api != "ecs:DescribeServices" {
			return
		}
		if looks++; looks == 2 {
			f.aws.stopped = append(f.aws.stopped, crash(1, 1*time.Second, "earlier"), crash(2, 3*time.Second, "later"))
		}
	}
	out := f.run("verify")
	f.want(out, "failed")
	if out.FailureDetail != "later" {
		t.Errorf("detail = %q, want the last crash", out.FailureDetail)
	}
}

func TestVerifyAStopThatIsNotTheThirdCrashOnlyRestartsTheWindow(t *testing.T) {
	cases := []struct {
		name   string
		before int
		task   ecstypes.Task
	}{
		{"the first crash", 0, exited},
		{"the second crash", 1, exited},
		{"someone stopped it", 3, stoppedTask("ecs-svc/old", ecstypes.TaskStopCodeUserInitiated, "Task stopped by user")},
		{"spot interruption", 3, stoppedTask("ecs-svc/old", ecstypes.TaskStopCodeSpotInterruption, "Your Spot Task was interrupted.")},
		{"a task of a deployment that is gone", 3, stoppedTask("ecs-svc/older", ecstypes.TaskStopCodeEssentialContainerExited, "Essential container in task exited")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.step.StableFor = 20 * time.Second
			for i := range tc.before {
				f.aws.stopped = append(f.aws.stopped, named(exited, -i-1))
			}
			stopTaskAt(f, tc.task, 3)
			f.want(f.run("verify"), "succeeded")
			if elapsed := f.clock.Now().Sub(t0); elapsed != 35*time.Second {
				t.Errorf("finished after %v, want 35s: the stop at 10s restarts the 20s window at 15s", elapsed)
			}
		})
	}
}

func TestVerifyPassesAServiceWhoseCrashesAreAllInThePast(t *testing.T) {
	f := newFixture(t)
	f.aws.stopped = []ecstypes.Task{named(exited, -1), named(exited, -2), named(exited, -3)}
	f.want(f.run("verify"), "succeeded")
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

func TestVerifyARefusedReadFailsAtOnceWithTheRealCode(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture)
	}{
		{
			name: "the load balancer read is refused",
			setup: func(f *fixture) {
				f.aws.svc.LoadBalancers = []ecstypes.LoadBalancer{{TargetGroupArn: aws.String("tg-1")}}
				f.aws.failAlways["elb:DescribeTargetHealth"] = refusal(403, "AccessDenied")
			},
		},
		{
			name: "the task list read is refused",
			setup: func(f *fixture) {
				f.aws.failAlways["ecs:ListTasks"] = refusal(403, "AccessDenied")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			out := f.run("verify")
			f.want(out, "failed")
			if !strings.Contains(out.FailureShort, "AccessDenied") {
				t.Errorf("short = %q", out.FailureShort)
			}
			if f.clock.Now().Sub(t0) > 10*time.Second {
				t.Errorf("waited %v for a permission error", f.clock.Now().Sub(t0))
			}
			f.noRawAWSText(out)
		})
	}
}

func TestVerifyCancelledBeforeAnyChangeEndsCancelled(t *testing.T) {
	f := newFixture(t)
	f.env.SetCancel(true)
	f.want(f.run("verify"), "cancelled")
}
