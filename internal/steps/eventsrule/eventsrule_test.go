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
			if busOf(&rule.bus) == busOf(&f.bus) && rule.managedBy == "" && rule.tags["Role"] == "nightly-jobs" {
				planned = append(planned, rule.name)
			}
		}
	}
	plan := manifest.StepPlan{Name: "the-step", Use: "events-rule", Do: do, Region: region, Tags: map[string]string{"Role": "nightly-jobs"}, Bus: busOf(&f.bus), Unreadable: f.unreadable}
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
