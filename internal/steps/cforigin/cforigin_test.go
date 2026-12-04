package cforigin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront/types"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/steps/cforigin/cforigintest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	envAccount     = "111122223333"
	cfAccount      = "666677778888"
	distribution   = "arn:aws:cloudfront::" + cfAccount + ":distribution/E1"
	runNumber      = 77
	changedMessage = "the distribution changed since the run was planned"
)

// clock is a virtual clock: Sleep moves time forward and records the wait.
type clock struct {
	now    time.Time
	sleeps []time.Duration
}

func (c *clock) Now() time.Time { return c.now }
func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

type fixture struct {
	t        *testing.T
	cf       *cforigintest.Fake
	env      *runnertest.Env
	clock    *clock
	original *types.DistributionConfig // the configuration as the distribution held it first
	plan     manifest.StepPlan
	restore  bool
	// others are the steps of other services in the manifest.
	others  []manifest.Service
	service string
	asked   []string
	timeout time.Duration
	// adjust, when set, changes the Deps before the executor is built (a test
	// of the real SDK client sets Options and clears API).
	adjust func(*Deps)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, cf: cforigintest.New(), env: &runnertest.Env{Attempt: 1}, clock: &clock{now: time.Unix(1_700_000_000, 0)}}
	f.original = cforigintest.SampleConfig()
	f.cf.Add("E1", f.original)
	f.plan = manifest.StepPlan{Name: "switch", Use: "cf-origin", Distribution: distribution, CFOrigin: &manifest.PlannedOrigin{
		Behaviour: "/app/*", Now: "blue", Target: "green", ETag: f.cf.ETag("E1"), Origins: []string{"blue", "green"},
	}}
	return f
}

// newRestoreFixture is a run that switched /app/* from blue to green, and a
// restore of it planned now.
func newRestoreFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.cf.Set("E1", "/app/*", "green")
	f.restore = true
	f.plan = manifest.StepPlan{Name: "restore-cf-origin-switch", Use: "restore-cf-origin", Distribution: distribution, RestoreCFOrigin: &manifest.RestoreCFOrigin{
		SourceRun: 40, SourceStep: "switch", Behaviour: "/app/*", BackTo: "blue", SetOrigin: "green", ETag: f.cf.ETag("E1"), Now: "green",
	}}
	return f
}

func (f *fixture) deps() Deps {
	d := f.baseDeps()
	if f.adjust != nil {
		f.adjust(&d)
	}
	return d
}

func (f *fixture) baseDeps() Deps {
	return Deps{
		AWS: func(_ context.Context, account, region, session string) (aws.Config, error) {
			f.asked = append(f.asked, account+" "+region)
			if !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("session %q", session)
			}
			return aws.Config{AppID: account, Region: region}, nil
		},
		API:            func(aws.Config) API { return f.cf },
		Clock:          f.clock,
		PollEvery:      5 * time.Second,
		DefaultTimeout: 10 * time.Minute,
	}
}

