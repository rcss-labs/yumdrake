package asgaction

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	runID = 1042
	legID = 5001
)

// fixture runs the executor against the in-memory groups.
type fixture struct {
	t     *testing.T
	aws   *fakeASG
	env   *runnertest.Env
	clock *fakeClock
	// planned are the group names the plan pinned; nil means every group of the fake.
	planned    []string
	set        *manifest.GroupSizes
	count      int
	unreadable bool
	timeout    time.Duration
	awsAsked   int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	clock := &fakeClock{t: t0}
	return &fixture{t: t, aws: newFakeASG(clock), env: &runnertest.Env{Attempt: 1}, clock: clock}
}

func size(n int32) *int32 { return &n }

func (f *fixture) run(do string) queue.Outcome {
	f.t.Helper()
	planned := f.planned
	if planned == nil {
		for _, group := range f.aws.groups {
			planned = append(planned, group.name)
		}
	}
	plan := manifest.StepPlan{Name: "the-step", Use: "asg-action", Do: do, Region: region, Tags: map[string]string{"Role": "workers"},
		Set: f.set, Count: f.count, Unreadable: f.unreadable}
	for _, name := range planned {
		plan.Groups = append(plan.Groups, manifest.PinnedGroup{Name: name})
	}
	raw, err := json.Marshal(manifest.Manifest{ID: "manifest-1", RunID: runID, AWSAccount: account,
		Services: []manifest.Service{{Name: "jump", Steps: []manifest.StepPlan{plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "jump", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw},
		Step: &store.RunStep{Name: "the-step", Use: "asg-action", Timeout: f.timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			f.awsAsked++
			if acct != account || r != region || !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			return aws.Config{}, nil
		},
		Clients:   func(aws.Config) Clients { return Clients{AutoScaling: f.aws} },
		PollEvery: 5 * time.Second, DefaultTimeout: 10 * time.Minute, Clock: f.clock,
	}
	return New(d).Execute(context.Background(), f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		calls := f.aws.calls
		if len(calls) > 12 {
			calls = calls[len(calls)-12:]
		}
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s\nlast calls: %v", out.State, out.FailureShort, out.FailureDetail, state, f.log(), calls)
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) noRawAWSText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.log(); strings.Contains(all, "secret detail") {
		f.t.Errorf("an AWS error message leaked:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

func (f *fixture) presetOp(name, key, state string) {
	f.env.PresetOps = append(f.env.PresetOps, store.Op{ID: int64(len(f.env.PresetOps) + 1), Seq: len(f.env.PresetOps) + 1, Name: name, Key: key, State: state, At: t0})
}

// changes lists the change calls, in order.
func (f *fixture) changes() []string {
	var out []string
	for _, c := range f.aws.calls {
		for _, api := range []string{"CreateOrUpdateTags", "UpdateAutoScalingGroup", "DeleteTags", "StartInstanceRefresh"} {
			if strings.HasPrefix(c, "autoscaling:"+api) {
				out = append(out, c)
			}
		}
	}
	return out
}

func equal(a, b []string) bool { return strings.Join(a, "|") == strings.Join(b, "|") }

func TestAChangedSetFailsBeforeAnythingIsCalled(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.planned = []string{"workers-a", "workers-b"}
	out := f.run("stop")
	f.want(out, "failed")
	if out.FailureShort != "the groups changed since planning: 1 found, 2 planned" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if len(f.changes()) != 0 {
		t.Errorf("a change was made: %v", f.aws.calls)
	}
}

func TestStopWritesTheTagFirstThenLowersMinAndDesiredAndLeavesMax(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.aws.settleIn = 2
	f.want(f.run("stop"), "succeeded")
	want := []string{
		"autoscaling:CreateOrUpdateTags workers-a yumdrake:resume=min=1/max=4/desired=2/run=1042 propagate=false",
		"autoscaling:UpdateAutoScalingGroup workers-a min=0 desired=0",
	}
	if got := f.changes(); !equal(got, want) {
		t.Fatalf("changes = %v\nwant %v", got, want)
	}
	group := f.aws.find("workers-a")
	if group.min != 0 || group.max != 4 || group.desired != 0 || group.instances != 0 {
		t.Errorf("group = %+v", group)
	}
	if keys := f.env.DoKeys(); len(keys) != 2 || keys[0] != "tag-group:5001:workers-a" || keys[1] != "update-group:5001:workers-a" {
		t.Errorf("Do keys = %v", keys)
	}
	for _, op := range f.env.OpsSnapshot() {
		if op.Name == "update-service" || op.Name == "put-config" {
			t.Errorf("op %q would make the run restorable", op.Name)
		}
	}
}

// Review focus 3: a second stop finds the tag and sizes 0 and must keep the record.
func TestAStopRunTwiceDoesNotOverwriteTheRecordedSizesWithZeros(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 0, 4, 0)
	group.tags["yumdrake:resume"] = recordTag(1, 4, 2, 900)
	f.want(f.run("stop"), "succeeded")
	if len(f.changes()) != 0 {
		t.Errorf("a change was made: %v", f.changes())
	}
	if got := group.tags["yumdrake:resume"]; got != "min=1/max=4/desired=2/run=900" {
		t.Errorf("tag = %q", got)
	}
}

func TestStopOfAGroupAtZeroWithNoTagCallsNothing(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 0, 4, 0)
	f.want(f.run("stop"), "succeeded")
	if len(f.changes()) != 0 || len(f.env.DoKeys()) != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestStopOfARunningGroupWithAStaleTagRecordsTheCurrentSizes(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 2, 6, 3)
	group.tags["yumdrake:resume"] = recordTag(1, 4, 2, 900)
	f.want(f.run("stop"), "succeeded")
	if got := group.tags["yumdrake:resume"]; got != "min=2/max=6/desired=3/run=1042" {
		t.Errorf("tag = %q", got)
	}
}

func TestStopFailsWhenTheTagCannotBeReadAndNeverOverwritesIt(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 1, 4, 2)
	group.tags["yumdrake:resume"] = "garbage"
	f.want(f.run("stop"), "failed")
	if len(f.changes()) != 0 || group.tags["yumdrake:resume"] != "garbage" {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestStartPutsTheRecordedSizesBackWaitsForTheInstancesAndThenDeletesTheTag(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 0, 4, 0)
	group.tags["yumdrake:resume"] = recordTag(1, 4, 2, 900)
	f.aws.settleIn = 2
	f.want(f.run("start"), "succeeded")
	want := []string{
		"autoscaling:UpdateAutoScalingGroup workers-a min=1 max=4 desired=2",
		"autoscaling:DeleteTags workers-a yumdrake:resume",
	}
	if got := f.changes(); !equal(got, want) {
		t.Fatalf("changes = %v\nwant %v", got, want)
	}
	if group.instances != 2 {
		t.Errorf("instances = %d, the leg returned before they were in service", group.instances)
	}
}

func TestStartOfAGroupWithInstancesAndNothingRecordedCallsNothing(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.want(f.run("start"), "succeeded")
	if len(f.changes()) != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestStartOfAnEmptyGroupWithNothingRecordedUsesTheCount(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 0, 4, 0)
	f.count = 3
	f.aws.settleIn = 1
	f.want(f.run("start"), "succeeded")
	if got := f.changes(); !equal(got, []string{"autoscaling:UpdateAutoScalingGroup workers-a desired=3"}) {
		t.Errorf("changes = %v", got)
	}
}

func TestStartOfAnEmptyGroupWithNothingRecordedAndNoCountFails(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 0, 4, 0)
	out := f.run("start")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, `nothing recorded the sizes of group "workers-a", and the step has no count`) || len(f.changes()) != 0 {
		t.Errorf("outcome = %q, calls %v", out.FailureShort, f.aws.calls)
	}
}

func TestSetMakesOneUpdateWithOnlyTheGivenValuesAndWaitsForTheInstances(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.set = &manifest.GroupSizes{Max: size(6), Desired: size(5)}
	f.aws.settleIn = 2
	f.want(f.run("set"), "succeeded")
	if got := f.changes(); !equal(got, []string{"autoscaling:UpdateAutoScalingGroup workers-a max=6 desired=5"}) {
		t.Errorf("changes = %v", got)
	}
	if f.aws.find("workers-a").instances != 5 {
		t.Errorf("instances = %d", f.aws.find("workers-a").instances)
	}
}

func TestSetThatBreaksTheOrderOfTheSizesAtRunTimeFailsBeforeTheCall(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.set = &manifest.GroupSizes{Desired: size(5)} // above the group's own max
	out := f.run("set")
	f.want(out, "failed")
	if len(f.changes()) != 0 || !strings.Contains(out.FailureShort, "desired 5 is above max 4") {
		t.Errorf("outcome = %q, calls %v", out.FailureShort, f.aws.calls)
	}
}

func TestRefreshStartsOneRefreshAndPollsItByIdUntilSuccessful(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.aws.settleIn = 2
	f.want(f.run("refresh"), "succeeded")
	if got := f.changes(); !equal(got, []string{"autoscaling:StartInstanceRefresh workers-a"}) {
		t.Errorf("changes = %v", got)
	}
	if f.aws.called("autoscaling:DescribeInstanceRefreshes") < 2 {
		t.Errorf("the refresh was not polled: %v", f.aws.calls)
	}
}

func TestRefreshThatEndsBadlyFailsWithTheStatus(t *testing.T) {
	for _, status := range []string{"Failed", "Cancelled", "RollbackSuccessful", "RollbackFailed"} {
		t.Run(status, func(t *testing.T) {
			f := newFixture(t)
			f.aws.add("workers-a", 1, 4, 2)
			f.aws.refreshEnd = status
			out := f.run("refresh")
			f.want(out, "failed")
			if !strings.Contains(out.FailureShort, status) {
				t.Errorf("FailureShort = %q", out.FailureShort)
			}
		})
	}
}

func TestAnAmbiguousRefreshStartAdoptsTheRefreshStartedAfterTheLegBegan(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 1, 4, 2)
	// An earlier attempt intended the start at t0, and AWS did start it.
	f.presetOp("start-refresh", "start-refresh:5001:workers-a", "intended")
	group.refreshes = append(group.refreshes, &fakeRefresh{id: "refresh-old", status: "Successful", startedAt: t0.Add(-48 * time.Hour)})
	group.refreshes = append(group.refreshes, &fakeRefresh{id: "refresh-mine", status: "InProgress", startedAt: t0.Add(time.Second), countdown: 2})
	f.env.Attempt = 2
	f.want(f.run("refresh"), "succeeded")
	if f.aws.called("autoscaling:StartInstanceRefresh") != 0 {
		t.Errorf("a second refresh was started: %v", f.aws.calls)
	}
}

func TestAnAmbiguousRefreshStartWithNothingStartedIsMadeAgainUnderANewKey(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.presetOp("start-refresh", "start-refresh:5001:workers-a", "intended")
	f.env.Attempt = 2
	f.want(f.run("refresh"), "succeeded")
	if f.aws.called("autoscaling:StartInstanceRefresh") != 1 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestTimeoutFailsWithHowManyGroupsWereStillScaling(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.aws.add("workers-b", 1, 4, 2)
	f.aws.stuck = true
	out := f.run("stop")
	f.want(out, "failed")
	if out.FailureShort != "2 groups still had instances after 10m0s" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestCancelBeforeAnyChangeEndsCancelledWithoutACall(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.env.Cancel = true
	f.want(f.run("stop"), "cancelled")
	if len(f.changes()) != 0 || f.awsAsked != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestCancelAfterTheFirstChangeRunsToItsOutcome(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.aws.settleIn = 1
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	f.want(f.run("stop"), "succeeded")
	if !strings.Contains(f.log(), "cancel was requested") {
		t.Errorf("the cancel was not noted:\n%s", f.log())
	}
}

func TestAChangeThatGotNoAnswerIsUnknownAndThenSettlesByReadingTheState(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 1, 4, 2)
	f.aws.failNext["autoscaling:UpdateAutoScalingGroup"] = []error{errDropped}
	out := f.run("stop")
	f.want(out, "unknown")
	f.noRawAWSText(out)

	// The update had gone through.
	group.min, group.desired, group.instances = 0, 0, 0
	f.env.Attempt = 2
	f.want(f.run("stop"), "succeeded")
	if f.aws.called("autoscaling:UpdateAutoScalingGroup") != 1 {
		t.Errorf("the update was made again: %v", f.aws.calls)
	}
	if got := group.tags["yumdrake:resume"]; got != "min=1/max=4/desired=2/run=1042" {
		t.Errorf("the record was lost on the second attempt: %q", got)
	}
}

func TestARefusedCallFailsWithTheCodeOnly(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.aws.failNext["autoscaling:CreateOrUpdateTags"] = []error{refusal(403, "AccessDenied")}
	out := f.run("stop")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "AccessDenied") || !strings.Contains(out.FailureDetail, "req-AccessDenied") {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
	f.noRawAWSText(out)
	if f.aws.called("autoscaling:UpdateAutoScalingGroup") != 0 {
		t.Error("the sizes were lowered although the record could not be written")
	}
}

func TestAnUnreadablePlanFails(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.unreadable = true
	f.want(f.run("stop"), "failed")
	if f.awsAsked != 0 || len(f.changes()) != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

// A scaling policy may move desired while the leg waits, so start waits for the group's own desired.
func TestStartWaitsForTheLiveDesiredWhenAScalingPolicyMovesItAndThenRemovesTheTag(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 0, 4, 0)
	group.tags["yumdrake:resume"] = recordTag(1, 4, 2, 900)
	f.aws.settleIn = 1
	moved := false
	f.aws.onCall = func(api string) {
		if api == "autoscaling:DescribeAutoScalingGroups" && f.aws.called("autoscaling:UpdateAutoScalingGroup") > 0 && !moved {
			moved = true
			f.aws.mu.Lock()
			group.desired = 3
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("start"), "succeeded")
	if group.instances != 3 {
		t.Errorf("instances = %d, want the 3 the policy asked for", group.instances)
	}
	if _, kept := group.tags["yumdrake:resume"]; kept {
		t.Error("the tag was not removed")
	}
}

// The tag is the only record of the sizes, so it stays until the instances are in service.
func TestStartKeepsTheTagWhileTheInstancesAreNotInService(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 0, 4, 0)
	group.tags["yumdrake:resume"] = recordTag(1, 4, 2, 900)
	f.aws.stuck = true
	f.want(f.run("start"), "failed")
	if f.aws.called("autoscaling:DeleteTags") != 0 || group.tags["yumdrake:resume"] == "" {
		t.Errorf("the tag was removed before the instances were in service: %v", f.aws.calls)
	}
}

// Everything is validated before the first change: a later group that cannot be handled must not leave
// the earlier ones changed.
func TestAStartWithALaterGroupThatHasNothingRecordedAndNoCountChangesNothing(t *testing.T) {
	f := newFixture(t)
	first := f.aws.add("workers-a", 0, 4, 0)
	first.tags["yumdrake:resume"] = recordTag(1, 4, 2, 900)
	f.aws.add("workers-b", 0, 4, 0)
	out := f.run("start")
	f.want(out, "failed")
	if len(f.changes()) != 0 || !strings.Contains(out.FailureShort, `"workers-b"`) {
		t.Errorf("outcome = %q, changes %v", out.FailureShort, f.changes())
	}
}

func TestAStopWithALaterGroupWhoseRecordCannotBeWrittenChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.aws.add("workers-b", 1, 20000, 2) // a max the record cannot hold
	out := f.run("stop")
	f.want(out, "failed")
	if len(f.changes()) != 0 {
		t.Errorf("changes: %v", f.changes())
	}
	f.noRawAWSText(out)
}

// A throttled call was turned away before it acted: the idempotent changes are asked for again.
func TestAThrottledGroupChangeIsAskedForAgain(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 0, 4, 0)
	group.tags["yumdrake:resume"] = recordTag(1, 4, 2, 900)
	for _, api := range []string{"autoscaling:UpdateAutoScalingGroup", "autoscaling:DeleteTags"} {
		f.aws.failNext[api] = []error{refusal(400, "Throttling")}
	}
	f.want(f.run("start"), "succeeded")
	if f.aws.called("autoscaling:UpdateAutoScalingGroup") != 2 || f.aws.called("autoscaling:DeleteTags") != 2 {
		t.Errorf("calls: %v", f.aws.calls)
	}

	g := newFixture(t)
	g.aws.add("workers-a", 1, 4, 2)
	g.aws.failNext["autoscaling:CreateOrUpdateTags"] = []error{refusal(400, "Throttling")}
	g.want(g.run("stop"), "succeeded")
	if g.aws.called("autoscaling:CreateOrUpdateTags") != 2 {
		t.Errorf("calls: %v", g.aws.calls)
	}
}

func TestAChangeThrottledUntilTheTimeoutFailsWithTheCode(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.aws.failAlways["autoscaling:CreateOrUpdateTags"] = refusal(400, "Throttling")
	out := f.run("stop")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "Throttling") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

// A refresh that may have started is never asked for again on a throttle: the answer is unknown.
func TestAThrottledRefreshStartIsNotRepeatedAndEndsUnknown(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.aws.failNext["autoscaling:StartInstanceRefresh"] = []error{refusal(400, "Throttling")}
	f.want(f.run("refresh"), "unknown")
	if f.aws.called("autoscaling:StartInstanceRefresh") != 1 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

// A refresh that began before the leg's operation was recorded is somebody else's: it is not adopted.
func TestAnAmbiguousRefreshStartDoesNotAdoptARefreshThatBeganBeforeTheOperation(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 1, 4, 2)
	f.presetOp("start-refresh", "start-refresh:5001:workers-a", "intended")
	group.refreshes = append(group.refreshes, &fakeRefresh{id: "refresh-before", status: "Successful", startedAt: t0.Add(-10 * time.Minute)})
	f.env.Attempt = 2
	f.want(f.run("refresh"), "succeeded")
	if f.aws.called("autoscaling:StartInstanceRefresh") != 1 {
		t.Errorf("the earlier refresh was adopted: %v", f.aws.calls)
	}
}

// A denied read is named by the action that was denied.
func TestADeniedRefreshReadNamesItsOwnAction(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.aws.failAlways["autoscaling:DescribeInstanceRefreshes"] = refusal(403, "AccessDenied")
	out := f.run("stop")
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "autoscaling:DescribeInstanceRefreshes") {
		t.Errorf("FailureDetail = %q", out.FailureDetail)
	}
	f.noRawAWSText(out)
}

