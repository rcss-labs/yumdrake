package rdsaction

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
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/rdsfake"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	runID = 1042
	legID = 5001
)

var selectorTags = map[string]string{"Role": "orders-db"}

// fixture runs the executor against the in-memory databases.
type fixture struct {
	t     *testing.T
	rds   *rdsfake.Fake
	env   *runnertest.Env
	clock *fakeClock
	// planned are the databases the plan pinned; nil means what the tags find now.
	planned    []manifest.PinnedDatabase
	unreadable bool
	timeout    time.Duration
	startedAt  *time.Time
	awsAsked   int
	// stuck keeps the transitions from settling.
	stuck  bool
	sleeps int
	hooks  map[int]func()
	// planDo overrides the do in the plan (for plans naming an unknown action).
	planDo string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, rds: rdsfake.New(), env: &runnertest.Env{Attempt: 1}, clock: &fakeClock{t: t0}, hooks: map[int]func(){}}
	f.clock.onSleep = func() {
		f.sleeps++
		if hook := f.hooks[f.sleeps]; hook != nil {
			hook()
		}
		if !f.stuck {
			f.rds.Advance()
		}
	}
	return f
}

// afterSleeps runs fn when the leg has slept n times (n polls have passed).
func (f *fixture) afterSleeps(n int, fn func()) { f.hooks[n] = fn }

func (f *fixture) instance(id, state string) {
	f.rds.AddInstance(rdsfake.InstanceSpec{ID: id, State: state, Tags: selectorTags})
}

func (f *fixture) cluster(id, state string) {
	f.rds.AddCluster(rdsfake.ClusterSpec{ID: id, State: state, Tags: selectorTags})
}

func (f *fixture) found() []manifest.PinnedDatabase {
	f.t.Helper()
	found, err := resolve.FindDatabases(context.Background(), f.rds, spec.TagSelector{Region: region, Tags: selectorTags})
	if err != nil {
		f.t.Fatal(err)
	}
	return found.Databases
}