func (f *fixture) run(legID int64) queue.Outcome {
	f.t.Helper()
	service := f.service
	if service == "" {
		service = "web"
	}
	services := append([]manifest.Service{{Name: service, Group: "g", Steps: []manifest.StepPlan{f.plan}}}, f.others...)
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runNumber, AWSAccount: envAccount, Services: services})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runNumber, Kind: "step", Service: service, Attempt: f.env.Attempt},
		Run:  store.Run{ID: runNumber, AWSAccount: envAccount, Manifest: raw},
		Step: &store.RunStep{Name: f.plan.Name, Use: f.plan.Use, Timeout: f.timeout},
	}
	if f.restore {
		return NewRestore(f.deps()).Execute(context.Background(), f.env, task)
	}
	return New(f.deps()).Execute(context.Background(), f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) noRawText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.log(); strings.Contains(all, "secret detail") {
		f.t.Errorf("an AWS message leaked:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

// onlyChanged says the distribution holds the original configuration with the
// target origin of one behaviour changed and nothing else, byte for byte.
func (f *fixture) onlyChanged(behaviour, origin string) {
	f.t.Helper()
	want := cforigintest.Bytes(cforigintest.WithTarget(f.original, behaviour, origin))
	if got := cforigintest.Bytes(f.cf.Config("E1")); got != want {
		f.t.Errorf("the configuration differs from the original in more than the target of %q:\n got %s\nwant %s", behaviour, got, want)
	}
}

func (f *fixture) result(out queue.Outcome) Result {
	f.t.Helper()
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil {
		f.t.Fatalf("result %s: %v", out.Result, err)
	}
	return res
}

// --- Review focus 1: only the one target origin changes ----------------------

func TestOnlyTheTargetOfTheOneBehaviourChangesAndTheRestIsSentBackAsRead(t *testing.T) {
	for behaviour, now := range map[string]string{"/app/*": "blue", "/api/*": "blue", "default": "blue"} {
		t.Run(behaviour, func(t *testing.T) {
			f := newFixture(t)
			f.plan.CFOrigin.Behaviour, f.plan.CFOrigin.Now = behaviour, now
			f.cf.PollsToDeploy = 2
			out := f.run(1)
			f.want(out, "succeeded")
			f.onlyChanged(behaviour, "green")
			if got := f.cf.Target("E1", behaviour); got != "green" {
				t.Errorf("target = %q", got)
			}
			// the other behaviours still use their own origins
			for _, other := range []string{"default", "/app/*", "/api/*"} {
				if other != behaviour && f.cf.Target("E1", other) != "blue" {
					t.Errorf("behaviour %q was changed", other)
				}
			}
		})
	}
}

func TestTheUpdateCarriesTheVersionTheStepWasPlannedAgainst(t *testing.T) {
	f := newFixture(t)
	pinned := f.plan.CFOrigin.ETag
	f.want(f.run(1), "succeeded")
	if got := f.cf.Calls(); !contains(got, "Update E1 "+pinned) {
		t.Errorf("calls = %v, want an update carrying %s", got, pinned)
	}
	if f.cf.Count("Update") != 1 {
		t.Errorf("updates = %d", f.cf.Count("Update"))
	}
}

func TestItWaitsUntilTheDistributionIsDeployedAndReportsTheSwitch(t *testing.T) {
	f := newFixture(t)
	f.cf.PollsToDeploy = 2
	out := f.run(1)
	f.want(out, "succeeded")
	if f.cf.Count("Status") != 3 || len(f.clock.sleeps) != 2 || f.clock.sleeps[0] != 5*time.Second {
		t.Errorf("status reads = %d, waits = %v", f.cf.Count("Status"), f.clock.sleeps)
	}
	res := f.result(out)
	if res.Distribution != distribution || res.Behaviour != "/app/*" || res.From != "blue" || res.To != "green" || !res.Changed || res.ETag != f.cf.ETag("E1") {
		t.Errorf("result = %+v", res)
	}
}

func TestTheAccountAndRegionAreTheDistributionsOwn(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(1), "succeeded")
	if len(f.asked) != 1 || f.asked[0] != cfAccount+" us-east-1" {
		t.Errorf("credentials asked for %v, want the ARN's account in us-east-1", f.asked)
	}
}

func TestTheRecordedIntentSaysWhatWasSwitchedAndTheVersionSent(t *testing.T) {
	f := newFixture(t)
	pinned := f.plan.CFOrigin.ETag
	f.want(f.run(1), "succeeded")
	ops := f.env.OpsSnapshot()
	if len(ops) != 1 || ops[0].Name != engine.OriginOperations[0] {
		t.Fatalf("ops = %+v, want one %q (the engine reads that name)", ops, engine.OriginOperations[0])
	}
	var intent map[string]string
	if err := json.Unmarshal(ops[0].Intent, &intent); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"distribution": distribution, "behaviour": "/app/*", "from": "blue", "to": "green", "if_match": pinned}
	for key, value := range want {
		if intent[key] != value {
			t.Errorf("intent %s = %q, want %q", key, intent[key], value)
		}
	}
}

