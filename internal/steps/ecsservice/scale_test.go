package ecsservice

import (
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
)

func sizes(min, max, desired int32) *manifest.GroupSizes {
	s := &manifest.GroupSizes{}
	if min >= 0 {
		s.Min = &min
	}
	if max >= 0 {
		s.Max = &max
	}
	if desired >= 0 {
		s.Desired = &desired
	}
	return s
}

// writes lists the changing calls in order.
func (f *fakeAWS) writes() string {
	return strings.Join(f.order("ecs:UpdateService", "aas:RegisterScalableTarget"), "|")
}

func TestScaleRaisingWidensTheBoundsBeforeTheCountAndTightensThemAfterwards(t *testing.T) {
	f := newFixture(t) // desired 2
	f.aws.withScalableTarget(resumestate.Scaling{Min: 1, Max: 4})
	f.set = sizes(2, 10, 6)
	f.want(f.run("ecs-scale"), "succeeded")
	if got, want := f.aws.writes(), "aas:RegisterScalableTarget min=1 max=10|ecs:UpdateService desired=6|aas:RegisterScalableTarget min=2 max=10"; got != want {
		t.Errorf("calls = %s, want %s", got, want)
	}
	if s := f.aws.scaling(); s == nil || s.Min != 2 || s.Max != 10 {
		t.Errorf("scaling = %+v", s)
	}
	if f.aws.svc.RunningCount != 6 {
		t.Errorf("running = %d, the leg must wait for the service to be steady", f.aws.svc.RunningCount)
	}
}

func TestScaleLoweringWidensFirstThenSetsTheCountThenTightens(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 6, 6
	f.aws.svc.Deployments[0].DesiredCount, f.aws.svc.Deployments[0].RunningCount = 6, 6
	f.aws.withScalableTarget(resumestate.Scaling{Min: 2, Max: 10})
	f.set = sizes(1, 4, 3)
	f.want(f.run("ecs-scale"), "succeeded")
	if got, want := f.aws.writes(), "aas:RegisterScalableTarget min=1 max=10|ecs:UpdateService desired=3|aas:RegisterScalableTarget min=1 max=4"; got != want {
		t.Errorf("calls = %s, want %s", got, want)
	}
}

func TestScaleKeepsTheSuspendedStateOfTheScalableTarget(t *testing.T) {
	f := newFixture(t)
	f.aws.withScalableTarget(resumestate.Scaling{Min: 1, Max: 4, SuspendedScaleIn: true})
	f.set = sizes(-1, 8, -1)
	f.want(f.run("ecs-scale"), "succeeded")
	if s := f.aws.scaling(); s == nil || s.Max != 8 || s.Min != 1 || !s.SuspendedScaleIn {
		t.Errorf("scaling = %+v", s)
	}
	if f.aws.called("ecs:UpdateService") != 0 {
		t.Errorf("the count was not asked for: %v", f.aws.calls)
	}
}

func TestScaleOfOnlyTheCountOnAServiceWithoutAutoScalingJustSetsIt(t *testing.T) {
	f := newFixture(t)
	f.set = sizes(-1, -1, 5)
	f.want(f.run("ecs-scale"), "succeeded")
	if got, want := f.aws.writes(), "ecs:UpdateService desired=5"; got != want {
		t.Errorf("calls = %s, want %s", got, want)
	}
}

func TestScaleAlreadyAtTheWantedNumbersCallsNothing(t *testing.T) {
	f := newFixture(t) // desired 2
	f.aws.withScalableTarget(resumestate.Scaling{Min: 1, Max: 4})
	f.set = sizes(1, 4, 2)
	f.want(f.run("ecs-scale"), "succeeded")
	if f.aws.writes() != "" || len(f.env.DoKeys()) != 0 {
		t.Errorf("changes were made: %v", f.aws.calls)
	}
	if got := f.aws.called("ecs:DescribeServices"); got != 1 {
		t.Errorf("DescribeServices called %d times, want 1 (no rollout wait)", got)
	}
}

func TestScaleRefusesAServiceThatEcsShutdownStopped(t *testing.T) {
	f := newFixture(t)
	f.shutDown("count=3/run=900", false)
	f.set = sizes(-1, -1, 4)
	out := f.run("ecs-scale")
	f.want(out, "failed")
	if want := `service "web" was stopped by ecs-shutdown; use ecs-resume to start it`; out.FailureShort != want {
		t.Errorf("short = %q", out.FailureShort)
	}
	if f.aws.writes() != "" || len(f.env.DoKeys()) != 0 {
		t.Errorf("changes were made: %v", f.aws.calls)
	}
}

func TestScaleBoundsOnAServiceWithoutAutoScalingFailBeforeChangingAnything(t *testing.T) {
	f := newFixture(t)
	f.set = sizes(1, -1, 3)
	out := f.run("ecs-scale")
	f.want(out, "failed")
	if want := `service "web" has no auto scaling, so min and max cannot be set`; out.FailureShort != want {
		t.Errorf("short = %q", out.FailureShort)
	}
	if len(f.env.DoKeys()) != 0 {
		t.Errorf("changes were made: %v", f.aws.calls)
	}
}

