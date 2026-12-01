package ecsservice

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
)

var allSuspended = resumestate.Scaling{Min: 0, Max: 10, SuspendedScaleIn: true, SuspendedScaleOut: true, SuspendedSchedule: true}

func TestShutdownWritesTheTagBeforeLoweringScalingAndTheCount(t *testing.T) {
	f := newFixture(t)
	f.aws.withScalableTarget(resumestate.Scaling{Min: 2, Max: 10})
	out := f.run("ecs-shutdown")
	f.want(out, "succeeded")

	order := f.aws.order("ecs:TagResource", "aas:RegisterScalableTarget", "ecs:UpdateService")
	want := []string{"ecs:TagResource " + serviceARN, "aas:RegisterScalableTarget min=0 max=10", "ecs:UpdateService desired=0"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("changes happened in this order: %v\nwant %v", order, want)
	}
	if got := f.aws.tag(); got != "count=2/min=2/max=10/suspended=000/run=1042" {
		t.Errorf("tag = %q", got)
	}
	if s := f.aws.scaling(); s == nil || *s != allSuspended {
		t.Errorf("scaling = %+v, want min 0, max kept, all suspended", s)
	}
	if f.aws.svc.DesiredCount != 0 || f.aws.svc.RunningCount != 0 {
		t.Errorf("service = desired %d running %d", f.aws.svc.DesiredCount, f.aws.svc.RunningCount)
	}
	keys := f.env.DoKeys()
	if len(keys) != 3 || keys[0] != "save-resume-state:5001" || keys[1] != "lower-scaling:5001" || keys[2] != "set-desired-count:5001" {
		t.Errorf("Do keys = %v", keys)
	}
	for _, op := range f.env.OpsSnapshot() {
		if op.Name == "update-service" || op.Name == "put-config" {
			t.Errorf("op %q would make the run restorable", op.Name)
		}
	}
}

func TestShutdownWithoutAScalableTargetNeverTouchesAutoScalingWrites(t *testing.T) {
	f := newFixture(t)
	f.want(f.run("ecs-shutdown"), "succeeded")
	if f.aws.called("aas:RegisterScalableTarget") != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
	if got := f.aws.tag(); got != "count=2/run=1042" {
		t.Errorf("tag = %q", got)
	}
}

func TestShutdownOfAServiceAlreadyAtZeroWithoutATagRecordsAndChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 0, 0
	f.aws.withScalableTarget(resumestate.Scaling{Min: 2, Max: 10})
	f.want(f.run("ecs-shutdown"), "succeeded")
	if len(f.env.DoKeys()) != 0 || f.aws.tag() != "" {
		t.Errorf("a tag was written or a change made: %v, tag %q", f.aws.calls, f.aws.tag())
	}
	if s := f.aws.scaling(); s == nil || s.Min != 2 {
		t.Errorf("scaling was lowered without anything recorded: %+v", s)
	}
}

func TestShutdownOfAHalfShutDownServiceKeepsWhatTheTagRecorded(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 0, 0
	f.aws.withScalableTarget(allSuspended)
	f.aws.tags[resumestate.ResumeTagKey] = "count=3/min=2/max=10/suspended=000/run=900"
	f.want(f.run("ecs-shutdown"), "succeeded")
	if got := f.aws.tag(); got != "count=3/min=2/max=10/suspended=000/run=900" {
		t.Errorf("tag = %q: the count, scaling and run id the earlier shutdown recorded must survive", got)
	}
	if f.aws.called("aas:RegisterScalableTarget") != 0 || f.aws.called("ecs:UpdateService") != 0 {
		t.Errorf("the service was already shut down, but %v", f.aws.calls)
	}
}

func TestShutdownTakesCountFromLiveStateWhenOnlyScalingIsAlreadyLowered(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 2, 2
	f.aws.withScalableTarget(allSuspended)
	f.aws.tags[resumestate.ResumeTagKey] = "count=3/min=2/max=10/suspended=000/run=900"
	f.want(f.run("ecs-shutdown"), "succeeded")
	if got := f.aws.tag(); got != "count=2/min=2/max=10/suspended=000/run=900" {
		t.Errorf("tag = %q: the live count (2) and the recorded scaling are what a resume needs, and the run that recorded the scaling stays", got)
	}
}