// --- the plan is the pin ----------------------------------------------------

func TestAConfigurationChangedSincethePlanIsRefusedWithoutAnUpdate(t *testing.T) {
	f := newFixture(t)
	f.cf.Touch("E1") // somebody edited the distribution after the plan
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedMessage {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if f.cf.Count("Update") != 0 {
		t.Error("an update was sent against a changed configuration")
	}
	f.noRawText(out)
}

func TestABehaviourSwitchedBySomebodyElseSinceThePlanIsRefused(t *testing.T) {
	f := newFixture(t)
	f.cf.Set("E1", "/app/*", "yellow")
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedMessage || f.cf.Count("Update") != 0 {
		t.Errorf("failure = %q, updates %d", out.FailureShort, f.cf.Count("Update"))
	}
}

func TestAChangeBetweenTheReadAndTheUpdateIsRefusedByTheVersion(t *testing.T) {
	f := newFixture(t)
	f.cf.BeforeUpdate = func(c *cforigintest.Fake, id string) { c.Touch(id) }
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedMessage {
		t.Errorf("failure = %q", out.FailureShort)
	}
	f.noRawText(out)
	if f.cf.Target("E1", "/app/*") != "blue" {
		t.Error("the update overwrote somebody else's change")
	}
}

// The plan saw blue; somebody has since switched it to the very origin this step
// wants. The configuration is not what the run was planned against, so it is refused.
func TestABehaviourSwitchedToTheSameTargetBySomebodyElseIsStillRefused(t *testing.T) {
	f := newFixture(t)
	f.cf.Set("E1", "/app/*", "green")
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedMessage {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestWhenTheBehaviourAlreadyUsesTheOriginNothingIsChanged(t *testing.T) {
	f := newFixture(t)
	f.cf.Set("E1", "/app/*", "green") // already switched; the plan saw it so
	f.plan.CFOrigin = &manifest.PlannedOrigin{Behaviour: "/app/*", Now: "green", Target: "green", ETag: f.cf.ETag("E1"), Unchanged: true}
	out := f.run(1)
	f.want(out, "succeeded")
	if f.cf.Count("Update") != 0 || f.cf.Count("Status") != 0 {
		t.Errorf("calls = %v", f.cf.Calls())
	}
	if res := f.result(out); res.Changed || res.ETag != "" {
		t.Errorf("result = %+v", res)
	}
	if len(f.env.OpsSnapshot()) != 0 {
		t.Error("an operation was recorded for no change")
	}
}

func TestAnOriginThatWentAwaySincethePlanFailsTheStep(t *testing.T) {
	f := newFixture(t)
	config := f.cf.Config("E1")
	config.Origins.Items = config.Origins.Items[:1] // green is gone
	f.cf.Add("E1", config)
	f.plan.CFOrigin.ETag = f.cf.ETag("E1")
	out := f.run(1)
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, `origin "green"`) || f.cf.Count("Update") != 0 {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestAnUnreadablePlanOrOneWithoutThePinFailsTheStep(t *testing.T) {
	f := newFixture(t)
	f.plan.Unreadable = true
	f.want(f.run(1), "failed")
	g := newFixture(t)
	g.plan.CFOrigin = nil
	g.want(g.run(1), "failed")
	if g.cf.Count("Get") != 0 || g.cf.Count("Update") != 0 {
		t.Errorf("calls = %v", g.cf.Calls())
	}
}

func TestACancelBeforeAnythingIsChangedEndsTheStepCancelled(t *testing.T) {
	f := newFixture(t)
	f.env.Cancel = true
	f.want(f.run(1), "cancelled")
	if f.cf.Count("Update") != 0 {
		t.Error("an update was sent after a cancel")
	}
}

// --- unknown outcomes (review focus 2: the pinned version guards the resend) --

func TestAnUnansweredUpdateThatWentThroughContinuesToWaiting(t *testing.T) {
	f := newFixture(t)
	f.cf.DropReplies = 1
	out := f.run(1)
	f.want(out, "succeeded")
	f.onlyChanged("/app/*", "green")
	if f.cf.Count("Update") != 1 {
		t.Errorf("updates = %d, want the one that went through", f.cf.Count("Update"))
	}
	// The version read afterwards may hold somebody else's edit too: it is not recorded for siblings.
	if res := f.result(out); !res.Changed || res.ETag != "" {
		t.Errorf("result = %+v, want a change with no version recorded", res)
	}
}

// The answer to the first step's update was lost and somebody edited the
// distribution after it: a later step must not take that version as the first step's.
func TestAStepAfterALostAnswerAndAForeignEditIsRefused(t *testing.T) {
	first := newFixture(t)
	first.cf.DropReplies = 1
	first.env.AfterDo = func(*runnertest.Env) { first.cf.Touch("E1") } // somebody edits it before the step looks again
	firstOut := first.run(1)
	first.want(firstOut, "succeeded")

	second := newFixture(t)
	second.cf = first.cf
	second.plan = manifest.StepPlan{Name: "switch-default", Use: "cf-origin", Distribution: distribution, CFOrigin: &manifest.PlannedOrigin{
		Behaviour: "default", Now: "blue", Target: "green", ETag: first.plan.CFOrigin.ETag,
	}}
	second.others = []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{first.plan}}}
	second.service = "docs"
	second.env.LegResults = map[string][]byte{"switch/web": firstOut.Result}
	out := second.run(2)
	second.want(out, "failed")
	if out.FailureShort != changedMessage || second.cf.Count("Update") != 1 {
		t.Errorf("failure = %q, updates %d", out.FailureShort, second.cf.Count("Update"))
	}
}

func TestAnUnansweredUpdateThatDidNotGoThroughIsSentOnceMoreWithThePinnedVersion(t *testing.T) {
	f := newFixture(t)
	pinned := f.plan.CFOrigin.ETag
	f.cf.UpdateErrs = []error{cforigintest.ErrDropped}
	out := f.run(1)
	f.want(out, "succeeded")
	f.onlyChanged("/app/*", "green")
	updates := 0
	for _, call := range f.cf.Calls() {
		if strings.HasPrefix(call, "Update ") {
			updates++
			if call != "Update E1 "+pinned {
				t.Errorf("call %q does not carry the pinned version %s", call, pinned)
			}
		}
	}
	if updates != 2 {
		t.Errorf("updates = %d, want 2", updates)
	}
}

func TestAnUnansweredUpdateIsNotSentAgainWhenTheVersionChangedMeanwhile(t *testing.T) {
	f := newFixture(t)
	f.cf.UpdateErrs = []error{cforigintest.ErrDropped}
	f.cf.BeforeUpdate = func(c *cforigintest.Fake, id string) { c.Touch(id); c.BeforeUpdate = nil }
	out := f.run(1)
	f.want(out, "unknown")
	f.noRawText(out)
	if f.cf.Count("Update") != 1 {
		t.Errorf("updates = %d, want 1", f.cf.Count("Update"))
	}
}

func TestAnUnansweredUpdateIsUnknownWhenTheBehaviourUsesAnotherOrigin(t *testing.T) {
	f := newFixture(t)
	f.cf.UpdateErrs = []error{cforigintest.ErrDropped}
	f.cf.BeforeUpdate = func(c *cforigintest.Fake, id string) { c.Set(id, "/app/*", "yellow"); c.BeforeUpdate = nil }
	f.want(f.run(1), "unknown")
	if f.cf.Count("Update") != 1 {
		t.Errorf("updates = %d, want 1", f.cf.Count("Update"))
	}
}

func TestTwoUnansweredUpdatesThatDidNotGoThroughEndUnknownWithoutAThird(t *testing.T) {
	f := newFixture(t)
	f.cf.UpdateErrs = []error{cforigintest.ErrDropped, cforigintest.ErrDropped, cforigintest.ErrDropped}
	out := f.run(1)
	f.want(out, "unknown")
	if f.cf.Count("Update") != 2 {
		t.Errorf("updates = %d, want 2", f.cf.Count("Update"))
	}
}

// A restart finds the update intended and unrecorded.
func intendedUpdate(f *fixture, key string, ifMatch string) store.Op {
	raw, _ := json.Marshal(map[string]string{"distribution": distribution, "behaviour": "/app/*", "from": "blue", "to": "green", "if_match": ifMatch})
	return store.Op{Name: engine.OriginOperations[0], Key: key, Intent: raw, State: "intended"}
}

func TestARestartFindsTheUpdateAppliedAndGoesStraightToWaiting(t *testing.T) {
	f := newFixture(t)
	pinned := f.plan.CFOrigin.ETag
	f.env.PresetOps = []store.Op{intendedUpdate(f, "update-origin:1", pinned)}
	f.cf.Set("E1", "/app/*", "green") // what the first attempt's call did
	f.env.Attempt = 2
	f.want(f.run(1), "succeeded")
	if f.cf.Count("Update") != 0 {
		t.Error("the update was sent again after it had gone through")
	}
}

func TestARestartFindsTheUpdateNotAppliedAndSendsItOnceWithThePinnedVersion(t *testing.T) {
	f := newFixture(t)
	pinned := f.plan.CFOrigin.ETag
	f.env.PresetOps = []store.Op{intendedUpdate(f, "update-origin:1", pinned)}
	f.env.Attempt = 2
	f.want(f.run(1), "succeeded")
	f.onlyChanged("/app/*", "green")
	if !contains(f.cf.Calls(), "Update E1 "+pinned) || f.cf.Count("Update") != 1 {
		t.Errorf("calls = %v", f.cf.Calls())
	}
}

func TestARestartAfterTheOneResendEndsUnknownWhenItIsStillNotApplied(t *testing.T) {
	f := newFixture(t)
	pinned := f.plan.CFOrigin.ETag
	f.env.PresetOps = []store.Op{intendedUpdate(f, "update-origin:1", pinned), intendedUpdate(f, "update-origin:1:resend", pinned)}
	f.env.Attempt = 3
	f.want(f.run(1), "unknown")
	if f.cf.Count("Update") != 0 {
		t.Error("a third update was sent")
	}
}

func TestARestartWithTheVersionChangedSinceTheIntendedUpdateEndsUnknown(t *testing.T) {
	f := newFixture(t)
	f.env.PresetOps = []store.Op{intendedUpdate(f, "update-origin:1", f.plan.CFOrigin.ETag)}
	f.cf.Touch("E1")
	f.env.Attempt = 2
	f.want(f.run(1), "unknown")
	if f.cf.Count("Update") != 0 {
		t.Error("an update was sent against a changed version")
	}
}

// The update was done and recorded; the leg stopped while waiting. The version
// moved because of the leg's own update, so it is not "changed since the plan".
func TestARestartAfterARecordedUpdateOnlyWaits(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(1), "succeeded")
	f.cf.PollsToDeploy = 1
	f.cf.Set("E1", "/app/*", "green") // makes it InProgress again, as a fresh update would
	f.env.Attempt = 2
	out := f.run(1)
	f.want(out, "succeeded")
	if f.cf.Count("Update") != 1 {
		t.Errorf("updates = %d, want only the first attempt's", f.cf.Count("Update"))
	}
}

func TestARefusedUpdateFailsWithTheCodeAndWithoutTheAwsMessageAndIsNotRepeated(t *testing.T) {
	f := newFixture(t)
	f.cf.UpdateErrs = []error{cforigintest.Refusal(403)}
	out := f.run(1)
	f.want(out, "failed")
	f.noRawText(out)
	f.env.Attempt = 2
	out = f.run(1)
	f.want(out, "failed")
	if f.cf.Count("Update") != 1 {
		t.Errorf("updates = %d, a refused update must not be repeated", f.cf.Count("Update"))
	}
}

func TestADistributionThatDoesNotDeployFailsAtTheTimeoutAndSaysTheSwitchWasMade(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	f.cf.PollsToDeploy = 1000
	out := f.run(1)
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "did not finish deploying within 1m0s") || !strings.Contains(out.FailureDetail, "was switched") {
		t.Errorf("failure = %q / %q", out.FailureShort, out.FailureDetail)
	}
	f.onlyChanged("/app/*", "green")
}