func TestScaleCountOutsideTheRangeFailsBeforeChangingAnything(t *testing.T) {
	f := newFixture(t)
	f.aws.withScalableTarget(resumestate.Scaling{Min: 2, Max: 10})
	f.set = sizes(-1, -1, 12)
	out := f.run("ecs-scale")
	f.want(out, "failed")
	if want := "desired 12 is outside the auto scaling range 2 to 10"; out.FailureShort != want {
		t.Errorf("short = %q", out.FailureShort)
	}
	if len(f.env.DoKeys()) != 0 {
		t.Errorf("changes were made: %v", f.aws.calls)
	}
}

func TestScaleWaitsForAFailingRolloutAndSaysSo(t *testing.T) {
	f := newFixture(t)
	f.set = sizes(-1, -1, 5)
	f.aws.onCall = func(api string) {
		if api == "ecs:DescribeServices" && f.aws.called("ecs:UpdateService") > 0 {
			f.aws.svc.Deployments[0].RolloutState = ecstypes.DeploymentRolloutStateFailed
			f.aws.svc.Deployments[0].RolloutStateReason = aws.String("tasks failed to start")
			f.aws.settle = nil
		}
	}
	f.want(f.run("ecs-scale"), "failed")
}

func TestScaleDroppedReplyIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.set = sizes(-1, -1, 5)
	f.aws.applyThenErr["ecs:UpdateService"] = errDropped
	f.want(f.run("ecs-scale"), "unknown")
}

func TestScaleTakeoverDoesNotChangeTheCountAgain(t *testing.T) {
	f := newFixture(t)
	f.env.Attempt = 2
	f.presetOp("set-desired-count", "set-desired-count:5001", "intended", t0.Add(-time.Minute))
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 5, 5 // the update did go through
	f.set = sizes(-1, -1, 5)
	f.want(f.run("ecs-scale"), "succeeded")
	if f.aws.called("ecs:UpdateService") != 0 {
		t.Errorf("the count was set a second time: %v", f.aws.calls)
	}
}

// An earlier attempt only tightened the bounds (nothing needed widening and the
// count stays) and died before the rollout wait. The live bounds already match,
// yet the takeover must not say nothing was changed: it finishes with the wait.
func TestScaleTakeoverAfterABoundsOnlyTightenStillWaitsForTheService(t *testing.T) {
	f := newFixture(t) // desired 2
	f.env.Attempt = 2
	f.aws.withScalableTarget(resumestate.Scaling{Min: 2, Max: 6}) // the tighten went through
	f.presetOp("set-scaling-tighten", "set-scaling-tighten:5001", "done", t0.Add(-time.Minute))
	f.set = sizes(2, 6, -1)
	f.want(f.run("ecs-scale"), "succeeded")
	for _, line := range f.env.Lines() {
		if strings.Contains(line.Text, "nothing was changed") {
			t.Errorf("the takeover said %q", line.Text)
		}
	}
	if f.aws.called("ecs:DescribeServices") < 2 {
		t.Errorf("the takeover skipped the rollout wait: calls %v", f.aws.calls)
	}
}

func TestScaleCancelledBeforeTheFirstChangeChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.env.SetCancel(true)
	f.set = sizes(-1, -1, 5)
	f.want(f.run("ecs-scale"), "cancelled")
	if len(f.aws.calls) != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

// F8: the count must never sit outside the bounds auto scaling holds. First widen
// (lower min, raise max where the new value is wider), then the count, then tighten.
func TestScaleOrdersTheCallsSoTheCountIsNeverOutsideTheLiveBounds(t *testing.T) {
	cases := []struct {
		name      string
		desired   int32 // the service's count now
		bounds    resumestate.Scaling
		set       *manifest.GroupSizes
		wantCalls string
	}{
		{"lowering below the current minimum", 8, resumestate.Scaling{Min: 6, Max: 10}, sizes(2, -1, 3),
			"aas:RegisterScalableTarget min=2 max=10|ecs:UpdateService desired=3"},
		{"raising above the current maximum", 3, resumestate.Scaling{Min: 1, Max: 5}, sizes(-1, 10, 8),
			"aas:RegisterScalableTarget min=1 max=10|ecs:UpdateService desired=8"},
		{"tightening around the new count", 2, resumestate.Scaling{Min: 1, Max: 10}, sizes(3, 6, 4),
			"ecs:UpdateService desired=4|aas:RegisterScalableTarget min=3 max=6"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.aws.svc.DesiredCount, f.aws.svc.RunningCount = tc.desired, tc.desired
			f.aws.svc.Deployments[0].DesiredCount, f.aws.svc.Deployments[0].RunningCount = tc.desired, tc.desired
			f.aws.withScalableTarget(tc.bounds)
			f.set = tc.set
			f.want(f.run("ecs-scale"), "succeeded")
			if got := f.aws.writes(); got != tc.wantCalls {
				t.Errorf("calls = %s, want %s", got, tc.wantCalls)
			}
		})
	}
}