func TestShutdownKeepsTheRunIdOfTheTagItTakesAnythingFrom(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 0, 0
	f.aws.tags[resumestate.ResumeTagKey] = "count=3/run=900"
	f.want(f.run("ecs-shutdown"), "succeeded")
	if got := f.aws.tag(); got != "count=3/run=900" {
		t.Errorf("tag = %q: a second shutdown must not claim the record for itself", got)
	}
}

func TestShutdownOfAServiceAtZeroWithoutATagWarnsThatActiveAutoScalingWasLeftAlone(t *testing.T) {
	tests := []struct {
		name     string
		scaling  *resumestate.Scaling
		wantWarn bool
	}{
		{"min above zero", &resumestate.Scaling{Min: 2, Max: 10}, true},
		{"min zero but not suspended", &resumestate.Scaling{Min: 0, Max: 10, SuspendedScaleIn: true, SuspendedScaleOut: true}, true},
		{"already lowered", &allSuspended, false},
		{"no scalable target", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 0, 0
			if tc.scaling != nil {
				f.aws.withScalableTarget(*tc.scaling)
			}
			f.want(f.run("ecs-shutdown"), "succeeded")
			warned := false
			for _, l := range f.env.Lines() {
				if l.Level == "warn" && strings.Contains(l.Text, "auto scaling is still active for this service and may start tasks again") {
					warned = true
				}
			}
			if warned != tc.wantWarn {
				t.Errorf("warned = %v, want %v\n%s", warned, tc.wantWarn, f.log())
			}
		})
	}
}

func TestShutdownWithoutATagDoesNotRecordScalingThatAlreadyLooksShutDown(t *testing.T) {
	f := newFixture(t) // desired 2
	f.aws.withScalableTarget(allSuspended)
	f.want(f.run("ecs-shutdown"), "succeeded")
	if got := f.aws.tag(); got != "count=2/run=1042" {
		t.Errorf("tag = %q, want the count only", got)
	}
	if f.aws.called("aas:RegisterScalableTarget") != 0 {
		t.Errorf("the scalable target must be left alone: %v", f.aws.calls)
	}
	warned := false
	for _, l := range f.env.Lines() {
		if l.Level == "warn" && strings.Contains(l.Text, "auto scaling already looks shut down and nothing recorded its settings") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("no warning:\n%s", f.log())
	}
}

func TestShutdownTakeoverUsesTheCheckpointedRecordNotTheLiveState(t *testing.T) {
	f := newFixture(t)
	f.env.Attempt = 2
	// Attempt 1 recorded count 2, then lost the reply of the tag write. Since then the live count moved to 5.
	f.env.Resumed = []byte(`{"record":{"count":2,"run_id":1042}}`)
	f.presetOp("save-resume-state", "save-resume-state:5001", "intended", t0.Add(-time.Minute))
	f.aws.svc.DesiredCount, f.aws.svc.RunningCount = 5, 5
	f.want(f.run("ecs-shutdown"), "succeeded")
	if got := f.aws.tag(); got != "count=2/run=1042" {
		t.Errorf("tag = %q, want the checkpointed record", got)
	}
	if keys := f.env.DoKeys(); keys[0] != "save-resume-state:5001" || keys[1] != "save-resume-state:5001:retry-2" {
		t.Errorf("Do keys = %v: the unrecorded tag write must be repeated under a retry key", keys)
	}
}

func TestShutdownTakeoverDoesNotRepeatChangesAlreadyInPlace(t *testing.T) {
	f := newFixture(t)
	f.env.Attempt = 2
	f.env.Resumed = []byte(`{"record":{"count":2,"scaling":{"min":2,"max":10,"suspended_scale_in":false,"suspended_scale_out":false,"suspended_scheduled":false},"run_id":1042}}`)
	f.presetOp("save-resume-state", "save-resume-state:5001", "done", t0.Add(-time.Minute))
	f.presetOp("lower-scaling", "lower-scaling:5001", "intended", t0.Add(-time.Minute))
	f.aws.tags[resumestate.ResumeTagKey] = "count=2/min=2/max=10/suspended=000/run=1042"
	f.aws.withScalableTarget(allSuspended) // the lowering did go through
	f.want(f.run("ecs-shutdown"), "succeeded")
	if f.aws.called("aas:RegisterScalableTarget") != 0 {
		t.Errorf("scaling was lowered a second time: %v", f.aws.calls)
	}
	if f.aws.svc.DesiredCount != 0 {
		t.Errorf("desired = %d", f.aws.svc.DesiredCount)
	}
}