func TestACancelWhileWaitingEndsCancelledAndSaysTheSwitchStays(t *testing.T) {
	f := newFixture(t)
	f.cf.PollsToDeploy = 1000
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	out := f.run(1)
	f.want(out, "cancelled")
	if !strings.Contains(out.FailureDetail, "already made") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
}

// --- review focus 4: two steps on one distribution ---------------------------

func TestASecondStepSeesTheFirstStepsNewVersion(t *testing.T) {
	first := newFixture(t)
	firstOut := first.run(1)
	first.want(firstOut, "succeeded")

	// The second step was planned against the same version as the first.
	second := newFixture(t)
	second.cf, second.original = first.cf, first.original
	second.plan = manifest.StepPlan{Name: "switch-default", Use: "cf-origin", Distribution: distribution, CFOrigin: &manifest.PlannedOrigin{
		Behaviour: "default", Now: "blue", Target: "green", ETag: first.plan.CFOrigin.ETag,
	}}
	second.others = []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{first.plan}}}
	second.service = "docs" // another service, so that this is not the first step's own entry
	second.env.LegResults = map[string][]byte{"switch/web": firstOut.Result}
	out := second.run(2)
	second.want(out, "succeeded")

	want := cforigintest.WithTarget(cforigintest.WithTarget(first.original, "/app/*", "green"), "default", "green")
	if got := cforigintest.Bytes(first.cf.Config("E1")); got != cforigintest.Bytes(want) {
		t.Errorf("configuration = %s\nwant %s", got, cforigintest.Bytes(want))
	}
}