// presetFailed adds an operation an earlier attempt recorded as failed, with the text it recorded.
func (f *fixture) presetFailed(name, key, text string) {
	result, _ := json.Marshal(map[string]string{"error": text})
	f.env.PresetOps = append(f.env.PresetOps, store.Op{ID: int64(len(f.env.PresetOps) + 1), Seq: len(f.env.PresetOps) + 1, Name: name, Key: key, State: "failed", Result: result, At: t0})
}

const throttledText = "yumdrake-throttled: operation error Auto Scaling: UpdateAutoScalingGroup, api error Throttling"

func (f *fixture) setMax() {
	f.set = &manifest.GroupSizes{Max: size(6)}
}

// After the backoff the live state is read again: a change that went through anyway is not made twice.
func TestAThrottledUpdateThatWentThroughAfterAllIsNotCalledAgain(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 1, 4, 2)
	f.setMax()
	f.aws.failNext["autoscaling:UpdateAutoScalingGroup"] = []error{refusal(400, "Throttling")}
	f.aws.onCall = func(api string) {
		if api == "autoscaling:DescribeAutoScalingGroups" && f.aws.called("autoscaling:UpdateAutoScalingGroup") > 0 {
			f.aws.mu.Lock()
			group.max = 6
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("set"), "succeeded")
	if f.aws.called("autoscaling:UpdateAutoScalingGroup") != 1 {
		t.Errorf("update called %d times, want 1", f.aws.called("autoscaling:UpdateAutoScalingGroup"))
	}
}

