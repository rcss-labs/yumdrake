package eventsrule

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const resumeTag = "yumdrake:resume"

func nightly(extra ...string) map[string]string {
	tags := map[string]string{"Role": "nightly-jobs"}
	for i := 0; i+1 < len(extra); i += 2 {
		tags[extra[i]] = extra[i+1]
	}
	return tags
}

// fixture runs the executor against the in-memory rules. The env is kept, so a
// second run is a later attempt of the same leg.
type fixture struct {
	t   *testing.T
	aws *fakeEvents
	env *runnertest.Env
	// bus is the bus of the plan; "" means the default one.
	bus string
	// planned are the rule names the plan pinned; nil means every rule of the
	// fake that is on the bus and not managed.
	planned    []string
	unreadable bool
	awsAsked   int
	// unsupported are what the plan listed as left alone for their state.
	unsupported []manifest.UnsupportedRule
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return &fixture{t: t, aws: newFakeEvents(), env: &runnertest.Env{Attempt: 1}}
}

func (f *fixture) run(do string) queue.Outcome {
	f.t.Helper()
	planned := f.planned
	if planned == nil {
		for _, rule := range f.aws.rules {
			if busOf(&rule.bus) == busOf(&f.bus) && rule.managedBy == "" && (rule.state == "ENABLED" || rule.state == "DISABLED") && rule.tags["Role"] == "nightly-jobs" {
				planned = append(planned, rule.name)
			}
		}
	}
	plan := manifest.StepPlan{Name: "the-step", Use: "events-rule", Do: do, Region: region, Tags: map[string]string{"Role": "nightly-jobs"}, Bus: busOf(&f.bus), Unreadable: f.unreadable, UnsupportedRules: f.unsupported}
	for _, name := range planned {
		plan.Rules = append(plan.Rules, manifest.PinnedRule{Name: name, State: "ENABLED"})
	}
	raw, err := json.Marshal(manifest.Manifest{ID: "manifest-1", RunID: runID, AWSAccount: account,
		Services: []manifest.Service{{Name: "cron", Steps: []manifest.StepPlan{plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "cron", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw},
		Step: &store.RunStep{Name: "the-step", Use: "events-rule"},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			f.awsAsked++
			if acct != account || r != region || !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			return aws.Config{}, nil
		},
		Clients: func(aws.Config) Clients { return Clients{Events: f.aws} },
	}
	return New(d).Execute(context.Background(), f.env, task)
}

// again runs the same leg once more as its next attempt.
func (f *fixture) again(do string) queue.Outcome {
	f.env.Attempt++
	return f.run(do)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s\ncalls: %v", out.State, out.FailureShort, out.FailureDetail, state, f.log(), f.aws.calls)
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) rule(name string) *fakeRule {
	f.t.Helper()
	rule := f.aws.byName(busOf(&f.bus), name)
	if rule == nil {
		f.t.Fatalf("no rule %q", name)
	}
	return rule
}

func (f *fixture) hasResume(name string) bool {
	_, ok := f.rule(name).tags[resumeTag]
	return ok
}

// indexOf is the position of the first call that starts with prefix, or -1.
func (f *fixture) indexOf(prefix string) int {
	return slices.IndexFunc(f.aws.calls, func(call string) bool { return strings.HasPrefix(call, prefix) })
}

func TestDisableTagsTheRuleBeforeItSwitchesItOffAndRecordsTheRun(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.add("", "nightly-b", "ENABLED", nightly())
	f.want(f.run("disable"), "succeeded")
	for _, name := range []string{"nightly-a", "nightly-b"} {
		if f.rule(name).state != "DISABLED" || f.rule(name).tags[resumeTag] != fmt.Sprint(runID) {
			t.Errorf("%s: state %s, tags %v", name, f.rule(name).state, f.rule(name).tags)
		}
		tagged, disabled := f.indexOf("events:TagResource bus=default "+name), f.indexOf("events:DisableRule bus=default "+name)
		if tagged < 0 || disabled < 0 || tagged > disabled {
			t.Errorf("%s: the tag (call %d) must come before the disable (call %d): %v", name, tagged, disabled, f.aws.calls)
		}
	}
	if f.rule("nightly-a").tags["Role"] != "nightly-jobs" {
		t.Error("the selector's own tags must stay")
	}
}

// Review focus 1: a rule someone switched off on purpose is never switched on later.
func TestARuleThatWasAlreadyDisabledGetsNoTagAndEnableLeavesItOff(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "on", "ENABLED", nightly())
	f.aws.add("", "off-on-purpose", "DISABLED", nightly())
	f.want(f.run("disable"), "succeeded")
	if f.hasResume("off-on-purpose") || f.aws.count("events:TagResource bus=default off-on-purpose") != 0 || f.aws.count("events:DisableRule bus=default off-on-purpose") != 0 {
		t.Errorf("the already disabled rule was touched: %v", f.aws.calls)
	}
	if !f.hasResume("on") {
		t.Fatal("the rule Yumdrake disabled carries no record")
	}

	f.aws.calls = nil
	f.want(f.run("enable"), "succeeded")
	if f.rule("on").state != "ENABLED" || f.hasResume("on") {
		t.Errorf("on: state %s, tags %v", f.rule("on").state, f.rule("on").tags)
	}
	if f.rule("off-on-purpose").state != "DISABLED" || f.aws.count("events:EnableRule bus=default off-on-purpose") != 0 {
		t.Errorf("enable switched on a rule Yumdrake never disabled: %v", f.aws.calls)
	}
	if !strings.Contains(f.log(), "off-on-purpose is disabled but was not disabled by Yumdrake; left as it is") {
		t.Errorf("the log does not say why the rule was left:\n%s", f.log())
	}
}

func TestEnableSwitchesOnBeforeItRemovesTheTag(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "DISABLED", nightly(resumeTag, "7"))
	f.want(f.run("enable"), "succeeded")
	enabled, untagged := f.indexOf("events:EnableRule bus=default nightly-a"), f.indexOf("events:UntagResource bus=default nightly-a")
	if enabled < 0 || untagged < 0 || enabled > untagged {
		t.Errorf("the enable (call %d) must come before the tag removal (call %d): %v", enabled, untagged, f.aws.calls)
	}
	if f.rule("nightly-a").state != "ENABLED" || f.hasResume("nightly-a") || f.rule("nightly-a").tags["Role"] != "nightly-jobs" {
		t.Errorf("rule = %+v", f.rule("nightly-a"))
	}
}

