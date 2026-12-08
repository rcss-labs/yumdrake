package ecsservice

import (
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
)

// shutDown puts the fake service in the state ecs-shutdown leaves it in.
func (f *fixture) shutDown(tag string, withScaling bool) {
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 0, 0
	for i := range f.aws.svc.Deployments {
		f.aws.svc.Deployments[i].DesiredCount, f.aws.svc.Deployments[i].RunningCount = 0, 0
	}
	if tag != "" {
		f.aws.tags[resumestate.ResumeTagKey] = tag
	}
	if withScaling {
		f.aws.withScalableTarget(allSuspended)
	}
}

func TestResumeUsesTheRecordedCountAndClearsTheTagAfterwards(t *testing.T) {
	f := newFixture(t)
	f.step.Count = 7 // the tag wins
	f.shutDown("count=3/run=900", false)
	f.want(f.run("ecs-resume"), "succeeded")
	if got := f.aws.order("ecs:UpdateService"); len(got) != 1 || got[0] != "ecs:UpdateService desired=3" {
		t.Errorf("UpdateService = %v, want desired=3 from the tag", got)
	}
	if f.aws.tag() != "" {
		t.Errorf("the tag %q was not removed after the service came back", f.aws.tag())
	}
	if f.aws.svc.RunningCount != 3 {
		t.Errorf("running = %d", f.aws.svc.RunningCount)
	}
	order := f.aws.order("ecs:UpdateService", "ecs:UntagResource")
	if len(order) != 2 || !strings.HasPrefix(order[1], "ecs:UntagResource") {
		t.Errorf("the tag must be removed after the count is put back: %v", order)
	}
}

func TestResumeFallsBackToTheStepsCountWhenNothingWasRecorded(t *testing.T) {
	f := newFixture(t)
	f.step.Count = 4
	f.shutDown("", false)
	f.want(f.run("ecs-resume"), "succeeded")
	if got := f.aws.order("ecs:UpdateService"); len(got) != 1 || got[0] != "ecs:UpdateService desired=4" {
		t.Errorf("UpdateService = %v", got)
	}
	if f.aws.called("ecs:UntagResource") != 0 {
		t.Error("there was no tag to remove")
	}
}

func TestResumeWarnsWhenAutoScalingIsPausedAndNothingRecordedItsSettings(t *testing.T) {
	const want = "auto scaling is paused and nothing recorded its settings; set it by hand"
	tests := []struct {
		name     string
		tag      string
		wantWarn bool
	}{
		{"no tag", "", true},
		{"tag without scaling", "count=3/run=900", true},
		{"tag with scaling", "count=3/min=2/max=10/suspended=000/run=900", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.step.Count = 3
			f.shutDown(tc.tag, true) // the live target is min 0, all suspended
			out := f.run("ecs-resume")
			f.want(out, "succeeded")
			warned := false
			for _, l := range f.env.Lines() {
				if l.Level == "warn" && strings.Contains(l.Text, want) {
					warned = true
				}
			}
			if warned != tc.wantWarn {
				t.Errorf("warned = %v, want %v\n%s", warned, tc.wantWarn, f.log())
			}
		})
	}
}

func TestResumeTakeoverWhoseFirstReadFailsIsUnknownWhileAnEarlierChangeIsUnreconciled(t *testing.T) {
	f := newFixture(t)
	f.env.Attempt = 2
	f.presetOp("set-desired-count", "set-desired-count:5001", "intended", t0.Add(-time.Minute))
	f.aws.failAlways["ecs:DescribeServices+tags"] = refusal(400, "InvalidParameterException")
	out := f.run("ecs-resume")
	// Failing here would release the run's locks over a count change that may be in place.
	f.want(out, "unknown")
}

func TestResumeWithNoRecordNoCountAndNothingRunningFails(t *testing.T) {
	f := newFixture(t)
	f.shutDown("", false)
	out := f.run("ecs-resume")
	f.want(out, "failed")
	if out.FailureShort != "nothing recorded how many tasks this service had, and the step has no count" {
		t.Errorf("short = %q", out.FailureShort)
	}
	if len(f.env.DoKeys()) != 0 {
		t.Errorf("changes were made: %v", f.aws.calls)
	}
}

func TestResumeLeavesAServiceThatAlreadyRunsAlone(t *testing.T) {
	cases := []struct {
		name      string
		stepCount int
	}{
		{name: "no step count", stepCount: 0},
		{name: "a fallback step count", stepCount: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t) // desired 2, running 2, no tag
			f.step.Count = tc.stepCount
			f.want(f.run("ecs-resume"), "succeeded")
			if f.aws.called("ecs:UpdateService") != 0 || len(f.env.DoKeys()) != 0 {
				t.Errorf("a running service with nothing recorded must be left alone: %v", f.aws.calls)
			}
		})
	}
}