func TestKeysThatEarlierAttemptsRecordedAsThrottledAreWalkedPast(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.setMax()
	f.presetFailed("update-group", "update-group:5001:workers-a", throttledText)
	for try := 2; try < 50; try++ {
		f.presetFailed("update-group", fmt.Sprintf("update-group:5001:workers-a:throttle-%d", try), throttledText)
	}
	f.want(f.run("set"), "succeeded")
	if f.aws.called("autoscaling:UpdateAutoScalingGroup") != 1 {
		t.Errorf("update called %d times, want 1", f.aws.called("autoscaling:UpdateAutoScalingGroup"))
	}
}

func TestAKeyAnEarlierAttemptRecordedAsRefusedIsNotSentAgain(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.setMax()
	f.presetFailed("update-group", "update-group:5001:workers-a", "operation error Auto Scaling: UpdateAutoScalingGroup, api error ValidationError")
	out := f.run("set")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "refused") || f.aws.called("autoscaling:UpdateAutoScalingGroup") != 0 {
		t.Errorf("outcome %q, calls %v", out.FailureShort, f.aws.calls)
	}
}

func TestACancelDuringTheBackoffEndsCancelledWhenNothingWasChanged(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.setMax()
	f.aws.failAlways["autoscaling:UpdateAutoScalingGroup"] = refusal(400, "Throttling")
	f.aws.onCall = func(api string) {
		if api == "autoscaling:UpdateAutoScalingGroup" {
			f.env.SetCancel(true)
		}
	}
	f.want(f.run("set"), "cancelled")
	if f.aws.called("autoscaling:UpdateAutoScalingGroup") != 1 {
		t.Errorf("update called %d times, want 1", f.aws.called("autoscaling:UpdateAutoScalingGroup"))
	}
}