func TestNothingToDoIsASuccessWithoutChanges(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "running", "ENABLED", nightly())
	f.want(f.run("enable"), "succeeded")
	g := newFixture(t)
	g.aws.add("", "stopped-by-us", "DISABLED", nightly(resumeTag, "7"))
	g.want(g.run("disable"), "succeeded")
	if f.aws.changeCalls() != 0 || g.aws.changeCalls() != 0 {
		t.Errorf("changes were made: %v %v", f.aws.calls, g.aws.calls)
	}
}

// Review focus 2.
func TestADisableInterruptedBetweenTagAndSwitchOffIsFinishedByTheNextAttemptWithTheRecordKept(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.failNext["events:DisableRule nightly-a"] = []error{errDropped}
	out := f.run("disable")
	f.want(out, "unknown")
	if !f.hasResume("nightly-a") || f.rule("nightly-a").state != "ENABLED" {
		t.Fatalf("after the interruption: %+v", f.rule("nightly-a"))
	}
	f.want(f.again("disable"), "succeeded")
	if f.rule("nightly-a").state != "DISABLED" || !f.hasResume("nightly-a") {
		t.Errorf("after the second attempt: %+v", f.rule("nightly-a"))
	}
	f.want(f.again("enable"), "succeeded")
	if f.rule("nightly-a").state != "ENABLED" || f.hasResume("nightly-a") {
		t.Errorf("after enable: %+v", f.rule("nightly-a"))
	}
}

func TestADisableWhoseReplyWasLostButWentThroughIsNotCalledAgain(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.failNext["events:DisableRule nightly-a"] = nil
	f.aws.applyThenErr["events:DisableRule nightly-a"] = errDropped
	f.want(f.run("disable"), "unknown")
	delete(f.aws.applyThenErr, "events:DisableRule nightly-a")
	f.want(f.again("disable"), "succeeded")
	if n := f.aws.count("events:DisableRule"); n != 1 {
		t.Errorf("DisableRule was called %d times, want 1: %v", n, f.aws.calls)
	}
	if f.rule("nightly-a").state != "DISABLED" || !f.hasResume("nightly-a") {
		t.Errorf("rule = %+v", f.rule("nightly-a"))
	}
}