func TestASecondStepAfterSomebodyElsesChangeIsStillRefused(t *testing.T) {
	first := newFixture(t)
	firstOut := first.run(1)
	first.want(firstOut, "succeeded")
	first.cf.Touch("E1") // somebody else edits it after the first step

	second := newFixture(t)
	second.cf = first.cf
	second.plan = manifest.StepPlan{Name: "switch-default", Use: "cf-origin", Distribution: distribution, CFOrigin: &manifest.PlannedOrigin{
		Behaviour: "default", Now: "blue", Target: "green", ETag: first.plan.CFOrigin.ETag,
	}}
	second.others = []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{first.plan}}}
	second.service = "docs"
	second.env.LegResults = map[string][]byte{"switch/web": firstOut.Result}
	out := second.run(2)
	second.want(out, "failed")
	if out.FailureShort != changedMessage {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestAStepOnAnotherDistributionIsNotASibling(t *testing.T) {
	first := newFixture(t)
	firstOut := first.run(1)
	first.want(firstOut, "succeeded")

	second := newFixture(t)
	second.cf = first.cf
	second.plan = manifest.StepPlan{Name: "switch-default", Use: "cf-origin", Distribution: distribution, CFOrigin: &manifest.PlannedOrigin{
		Behaviour: "default", Now: "blue", Target: "green", ETag: first.plan.CFOrigin.ETag,
	}}
	other := first.plan
	other.Distribution = "arn:aws:cloudfront::" + cfAccount + ":distribution/E2"
	second.others = []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{other}}}
	second.service = "docs"
	second.env.LegResults = map[string][]byte{"switch/web": firstOut.Result}
	second.want(second.run(2), "failed")
}