func TestAChangeThrottledPastTheTimeoutIsReadOnceMoreBeforeItFails(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 1, 4, 2)
	f.setMax()
	f.aws.failAlways["autoscaling:UpdateAutoScalingGroup"] = refusal(400, "Throttling")
	f.aws.onCall = func(api string) {
		if api == "autoscaling:UpdateAutoScalingGroup" && f.clock.Now().After(t0.Add(10*time.Minute)) {
			f.aws.mu.Lock()
			group.max = 6 // the SDK's own retry had applied it
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("set"), "succeeded")
}

func TestAChangeThrottledPastTheTimeoutWhoseFinalReadFailsEndsUnknown(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.setMax()
	f.aws.failAlways["autoscaling:UpdateAutoScalingGroup"] = refusal(400, "Throttling")
	f.aws.onCall = func(api string) {
		if api == "autoscaling:UpdateAutoScalingGroup" && f.clock.Now().After(t0.Add(10*time.Minute)) {
			f.aws.mu.Lock()
			f.aws.failAlways["autoscaling:DescribeAutoScalingGroups"] = errDropped
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("set"), "unknown")
}

// One deadline covers every change of the leg: a hundred throttled tries per group do not each get a fresh ten minutes.
func TestSustainedThrottlingOverManyGroupsEndsWithinTheLegTimeout(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"workers-a", "workers-b", "workers-c", "workers-d", "workers-e"} {
		f.aws.add(name, 1, 4, 2)
	}
	f.setMax()
	// Each group is throttled a hundred times (500 seconds) and then goes through: with a fresh
	// ten minutes per group the leg would succeed after 2500 seconds.
	var throttles []error
	for range 5 {
		for range 100 {
			throttles = append(throttles, refusal(400, "Throttling"))
		}
		throttles = append(throttles, nil)
	}
	f.aws.failNext["autoscaling:UpdateAutoScalingGroup"] = throttles
	f.want(f.run("set"), "failed")
	if elapsed := f.clock.Now().Sub(t0); elapsed > 11*time.Minute {
		t.Errorf("the leg ran %s, want at most the 10 minute timeout and a poll", elapsed)
	}
}