func (f *fixture) run(do string) queue.Outcome {
	f.t.Helper()
	planned := f.planned
	if planned == nil {
		planned = f.found()
	}
	planDo := do
	if f.planDo != "" {
		planDo = f.planDo
	}
	plan := manifest.StepPlan{Name: "the-step", Use: "rds-action", Do: planDo, Region: region, Tags: selectorTags, Databases: planned, Unreadable: f.unreadable}
	raw, err := json.Marshal(manifest.Manifest{ID: "manifest-1", RunID: runID, AWSAccount: account,
		Services: []manifest.Service{{Name: "orders", Steps: []manifest.StepPlan{plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "orders", Attempt: f.env.Attempt, StartedAt: f.startedAt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw},
		Step: &store.RunStep{Name: "the-step", Use: "rds-action", Timeout: f.timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			f.awsAsked++
			if acct != account || r != region || !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			return aws.Config{}, nil
		},
		Clients:   func(aws.Config) Clients { return Clients{RDS: f.rds} },
		PollEvery: 5 * time.Second, Clock: f.clock,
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
	all := out.FailureShort + out.FailureDetail + f.log()
	for _, leak := range []string{"secret detail", "does not allow this call"} {
		if strings.Contains(all, leak) {
			f.t.Errorf("an AWS error message leaked (%q):\n%s %s\n%s", leak, out.FailureShort, out.FailureDetail, f.log())
		}
	}
}

var changeAPIs = []string{"StopDBInstance", "StartDBInstance", "RebootDBInstance", "StopDBCluster", "StartDBCluster"}

// changes are the calls that change a database, as "API id" in call order.
func (f *fixture) changes() []string {
	var out []string
	for _, call := range f.rds.Calls() {
		for _, api := range changeAPIs {
			if call.API == api {
				out = append(out, api+" "+call.ID)
			}
		}
	}
	return out
}

func (f *fixture) called(api, id string) int {
	n := 0
	for _, c := range f.changes() {
		if c == api+" "+id {
			n++
		}
	}
	return n
}

func (f *fixture) state(kind, id string) string {
	s, _ := f.rds.State(kind, id)
	return s
}

func (f *fixture) presetOp(name, key, state string, at time.Time) {
	f.env.PresetOps = append(f.env.PresetOps, store.Op{ID: int64(len(f.env.PresetOps) + 1), Seq: len(f.env.PresetOps) + 1, Name: name, Key: key, State: state, At: at})
}

func (f *fixture) presetFailed(name, key, text string) {
	result, _ := json.Marshal(map[string]string{"error": text})
	f.env.PresetOps = append(f.env.PresetOps, store.Op{ID: int64(len(f.env.PresetOps) + 1), Seq: len(f.env.PresetOps) + 1, Name: name, Key: key, State: "failed", Result: result, At: t0})
}

func (f *fixture) noRestorableOps() {
	f.t.Helper()
	for _, op := range f.env.OpsSnapshot() {
		if op.Name == "update-service" || op.Name == "put-config" {
			f.t.Errorf("op %q would make the run restorable", op.Name)
		}
	}
}

const (
	inst = rdsfake.KindInstance
	clus = rdsfake.KindCluster
)

// --- the pinned set ----------------------------------------------------------------

// Review focus 2: a database gone between plan and run.
func TestAChangedSetFailsBeforeAnythingIsCalled(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.instance("orders-2", "available")
	f.planned = append(f.found(), manifest.PinnedDatabase{ID: "orders-3", Kind: manifest.DatabaseInstance, State: "available"})
	out := f.run("stop")
	f.want(out, "failed")
	if out.FailureShort != "the databases changed since planning: 2 found, 3 planned" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if got := f.changes(); len(got) != 0 {
		t.Errorf("a change was made: %v", got)
	}
}

func TestADatabaseThatAppearedSincePlanningFailsToo(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.instance("orders-2", "available")
	f.planned = f.found()[:1]
	out := f.run("stop")
	f.want(out, "failed")
	if out.FailureShort != "the databases changed since planning: 2 found, 1 planned" || len(f.changes()) != 0 {
		t.Errorf("%q, changes %v", out.FailureShort, f.changes())
	}
}

// The pinned set compares kind and identifier: an instance and a cluster of one name are two databases.
func TestAPinnedInstanceThatIsNowAClusterOfTheSameNameIsAChangedSet(t *testing.T) {
	f := newFixture(t)
	f.cluster("orders", "available")
	f.planned = []manifest.PinnedDatabase{{ID: "orders", Kind: manifest.DatabaseInstance, State: "available"}}
	out := f.run("stop")
	f.want(out, "failed")
	if !strings.HasPrefix(out.FailureShort, "the databases changed since planning") || len(f.changes()) != 0 {
		t.Errorf("%q, changes %v", out.FailureShort, f.changes())
	}
}

// Review focus 2: members are acted on through their cluster, never by themselves.
func TestMemberInstancesOfAClusterAreNeverCalled(t *testing.T) {
	for _, do := range []string{"stop", "start"} {
		t.Run(do, func(t *testing.T) {
			f := newFixture(t)
			from := "available"
			if do == "start" {
				from = "stopped"
			}
			f.cluster("orders", from)
			f.rds.AddInstance(rdsfake.InstanceSpec{ID: "orders-1", Engine: "aurora-postgresql", Cluster: "orders", State: from, Tags: selectorTags})
			f.rds.AddInstance(rdsfake.InstanceSpec{ID: "orders-2", Engine: "aurora-postgresql", Cluster: "orders", State: from, Tags: selectorTags})
			f.want(f.run(do), "succeeded")
			api := map[string]string{"stop": "StopDBCluster", "start": "StartDBCluster"}[do]
			if got := f.changes(); len(got) != 1 || got[0] != api+" orders" {
				t.Errorf("changes = %v, want only the cluster", got)
			}
		})
	}
}

func TestAnUnreadablePlanFailsWithoutAskingForCredentials(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.unreadable = true
	out := f.run("stop")
	f.want(out, "failed")
	if len(f.changes()) != 0 || f.awsAsked != 0 {
		t.Errorf("changes %v, credentials asked %d", f.changes(), f.awsAsked)
	}
}

func TestAPlanThatNamesAnUnknownActionFails(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.planDo = "delete"
	f.want(f.run("stop"), "failed")
	if len(f.changes()) != 0 {
		t.Errorf("changes %v", f.changes())
	}
}

// --- states that never become right, busy states ------------------------------------

func TestAStateThatNeverBecomesRightFailsBeforeAnyCall(t *testing.T) {
	cases := []struct{ do, state, want string }{
		{"stop", "failed", "orders-2 is failed"},
		{"start", "storage-full", "orders-2 is storage-full"},
		{"reboot", "incompatible-parameters", "orders-2 is incompatible-parameters"},
		{"reboot", "stopped", "orders-2 is stopped, not available: nothing was rebooted"},
	}
	for _, c := range cases {
		t.Run(c.do+" "+c.state, func(t *testing.T) {
			f := newFixture(t)
			other := "available"
			if c.do == "start" {
				other = "stopped"
			}
			f.instance("orders-1", other)
			f.instance("orders-2", c.state)
			out := f.run(c.do)
			f.want(out, "failed")
			if out.FailureShort != c.want || len(f.changes()) != 0 {
				t.Errorf("%q, changes %v; want %q", out.FailureShort, f.changes(), c.want)
			}
		})
	}
}

func TestRebootOfAClusterIsRefusedBeforeAnyCall(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.cluster("orders-2", "available")
	out := f.run("reboot")
	f.want(out, "failed")
	if out.FailureShort != "orders-2 is a cluster: reboot works on instances only in this version" || len(f.changes()) != 0 {
		t.Errorf("%q, changes %v", out.FailureShort, f.changes())
	}
}

// Review focus 3: waiting never calls. A busy database gets no call until its state allows one.
func TestABusyDatabaseGetsNoCallUntilItsStateAllowsOne(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "backing-up")
	f.instance("orders-2", "available")
	f.afterSleeps(3, func() { f.rds.SetState(inst, "orders-1", "available") })
	f.want(f.run("stop"), "succeeded")
	if f.called("StopDBInstance", "orders-1") != 1 || f.called("StopDBInstance", "orders-2") != 1 {
		t.Errorf("changes = %v", f.changes())
	}
	// The fake refuses a stop of a database that is backing up: no refusal means no early call.
	if f.state(inst, "orders-1") != "stopped" {
		t.Errorf("orders-1 is %s", f.state(inst, "orders-1"))
	}
}

func TestABusyDatabaseThatNeverSettlesFailsAtTheTimeoutAndNothingWasCalledForIt(t *testing.T) {
	for _, do := range []string{"stop", "start", "reboot"} {
		t.Run(do, func(t *testing.T) {
			f := newFixture(t)
			f.instance("orders-1", "backing-up")
			f.timeout = 2 * time.Minute
			out := f.run(do)
			f.want(out, "failed")
			if out.FailureShort != "orders-1 is still backing-up after 2m0s; nothing was called for it" {
				t.Errorf("FailureShort = %q", out.FailureShort)
			}
			if len(f.changes()) != 0 || len(f.env.DoKeys()) != 0 {
				t.Errorf("changes %v, keys %v", f.changes(), f.env.DoKeys())
			}
		})
	}
}

// --- stop ------------------------------------------------------------------------

func TestStopCallsOnlyAvailableDatabasesInIdentifierOrderAndWaitsForAllStopped(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-3", "stopping")
	f.instance("orders-1", "available")
	f.instance("orders-2", "stopped")
	f.cluster("analytics", "available")
	f.afterSleeps(2, func() { f.rds.SetState(inst, "orders-3", "stopped") })
	out := f.run("stop")
	f.want(out, "succeeded")
	if got := strings.Join(f.changes(), ","); got != "StopDBCluster analytics,StopDBInstance orders-1" {
		t.Errorf("changes = %s", got)
	}
	for _, c := range []struct{ kind, id string }{{clus, "analytics"}, {inst, "orders-1"}, {inst, "orders-2"}, {inst, "orders-3"}} {
		if s := f.state(c.kind, c.id); s != "stopped" {
			t.Errorf("%s is %s", c.id, s)
		}
	}
	keys := f.env.DoKeys()
	if len(keys) != 2 || keys[0] != "stop-db:5001:cluster:analytics" || keys[1] != "stop-db:5001:instance:orders-1" {
		t.Errorf("Do keys = %v", keys)
	}
	for _, op := range f.env.OpsSnapshot() {
		if op.Name != "stop-db" {
			t.Errorf("op name %q", op.Name)
		}
	}
	f.noRestorableOps()
	if string(out.Result) != `{"databases":4}` {
		t.Errorf("Result = %s", out.Result)
	}
}

func TestStopOfDatabasesAlreadyStoppedOrStoppingSucceedsWithoutACall(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "stopped")
	f.instance("orders-2", "stopping")
	f.afterSleeps(1, func() { f.rds.SetState(inst, "orders-2", "stopped") })
	f.want(f.run("stop"), "succeeded")
	if len(f.changes()) != 0 || len(f.env.DoKeys()) != 0 {
		t.Errorf("changes %v, keys %v", f.changes(), f.env.DoKeys())
	}
	if !strings.Contains(f.log(), "Every database is already stopped or stopping; nothing was changed.") {
		t.Errorf("log:\n%s", f.log())
	}
}

func TestStopTimeoutNamesTheDatabaseStillStopping(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.stuck = true
	f.timeout = 2 * time.Minute
	out := f.run("stop")
	f.want(out, "failed")
	if out.FailureShort != "orders-1 is still stopping after 2m0s" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

// --- start -----------------------------------------------------------------------

func TestStartCallsOnlyStoppedDatabasesAndLeavesRunningOnesAlone(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "stopped")
	f.instance("orders-2", "available")
	f.instance("orders-3", "starting")
	f.instance("orders-4", "backing-up")
	f.afterSleeps(2, func() {
		f.rds.SetState(inst, "orders-3", "available")
		f.rds.SetState(inst, "orders-4", "available")
	})
	f.want(f.run("start"), "succeeded")
	if got := strings.Join(f.changes(), ","); got != "StartDBInstance orders-1" {
		t.Errorf("changes = %s", got)
	}
	if keys := f.env.DoKeys(); len(keys) != 1 || keys[0] != "start-db:5001:instance:orders-1" {
		t.Errorf("Do keys = %v", keys)
	}
}

func TestStartWaitsForAStoppingDatabaseAndThenStartsIt(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "stopping")
	f.afterSleeps(3, func() { f.rds.SetState(inst, "orders-1", "stopped") })
	f.want(f.run("start"), "succeeded")
	if got := strings.Join(f.changes(), ","); got != "StartDBInstance orders-1" {
		t.Errorf("changes = %s", got)
	}
	if f.state(inst, "orders-1") != "available" {
		t.Errorf("orders-1 is %s", f.state(inst, "orders-1"))
	}
}

func TestStartOfRunningDatabasesSucceedsWithoutACall(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.cluster("orders-2", "available")
	f.want(f.run("start"), "succeeded")
	if len(f.changes()) != 0 || !strings.Contains(f.log(), "Every database is already running; nothing was changed.") {
		t.Errorf("changes %v\n%s", f.changes(), f.log())
	}
}

// --- reboot ----------------------------------------------------------------------

func TestRebootCallsEachInstanceOnceWithoutAFailoverAndWaitsAtLeast30s(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.instance("orders-2", "available")
	f.want(f.run("reboot"), "succeeded")
	if got := strings.Join(f.changes(), ","); got != "RebootDBInstance orders-1,RebootDBInstance orders-2" {
		t.Errorf("changes = %s", got)
	}
	if f.rds.ForcedFailovers() != 0 {
		t.Error("a failover was forced")
	}
	if waited := f.clock.Now().Sub(t0); waited < 30*time.Second {
		t.Errorf("succeeded after %s, want at least 30s", waited)
	}
	if keys := f.env.DoKeys(); len(keys) != 2 || keys[0] != "reboot-db:5001:instance:orders-1" {
		t.Errorf("Do keys = %v", keys)
	}
}

// The 30s count from the first recorded reboot, also when an earlier attempt made it.
func TestTheRebootWaitCountsFromTheFirstRecordedRebootAcrossATakeover(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.presetOp("reboot-db", "reboot-db:5001:instance:orders-1", "done", t0)
	f.clock.Set(t0.Add(20 * time.Second))
	f.env.Attempt = 2
	f.want(f.run("reboot"), "succeeded")
	elapsed := f.clock.Now().Sub(t0)
	if elapsed < 30*time.Second || elapsed >= 40*time.Second {
		t.Errorf("succeeded %s after the first reboot, want 30s to 40s", elapsed)
	}
	if len(f.changes()) != 0 {
		t.Errorf("a done reboot was repeated: %v", f.changes())
	}
}

// Review focus 1: a reboot is not repeated after an unanswered call.
func TestAnUnansweredRebootIsUnknownAndIsNeverRepeated(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.FailNext("RebootDBInstance", errDropped)
	out := f.run("reboot")
	f.want(out, "unknown")
	f.noRawAWSText(out)
	if f.called("RebootDBInstance", "orders-1") != 1 {
		t.Fatalf("changes: %v", f.changes())
	}
	f.env.Attempt = 2
	f.want(f.run("reboot"), "succeeded")
	if f.called("RebootDBInstance", "orders-1") != 1 {
		t.Errorf("the reboot was repeated: %v", f.changes())
	}
}

func TestARebootAnEarlierAttemptLeftIntendedIsNotCalledAgain(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.instance("orders-2", "available")
	f.presetOp("reboot-db", "reboot-db:5001:instance:orders-1", "intended", t0)
	f.env.Attempt = 2
	f.want(f.run("reboot"), "succeeded")
	if got := strings.Join(f.changes(), ","); got != "RebootDBInstance orders-2" {
		t.Errorf("changes = %s", got)
	}
}

func TestAThrottledRebootIsNotRepeatedAndEndsUnknown(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.FailNext("RebootDBInstance", refusal(503, "RequestLimitExceeded"))
	f.want(f.run("reboot"), "unknown")
	if f.called("RebootDBInstance", "orders-1") != 1 {
		t.Errorf("changes: %v", f.changes())
	}
}

func TestRebootTimeoutNamesTheInstanceStillRebooting(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.stuck = true
	out := f.run("reboot") // no step timeout: the default of 30m applies
	f.want(out, "failed")
	if out.FailureShort != "orders-1 is still rebooting after 30m0s" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

// --- timeouts --------------------------------------------------------------------

func TestTheDefaultTimeoutIs30mForStopStartRebootAnd1hForSnapshot(t *testing.T) {
	for do, want := range map[string]time.Duration{"stop": 30 * time.Minute, "start": 30 * time.Minute, "reboot": 30 * time.Minute, "snapshot": time.Hour} {
		if got := DefaultTimeout(do); got != want {
			t.Errorf("DefaultTimeout(%q) = %s, want %s", do, got, want)
		}
	}
	f := newFixture(t)
	f.instance("orders-1", "stopped")
	f.stuck = true
	out := f.run("start")
	f.want(out, "failed")
	if out.FailureShort != "orders-1 is still starting after 30m0s" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestTheStepTimeoutOverridesTheDefault(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.stuck = true
	f.timeout = 90 * time.Second
	out := f.run("stop")
	f.want(out, "failed")
	if out.FailureShort != "orders-1 is still stopping after 1m30s" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

// Review focus 3: the timeout counts from the leg's start, not from this attempt's.
func TestTheTimeoutCountsFromTheLegStartAcrossATakeover(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "backing-up")
	start := t0
	f.startedAt = &start
	f.clock.Set(t0.Add(9 * time.Minute))
	f.timeout = 10 * time.Minute
	f.env.Attempt = 2
	out := f.run("stop")
	f.want(out, "failed")
	if elapsed := f.clock.Now().Sub(t0); elapsed > 10*time.Minute+10*time.Second {
		t.Errorf("the leg waited until %s after its start", elapsed)
	}
	if !strings.Contains(out.FailureShort, "after 10m0s; nothing was called for it") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

// Without a recorded start, the first recorded operation is the earliest the leg is known to have begun.
func TestTheTimeoutCountsFromTheFirstRecordedOperationWhenTheLegStartIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "backing-up")
	f.instance("orders-2", "stopped")
	f.presetOp("stop-db", "stop-db:5001:instance:orders-2", "done", t0)
	f.clock.Set(t0.Add(9 * time.Minute))
	f.timeout = 10 * time.Minute
	f.env.Attempt = 2
	f.want(f.run("stop"), "failed")
	if elapsed := f.clock.Now().Sub(t0); elapsed > 10*time.Minute+10*time.Second {
		t.Errorf("the leg waited until %s after its first operation", elapsed)
	}
}

// --- never twice, unknown outcomes ----------------------------------------------------

func TestAStopOrStartThatGotNoAnswerIsUnknownAndThenSettlesByReadingTheState(t *testing.T) {
	for _, do := range []string{"stop", "start"} {
		t.Run(do, func(t *testing.T) {
			f := newFixture(t)
			from, to, api := "available", "stopped", "StopDBInstance"
			if do == "start" {
				from, to, api = "stopped", "available", "StartDBInstance"
			}
			f.instance("orders-1", from)
			f.rds.FailNext(api, errDropped)
			out := f.run(do)
			f.want(out, "unknown")
			f.noRawAWSText(out)

			// The change had gone through. The next attempt finds the op intended.
			f.rds.SetState(inst, "orders-1", to)
			f.env.Attempt = 2
			f.want(f.run(do), "succeeded")
			if f.called(api, "orders-1") != 1 {
				t.Errorf("the change was made again: %v", f.changes())
			}
		})
	}
}

func TestAnInterruptedStopThatDidNotTakeEffectIsMadeAgainUnderANewKey(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.presetOp("stop-db", "stop-db:5001:instance:orders-1", "intended", t0)
	f.env.Attempt = 2
	f.want(f.run("stop"), "succeeded")
	if f.called("StopDBInstance", "orders-1") != 1 {
		t.Errorf("changes: %v", f.changes())
	}
	if keys := f.env.DoKeys(); len(keys) != 2 || keys[1] != "stop-db:5001:instance:orders-1:retry-2" {
		t.Errorf("Do keys = %v", keys)
	}
}

// Pending is per database: another database's recorded operation does not stand in for this one's.
func TestAnIntendedStopOfOneDatabaseDoesNotHideTheNeedToStopAnother(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.instance("orders-2", "stopping")
	f.afterSleeps(1, func() { f.rds.SetState(inst, "orders-2", "stopped") })
	f.presetOp("stop-db", "stop-db:5001:instance:orders-2", "intended", t0)
	f.env.Attempt = 2
	f.want(f.run("stop"), "succeeded")
	if got := strings.Join(f.changes(), ","); got != "StopDBInstance orders-1" {
		t.Errorf("changes = %s", got)
	}
}

// --- failures part way -------------------------------------------------------------

// Review focus 4: the short reason says how many databases this step already changed.
func TestARefusalPartWayFailsTheLegAndCountsWhatWasDone(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.AddInstance(rdsfake.InstanceSpec{ID: "orders-2", Tags: selectorTags, ReadReplicas: []string{"orders-2-replica"}}) // RDS refuses to stop it
	f.instance("orders-3", "available")
	out := f.run("stop")
	f.want(out, "failed")
	if out.FailureShort != "InvalidDBInstanceState on rds:StopDBInstance for orders-2; 1 of 3 databases were already stopped by this step" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if f.called("StopDBInstance", "orders-3") != 0 {
		t.Errorf("a call was made after the refusal: %v", f.changes())
	}
	f.noRawAWSText(out)
}

func TestARefusalPartWayWhileAnOperationIsIntendedEndsUnknown(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.instance("orders-2", "available")
	f.presetOp("stop-db", "stop-db:5001:instance:orders-2", "intended", t0)
	f.rds.FailNext("StopDBInstance", refusal(400, "InvalidDBInstanceState"))
	f.env.Attempt = 2
	out := f.run("stop")
	f.want(out, "unknown")
	if out.FailureShort != "InvalidDBInstanceState on rds:StopDBInstance for orders-1; 0 of 2 databases were already stopped by this step" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	f.noRawAWSText(out)
}

func TestTheVerbInTheShortReasonFollowsTheAction(t *testing.T) {
	for do, want := range map[string]string{"start": "started", "reboot": "rebooted"} {
		t.Run(do, func(t *testing.T) {
			f := newFixture(t)
			from := "available"
			if do == "start" {
				from = "stopped"
			}
			f.instance("orders-1", from)
			f.instance("orders-2", from)
			api := map[string]string{"start": "StartDBInstance", "reboot": "RebootDBInstance"}[do]
			f.rds.FailNext(api, refusal(400, "InvalidDBInstanceState"))
			out := f.run(do)
			f.want(out, "failed")
			if !strings.HasSuffix(out.FailureShort, "0 of 2 databases were already "+want+" by this step") {
				t.Errorf("FailureShort = %q", out.FailureShort)
			}
		})
	}
}

func TestARefusedCallFailsWithTheCodeAndRequestIdOnly(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.FailNext("StopDBInstance", refusal(403, "AccessDenied"))
	out := f.run("stop")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "AccessDenied on rds:StopDBInstance for orders-1") || !strings.Contains(out.FailureDetail, "req-AccessDenied") {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
	f.noRawAWSText(out)
}

// A key an earlier attempt recorded as refused ends the leg failed and is never sent again.
func TestAKeyAnEarlierAttemptRecordedAsRefusedIsNotSentAgain(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.presetFailed("stop-db", "stop-db:5001:instance:orders-1", "operation error RDS: StopDBInstance, api error AccessDenied")
	out := f.run("stop")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "refused") || len(f.changes()) != 0 {
		t.Errorf("outcome %q, changes %v", out.FailureShort, f.changes())
	}
}

// --- throttling --------------------------------------------------------------------

func TestAThrottledStopOrStartIsAskedForAgainAndSucceeds(t *testing.T) {
	for _, do := range []string{"stop", "start"} {
		t.Run(do, func(t *testing.T) {
			f := newFixture(t)
			from, api := "available", "StopDBInstance"
			if do == "start" {
				from, api = "stopped", "StartDBInstance"
			}
			f.instance("orders-1", from)
			f.rds.FailNext(api, refusal(503, "RequestLimitExceeded"))
			f.rds.FailNext(api, refusal(503, "RequestLimitExceeded"))
			f.want(f.run(do), "succeeded")
			if f.called(api, "orders-1") != 3 {
				t.Errorf("%s was called %d times, want 3", api, f.called(api, "orders-1"))
			}
		})
	}
}

func TestAStopThrottledUntilTheTimeoutFailsWithTheCode(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.timeout = 2 * time.Minute
	for i := 0; i < 100; i++ {
		f.rds.FailNext("StopDBInstance", refusal(503, "RequestLimitExceeded"))
	}
	out := f.run("stop")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "RequestLimitExceeded") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

// After the backoff the live state is read again: a change that went through anyway is not made twice.
func TestAThrottledStopThatWentThroughAfterAllIsNotCalledAgain(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.FailNext("StopDBInstance", refusal(503, "RequestLimitExceeded"))
	f.afterSleeps(1, func() { f.rds.SetState(inst, "orders-1", "stopped") })
	f.want(f.run("stop"), "succeeded")
	if f.called("StopDBInstance", "orders-1") != 1 {
		t.Errorf("changes: %v", f.changes())
	}
}

// A throttled listing or state read says nothing about the databases: it is asked again.
func TestAThrottledListingBeforeTheChangeIsAskedAgain(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "stopped")
	planned := f.found()
	f.planned = planned
	f.rds.FailNext("DescribeDBInstances", refusal(400, "Throttling"))
	f.want(f.run("stop"), "succeeded")
}