func TestResumeRestoresScalingFromTheTagBeforeTheCount(t *testing.T) {
	f := newFixture(t)
	f.shutDown("count=3/min=2/max=10/suspended=010/run=900", true)
	f.want(f.run("ecs-resume"), "succeeded")
	order := f.aws.order("aas:RegisterScalableTarget", "ecs:UpdateService", "ecs:UntagResource")
	want := []string{"aas:RegisterScalableTarget min=2 max=10", "ecs:UpdateService desired=3", "ecs:UntagResource " + serviceARN}
	if strings.Join(order, "|") != strings.Join(want, "|") {
		t.Errorf("order = %v, want %v", order, want)
	}
	if s := f.aws.scaling(); s == nil || *s != (resumestate.Scaling{Min: 2, Max: 10, SuspendedScaleOut: true}) {
		t.Errorf("scaling = %+v", s)
	}
}

func TestResumeLeavesScalingAloneWhenTheTagHasNoScalingValues(t *testing.T) {
	f := newFixture(t)
	f.shutDown("count=3/run=900", true)
	f.want(f.run("ecs-resume"), "succeeded")
	if f.aws.called("aas:RegisterScalableTarget") != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestResumeDoesNotCreateAScalableTargetThatNoLongerExists(t *testing.T) {
	f := newFixture(t)
	f.shutDown("count=3/min=2/max=10/suspended=000/run=900", false)
	f.want(f.run("ecs-resume"), "succeeded")
	if f.aws.called("aas:RegisterScalableTarget") != 0 || f.aws.target != nil {
		t.Errorf("a scalable target was registered: %v", f.aws.calls)
	}
	if !strings.Contains(f.log(), "no scalable target") {
		t.Errorf("log: %s", f.log())
	}
}

func TestResumeKeepsTheTagWhenTheServiceDoesNotComeBack(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(f *fixture)
		wantShort string
	}{
		{
			name: "the rollout fails",
			setup: func(f *fixture) {
				f.aws.onCall = func(api string) {
					if api == "ecs:DescribeServices" && f.aws.called("ecs:UpdateService") > 0 {
						f.aws.svc.Deployments[0].RolloutState = ecstypes.DeploymentRolloutStateFailed
						f.aws.svc.Deployments[0].RolloutStateReason = aws.String("tasks failed to start")
						f.aws.settle = nil
					}
				}
			},
		},
		{
			name: "the rollout times out",
			setup: func(f *fixture) {
				f.timeout = time.Minute
				f.aws.onCall = func(api string) {
					if api == "ecs:DescribeServices" {
						f.aws.settle = nil
					}
				}
			},
			wantShort: "timed out after 1m0s",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.shutDown("count=3/run=900", false)
			tc.setup(f)
			out := f.run("ecs-resume")
			f.want(out, "failed")
			if f.aws.tag() == "" || f.aws.called("ecs:UntagResource") != 0 {
				t.Errorf("the record was removed although the service did not come back: %v", f.aws.calls)
			}
			if tc.wantShort != "" && !strings.Contains(out.FailureShort, tc.wantShort) {
				t.Errorf("short %q, tag %q", out.FailureShort, f.aws.tag())
			}
		})
	}
}

func TestResumeWithAnUnreadableTagChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.step.Count = 4
	f.shutDown("count=banana", true)
	out := f.run("ecs-resume")
	f.want(out, "failed")
	if len(f.env.DoKeys()) != 0 {
		t.Errorf("changes were made: %v", f.aws.calls)
	}
	if !strings.Contains(out.FailureShort, "could not be read") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestResumeCannotSeeAutoScalingFailsBeforeChangingAnything(t *testing.T) {
	f := newFixture(t)
	f.shutDown("count=3/run=900", false)
	f.aws.failAlways["aas:DescribeScalableTargets"] = refusal(400, "AccessDeniedException")
	out := f.run("ecs-resume")
	f.want(out, "failed")
	if len(f.env.DoKeys()) != 0 {
		t.Errorf("changes were made: %v", f.aws.calls)
	}
	f.noRawAWSText(out)
}

func TestResumeDroppedReplyIsUnknownAndKeepsTheTag(t *testing.T) {
	f := newFixture(t)
	f.shutDown("count=3/run=900", false)
	f.aws.applyThenErr["ecs:UpdateService"] = errDropped
	f.want(f.run("ecs-resume"), "unknown")
	if f.aws.tag() == "" {
		t.Error("the tag was removed")
	}
}

func TestResumeTakeoverDoesNotChangeTheCountAgain(t *testing.T) {
	f := newFixture(t)
	f.env.Attempt = 2
	f.presetOp("set-desired-count", "set-desired-count:5001", "intended", t0.Add(-time.Minute))
	f.aws.tags[resumestate.ResumeTagKey] = "count=3/run=900"
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 3, 3 // the update did go through
	f.want(f.run("ecs-resume"), "succeeded")
	if f.aws.called("ecs:UpdateService") != 0 {
		t.Errorf("the count was set a second time: %v", f.aws.calls)
	}
	if f.aws.tag() != "" {
		t.Error("the tag was not removed")
	}
}

func TestResumeCancelledBeforeTheFirstChangeChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.env.SetCancel(true)
	f.shutDown("count=3/run=900", false)
	f.want(f.run("ecs-resume"), "cancelled")
	if len(f.aws.calls) != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}