// The first describe after the update may still show the old sizes: desired 0 is not "all in service".
func TestStartDoesNotPassOnAStaleReadThatStillShowsDesiredZero(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 0, 4, 0)
	group.tags["yumdrake:resume"] = recordTag(1, 4, 2, 900)
	f.aws.settleIn = 1
	stale, atUntag := 0, int32(-1)
	f.aws.onCall = func(api string) {
		if api == "autoscaling:DeleteTags" {
			f.aws.mu.Lock()
			atUntag = group.instances
			f.aws.mu.Unlock()
		}
		if api != "autoscaling:DescribeAutoScalingGroups" || f.aws.called("autoscaling:UpdateAutoScalingGroup") == 0 {
			return
		}
		stale++
		f.aws.mu.Lock()
		defer f.aws.mu.Unlock()
		if stale == 1 {
			group.desired, group.min = 0, 0 // the read before the update showed
		} else {
			group.desired, group.min = 2, 1
			if stale == 2 {
				group.countdown = 3 // the real sizes show, the instances take three reads
			}
		}
	}
	f.want(f.run("start"), "succeeded")
	if atUntag != 2 {
		t.Errorf("%d instances were in service when the tag was removed, want 2", atUntag)
	}
}

// A throttled change that turns out to be in place has changed the group: a cancel during a later backoff
// must not report the leg as cancelled before anything was changed.
func TestACancelAfterAThrottledChangeWasFoundInPlaceIsNotCancelled(t *testing.T) {
	f := newFixture(t)
	a := f.aws.add("workers-a", 1, 4, 2)
	f.aws.add("workers-b", 1, 4, 2)
	throttled := refusal(400, "Throttling")
	f.aws.failNext["autoscaling:CreateOrUpdateTags"] = []error{throttled, throttled}
	f.aws.failNext["autoscaling:UpdateAutoScalingGroup"] = []error{throttled}
	f.aws.onCall = func(api string) {
		switch {
		case api == "autoscaling:CreateOrUpdateTags" && f.aws.called(api) == 1: // an SDK-internal try applied it
			f.aws.mu.Lock()
			a.tags["yumdrake:resume"] = recordTag(1, 4, 2, runID)
			f.aws.mu.Unlock()
		case api == "autoscaling:UpdateAutoScalingGroup" && f.aws.called(api) == 1:
			f.aws.mu.Lock()
			a.min, a.desired = 0, 0
			f.aws.mu.Unlock()
		case api == "autoscaling:CreateOrUpdateTags" && f.aws.called(api) == 2: // workers-b's tag
			f.env.SetCancel(true)
		}
	}
	out := f.run("stop")
	if out.State == "cancelled" {
		t.Fatalf("outcome = cancelled (%s) with workers-a at min %d desired %d\nlog:\n%s", out.FailureShort, a.min, a.desired, f.log())
	}
	f.want(out, "succeeded")
}