// --- cancel -----------------------------------------------------------------------

func TestCancelBeforeAnyCallEndsCancelledWithoutAskingForCredentials(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.env.Cancel = true
	f.want(f.run("stop"), "cancelled")
	if len(f.changes()) != 0 || f.awsAsked != 0 {
		t.Errorf("changes %v, credentials asked %d", f.changes(), f.awsAsked)
	}
}

func TestCancelWhileOnlyWaitingForABusyDatabaseEndsCancelled(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "backing-up")
	f.afterSleeps(2, func() { f.env.SetCancel(true) })
	f.want(f.run("stop"), "cancelled")
	if len(f.changes()) != 0 {
		t.Errorf("changes %v", f.changes())
	}
}

func TestCancelAfterTheFirstCallRunsToItsOutcome(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.instance("orders-2", "available")
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	f.want(f.run("stop"), "succeeded")
	if !strings.Contains(f.log(), "cancel was requested") {
		t.Errorf("the cancel was not noted:\n%s", f.log())
	}
	if len(f.changes()) != 2 {
		t.Errorf("changes %v: the calls after the first must still be made so the set is whole", f.changes())
	}
}

// --- reads ------------------------------------------------------------------------

func TestReadsFailingForTwoMinutesEndUnknown(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.stuck = true
	f.afterSleeps(1, func() {
		for i := 0; i < 200; i++ {
			f.rds.FailNext("DescribeDBInstances", errDropped)
		}
	})
	out := f.run("stop")
	f.want(out, "unknown")
	if !strings.Contains(out.FailureShort, "could not read the databases for 2m0s") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestADatabaseDeletedWhileWaitingFailsTheLeg(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.stuck = true
	f.afterSleeps(2, func() { f.rds.SetState(inst, "orders-1", "deleting") })
	out := f.run("stop")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "orders-1 is deleting") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

var _ = fmt.Sprint

// Review focus 3: an attempt that starts after the deadline makes no new call.
func TestAnAttemptStartedAfterTheDeadlineCallsNothing(t *testing.T) {
	for _, do := range []string{"stop", "start", "reboot"} {
		t.Run(do, func(t *testing.T) {
			f := newFixture(t)
			state := "available"
			if do == "start" {
				state = "stopped"
			}
			f.instance("orders-1", state)
			start := t0
			f.startedAt = &start
			f.clock.Set(t0.Add(45 * time.Minute))
			f.timeout = 30 * time.Minute
			f.env.Attempt = 2
			out := f.run(do)
			f.want(out, "failed")
			if len(f.changes()) != 0 || len(f.env.DoKeys()) != 0 {
				t.Errorf("a call was made after the deadline: %v", f.changes())
			}
			if want := fmt.Sprintf("orders-1 is still %s after 30m0s; nothing was called for it", state); out.FailureShort != want {
				t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
			}
		})
	}
}