func TestAnInterruptedTagWriteIsRepeatedBeforeTheSwitchOff(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.failNext["events:TagResource nightly-a"] = []error{errDropped}
	f.want(f.run("disable"), "unknown")
	if f.rule("nightly-a").state != "ENABLED" || f.aws.count("events:DisableRule") != 0 {
		t.Fatalf("the rule was switched off without a record: %v", f.aws.calls)
	}
	f.want(f.again("disable"), "succeeded")
	if f.rule("nightly-a").state != "DISABLED" || !f.hasResume("nightly-a") {
		t.Errorf("rule = %+v", f.rule("nightly-a"))
	}
}

func TestAnEnableInterruptedBetweenSwitchOnAndTagRemovalKeepsTheRecordUntilTheNextAttemptRemovesIt(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "DISABLED", nightly(resumeTag, "7"))
	f.aws.failNext["events:UntagResource nightly-a"] = []error{errDropped}
	f.want(f.run("enable"), "unknown")
	if f.rule("nightly-a").state != "ENABLED" || !f.hasResume("nightly-a") {
		t.Fatalf("after the interruption: %+v", f.rule("nightly-a"))
	}
	f.want(f.again("enable"), "succeeded")
	if f.hasResume("nightly-a") || f.aws.count("events:EnableRule") != 1 {
		t.Errorf("tag %v, EnableRule calls %d", f.rule("nightly-a").tags, f.aws.count("events:EnableRule"))
	}
}

func TestAnEnableThatWasInterruptedBeforeTheCallIsRepeated(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "DISABLED", nightly(resumeTag, "7"))
	f.aws.failNext["events:EnableRule nightly-a"] = []error{errDropped}
	f.want(f.run("enable"), "unknown")
	if f.rule("nightly-a").state != "DISABLED" || !f.hasResume("nightly-a") {
		t.Fatalf("the record must stay while the rule is off: %+v", f.rule("nightly-a"))
	}
	f.want(f.again("enable"), "succeeded")
	if f.rule("nightly-a").state != "ENABLED" || f.hasResume("nightly-a") {
		t.Errorf("rule = %+v", f.rule("nightly-a"))
	}
}

func TestARuleLeftEnabledWithTheTagByAnEarlierInterruptionIsSwitchedOff(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly(resumeTag, "7"))
	f.want(f.run("disable"), "succeeded")
	if f.rule("nightly-a").state != "DISABLED" || !f.hasResume("nightly-a") {
		t.Errorf("rule = %+v", f.rule("nightly-a"))
	}
}

func TestAThrottledChangeFailsTheLegAndCheckAgainAsksForItAgain(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.failNext["events:DisableRule nightly-a"] = []error{refusal(400, "ThrottlingException")}
	out := f.run("disable")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "ThrottlingException") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	f.want(f.again("disable"), "succeeded")
	if f.rule("nightly-a").state != "DISABLED" {
		t.Errorf("rule = %+v", f.rule("nightly-a"))
	}
}

func TestARefusedChangeFailsWithTheCodeAndIsNotRepeated(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.failNext["events:DisableRule nightly-a"] = []error{refusal(403, "AccessDeniedException")}
	out := f.run("disable")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "AccessDeniedException on events:DisableRule") || strings.Contains(out.FailureShort+out.FailureDetail+f.log(), "secret detail") {
		t.Errorf("outcome %q / %q\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
	f.want(f.again("disable"), "failed")
	if n := f.aws.count("events:DisableRule"); n != 1 {
		t.Errorf("a refused change was repeated: %d calls", n)
	}
}

// Review focus 3.
func TestAManagedRuleThatMatchesTheTagsIsNeverChanged(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "mine", "ENABLED", nightly())
	managed := f.aws.add("", "aws-managed", "ENABLED", nightly(resumeTag, "7"))
	managed.managedBy = "events.amazonaws.com"
	f.want(f.run("disable"), "succeeded")
	f.want(f.run("enable"), "succeeded")
	for _, call := range f.aws.calls {
		if strings.Contains(call, "aws-managed") && !strings.HasPrefix(call, "events:ListTagsForResource") {
			t.Errorf("the managed rule was called: %q", call)
		}
	}
	if managed.state != "ENABLED" || managed.tags[resumeTag] != "7" {
		t.Errorf("managed = %+v", managed)
	}
}