// With a restored min of 0 a scaling policy may take the group to 0 once the restored desired has shown:
// that is all in service, and the tag is removed.
func TestStartPassesWhenAPolicyScalesToZeroAfterTheRestoredDesiredShowed(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 0, 4, 0)
	group.tags["yumdrake:resume"] = recordTag(0, 4, 2, 900)
	f.aws.settleIn = 2
	f.timeout = time.Minute
	reads := 0
	f.aws.onCall = func(api string) {
		if api != "autoscaling:DescribeAutoScalingGroups" || f.aws.called("autoscaling:UpdateAutoScalingGroup") == 0 {
			return
		}
		reads++
		if reads == 2 { // the first wait read showed desired 2; then the policy scaled in to 0
			f.aws.mu.Lock()
			group.desired = 0
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("start"), "succeeded")
	if _, kept := group.tags["yumdrake:resume"]; kept {
		t.Error("the tag was not removed")
	}
}

// The wait has to see the restored min: a read with desired above 0 but below it is not the restored sizes.
func TestStartDoesNotPassOnAReadWithDesiredBelowTheRestoredMin(t *testing.T) {
	f := newFixture(t)
	group := f.aws.add("workers-a", 0, 4, 0)
	group.tags["yumdrake:resume"] = recordTag(2, 4, 3, 900)
	f.aws.settleIn = 1
	reads, atUntag := 0, int32(-1)
	f.aws.onCall = func(api string) {
		if api == "autoscaling:DeleteTags" {
			f.aws.mu.Lock()
			atUntag = group.instances
			f.aws.mu.Unlock()
		}
		if api != "autoscaling:DescribeAutoScalingGroups" || f.aws.called("autoscaling:UpdateAutoScalingGroup") == 0 {
			return
		}
		reads++
		f.aws.mu.Lock()
		defer f.aws.mu.Unlock()
		switch reads {
		case 1: // an in-between read: desired 1, min 0, one in service
			group.min, group.desired, group.instances, group.countdown = 0, 1, 1, 0
		case 2:
			group.min, group.desired, group.countdown = 2, 3, 2
		}
	}
	f.want(f.run("start"), "succeeded")
	if atUntag != 3 {
		t.Errorf("%d instances were in service when the tag was removed, want 3", atUntag)
	}
}