// --- restore -----------------------------------------------------------------

func TestARestoreSwitchesOnlyTheTargetBackAndNothingElse(t *testing.T) {
	f := newRestoreFixture(t)
	pinned := f.plan.RestoreCFOrigin.ETag
	out := f.run(1)
	f.want(out, "succeeded")
	f.onlyChanged("/app/*", "blue")
	if !contains(f.cf.Calls(), "Update E1 "+pinned) {
		t.Errorf("calls = %v, want an update carrying %s", f.cf.Calls(), pinned)
	}
	res := f.result(out)
	if res.Behaviour != "/app/*" || res.From != "green" || res.To != "blue" || !res.Changed {
		t.Errorf("result = %+v", res)
	}
	ops := f.env.OpsSnapshot()
	if len(ops) != 1 || ops[0].Name != engine.OriginOperations[0] {
		t.Fatalf("ops = %+v", ops)
	}
	var intent map[string]string
	_ = json.Unmarshal(ops[0].Intent, &intent)
	if intent["from"] != "green" || intent["to"] != "blue" || intent["distribution"] != distribution {
		t.Errorf("intent = %v (a restore of the restore needs from and to as they were switched)", intent)
	}
}

// Review focus 3: a later switch by somebody else is never undone.
func TestARestoreLeavesABehaviourSomebodySwitchedSinceAndSaysSo(t *testing.T) {
	f := newRestoreFixture(t)
	f.cf.Set("E1", "/app/*", "yellow")
	out := f.run(1)
	f.want(out, "failed")
	want := `behaviour "/app/*" uses origin "yellow" now, not origin "green" that run #40 set: it was changed since, so it was left as it is`
	if out.FailureShort != want {
		t.Errorf("failure = %q, want %q", out.FailureShort, want)
	}
	if f.cf.Count("Update") != 0 || f.cf.Target("E1", "/app/*") != "yellow" {
		t.Error("the restore touched a behaviour somebody else switched")
	}
}

