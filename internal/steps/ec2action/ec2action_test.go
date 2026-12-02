package ec2action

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
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	runID = 1042
	legID = 5001
)

// fixture runs the executor against the in-memory instances.
type fixture struct {
	t     *testing.T
	aws   *fakeEC2
	env   *runnertest.Env
	clock *fakeClock
	// planned are the instance ids the plan pinned; nil means every instance of the fake.
	planned    []string
	unreadable bool
	timeout    time.Duration
	awsAsked   int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	clock := &fakeClock{t: t0}
	f := &fixture{t: t, aws: newFakeEC2(clock), env: &runnertest.Env{Attempt: 1}, clock: clock}
	return f
}

func (f *fixture) run(do string) queue.Outcome {
	f.t.Helper()
	planned := f.planned
	if planned == nil {
		for _, instance := range f.aws.instances {
			planned = append(planned, instance.id)
		}
	}
	plan := manifest.StepPlan{Name: "the-step", Use: "ec2-action", Do: do, Region: region, Tags: map[string]string{"Role": "jumphost"}, Unreadable: f.unreadable}
	for _, id := range planned {
		plan.Instances = append(plan.Instances, manifest.PinnedInstance{ID: id, State: "running"})
	}
	raw, err := json.Marshal(manifest.Manifest{ID: "manifest-1", RunID: runID, AWSAccount: account,
		Services: []manifest.Service{{Name: "jump", Steps: []manifest.StepPlan{plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "jump", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw},
		Step: &store.RunStep{Name: "the-step", Use: "ec2-action", Timeout: f.timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			f.awsAsked++
			if acct != account || r != region || !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			return aws.Config{}, nil
		},
		Clients:   func(aws.Config) Clients { return Clients{EC2: f.aws} },
		PollEvery: 5 * time.Second, DefaultTimeout: 10 * time.Minute, Clock: f.clock,
	}
	return New(d).Execute(context.Background(), f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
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

func (f *fixture) changeCalls() int {
	return f.aws.called("ec2:StopInstances") + f.aws.called("ec2:StartInstances") + f.aws.called("ec2:RebootInstances")
}

// Review focus 2: an instance terminated between plan and run.
func TestAChangedSetFailsBeforeAnythingIsCalled(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.add("i-2", "running")
	f.planned = []string{"i-1", "i-2", "i-3"} // i-3 was terminated since planning
	out := f.run("stop")
	f.want(out, "failed")
	if out.FailureShort != "the instances changed since planning: 2 found, 3 planned" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if f.changeCalls() != 0 {
		t.Errorf("a change was made: %v", f.aws.calls)
	}
}

func TestAnInstanceThatAppearedSinceTheTagsWereReadFailsToo(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.add("i-2", "running")
	f.planned = []string{"i-1"}
	out := f.run("stop")
	f.want(out, "failed")
	if out.FailureShort != "the instances changed since planning: 2 found, 1 planned" || f.changeCalls() != 0 {
		t.Errorf("%q, calls %v", out.FailureShort, f.aws.calls)
	}
}

func TestStopCallsOnlyForInstancesNotStoppedAndWaitsForAllStopped(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.add("i-2", "stopped")
	stopping := f.aws.add("i-3", "stopping")
	stopping.target, stopping.countdown = "stopped", 1
	f.aws.add("i-4", "running")
	f.aws.settleIn = 2
	f.want(f.run("stop"), "succeeded")
	if f.aws.called("ec2:StopInstances i-1,i-4") != 1 || f.aws.called("ec2:StopInstances") != 1 {
		t.Errorf("calls: %v", f.aws.calls)
	}
	for _, id := range []string{"i-1", "i-2", "i-4"} {
		if f.aws.stateOf(id) != "stopped" {
			t.Errorf("%s is %s", id, f.aws.stateOf(id))
		}
	}
	if keys := f.env.DoKeys(); len(keys) != 1 || keys[0] != "stop-instances:5001" {
		t.Errorf("Do keys = %v", keys)
	}
	for _, op := range f.env.OpsSnapshot() {
		if op.Name == "update-service" || op.Name == "put-config" {
			t.Errorf("op %q would make the run restorable", op.Name)
		}
	}
}

func TestStopOfInstancesAlreadyStoppedMakesNoCall(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "stopped")
	f.aws.add("i-2", "stopped")
	f.want(f.run("stop"), "succeeded")
	if f.changeCalls() != 0 || len(f.env.DoKeys()) != 0 {
		t.Errorf("calls: %v, keys %v", f.aws.calls, f.env.DoKeys())
	}
}

func TestStartSucceedsOnlyWhenRunningAndBothStatusChecksAreOk(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "stopped")
	f.aws.add("i-2", "running")
	f.aws.settleIn = 3
	f.want(f.run("start"), "succeeded")
	if f.aws.called("ec2:StartInstances i-1") != 1 || f.aws.called("ec2:StartInstances") != 1 {
		t.Errorf("calls: %v", f.aws.calls)
	}
	if f.aws.called("ec2:DescribeInstanceStatus") == 0 {
		t.Error("the status checks were never read")
	}
	if !f.aws.find("i-1").checksOK {
		t.Error("returned before the checks were ok")
	}
}

func TestStartDoesNotSucceedWhileAStatusCheckIsStillInitializing(t *testing.T) {
	f := newFixture(t)
	instance := f.aws.add("i-1", "running")
	instance.checksOK = false // running, but the checks have not passed
	f.timeout = time.Minute
	out := f.run("start")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "1 instance was still starting after 1m0s") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestRebootCallsOnceAndWaitsAtLeast30sEvenWhenTheChecksAreOk(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.add("i-2", "running")
	f.want(f.run("reboot"), "succeeded")
	if f.aws.called("ec2:RebootInstances i-1,i-2") != 1 || f.aws.called("ec2:RebootInstances") != 1 {
		t.Errorf("calls: %v", f.aws.calls)
	}
	if waited := f.clock.Now().Sub(t0); waited < 30*time.Second {
		t.Errorf("succeeded after %s, want at least 30s", waited)
	}
}

// The 30s count from the reboot call, not from the start of the leg: a slow listing before it does not shorten them.
func TestTheRebootWaitCountsFromTheRebootNotFromTheLegStart(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	var rebootedAt time.Time
	f.aws.onCall = func(api string) {
		switch {
		case api == "ec2:DescribeInstances" && f.aws.called("ec2:DescribeInstances") == 1:
			_ = f.clock.Sleep(context.Background(), 40*time.Second) // the listing took 40s
		case api == "ec2:RebootInstances":
			rebootedAt = f.clock.Now()
		}
	}
	f.want(f.run("reboot"), "succeeded")
	if waited := f.clock.Now().Sub(rebootedAt); waited < 30*time.Second {
		t.Errorf("succeeded %s after the reboot call, want at least 30s", waited)
	}
}

func TestTimeoutFailsWithHowManyWereStillStopping(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.add("i-2", "running")
	f.aws.stuck = true
	out := f.run("stop")
	f.want(out, "failed")
	if out.FailureShort != "2 instances were still stopping after 10m0s" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestStepTimeoutOverridesTheDefault(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.stuck = true
	f.timeout = 2 * time.Minute
	out := f.run("stop")
	f.want(out, "failed")
	if out.FailureShort != "1 instance was still stopping after 2m0s" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestCancelBeforeAnyChangeEndsCancelledWithoutACall(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.env.Cancel = true
	f.want(f.run("stop"), "cancelled")
	if f.changeCalls() != 0 || f.awsAsked != 0 {
		t.Errorf("calls: %v, credentials asked %d", f.aws.calls, f.awsAsked)
	}
}

func TestCancelAfterTheChangeRunsToItsOutcome(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.settleIn = 2
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	f.want(f.run("stop"), "succeeded")
	if !strings.Contains(f.log(), "cancel was requested") {
		t.Errorf("the cancel was not noted:\n%s", f.log())
	}
}

func TestAChangeThatGotNoAnswerIsUnknownAndThenSettlesByReadingTheState(t *testing.T) {
	for _, do := range []string{"stop", "start"} {
		t.Run(do, func(t *testing.T) {
			f := newFixture(t)
			state, api := "running", "ec2:StopInstances"
			if do == "start" {
				state, api = "stopped", "ec2:StartInstances"
			}
			f.aws.add("i-1", state)
			f.aws.failNext[api] = []error{errDropped}
			out := f.run(do)
			f.want(out, "unknown")
			f.noRawAWSText(out)

			// The change had gone through. The next attempt finds the op intended.
			f.aws.instances[0].state = map[string]string{"stop": "stopped", "start": "running"}[do]
			f.aws.instances[0].checksOK = do == "start"
			f.env.Attempt = 2
			f.want(f.run(do), "succeeded")
			if f.aws.called(api) != 1 {
				t.Errorf("the change was made again: %v", f.aws.calls)
			}
		})
	}
}

func TestAnInterruptedChangeThatDidNotTakeEffectIsMadeAgainUnderANewKey(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.presetOp("stop-instances", "stop-instances:5001", "intended")
	f.env.Attempt = 2
	f.want(f.run("stop"), "succeeded")
	if f.aws.called("ec2:StopInstances") != 1 {
		t.Errorf("calls: %v", f.aws.calls)
	}
	if keys := f.env.DoKeys(); len(keys) != 2 || keys[1] != "stop-instances:5001:retry-2" {
		t.Errorf("Do keys = %v", keys)
	}
}

// Decision 4: an ambiguous reboot is never repeated.
func TestAnAmbiguousRebootIsNeverRepeatedAndOnlyWaitsForTheChecks(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.failNext["ec2:RebootInstances"] = []error{errDropped}
	f.want(f.run("reboot"), "unknown")
	if f.aws.called("ec2:RebootInstances") != 1 {
		t.Fatalf("calls: %v", f.aws.calls)
	}
	f.env.Attempt = 2
	f.want(f.run("reboot"), "succeeded")
	if f.aws.called("ec2:RebootInstances") != 1 {
		t.Errorf("the reboot was repeated: %v", f.aws.calls)
	}
}

func TestARefusedCallFailsWithTheCodeOnly(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.failNext["ec2:StopInstances"] = []error{refusal(403, "UnauthorizedOperation")}
	out := f.run("stop")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "UnauthorizedOperation") || !strings.Contains(out.FailureDetail, "req-UnauthorizedOperation") {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
	f.noRawAWSText(out)
}

func TestAThrottledReadDuringTheWaitIsWaitedOutAndAThrottledChangeIsNotARefusal(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.settleIn = 2
	reads := 0
	f.aws.onCall = func(api string) {
		if api != "ec2:DescribeInstances" {
			return
		}
		reads++
		if reads == 4 { // a read during the wait
			f.aws.mu.Lock()
			f.aws.failNext["ec2:DescribeInstances"] = []error{refusal(400, "RequestLimitExceeded")}
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("stop"), "succeeded")
	if !strings.Contains(f.log(), "trying again") {
		t.Errorf("the throttled read was not retried:\n%s", f.log())
	}
}

// A throttled call was turned away before it acted: stop and start are asked for again
// within the leg's timeout, so the leg does not keep its locks as unknown.
func TestAThrottledStopOrStartIsAskedForAgainAndSucceeds(t *testing.T) {
	for _, do := range []string{"stop", "start"} {
		t.Run(do, func(t *testing.T) {
			f := newFixture(t)
			from, api := "running", "ec2:StopInstances"
			if do == "start" {
				from, api = "stopped", "ec2:StartInstances"
			}
			f.aws.add("i-1", from)
			f.aws.failNext[api] = []error{refusal(503, "RequestLimitExceeded"), refusal(503, "RequestLimitExceeded")}
			f.want(f.run(do), "succeeded")
			if f.aws.called(api) != 3 {
				t.Errorf("%s was called %d times, want 3", api, f.aws.called(api))
			}
		})
	}
}

func TestAChangeThrottledUntilTheTimeoutFailsWithTheCode(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.failAlways["ec2:StopInstances"] = refusal(503, "RequestLimitExceeded")
	out := f.run("stop")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "RequestLimitExceeded") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

// A reboot has no state to look at afterwards, so a throttled reboot is not asked for again.
func TestAThrottledRebootIsNotRepeatedAndEndsUnknown(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.failNext["ec2:RebootInstances"] = []error{refusal(503, "RequestLimitExceeded")}
	f.want(f.run("reboot"), "unknown")
	if f.aws.called("ec2:RebootInstances") != 1 {
		t.Errorf("reboot called %d times", f.aws.called("ec2:RebootInstances"))
	}
}

// The pinned-set guard applies before the change only. An instance that is terminated while
// a stop is being waited for counts as stopped; for start and reboot it fails the leg.
func TestAnInstanceTerminatedDuringAStopWaitCountsAsStopped(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.add("i-2", "running")
	f.aws.settleIn = 3
	reads := 0
	f.aws.onCall = func(api string) {
		if api != "ec2:DescribeInstances" {
			return
		}
		reads++
		if reads == 4 {
			f.aws.mu.Lock()
			f.aws.find("i-2").state, f.aws.find("i-2").target = "terminated", "terminated"
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("stop"), "succeeded")
}

// The read of the states that decides whether a change is still needed is asked again when throttled.
func TestAThrottledReadOfTheStatesBeforeAChangeIsAskedAgain(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	reads := 0
	f.aws.onCall = func(api string) {
		if api != "ec2:DescribeInstances" {
			return
		}
		reads++
		if reads == 2 { // the read inside needed(), after the listing
			f.aws.mu.Lock()
			f.aws.failNext["ec2:DescribeInstances"] = []error{refusal(400, "RequestLimitExceeded")}
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("stop"), "succeeded")
}

func TestAThrottledListingBeforeTheChangeIsAskedAgain(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "stopped")
	f.aws.failNext["ec2:DescribeInstances"] = []error{refusal(400, "RequestLimitExceeded")}
	f.want(f.run("stop"), "succeeded")
}

func TestAnUnreadablePlanFails(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.unreadable = true
	out := f.run("stop")
	f.want(out, "failed")
	if f.changeCalls() != 0 || f.awsAsked != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestAnAmbiguousStopIsUnknownNotFailedWhenTheStateCannotBeRead(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.presetOp("stop-instances", "stop-instances:5001", "intended")
	f.aws.failAlways["ec2:DescribeInstances"] = refusal(403, "UnauthorizedOperation")
	f.env.Attempt = 2
	f.want(f.run("stop"), "unknown")
}

func (f *fixture) presetOp(name, key, state string) {
	f.env.PresetOps = append(f.env.PresetOps, store.Op{ID: int64(len(f.env.PresetOps) + 1), Seq: len(f.env.PresetOps) + 1, Name: name, Key: key, State: state, At: t0})
}

var _ = resolve.CallTimeout

// presetFailed adds an operation an earlier attempt recorded as failed, with the text it recorded.
func (f *fixture) presetFailed(name, key, text string) {
	result, _ := json.Marshal(map[string]string{"error": text})
	f.env.PresetOps = append(f.env.PresetOps, store.Op{ID: int64(len(f.env.PresetOps) + 1), Seq: len(f.env.PresetOps) + 1, Name: name, Key: key, State: "failed", Result: result, At: t0})
}

const throttledText = "yumdrake-throttled: operation error EC2: StopInstances, api error RequestLimitExceeded"

// After the backoff the live state is read again: a change that went through anyway is not made twice.
func TestAThrottledStopThatWentThroughAfterAllIsNotCalledAgain(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.failNext["ec2:StopInstances"] = []error{refusal(503, "RequestLimitExceeded")}
	f.aws.onCall = func(api string) {
		if api == "ec2:DescribeInstances" && f.aws.called("ec2:StopInstances") > 0 {
			f.aws.mu.Lock()
			f.aws.find("i-1").state, f.aws.find("i-1").target = "stopped", "stopped"
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("stop"), "succeeded")
	if f.aws.called("ec2:StopInstances") != 1 {
		t.Errorf("StopInstances called %d times, want 1", f.aws.called("ec2:StopInstances"))
	}
}

// A key an earlier attempt recorded as throttled is walked past, up to 49 earlier tries.
func TestKeysThatEarlierAttemptsRecordedAsThrottledAreWalkedPast(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.presetFailed("stop-instances", "stop-instances:5001", throttledText)
	for try := 2; try < 50; try++ {
		f.presetFailed("stop-instances", fmt.Sprintf("stop-instances:5001:throttle-%d", try), throttledText)
	}
	f.want(f.run("stop"), "succeeded")
	if f.aws.called("ec2:StopInstances") != 1 {
		t.Errorf("StopInstances called %d times, want 1", f.aws.called("ec2:StopInstances"))
	}
}

// A key an earlier attempt recorded as refused ends the leg failed and is never sent again.
func TestAKeyAnEarlierAttemptRecordedAsRefusedIsNotSentAgain(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.presetFailed("stop-instances", "stop-instances:5001", "operation error EC2: StopInstances, api error UnauthorizedOperation")
	out := f.run("stop")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "refused") || f.aws.called("ec2:StopInstances") != 0 {
		t.Errorf("outcome %q, calls %v", out.FailureShort, f.aws.calls)
	}
}

// A cancel requested while a throttled change waits ends the leg cancelled when nothing was changed.
func TestACancelDuringTheBackoffEndsCancelledWhenNothingWasChanged(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.failAlways["ec2:StopInstances"] = refusal(503, "RequestLimitExceeded")
	f.aws.onCall = func(api string) {
		if api == "ec2:StopInstances" {
			f.env.SetCancel(true)
		}
	}
	f.want(f.run("stop"), "cancelled")
	if f.aws.called("ec2:StopInstances") != 1 {
		t.Errorf("StopInstances called %d times, want 1", f.aws.called("ec2:StopInstances"))
	}
}

// The last throttled try may have been applied by the SDK's own retries: one more read decides.
func TestAChangeThrottledPastTheTimeoutIsReadOnceMoreBeforeItFails(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.failAlways["ec2:StopInstances"] = refusal(503, "RequestLimitExceeded")
	f.aws.onCall = func(api string) {
		if api == "ec2:DescribeInstances" && f.clock.Now().After(t0.Add(10*time.Minute)) {
			f.aws.mu.Lock()
			f.aws.find("i-1").state, f.aws.find("i-1").target = "stopped", "stopped"
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("stop"), "succeeded")
}

func TestAChangeThrottledPastTheTimeoutWhoseFinalReadFailsEndsUnknown(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.failAlways["ec2:StopInstances"] = refusal(503, "RequestLimitExceeded")
	f.aws.onCall = func(api string) {
		if api == "ec2:StopInstances" && f.clock.Now().After(t0.Add(10*time.Minute)) { // the call that finds the leg out of time
			f.aws.mu.Lock()
			f.aws.failAlways["ec2:DescribeInstances"] = errDropped
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("stop"), "unknown")
}

// An earlier attempt recorded an operation, so a cancel during the backoff cannot claim nothing was changed.
func TestACancelDuringTheBackoffIsNotCancelledWhenAnEarlierAttemptRecordedAnOperation(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.presetOp("stop-instances", "stop-instances:5001", "intended")
	f.env.Attempt = 2
	f.aws.failNext["ec2:StopInstances"] = []error{refusal(503, "RequestLimitExceeded")}
	f.aws.onCall = func(api string) {
		if api == "ec2:StopInstances" {
			f.env.SetCancel(true)
		}
	}
	f.want(f.run("stop"), "succeeded")
}

// Only the read made after the deadline shows the change in place: it decides, not the throttle.
func TestAChangeThrottledPastTheTimeoutSucceedsWhenOnlyTheFinalReadShowsItInPlace(t *testing.T) {
	f := newFixture(t)
	f.aws.add("i-1", "running")
	f.aws.failAlways["ec2:StopInstances"] = refusal(503, "RequestLimitExceeded")
	appliedLate := false
	f.aws.onCall = func(api string) {
		switch {
		case api == "ec2:StopInstances" && f.clock.Now().Sub(t0) > 10*time.Minute: // the try that finds the leg out of time
			appliedLate = true
		case api == "ec2:DescribeInstances" && appliedLate:
			f.aws.mu.Lock()
			f.aws.find("i-1").state = "stopped"
			f.aws.mu.Unlock()
		}
	}
	f.want(f.run("stop"), "succeeded")
}