// Review focus 4.
func TestAChangedSetOfRulesFailsBeforeAnythingIsChanged(t *testing.T) {
	cases := []struct {
		name    string
		planned []string
		short   string
	}{
		{"a rule was removed since planning", []string{"a", "b", "gone"}, "the rules changed since planning: 2 found, 3 planned"},
		{"a rule appeared since planning", []string{"a"}, "the rules changed since planning: 2 found, 1 planned"},
		{"a rule was swapped for another", []string{"a", "c"}, "the rules changed since planning: 2 found, 2 planned"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.aws.add("", "a", "ENABLED", nightly())
			f.aws.add("", "b", "ENABLED", nightly())
			f.planned = tc.planned
			out := f.run("disable")
			f.want(out, "failed")
			if out.FailureShort != tc.short || f.aws.changeCalls() != 0 {
				t.Errorf("%q, calls %v", out.FailureShort, f.aws.calls)
			}
		})
	}
}

// Review focus 5.
func TestACustomBusIsNamedInEveryCallAndTheSameNameOnTheDefaultBusIsUntouched(t *testing.T) {
	f := newFixture(t)
	f.bus = "custom-bus"
	f.aws.add("custom-bus", "nightly-a", "ENABLED", nightly())
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.want(f.run("disable"), "succeeded")
	if f.aws.byName("default", "nightly-a").state != "ENABLED" || len(f.aws.byName("default", "nightly-a").tags) != 1 {
		t.Errorf("the rule on the default bus changed: %+v", f.aws.byName("default", "nightly-a"))
	}
	if f.aws.byName("custom-bus", "nightly-a").state != "DISABLED" {
		t.Error("the rule on the custom bus was not disabled")
	}
	for _, call := range f.aws.calls {
		busCall := strings.HasPrefix(call, "events:ListRules") || strings.HasPrefix(call, "events:DescribeRule") ||
			strings.HasPrefix(call, "events:DisableRule") || strings.HasPrefix(call, "events:EnableRule")
		if busCall && !strings.Contains(call, "bus=custom-bus") {
			t.Errorf("a call did not name the bus: %q", call)
		}
	}
	f.want(f.run("enable"), "succeeded")
	if f.aws.byName("custom-bus", "nightly-a").state != "ENABLED" {
		t.Error("the rule on the custom bus was not enabled")
	}
}

func TestAnUnusablePlanFailsWithoutCallingAWS(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "a", "ENABLED", nightly())
	f.unreadable = true
	f.want(f.run("disable"), "failed")
	if f.awsAsked != 0 || len(f.aws.calls) != 0 {
		t.Errorf("AWS was used: %v", f.aws.calls)
	}
}

func TestACancelBeforeAnythingIsChangedEndsCancelled(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "a", "ENABLED", nightly())
	f.env.Cancel = true
	f.want(f.run("disable"), "cancelled")
	if f.aws.changeCalls() != 0 {
		t.Errorf("changes were made: %v", f.aws.calls)
	}
}

// F1: a state that enabling cannot put back is never touched.
func TestARuleInAStateEnableCannotPutBackIsNeverCalled(t *testing.T) {
	const trail = "ENABLED_WITH_ALL_CLOUDTRAIL_MANAGEMENT_EVENTS"
	for _, do := range []string{"disable", "enable"} {
		t.Run(do, func(t *testing.T) {
			f := newFixture(t)
			f.aws.add("", "plain", "ENABLED", nightly(resumeTag, "7"))
			f.aws.add("", "trail", trail, nightly(resumeTag, "7")).tags["Env"] = "x"
			f.aws.add("", "future", "SOMETHING_NEW", nightly())
			f.unsupported = []manifest.UnsupportedRule{{Name: "future", State: "SOMETHING_NEW"}, {Name: "trail", State: trail}}
			f.want(f.run(do), "succeeded")
			for _, call := range f.aws.calls {
				if (strings.Contains(call, " trail") || strings.Contains(call, " future")) && !strings.HasPrefix(call, "events:ListTagsForResource") {
					t.Errorf("a rule in another state was called: %q", call)
				}
			}
			if f.rule("trail").state != trail || f.rule("future").state != "SOMETHING_NEW" {
				t.Error("a rule in another state changed")
			}
			if !strings.Contains(f.log(), "trail is in state "+trail+": left alone, its state cannot be put back by enabling it") {
				t.Errorf("the log does not say why:\n%s", f.log())
			}
		})
	}
}