func TestARestoreOfABehaviourThatIsAlreadyBackChangesNothing(t *testing.T) {
	f := newRestoreFixture(t)
	f.cf.Set("E1", "/app/*", "blue")
	out := f.run(1)
	f.want(out, "succeeded")
	if f.cf.Count("Update") != 0 || f.result(out).Changed {
		t.Errorf("calls = %v", f.cf.Calls())
	}
}

func TestARestoreWithAConfigurationChangedSinceItsPlanIsRefused(t *testing.T) {
	f := newRestoreFixture(t)
	f.cf.Touch("E1")
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedMessage || f.cf.Count("Update") != 0 {
		t.Errorf("failure = %q, updates %d", out.FailureShort, f.cf.Count("Update"))
	}
}

func TestARestoreUpdateIsGuardedByTheVersionEvenAfterAnUnansweredCall(t *testing.T) {
	f := newRestoreFixture(t)
	pinned := f.plan.RestoreCFOrigin.ETag
	f.cf.UpdateErrs = []error{cforigintest.ErrDropped}
	f.want(f.run(1), "succeeded")
	for _, call := range f.cf.Calls() {
		if strings.HasPrefix(call, "Update ") && call != "Update E1 "+pinned {
			t.Errorf("call %q does not carry the pinned version", call)
		}
	}
	f.onlyChanged("/app/*", "blue")
}

func TestARestoreOfABehaviourThatIsGoneFailsTheStep(t *testing.T) {
	f := newRestoreFixture(t)
	f.plan.RestoreCFOrigin.Behaviour = "/gone/*"
	out := f.run(1)
	f.want(out, "failed")
	if f.cf.Count("Update") != 0 {
		t.Error("an update was sent")
	}
}