// The wait shares the leg's one deadline: time spent throttled before it is not given back.
func TestTheGroupWaitCountsFromTheLegStart(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.set = &manifest.GroupSizes{Desired: size(3)}
	f.timeout = 2 * time.Minute
	f.aws.stuck = true
	var throttles []error
	for range 20 { // 100 seconds of throttling
		throttles = append(throttles, refusal(400, "Throttling"))
	}
	f.aws.failNext["autoscaling:UpdateAutoScalingGroup"] = throttles
	f.want(f.run("set"), "failed")
	if elapsed := f.clock.Now().Sub(t0); elapsed > 2*time.Minute+10*time.Second {
		t.Errorf("the leg ran %s, want at most the 2 minute timeout and a poll", elapsed)
	}
}

// A change that went through counts as a change: a cancel during a later group's backoff does not end the leg cancelled.
func TestACancelDuringALaterBackoffIsNotCancelledOnceAGroupWasChanged(t *testing.T) {
	f := newFixture(t)
	f.aws.add("workers-a", 1, 4, 2)
	f.aws.add("workers-b", 1, 4, 2)
	f.setMax()
	f.aws.failNext["autoscaling:UpdateAutoScalingGroup"] = []error{nil, refusal(400, "Throttling")}
	f.aws.onCall = func(api string) {
		if api == "autoscaling:UpdateAutoScalingGroup" && f.aws.called(api) == 2 {
			f.env.SetCancel(true)
		}
	}
	f.want(f.run("set"), "succeeded")
}