// F2.
func TestTheResultAndTheLogCountOnlyTheRulesSwitched(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "a", "ENABLED", nightly())
	f.aws.add("", "b", "ENABLED", nightly())
	out := f.run("disable")
	f.want(out, "succeeded")
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil || res.Rules != 2 || res.Changed != 2 {
		t.Errorf("result = %s (%v)", out.Result, err)
	}
	if !strings.Contains(f.log(), "2 of 2 rules switched off.") {
		t.Errorf("log:\n%s", f.log())
	}
	g := newFixture(t)
	g.aws.add("", "a", "DISABLED", nightly(resumeTag, "7"))
	g.aws.add("", "b", "ENABLED", nightly(resumeTag, "7"))
	out = g.run("enable")
	_ = json.Unmarshal(out.Result, &res)
	if res.Changed != 1 {
		t.Errorf("enable result = %s", out.Result)
	}
}

// F3.
func TestARefusedSwitchOffTakesTheJustWrittenTagBack(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.failNext["events:DisableRule nightly-a"] = []error{refusal(403, "AccessDeniedException")}
	f.want(f.run("disable"), "failed")
	if f.hasResume("nightly-a") || f.rule("nightly-a").state != "ENABLED" || f.aws.count("events:UntagResource") != 1 {
		t.Errorf("rule = %+v, calls %v", f.rule("nightly-a"), f.aws.calls)
	}
}

func TestARefusedSwitchOffThatCannotTakeTheTagBackSaysWhichTagToRemove(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.failNext["events:DisableRule nightly-a"] = []error{refusal(403, "AccessDeniedException")}
	f.aws.failNext["events:UntagResource nightly-a"] = []error{refusal(403, "AccessDeniedException")}
	out := f.run("disable")
	f.want(out, "failed")
	want := "the tag " + resumeTag + " could not be removed from rule nightly-a: remove it by hand"
	if !f.hasResume("nightly-a") || !strings.Contains(out.FailureDetail, want) || !strings.Contains(f.log(), want) {
		t.Errorf("detail %q\n%s", out.FailureDetail, f.log())
	}
}

func TestAnUnknownSwitchOffKeepsTheTag(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.failNext["events:DisableRule nightly-a"] = []error{errDropped}
	f.want(f.run("disable"), "unknown")
	if !f.hasResume("nightly-a") || f.aws.count("events:UntagResource") != 0 {
		t.Errorf("the record was removed: %v", f.aws.calls)
	}
}

// F4.
func TestTheStateReadNamesTheBusOfAPartnerOrCustomBus(t *testing.T) {
	for _, bus := range []string{"custom-bus", "aws.partner/example.com/1234/my-bus"} {
		t.Run(bus, func(t *testing.T) {
			f := newFixture(t)
			f.bus = bus
			f.aws.add(bus, "nightly-a", "ENABLED", nightly())
			f.aws.failNext["events:DisableRule nightly-a"] = []error{errDropped}
			f.want(f.run("disable"), "unknown")
			f.want(f.again("disable"), "succeeded") // reads the rule through the ambiguous path
			reads := 0
			for _, call := range f.aws.calls {
				if strings.HasPrefix(call, "events:DescribeRule") {
					reads++
					if !strings.Contains(call, "bus="+bus+" ") {
						t.Errorf("the read did not name the bus: %q", call)
					}
				}
			}
			if reads == 0 {
				t.Error("the ambiguous path did not read the rule")
			}
		})
	}
}

func TestEnableOnATaggedRuleThatIsAlreadyOnOnlyRemovesTheTag(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly(resumeTag, "7"))
	f.want(f.run("enable"), "succeeded")
	if f.aws.count("events:EnableRule") != 0 || f.aws.count("events:UntagResource") != 1 || f.hasResume("nightly-a") {
		t.Errorf("calls %v, tags %v", f.aws.calls, f.rule("nightly-a").tags)
	}
}