func TestShutdownWaitsUntilNoTaskRuns(t *testing.T) {
	f := newFixture(t)
	slowed := false
	f.aws.onCall = func(api string) {
		if api == "ecs:DescribeServices" && f.aws.called("ecs:UpdateService") > 0 && !slowed {
			slowed, f.aws.settleIn = true, 3 // tasks take three polls to stop
		}
	}
	f.want(f.run("ecs-shutdown"), "succeeded")
	if f.clock.Now().Sub(t0) < 15*time.Second {
		t.Errorf("returned after %v, while tasks were still stopping", f.clock.Now().Sub(t0))
	}
}

func TestShutdownTimesOutAsFailedWhenTasksKeepRunning(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	f.aws.onCall = func(api string) {
		if api == "ecs:DescribeServices" {
			f.aws.settle = nil
		}
	}
	out := f.run("ecs-shutdown")
	f.want(out, "failed")
	if out.FailureShort != "tasks were still stopping after 1m0s" {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestShutdownRefusedTagWriteChangesNothingElse(t *testing.T) {
	f := newFixture(t)
	f.aws.withScalableTarget(resumestate.Scaling{Min: 2, Max: 10})
	f.aws.failNext["ecs:TagResource"] = []error{refusal(400, "AccessDeniedException")}
	out := f.run("ecs-shutdown")
	f.want(out, "failed")
	if f.aws.called("aas:RegisterScalableTarget") != 0 || f.aws.called("ecs:UpdateService") != 0 {
		t.Errorf("the count and scaling must not change when the tag could not be written: %v", f.aws.calls)
	}
	f.noRawAWSText(out)
}

func TestShutdownCannotSeeAutoScalingFailsBeforeChangingAnything(t *testing.T) {
	f := newFixture(t)
	f.aws.failAlways["aas:DescribeScalableTargets"] = refusal(400, "AccessDeniedException")
	out := f.run("ecs-shutdown")
	f.want(out, "failed")
	if len(f.env.DoKeys()) != 0 {
		t.Errorf("changes were made: %v", f.aws.calls)
	}
	if !strings.Contains(out.FailureShort, "auto scaling") || !strings.Contains(out.FailureShort, "AccessDeniedException") {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noRawAWSText(out)
}

func TestShutdownRefusesToOverwriteATagItCannotRead(t *testing.T) {
	f := newFixture(t)
	f.aws.tags[resumestate.ResumeTagKey] = "somebody wrote this"
	out := f.run("ecs-shutdown")
	f.want(out, "failed")
	if len(f.env.DoKeys()) != 0 || f.aws.tag() != "somebody wrote this" {
		t.Errorf("calls %v, tag %q", f.aws.calls, f.aws.tag())
	}
}

func TestShutdownDroppedReplyOfTheCountChangeIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.aws.applyThenErr["ecs:UpdateService"] = errDropped
	out := f.run("ecs-shutdown")
	f.want(out, "unknown")
	if f.aws.tag() == "" {
		t.Error("the count was lost: the tag was written before the change, so it must remain")
	}
}

func TestShutdownCancelledBeforeTheFirstChangeWritesNoTag(t *testing.T) {
	f := newFixture(t)
	f.env.SetCancel(true)
	f.want(f.run("ecs-shutdown"), "cancelled")
	if f.aws.tag() != "" || len(f.aws.calls) != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestShutdownRecordIsCheckpointedBeforeAnyChange(t *testing.T) {
	f := newFixture(t)
	f.aws.failNext["ecs:TagResource"] = []error{refusal(400, "ValidationException")}
	f.run("ecs-shutdown")
	var plan struct {
		Record *resumestate.Record `json:"record"`
	}
	if err := json.Unmarshal(f.env.Resumed, &plan); err != nil || plan.Record == nil || plan.Record.Count != 2 {
		t.Errorf("checkpoint = %s (%v)", f.env.Resumed, err)
	}
}
