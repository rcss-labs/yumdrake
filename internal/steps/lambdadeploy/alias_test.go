package lambdadeploy

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/approval/approvaltest"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// aliasFixture runs lambda-alias against fakeLambdas: every function has the
// alias "live" on version 7 and the plan moves it to 9.
type aliasFixture struct {
	t         *testing.T
	fns       *fakeLambdas
	env       *runnertest.Env
	clock     *fakeClock
	targets   []manifest.PlannedLambda
	approvers *spec.Approvers
	waiter    *approvaltest.Fake
	noWaiter  bool
	several   bool
}

func newAliasFixture(t *testing.T, names ...string) *aliasFixture {
	t.Helper()
	f := &aliasFixture{t: t, fns: newFakeLambdas(names...), env: &runnertest.Env{Attempt: 1}, clock: &fakeClock{t: t0}, waiter: &approvaltest.Fake{}, several: len(names) > 1}
	for _, name := range names {
		f.targets = append(f.targets, manifest.PlannedLambda{Function: name, Region: region, Alias: "live", AliasVersion: "7", TargetVersion: "9", Restorable: true})
	}
	return f
}

func (f *aliasFixture) run() queue.Outcome {
	f.t.Helper()
	stepPlan := manifest.StepPlan{Name: "move", Use: "lambda-alias"}
	if f.several {
		stepPlan.Lambdas = f.targets
	} else {
		stepPlan.Lambda = &f.targets[0]
	}
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runID, AWSAccount: account,
		Services: []manifest.Service{{Name: "orders", Steps: []manifest.StepPlan{stepPlan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	snapshot, _ := json.Marshal(spec.Job{Steps: []spec.Step{{Name: "move", Use: "lambda-alias", Approvers: f.approvers}}})
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "orders", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw, JobSnapshot: snapshot},
		Step: &store.RunStep{Name: "move", Use: "lambda-alias"},
	}
	d := Deps{
		AWS:       func(context.Context, string, string, string) (aws.Config, error) { return aws.Config{}, nil },
		Clients:   func(aws.Config) Clients { return Clients{Lambda: f.fns} },
		PollEvery: 3 * time.Second, DefaultTimeout: 10 * time.Minute, Clock: f.clock,
	}
	if !f.noWaiter {
		d.Approvals = f.waiter
	}
	return NewAlias(d).Execute(context.Background(), f.env, task)
}

func (f *aliasFixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *aliasFixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *aliasFixture) updates() int {
	n := 0
	for _, c := range f.fns.calls() {
		if strings.HasPrefix(c, "lambda:UpdateAlias") {
			n++
		}
	}
	return n
}

func (f *aliasFixture) opNames() []string {
	var names []string
	for _, op := range f.env.OpsSnapshot() {
		names = append(names, op.Name+":"+op.State)
	}
	return names
}

func TestAliasMovesTheAliasToTheTargetVersion(t *testing.T) {
	f := newAliasFixture(t, "fn-a")
	out := f.run()
	f.want(out, "succeeded")
	fn := f.fns.fns["fn-a"]
	if fn.aliases["live"] != "9" {
		t.Errorf("alias = %s", fn.aliases["live"])
	}
	if out.Outputs["version"] != "9" || out.Outputs["previous"] != "7" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	ops := f.env.OpsSnapshot()
	if len(ops) != 1 || ops[0].Name != OpUpdateAlias || ops[0].Key != "update-alias:901" {
		t.Fatalf("ops = %+v", ops)
	}
	var intent map[string]any
	_ = json.Unmarshal(ops[0].Intent, &intent)
	if intent["function"] != "fn-a" || intent["alias"] != "live" || intent["from"] != "7" || intent["to"] != "9" || intent["region"] != region {
		t.Errorf("intent = %v", intent)
	}
	if _, has := intent["from_weights"]; has {
		t.Errorf("intent names weights for an alias that had none: %v", intent)
	}
	if in := fn.aliasInputs[0]; in.RoutingConfig == nil || len(in.RoutingConfig.AdditionalVersionWeights) != 0 {
		t.Errorf("the move did not clear the routing: %+v", in.RoutingConfig)
	}
	var res Result
	_ = json.Unmarshal(out.Result, &res)
	if res.Function != "fn-a" || res.Version != "9" || res.PreviousVersion != "7" || res.Alias != "live" {
		t.Errorf("result = %+v", res)
	}
}

func TestAliasAlreadyOnTheTargetIsInPlaceAndAsksNoApproval(t *testing.T) {
	f := newAliasFixture(t, "fn-a")
	f.fns.fns["fn-a"].aliases["live"] = "9"
	f.targets[0].AliasVersion, f.targets[0].InPlace = "9", true
	f.approvers = &spec.Approvers{Groups: []string{"platform"}}
	out := f.run()
	f.want(out, "succeeded")
	if f.updates() != 0 || len(f.waiter.Opened()) != 0 || len(f.env.OpsSnapshot()) != 0 {
		t.Errorf("updates=%d approvals=%d ops=%v", f.updates(), len(f.waiter.Opened()), f.opNames())
	}
	if out.Outputs["version"] != "9" {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestAliasResetsASplitAndRecordsTheWeights(t *testing.T) {
	f := newAliasFixture(t, "fn-a")
	weights := map[string]float64{"8": 0.1}
	f.fns.fns["fn-a"].routing["live"] = maps.Clone(weights)
	f.targets[0].AliasWeights = weights
	f.want(f.run(), "succeeded")
	fn := f.fns.fns["fn-a"]
	if fn.aliases["live"] != "9" || len(fn.routing["live"]) != 0 {
		t.Errorf("alias = %s routing = %v", fn.aliases["live"], fn.routing["live"])
	}
	var intent struct {
		FromWeights map[string]float64 `json:"from_weights"`
	}
	_ = json.Unmarshal(f.env.OpsSnapshot()[0].Intent, &intent)
	if intent.FromWeights["8"] != 0.1 {
		t.Errorf("from_weights = %v", intent.FromWeights)
	}
}

func TestAliasMovedSinceThePlanChangesNothing(t *testing.T) {
	f := newAliasFixture(t, "fn-a")
	f.fns.fns["fn-a"].aliases["live"] = "8"
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "not as planned") || !strings.Contains(out.FailureShort, "nothing was changed") || f.updates() != 0 {
		t.Errorf("short = %q updates = %d", out.FailureShort, f.updates())
	}
}

func TestAliasSplitSinceThePlanChangesNothing(t *testing.T) {
	f := newAliasFixture(t, "fn-a")
	f.fns.fns["fn-a"].routing["live"] = map[string]float64{"8": 0.5}
	f.want(f.run(), "failed")
	if f.updates() != 0 {
		t.Errorf("updates = %d", f.updates())
	}
}

func TestAliasRejectedApprovalChangesNothing(t *testing.T) {
	f := newAliasFixture(t, "fn-a")
	f.approvers = &spec.Approvers{Groups: []string{"platform"}}
	f.waiter.Decide = func(approval.Request) approval.Decision {
		return approval.Decision{Outcome: approval.Rejected, By: []approval.Person{approvaltest.Approver}, Comment: "not now"}
	}
	out := f.run()
	f.want(out, "failed")
	if f.updates() != 0 || len(f.waiter.Opened()) != 1 {
		t.Errorf("updates=%d approvals=%d", f.updates(), len(f.waiter.Opened()))
	}
	if !strings.Contains(out.FailureShort, "rejected") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestAliasApprovalIsAskedOnceBeforeTheMoves(t *testing.T) {
	f := newAliasFixture(t, "fn-a", "fn-b")
	f.approvers = &spec.Approvers{Groups: []string{"platform"}}
	f.want(f.run(), "succeeded")
	opened := f.waiter.Opened()
	if len(opened) != 1 || opened[0].Leg != (approval.Leg{RunID: runID, LegID: legID}) || len(opened[0].Request.From.Groups) != 1 {
		t.Fatalf("opened = %+v", opened)
	}
	for _, fn := range []string{"fn-a", "fn-b"} {
		if !strings.Contains(opened[0].Request.Summary, fn) {
			t.Errorf("summary %q lacks %s", opened[0].Request.Summary, fn)
		}
	}
	if f.updates() != 2 {
		t.Errorf("updates = %d", f.updates())
	}
}

func TestAliasWithApproversButNoApprovalEngineFailsBeforeAnyCall(t *testing.T) {
	f := newAliasFixture(t, "fn-a")
	f.approvers, f.noWaiter = &spec.Approvers{Groups: []string{"platform"}}, true
	f.want(f.run(), "failed")
	if len(f.fns.calls()) != 0 {
		t.Errorf("calls = %v", f.fns.calls())
	}
}

func TestAliasCancelBeforeTheFirstChangeCancels(t *testing.T) {
	f := newAliasFixture(t, "fn-a")
	f.env.Cancel = true
	f.want(f.run(), "cancelled")
	if f.updates() != 0 {
		t.Errorf("updates = %d", f.updates())
	}
}

func TestAliasSeveralFunctionsMoveInOrderWithOneKeyEach(t *testing.T) {
	f := newAliasFixture(t, "fn-a", "fn-b")
	out := f.run()
	f.want(out, "succeeded")
	if out.Outputs["versions"] != `{"fn-a":"9","fn-b":"9"}` {
		t.Errorf("versions = %q", out.Outputs["versions"])
	}
	if _, has := out.Outputs["version"]; has {
		t.Errorf("a several-function leg has a single version: %v", out.Outputs)
	}
	var res Result
	_ = json.Unmarshal(out.Result, &res)
	if len(res.Functions) != 2 || res.Functions[0].Function != "fn-a" || res.Functions[1].Version != "9" || res.Functions[1].PreviousVersion != "7" {
		t.Errorf("result = %+v", res)
	}
	ops := f.env.OpsSnapshot()
	if len(ops) != 2 || ops[0].Key != "update-alias:901:fn-a" || ops[1].Key != "update-alias:901:fn-b" {
		t.Errorf("ops = %+v", ops)
	}
}

func TestAliasSeveralSecondMovedBeforeAnyChangeChangesNothing(t *testing.T) {
	f := newAliasFixture(t, "fn-a", "fn-b")
	f.fns.fns["fn-b"].aliases["live"] = "8"
	out := f.run()
	f.want(out, "failed")
	if f.updates() != 0 || f.fns.fns["fn-a"].aliases["live"] != "7" {
		t.Errorf("updates = %d", f.updates())
	}
	if !strings.Contains(out.FailureShort, "fn-b") || !strings.Contains(out.FailureShort, "nothing was changed") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestAliasSeveralSecondFailsPutsTheFirstBack(t *testing.T) {
	f := newAliasFixture(t, "fn-a", "fn-b")
	f.fns.fns["fn-b"].onUpdateAlias = func(fn *fakeLambda) { fn.setAlias("live", "8") } // somebody moves it after the gate
	out := f.run()
	f.want(out, "failed")
	if got := f.fns.fns["fn-a"].aliases["live"]; got != "7" {
		t.Errorf("fn-a alias = %s, want it put back on 7", got)
	}
	if got := f.fns.fns["fn-b"].aliases["live"]; got != "8" {
		t.Errorf("fn-b alias = %s, want the other deployer's 8 left alone", got)
	}
	names := f.opNames()
	if len(names) < 3 || names[0] != "update-alias:done" || names[len(names)-1] != "revert-alias:done" {
		t.Errorf("ops = %v", names)
	}
	if !strings.Contains(out.FailureShort, "fn-b") {
		t.Errorf("short = %q", out.FailureShort)
	}
	var res Result
	_ = json.Unmarshal(out.Result, &res)
	if len(res.Functions) != 2 || res.Functions[0].State != "moved back" || res.Functions[1].State != "failed" {
		t.Errorf("result = %+v", res)
	}
}

func TestAliasPreconditionFailureNamesTheMovedAlias(t *testing.T) {
	f := newAliasFixture(t, "fn-a")
	f.fns.fns["fn-a"].onUpdateAlias = func(fn *fakeLambda) { fn.setAlias("live", "8") }
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "another version than planned") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestAliasTakeoverAfterAnUnansweredUpdateFindsTheMoveInPlace(t *testing.T) {
	f := newAliasFixture(t, "fn-a")
	f.fns.fns["fn-a"].aliases["live"] = "9" // the earlier attempt's call went through unanswered
	f.env.Attempt = 2
	intent, _ := json.Marshal(map[string]string{"function": "fn-a", "alias": "live", "from": "7", "to": "9"})
	f.env.PresetOps = []store.Op{{ID: 1, Seq: 1, Name: OpUpdateAlias, Key: "update-alias:901", Intent: intent, State: "intended", At: t0}}
	out := f.run()
	f.want(out, "succeeded")
	if f.updates() != 0 {
		t.Errorf("the move was made again: %v", f.fns.calls())
	}
	if out.Outputs["version"] != "9" || out.Outputs["previous"] != "7" {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestAliasTakeoverAfterAnUnansweredUpdateThatDidNotHappenMovesIt(t *testing.T) {
	f := newAliasFixture(t, "fn-a")
	f.env.Attempt = 2
	intent, _ := json.Marshal(map[string]string{"function": "fn-a", "alias": "live", "from": "7", "to": "9"})
	f.env.PresetOps = []store.Op{{ID: 1, Seq: 1, Name: OpUpdateAlias, Key: "update-alias:901", Intent: intent, State: "intended", At: t0}}
	f.approvers = &spec.Approvers{Groups: []string{"platform"}}
	f.want(f.run(), "succeeded")
	if f.fns.fns["fn-a"].aliases["live"] != "9" || len(f.waiter.Opened()) != 0 {
		t.Errorf("alias = %s approvals = %d", f.fns.fns["fn-a"].aliases["live"], len(f.waiter.Opened()))
	}
}

// presetAliasOp is an operation of the first attempt, as the store holds it.
func presetAliasOp(id int, name, key, state, from, to string) store.Op {
	intent, _ := json.Marshal(map[string]string{"alias": "live", "from": from, "to": to})
	result, _ := json.Marshal(map[string]string{"version": to})
	op := store.Op{ID: int64(id), Seq: id, Name: name, Key: key, Intent: intent, State: state, At: t0}
	if state == "done" {
		op.Result = result
	}
	return op
}

// F1: an earlier attempt moved fn-a and put it back (the revert is recorded),
// then died. A takeover must never move forward again: fn-b stays where it is.
func TestAliasTakeoverAfterACompensatingRevertDoesNotMoveForwardAgain(t *testing.T) {
	f := newAliasFixture(t, "fn-a", "fn-b")
	f.env.Attempt = 2
	f.env.PresetOps = []store.Op{
		presetAliasOp(1, OpUpdateAlias, "update-alias:901:fn-a", "done", "7", "9"),
		presetAliasOp(2, OpRevertAlias, "revert-alias:901:fn-a", "done", "9", "7"),
	}
	out := f.run()
	f.want(out, "failed")
	if a, b := f.fns.fns["fn-a"].aliases["live"], f.fns.fns["fn-b"].aliases["live"]; a != "7" || b != "7" {
		t.Errorf("fn-a = %s, fn-b = %s, want both on 7", a, b)
	}
	if f.updates() != 0 {
		t.Errorf("an alias was moved: %v", f.fns.calls())
	}
}

// F1: the earlier attempt died in the middle of putting fn-a back: the revert
// is finished (only while the alias is on the target) and the step fails.
func TestAliasTakeoverFinishesAnUnfinishedRevert(t *testing.T) {
	f := newAliasFixture(t, "fn-a", "fn-b")
	f.env.Attempt = 2
	f.fns.fns["fn-a"].aliases["live"] = "9"
	f.env.PresetOps = []store.Op{
		presetAliasOp(1, OpUpdateAlias, "update-alias:901:fn-a", "done", "7", "9"),
		presetAliasOp(2, OpRevertAlias, "revert-alias:901:fn-a", "intended", "9", "7"),
	}
	f.want(f.run(), "failed")
	if a, b := f.fns.fns["fn-a"].aliases["live"], f.fns.fns["fn-b"].aliases["live"]; a != "7" || b != "7" {
		t.Errorf("fn-a = %s, fn-b = %s, want both on 7", a, b)
	}
}

// F1: a move recorded as made whose alias is not on the target is not counted as moved.
func TestAliasMoveRecordedDoneButNotInPlaceIsNotCountedAsMoved(t *testing.T) {
	f := newAliasFixture(t, "fn-a", "fn-b")
	f.env.Attempt = 2
	f.env.PresetOps = []store.Op{presetAliasOp(1, OpUpdateAlias, "update-alias:901:fn-a", "done", "7", "9")}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "not where this run moved it") {
		t.Errorf("short = %q", out.FailureShort)
	}
	if f.fns.fns["fn-b"].aliases["live"] != "7" {
		t.Errorf("fn-b was moved")
	}
}

// F3: fn-b's earlier move is unresolved (its alias cannot be read); fn-a's
// settled move must not clear it, so the outcome is unknown.
func TestAliasUnresolvedMoveOfASecondFunctionKeepsTheOutcomeUnknown(t *testing.T) {
	f := newAliasFixture(t, "fn-a", "fn-b")
	f.env.Attempt = 2
	f.fns.fns["fn-a"].aliases["live"] = "9"
	f.env.PresetOps = []store.Op{
		presetAliasOp(1, OpUpdateAlias, "update-alias:901:fn-a", "done", "7", "9"),
		presetAliasOp(2, OpUpdateAlias, "update-alias:901:fn-b", "intended", "7", "9"),
	}
	f.fns.fns["fn-b"].before["lambda:GetAlias"] = []error{refusal(403, "AccessDeniedException")}
	f.want(f.run(), "unknown")
}