// The re-check before repeating an ambiguous change matters when the rule
// changes between the listing and the check: here somebody switches it off.
func TestAnAmbiguousSwitchOffIsNotRepeatedWhenTheRuleWasSwitchedOffMeanwhile(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.failNext["events:DisableRule nightly-a"] = []error{errDropped}
	f.want(f.run("disable"), "unknown")
	f.aws.afterList = func() { f.rule("nightly-a").state = "DISABLED" }
	f.want(f.again("disable"), "succeeded")
	if n := f.aws.count("events:DisableRule"); n != 1 {
		t.Errorf("DisableRule was called %d times: %v", n, f.aws.calls)
	}
}

func (f *fixture) presetTagOp(rule, state string) {
	f.env.PresetOps = append(f.env.PresetOps, store.Op{ID: 1, Seq: 1, Name: "tag-rule", Key: fmt.Sprintf("tag-rule:%d:%s", legID, rule), State: state})
}

// Takeover: the tag an earlier attempt of this leg wrote is this leg's.
func TestATagAnEarlierAttemptOfThisLegWroteIsTakenBackWhenTheSwitchOffIsRefused(t *testing.T) {
	for _, state := range []string{"done", "intended"} {
		t.Run("tag op "+state, func(t *testing.T) {
			f := newFixture(t)
			f.aws.add("", "nightly-a", "ENABLED", nightly(resumeTag, fmt.Sprint(runID)))
			f.presetTagOp("nightly-a", state)
			f.env.Attempt = 2
			f.aws.failNext["events:DisableRule nightly-a"] = []error{refusal(403, "AccessDeniedException")}
			f.want(f.run("disable"), "failed")
			if f.hasResume("nightly-a") || f.aws.count("events:UntagResource") != 1 {
				t.Errorf("tag %v, calls %v", f.rule("nightly-a").tags, f.aws.calls)
			}
		})
	}
}

func TestASwitchOffThatGotNoAnswerAndIsRefusedOnTheNextAttemptTakesTheTagBack(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.failNext["events:DisableRule nightly-a"] = []error{errDropped}
	f.want(f.run("disable"), "unknown")
	f.aws.failNext["events:DisableRule nightly-a"] = []error{refusal(403, "AccessDeniedException")}
	f.want(f.again("disable"), "failed")
	if f.hasResume("nightly-a") || f.rule("nightly-a").state != "ENABLED" {
		t.Errorf("rule = %+v", f.rule("nightly-a"))
	}
}

func TestATagWhoseWriteGotNoAnswerThatLandedIsTakenBackWhenTheSwitchOffIsRefused(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.applyThenErr["events:TagResource nightly-a"] = errDropped
	f.want(f.run("disable"), "unknown")
	delete(f.aws.applyThenErr, "events:TagResource nightly-a")
	f.aws.failNext["events:DisableRule nightly-a"] = []error{refusal(403, "AccessDeniedException")}
	f.want(f.again("disable"), "failed")
	if f.hasResume("nightly-a") {
		t.Errorf("the tag stayed: %v", f.aws.calls)
	}
}

// A tag another run wrote is not this leg's: a refused switch-off keeps it.
func TestARefusedSwitchOffKeepsATagAnEarlierRunWrote(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly(resumeTag, "3"))
	f.aws.failNext["events:DisableRule nightly-a"] = []error{refusal(403, "AccessDeniedException")}
	f.want(f.run("disable"), "failed")
	if f.rule("nightly-a").tags[resumeTag] != "3" || f.aws.count("events:UntagResource") != 0 {
		t.Errorf("tags %v, calls %v", f.rule("nightly-a").tags, f.aws.calls)
	}
}

func TestATakeBackThatGetsNoAnswerSaysTheTagMayStillBeThere(t *testing.T) {
	f := newFixture(t)
	f.aws.add("", "nightly-a", "ENABLED", nightly())
	f.aws.failNext["events:DisableRule nightly-a"] = []error{refusal(403, "AccessDeniedException")}
	f.aws.failNext["events:UntagResource nightly-a"] = []error{errDropped}
	out := f.run("disable")
	f.want(out, "unknown")
	want := "the tag " + resumeTag + " may not have been removed from rule nightly-a: check the rule and remove the tag if it is there"
	if !strings.Contains(out.FailureDetail, want) || !strings.Contains(f.log(), want) || strings.Contains(out.FailureDetail, "could not be removed") {
		t.Errorf("detail %q\n%s", out.FailureDetail, f.log())
	}
}