func TestTwoRestoresOfOneDistributionTakeTurnsOnTheVersion(t *testing.T) {
	// Run #40 switched /app/* and default to green; both are restored.
	f := newRestoreFixture(t)
	f.cf.Set("E1", "default", "green")
	f.plan.RestoreCFOrigin.ETag = f.cf.ETag("E1")
	second := manifest.StepPlan{Name: "restore-cf-origin-switch-default", Use: "restore-cf-origin", Distribution: distribution, RestoreCFOrigin: &manifest.RestoreCFOrigin{
		SourceRun: 40, SourceStep: "switch-default", Behaviour: "default", BackTo: "blue", SetOrigin: "green", ETag: f.cf.ETag("E1"),
	}}
	firstOut := f.run(1)
	f.want(firstOut, "succeeded")

	g := newRestoreFixture(t)
	g.cf, g.original = f.cf, f.original
	g.plan = second
	g.others = []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{f.plan}}}
	g.service = "docs"
	g.env.LegResults = map[string][]byte{f.plan.Name + "/web": firstOut.Result}
	g.want(g.run(2), "succeeded")
	if f.cf.Target("E1", "default") != "blue" || f.cf.Target("E1", "/app/*") != "blue" {
		t.Errorf("targets: default %q, /app/* %q", f.cf.Target("E1", "default"), f.cf.Target("E1", "/app/*"))
	}
}

// An origin group is a valid target of a behaviour: switching away from one and
// restoring it back must both work.
func TestABehaviourOnAnOriginGroupIsSwitchedToAnOriginAndRestoredToTheGroup(t *testing.T) {
	f := newFixture(t)
	cforigintest.WithOriginGroup(f.original, "og-blue")
	*cforigintest.TargetField(f.original, "/app/*") = aws.String("og-blue")
	f.cf.Add("E1", f.original)
	f.plan.CFOrigin.Now, f.plan.CFOrigin.ETag = "og-blue", f.cf.ETag("E1")
	f.want(f.run(1), "succeeded")
	f.onlyChanged("/app/*", "green")

	r := newRestoreFixture(t)
	cforigintest.WithOriginGroup(r.original, "og-blue")
	*cforigintest.TargetField(r.original, "/app/*") = aws.String("green")
	r.cf.Add("E1", r.original)
	r.plan.RestoreCFOrigin.BackTo, r.plan.RestoreCFOrigin.ETag = "og-blue", r.cf.ETag("E1")
	r.want(r.run(1), "succeeded")
	if got := cforigintest.TargetOf(r.cf.Config("E1"), "/app/*"); got != "og-blue" {
		t.Errorf("target after the restore = %q, want og-blue", got)
	}
}

func TestABehaviourCanBeSwitchedToAnOriginGroup(t *testing.T) {
	f := newFixture(t)
	cforigintest.WithOriginGroup(f.original, "og-blue")
	f.cf.Add("E1", f.original)
	f.plan.CFOrigin.Target, f.plan.CFOrigin.ETag = "og-blue", f.cf.ETag("E1")
	f.want(f.run(1), "succeeded")
	f.onlyChanged("/app/*", "og-blue")
}

// Two services of one step on one distribution (max_parallel: 1 makes them run
// one after the other): the later leg accepts the version the earlier leg left.
func TestTwoServicesOfOneStepOnOneDistributionSwitchOneAfterTheOther(t *testing.T) {
	first := newFixture(t) // service web: /app/* to green
	firstOut := first.run(1)
	first.want(firstOut, "succeeded")

	second := newFixture(t)
	second.cf, second.original = first.cf, first.original
	second.plan = manifest.StepPlan{Name: "switch", Use: "cf-origin", Distribution: distribution, CFOrigin: &manifest.PlannedOrigin{
		Behaviour: "default", Now: "blue", Target: "green", ETag: first.plan.CFOrigin.ETag,
	}}
	second.others = []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{first.plan}}}
	second.service = "docs"
	second.env.LegResults = map[string][]byte{"switch/web": firstOut.Result}
	second.want(second.run(2), "succeeded")

	want := cforigintest.WithTarget(cforigintest.WithTarget(first.original, "/app/*", "green"), "default", "green")
	if got := cforigintest.Bytes(first.cf.Config("E1")); got != cforigintest.Bytes(want) {
		t.Errorf("configuration = %s\nwant %s", got, cforigintest.Bytes(want))
	}
}
