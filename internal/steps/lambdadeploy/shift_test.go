package lambdadeploy

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/approval/approvaltest"
	"github.com/rcss-labs/yumdrake/internal/lambdametrics"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// hookClock is the fake clock with a hook that runs before each Sleep, to stop
// a leg (cancel its context) or to ask for a cancel in the middle of a wait.
type hookClock struct {
	*fakeClock
	mu      sync.Mutex
	sleeps  int
	onSleep func(n int)
}

func (c *hookClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.sleeps++
	n, hook := c.sleeps, c.onSleep
	c.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return c.fakeClock.Sleep(ctx, d)
}

// fakeEvaluator is the CloudWatch evaluator of a test: it passes unless a test
// sets metrics or alarms.
type fakeEvaluator struct {
	mu          sync.Mutex
	metrics     func(target lambdametrics.Target, start, end time.Time, n int) (lambdametrics.MetricsVerdict, error)
	alarms      func(n int) (lambdametrics.AlarmsVerdict, error)
	metricCalls []metricCall
	alarmCalls  int
}

type metricCall struct {
	Target     lambdametrics.Target
	Start, End time.Time
}

func (e *fakeEvaluator) Metrics(_ context.Context, target lambdametrics.Target, _ spec.LambdaCheck, start, end time.Time) (lambdametrics.MetricsVerdict, error) {
	e.mu.Lock()
	e.metricCalls = append(e.metricCalls, metricCall{target, start, end})
	n := len(e.metricCalls)
	fn := e.metrics
	e.mu.Unlock()
	if fn != nil {
		return fn(target, start, end, n)
	}
	return lambdametrics.MetricsVerdict{Target: target, Start: start, End: end}, nil
}

func (e *fakeEvaluator) Alarms(context.Context, spec.LambdaCheck) (lambdametrics.AlarmsVerdict, error) {
	e.mu.Lock()
	e.alarmCalls++
	n := e.alarmCalls
	fn := e.alarms
	e.mu.Unlock()
	if fn != nil {
		return fn(n)
	}
	return lambdametrics.AlarmsVerdict{}, nil
}

func (e *fakeEvaluator) metricsSeen() []metricCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]metricCall(nil), e.metricCalls...)
}

func failing(target lambdametrics.Target, text string) lambdametrics.MetricsVerdict {
	return lambdametrics.MetricsVerdict{Target: target, Failures: []string{text}}
}

// shiftFix runs the lambda-shift executor against in-memory functions.
type shiftFix struct {
	t       *testing.T
	fns     []string
	multi   bool
	lam     *fakeLambdas
	ev      *fakeEvaluator
	env     *runnertest.Env
	clock   *hookClock
	waiter  *approvaltest.Fake
	ctx     context.Context
	planned []manifest.PlannedLambda
	step    spec.Step
	// noWaiter leaves Deps.Approvals nil.
	noWaiter bool
}

func ptr[T any](v T) *T { return &v }

func newShiftFix(t *testing.T, fns ...string) *shiftFix {
	t.Helper()
	f := &shiftFix{t: t, fns: fns, multi: len(fns) > 1, lam: newFakeLambdas(fns...), ev: &fakeEvaluator{},
		env: &runnertest.Env{Attempt: 1}, clock: &hookClock{fakeClock: &fakeClock{t: t0}}, waiter: &approvaltest.Fake{}, ctx: context.Background()}
	for _, fn := range fns {
		f.planned = append(f.planned, manifest.PlannedLambda{Function: fn, Region: region, Alias: "live", AliasVersion: "7", TargetVersion: "8", Restorable: true})
	}
	f.step = spec.Step{Name: "shift", Use: spec.ActionLambdaShift, Alias: "live", Lambda: &spec.LambdaStep{
		Steps: []int{10, 50, 100}, Interval: 5 * time.Minute, Check: &spec.LambdaCheck{MaxErrorRate: ptr(1.0)},
	}}
	return f
}

func (f *shiftFix) run() queue.Outcome {
	f.t.Helper()
	sp := manifest.StepPlan{Name: "shift", Use: spec.ActionLambdaShift}
	if f.multi {
		sp.Lambdas = f.planned
	} else {
		sp.Lambda = &f.planned[0]
	}
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runID, AWSAccount: account, Services: []manifest.Service{{Name: "orders", Steps: []manifest.StepPlan{sp}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	job, _ := json.Marshal(spec.Job{Steps: []spec.Step{f.step}})
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "orders", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw, JobSnapshot: job},
		Step: &store.RunStep{Name: "shift", Use: spec.ActionLambdaShift, Timeout: f.step.Timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			if acct != account || r != region || !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			return aws.Config{}, nil
		},
		Clients:   func(aws.Config) Clients { return Clients{Lambda: f.lam} },
		Evaluator: func(lambdametrics.CloudWatchAPI) lambdametrics.Evaluator { return f.ev },
		PollEvery: 3 * time.Second, DefaultTimeout: 10 * time.Minute, Clock: f.clock,
	}
	if !f.noWaiter {
		d.Approvals = f.waiter
	}
	return NewShift(d).Execute(f.ctx, f.env, task)
}

func (f *shiftFix) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *shiftFix) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

// alias describes where fn's alias is: "7", or "7+8:0.1" when it is split.
func (f *shiftFix) alias(fn string) string {
	l := f.lam.fns[fn]
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.aliases["live"]
	var parts []string
	for v, w := range l.routing["live"] {
		parts = append(parts, fmt.Sprintf("%s:%v", v, w))
	}
	sort.Strings(parts)
	if len(parts) > 0 {
		out += "+" + strings.Join(parts, ",")
	}
	return out
}

// moves lists, in order, what each UpdateAlias of fn asked for.
func (f *shiftFix) moves(fn string) []string {
	l := f.lam.fns[fn]
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, in := range l.aliasInputs {
		s := aws.ToString(in.FunctionVersion)
		var parts []string
		if in.RoutingConfig != nil {
			for v, w := range in.RoutingConfig.AdditionalVersionWeights {
				parts = append(parts, fmt.Sprintf("%s:%v", v, w))
			}
		}
		sort.Strings(parts)
		if len(parts) > 0 {
			s += "+" + strings.Join(parts, ",")
		}
		out = append(out, s)
	}
	return out
}

func (f *shiftFix) opNames() []string {
	var names []string
	for _, op := range f.env.OpsSnapshot() {
		names = append(names, op.Name+":"+op.State)
	}
	return names
}

func (f *shiftFix) onlyAliasCalls() {
	f.t.Helper()
	for fn, l := range f.lam.fns {
		l.mu.Lock()
		for _, c := range l.calls {
			if c != "lambda:GetAlias" && c != "lambda:UpdateAlias" {
				f.t.Errorf("%s: %s was called; a shift only reads and moves the alias", fn, c)
			}
		}
		l.mu.Unlock()
	}
}

func (f *shiftFix) elapsed() time.Duration { return f.clock.Now().Sub(t0) }

func sameStrings(got, want []string) bool { return strings.Join(got, "|") == strings.Join(want, "|") }

func TestShiftMovesThroughTheStepsAndJudgesTheNewVersionEachInterval(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	out := f.run()
	f.want(out, "succeeded")
	if got := f.moves("orders-fn"); !sameStrings(got, []string{"7+8:0.1", "7+8:0.5", "8"}) {
		t.Errorf("moves = %v", got)
	}
	if got := f.alias("orders-fn"); got != "8" {
		t.Errorf("alias = %s, want 8 alone", got)
	}
	if got := f.opNames(); !sameStrings(got, []string{"shift-alias:done", "shift-alias:done", "update-alias:done"}) {
		t.Errorf("ops = %v", got)
	}
	if got := f.env.DoKeys(); !sameStrings(got, []string{"shift-alias:901:s1", "shift-alias:901:s2", "update-alias:901:s3"}) {
		t.Errorf("keys = %v", got)
	}
	// Two intervals of 5m, each followed by the 2m metric lag; the last step has none.
	if f.elapsed() != 14*time.Minute {
		t.Errorf("elapsed = %s, want 14m", f.elapsed())
	}
	calls := f.ev.metricsSeen()
	if len(calls) != 2 {
		t.Fatalf("metrics calls = %d, want 2", len(calls))
	}
	want := lambdametrics.Target{Function: "orders-fn", Qualifier: "live", ExecutedVersion: "8"}
	if calls[0].Target != want || !calls[0].Start.Equal(t0) || !calls[0].End.Equal(t0.Add(5*time.Minute)) {
		t.Errorf("first judgement = %+v", calls[0])
	}
	if !calls[1].Start.Equal(t0.Add(7*time.Minute)) || !calls[1].End.Equal(t0.Add(12*time.Minute)) {
		t.Errorf("second judgement window = %v to %v", calls[1].Start, calls[1].End)
	}
	if outputs := out.Outputs; outputs["version"] != "8" || outputs["previous"] != "7" || outputs["versions"] != "" {
		t.Errorf("outputs = %v", outputs)
	}
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil || res.Function != "orders-fn" || res.Version != "8" || res.PreviousVersion != "7" || res.Alias != "live" {
		t.Errorf("result = %+v (%v)", res, err)
	}
	f.onlyAliasCalls()
}

func TestShiftWithoutACheckOnlyWaitsTheIntervals(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Lambda.Check = nil
	f.step.Lambda.Steps = []int{50, 100}
	f.want(f.run(), "succeeded")
	if f.elapsed() != 5*time.Minute || len(f.ev.metricsSeen()) != 0 || f.ev.alarmCalls != 0 {
		t.Errorf("elapsed %s, metrics %d, alarms %d", f.elapsed(), len(f.ev.metricsSeen()), f.ev.alarmCalls)
	}
}

func TestShiftOfOneStepMovesStraightToTheNewVersion(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Lambda.Steps = []int{100}
	f.want(f.run(), "succeeded")
	if got := f.moves("orders-fn"); !sameStrings(got, []string{"8"}) || f.elapsed() != 0 || len(f.ev.metricsSeen()) != 0 {
		t.Errorf("moves %v, elapsed %s, metrics %d", got, f.elapsed(), len(f.ev.metricsSeen()))
	}
}

func TestShiftRevertsWhenTheCheckFailsAtTheSecondStep(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.ev.metrics = func(target lambdametrics.Target, _, _ time.Time, n int) (lambdametrics.MetricsVerdict, error) {
		if n == 2 {
			return failing(target, "error rate 4.2% is above the 1% allowed"), nil
		}
		return lambdametrics.MetricsVerdict{Target: target}, nil
	}
	out := f.run()
	f.want(out, "failed")
	if got := f.moves("orders-fn"); !sameStrings(got, []string{"7+8:0.1", "7+8:0.5", "7"}) || f.alias("orders-fn") != "7" {
		t.Errorf("moves %v, alias %s", got, f.alias("orders-fn"))
	}
	for _, want := range []string{"orders-fn", "error rate 4.2% is above the 1% allowed", "50%"} {
		if !strings.Contains(out.FailureShort, want) {
			t.Errorf("failure %q lacks %q", out.FailureShort, want)
		}
	}
	if got := f.opNames(); !sameStrings(got, []string{"shift-alias:done", "shift-alias:done", "revert-alias:done"}) {
		t.Errorf("ops = %v", got)
	}
	if got := f.env.DoKeys(); got[2] != "revert-alias:901:revert" {
		t.Errorf("keys = %v", got)
	}
	f.onlyAliasCalls()
}

func TestShiftRevertsEarlyWhenAnAlarmFiresDuringTheInterval(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Lambda.Check = &spec.LambdaCheck{Alarms: []string{"orders-errors"}}
	f.ev.alarms = func(n int) (lambdametrics.AlarmsVerdict, error) {
		if n == 4 {
			return lambdametrics.AlarmsVerdict{Failures: []string{`alarm "orders-errors" is in ALARM`}}, nil
		}
		return lambdametrics.AlarmsVerdict{}, nil
	}
	out := f.run()
	f.want(out, "failed")
	if f.alias("orders-fn") != "7" || len(f.ev.metricsSeen()) != 0 || f.elapsed() >= 5*time.Minute {
		t.Errorf("alias %s, metrics %d, elapsed %s", f.alias("orders-fn"), len(f.ev.metricsSeen()), f.elapsed())
	}
	if !strings.Contains(out.FailureShort, `alarm "orders-errors" is in ALARM`) {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestShiftACancelPutsTheAliasBackAndEndsCancelled(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.clock.onSleep = func(n int) {
		if n == 3 {
			f.env.SetCancel(true)
		}
	}
	out := f.run()
	f.want(out, "cancelled")
	if f.alias("orders-fn") != "7" || !sameStrings(f.moves("orders-fn"), []string{"7+8:0.1", "7"}) {
		t.Errorf("alias %s, moves %v", f.alias("orders-fn"), f.moves("orders-fn"))
	}
	if got := f.opNames(); !sameStrings(got, []string{"shift-alias:done", "revert-alias:done"}) {
		t.Errorf("ops = %v (the revert must go through although a cancel is requested)", got)
	}
}

func TestShiftTimesOutAndPutsTheAliasBack(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Timeout = 3 * time.Minute
	out := f.run()
	f.want(out, "failed")
	if f.alias("orders-fn") != "7" || !strings.Contains(out.FailureShort, "timed out after 3m0s") {
		t.Errorf("alias %s, failure %q", f.alias("orders-fn"), out.FailureShort)
	}
}

func TestShiftTimeoutCountsFromTheFirstChangeNotFromTheApproval(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Approvers = &spec.Approvers{Groups: []string{"platform"}}
	f.step.Lambda.Check = nil
	f.step.Lambda.Steps = []int{50, 100}
	f.step.Timeout = 20 * time.Minute
	f.waiter.Decide = func(approval.Request) approval.Decision {
		_ = f.clock.fakeClock.Sleep(context.Background(), 3*time.Hour) // the approval takes long
		return approval.Decision{Outcome: approval.Approved, By: []approval.Person{approvaltest.Approver}}
	}
	f.want(f.run(), "succeeded")
	if f.alias("orders-fn") != "8" {
		t.Errorf("alias = %s", f.alias("orders-fn"))
	}
}

func TestShiftKeepsRetryingACheckCloudWatchCannotAnswerUntilItSucceeds(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Lambda.Steps = []int{50, 100}
	f.ev.metrics = func(target lambdametrics.Target, _, _ time.Time, n int) (lambdametrics.MetricsVerdict, error) {
		if n <= 3 {
			return lambdametrics.MetricsVerdict{}, fmt.Errorf("cloudwatch:GetMetricData: connection refused")
		}
		return lambdametrics.MetricsVerdict{Target: target}, nil
	}
	f.want(f.run(), "succeeded")
	if len(f.ev.metricsSeen()) != 4 || f.alias("orders-fn") != "8" {
		t.Errorf("metrics calls %d, alias %s", len(f.ev.metricsSeen()), f.alias("orders-fn"))
	}
}

func TestShiftRevertsAndSaysSoWhenCloudWatchStaysUnreachableUntilTheTimeout(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Timeout = 10 * time.Minute
	f.ev.metrics = func(lambdametrics.Target, time.Time, time.Time, int) (lambdametrics.MetricsVerdict, error) {
		return lambdametrics.MetricsVerdict{}, fmt.Errorf("cloudwatch:GetMetricData: connection refused")
	}
	out := f.run()
	f.want(out, "failed")
	if f.alias("orders-fn") != "7" {
		t.Errorf("alias = %s", f.alias("orders-fn"))
	}
	for _, want := range []string{"CloudWatch", "could not be evaluated", "10m0s"} {
		if !strings.Contains(out.FailureShort, want) {
			t.Errorf("failure %q lacks %q", out.FailureShort, want)
		}
	}
}

func TestShiftMovesEveryFunctionInLockstepAndRevertsAllWhenOneMoveFails(t *testing.T) {
	f := newShiftFix(t, "fn-a", "fn-b")
	f.lam.fns["fn-b"].before["lambda:UpdateAlias"] = []error{nil, refusal(400, "InvalidParameterValueException")} // step 1 passes, step 2 is refused
	out := f.run()
	f.want(out, "failed")
	calls := f.lam.calls()
	var updates []string
	for _, c := range calls {
		if strings.HasPrefix(c, "lambda:UpdateAlias") {
			updates = append(updates, c)
		}
	}
	want := []string{"lambda:UpdateAlias fn-a", "lambda:UpdateAlias fn-b", "lambda:UpdateAlias fn-a", "lambda:UpdateAlias fn-b", "lambda:UpdateAlias fn-a", "lambda:UpdateAlias fn-b"}
	if !sameStrings(updates, want) {
		t.Errorf("updates = %v", updates)
	}
	if f.alias("fn-a") != "7" || f.alias("fn-b") != "7" {
		t.Errorf("aliases %s, %s", f.alias("fn-a"), f.alias("fn-b"))
	}
	if !strings.Contains(out.FailureShort, "fn-b") {
		t.Errorf("failure %q does not name fn-b", out.FailureShort)
	}
	keys := f.env.DoKeys()
	if keys[0] != "shift-alias:901:fn-a:s1" || keys[1] != "shift-alias:901:fn-b:s1" {
		t.Errorf("keys = %v", keys)
	}
	if got := keys[len(keys)-2:]; !sameStrings(got, []string{"revert-alias:901:fn-a:revert", "revert-alias:901:fn-b:revert"}) {
		t.Errorf("revert keys = %v", got)
	}
}

func TestShiftBothFunctionsAreAtThePercentageBeforeTheIntervalStarts(t *testing.T) {
	f := newShiftFix(t, "fn-a", "fn-b")
	f.ev.metrics = func(target lambdametrics.Target, _, _ time.Time, _ int) (lambdametrics.MetricsVerdict, error) {
		if got := f.alias("fn-a") + " " + f.alias("fn-b"); got != "7+8:0.1 7+8:0.1" && got != "7+8:0.5 7+8:0.5" {
			t.Errorf("at the judgement the aliases were %s", got)
		}
		return lambdametrics.MetricsVerdict{Target: target}, nil
	}
	out := f.run()
	f.want(out, "succeeded")
	if got := out.Outputs["versions"]; got != `{"fn-a":"8","fn-b":"8"}` || out.Outputs["version"] != "" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if n := len(f.ev.metricsSeen()); n != 4 {
		t.Errorf("metrics calls = %d, want one per function per interval", n)
	}
	var res Result
	_ = json.Unmarshal(out.Result, &res)
	if len(res.Functions) != 2 || res.Functions[1].Function != "fn-b" || res.Functions[1].Version != "8" || res.Functions[1].PreviousVersion != "7" {
		t.Errorf("result = %+v", res)
	}
}

func TestShiftRevertsFromTheNewVersionWhenTheLastMoveOfASecondFunctionFails(t *testing.T) {
	f := newShiftFix(t, "fn-a", "fn-b")
	f.step.Lambda.Steps = []int{100}
	f.lam.fns["fn-b"].before["lambda:UpdateAlias"] = []error{refusal(400, "InvalidParameterValueException")}
	out := f.run()
	f.want(out, "failed")
	if f.alias("fn-a") != "7" || f.alias("fn-b") != "7" {
		t.Errorf("aliases %s, %s", f.alias("fn-a"), f.alias("fn-b"))
	}
	if got := f.opNames(); !sameStrings(got, []string{"update-alias:done", "update-alias:failed", "revert-alias:done"}) {
		t.Errorf("ops = %v", got)
	}
}

func TestShiftUsesTheVersionTheDeployStepPublished(t *testing.T) {
	f := newShiftFix(t, "fn-a", "fn-b")
	for i := range f.planned {
		f.planned[i].TargetVersion, f.planned[i].TargetStep = "", "deploy"
	}
	f.env.LegResults = map[string][]byte{"deploy/orders": []byte(`{"functions":[{"function":"fn-a","version":"11"},{"function":"fn-b","version":"12"}]}`)}
	f.want(f.run(), "succeeded")
	if got := f.moves("fn-a"); !sameStrings(got, []string{"7+11:0.1", "7+11:0.5", "11"}) {
		t.Errorf("fn-a moves = %v", got)
	}
	if got := f.moves("fn-b"); !sameStrings(got, []string{"7+12:0.1", "7+12:0.5", "12"}) {
		t.Errorf("fn-b moves = %v", got)
	}
	if calls := f.ev.metricsSeen(); calls[1].Target.ExecutedVersion != "12" {
		t.Errorf("judged %+v", calls[1].Target)
	}
}

func TestShiftFailsBeforeChangingAnythingWhenTheDeployStepPublishedNothing(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.planned[0].TargetVersion, f.planned[0].TargetStep = "", "deploy"
	f.env.LegResults = map[string][]byte{"deploy/orders": []byte(`{"function":"orders-fn","alias":"live"}`)}
	out := f.run()
	f.want(out, "failed")
	if len(f.moves("orders-fn")) != 0 || !strings.Contains(out.FailureShort, "deploy") {
		t.Errorf("moves %v, failure %q", f.moves("orders-fn"), out.FailureShort)
	}
}

func TestShiftChangesNothingWhenTheAliasMovedSincePlanning(t *testing.T) {
	for name, set := range map[string]func(f *shiftFix){
		"another version": func(f *shiftFix) { f.lam.fns["orders-fn"].setAlias("live", "9") },
		"already split": func(f *shiftFix) {
			f.lam.fns["orders-fn"].routing["live"] = map[string]float64{"9": 0.3}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newShiftFix(t, "orders-fn")
			set(f)
			out := f.run()
			f.want(out, "failed")
			if len(f.moves("orders-fn")) != 0 || !strings.Contains(out.FailureShort, "nothing was changed") || len(f.waiter.Opened()) != 0 {
				t.Errorf("moves %v, failure %q", f.moves("orders-fn"), out.FailureShort)
			}
		})
	}
}

func TestShiftSucceedsWithoutChangesWhenEveryAliasIsAlreadyOnTheNewVersion(t *testing.T) {
	f := newShiftFix(t, "fn-a", "fn-b")
	f.step.Approvers = &spec.Approvers{Groups: []string{"platform"}}
	f.lam.fns["fn-a"].setAlias("live", "8")
	f.lam.fns["fn-b"].setAlias("live", "8")
	out := f.run()
	f.want(out, "succeeded")
	if len(f.moves("fn-a"))+len(f.moves("fn-b")) != 0 || len(f.waiter.Opened()) != 0 || out.Outputs["versions"] != `{"fn-a":"8","fn-b":"8"}` {
		t.Errorf("moves %v %v, approvals %d, outputs %v", f.moves("fn-a"), f.moves("fn-b"), len(f.waiter.Opened()), out.Outputs)
	}
}

func TestShiftOfAnAliasAlreadyOnTheTargetInThePlanAsksNoApproval(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Approvers = &spec.Approvers{Groups: []string{"platform"}}
	f.planned[0].TargetVersion, f.planned[0].InPlace = "7", true
	out := f.run()
	f.want(out, "succeeded")
	if len(f.moves("orders-fn")) != 0 || len(f.waiter.Opened()) != 0 || out.Outputs["version"] != "7" {
		t.Errorf("moves %v, approvals %d, outputs %v", f.moves("orders-fn"), len(f.waiter.Opened()), out.Outputs)
	}
}

func TestShiftAsksOnceForTheApprovalBeforeTheFirstChange(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Approvers = &spec.Approvers{Groups: []string{"platform"}}
	f.waiter.Decide = func(approval.Request) approval.Decision {
		if n := len(f.moves("orders-fn")); n != 0 {
			t.Errorf("%d moves before the approval", n)
		}
		return approval.Decision{Outcome: approval.Approved, By: []approval.Person{approvaltest.Approver}}
	}
	f.want(f.run(), "succeeded")
	opened := f.waiter.Opened()
	if len(opened) != 1 || opened[0].Request.Key != "shift" || opened[0].Leg != (approval.Leg{RunID: runID, LegID: legID}) || len(opened[0].Request.From.Groups) != 1 {
		t.Fatalf("approvals = %+v", opened)
	}
	if !strings.Contains(opened[0].Request.Title, "orders-fn") || !strings.Contains(opened[0].Request.Summary, "10%") {
		t.Errorf("request = %+v", opened[0].Request)
	}
}

func TestShiftRejectedApprovalChangesNothing(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Approvers = &spec.Approvers{Groups: []string{"platform"}}
	f.waiter.Decide = func(approval.Request) approval.Decision {
		return approval.Decision{Outcome: approval.Rejected, By: []approval.Person{approvaltest.Approver}, Comment: "not now"}
	}
	out := f.run()
	f.want(out, "failed")
	if len(f.moves("orders-fn")) != 0 || f.alias("orders-fn") != "7" {
		t.Errorf("moves %v", f.moves("orders-fn"))
	}
}

func TestShiftThatAsksForAnApprovalFailsWithoutAnApprovalEngine(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Approvers = &spec.Approvers{Groups: []string{"platform"}}
	f.noWaiter = true
	f.want(f.run(), "failed")
	if len(f.moves("orders-fn")) != 0 {
		t.Errorf("moves %v", f.moves("orders-fn"))
	}
}

// A takeover resumes the interval of the recorded step from its recorded start:
// the alias is not shifted again and the interval is not begun again.
func TestShiftTakeoverMidIntervalResumesWithoutShiftingAgain(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Lambda.Check = nil
	f.step.Lambda.Steps = []int{10, 100}
	ctx, cancel := context.WithCancel(context.Background())
	f.ctx = ctx
	f.clock.onSleep = func(n int) {
		if n == 2 {
			cancel() // the runner dies in the middle of the interval
		}
	}
	f.want(f.run(), "unknown")
	if f.alias("orders-fn") != "7+8:0.1" || len(f.moves("orders-fn")) != 1 {
		t.Fatalf("after the crash alias %s, moves %v", f.alias("orders-fn"), f.moves("orders-fn"))
	}
	f.ctx, f.clock.onSleep = context.Background(), nil
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if got := f.moves("orders-fn"); !sameStrings(got, []string{"7+8:0.1", "8"}) {
		t.Errorf("moves = %v", got)
	}
	if f.elapsed() != 5*time.Minute {
		t.Errorf("elapsed = %s: the interval was started again", f.elapsed())
	}
}

// A takeover after the runner died between the moves of two functions finishes
// the step, and does not move the first function again.
func TestShiftTakeoverBetweenTheMovesOfTwoFunctionsFinishesTheStep(t *testing.T) {
	f := newShiftFix(t, "fn-a", "fn-b")
	f.step.Lambda.Check = nil
	f.step.Lambda.Steps = []int{50, 100}
	ctx, cancel := context.WithCancel(context.Background())
	f.ctx = ctx
	// The runner dies as it sends fn-b's move: the call does not reach AWS and is left intended.
	f.lam.fns["fn-b"].onUpdateAlias = func(*fakeLambda) { cancel() }
	f.lam.fns["fn-b"].before["lambda:UpdateAlias"] = []error{errDropped}
	f.want(f.run(), "unknown")
	if f.alias("fn-a") != "7+8:0.5" || f.alias("fn-b") != "7" {
		t.Fatalf("after the crash %s, %s", f.alias("fn-a"), f.alias("fn-b"))
	}
	f.ctx, f.lam.fns["fn-b"].onUpdateAlias = context.Background(), nil
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if len(f.moves("fn-a")) != 2 || len(f.moves("fn-b")) != 3 || f.alias("fn-a") != "8" || f.alias("fn-b") != "8" {
		t.Errorf("moves %v %v, aliases %s %s", f.moves("fn-a"), f.moves("fn-b"), f.alias("fn-a"), f.alias("fn-b"))
	}
}

// A takeover after a crash during the revert finishes it: the revert call may
// have gone through or not.
func TestShiftTakeoverAfterACrashDuringTheRevertFinishesTheRevert(t *testing.T) {
	for name, inject := range map[string]func(l *fakeLambda){
		"the revert was applied":     func(l *fakeLambda) { l.after["lambda:UpdateAlias"] = []error{nil, errDropped} },
		"the revert was not applied": func(l *fakeLambda) { l.before["lambda:UpdateAlias"] = []error{nil, errDropped} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newShiftFix(t, "orders-fn")
			inject(f.lam.fns["orders-fn"])
			f.ev.metrics = func(target lambdametrics.Target, _, _ time.Time, _ int) (lambdametrics.MetricsVerdict, error) {
				return failing(target, "error rate 9.0% is above the 1% allowed"), nil
			}
			f.want(f.run(), "unknown") // the revert could not be confirmed
			if got := f.opNames(); !sameStrings(got, []string{"shift-alias:done", "revert-alias:intended"}) {
				t.Fatalf("ops after the crash = %v", got)
			}
			f.env.Attempt = 2
			out := f.run()
			f.want(out, "failed")
			if f.alias("orders-fn") != "7" || !strings.Contains(out.FailureShort, "error rate 9.0%") {
				t.Errorf("alias %s, failure %q", f.alias("orders-fn"), out.FailureShort)
			}
			if got := f.opNames(); len(f.moves("orders-fn")) < 1 || len(got) < 2 {
				t.Errorf("ops = %v", got)
			}
			if n := len(f.ev.metricsSeen()); n != 1 {
				t.Errorf("the takeover judged again (%d metrics calls)", n)
			}
		})
	}
}

// Somebody else moved the alias to a third version: the revert leaves it alone.
func TestShiftRevertLeavesAnAliasSomebodyElseMovedAsItIs(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.ev.metrics = func(target lambdametrics.Target, _, _ time.Time, _ int) (lambdametrics.MetricsVerdict, error) {
		f.lam.fns["orders-fn"].setAlias("live", "9")
		return failing(target, "error rate 9.0% is above the 1% allowed"), nil
	}
	out := f.run()
	f.want(out, "failed")
	if got := f.moves("orders-fn"); len(got) != 1 || !strings.Contains(out.FailureShort, "left as it is") {
		t.Errorf("moves %v, failure %q", got, out.FailureShort)
	}
}

func TestShiftReportsUnknownWhenTheRevertIsRefused(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.lam.fns["orders-fn"].before["lambda:UpdateAlias"] = []error{nil, refusal(400, "InvalidParameterValueException")}
	f.ev.metrics = func(target lambdametrics.Target, _, _ time.Time, _ int) (lambdametrics.MetricsVerdict, error) {
		return failing(target, "error rate 9.0% is above the 1% allowed"), nil
	}
	out := f.run()
	f.want(out, "unknown")
	if f.alias("orders-fn") != "7+8:0.1" || !strings.Contains(out.FailureShort, "orders-fn") {
		t.Errorf("alias %s, failure %q", f.alias("orders-fn"), out.FailureShort)
	}
}

// shiftOp is an operation of an earlier attempt of the shift, as the store holds it.
func shiftOp(id int, name, key, state string) store.Op {
	return store.Op{ID: int64(id), Seq: id, Name: name, Key: key, Intent: []byte(`{}`), Result: []byte(`{}`), State: state, At: t0}
}

// F2: the takeover inherits an intended move whose answer it cannot read; the
// revert is confirmed (the alias is on the old version), so the leg ends failed.
func TestShiftConfirmedRevertEndsFailedEvenWithAnUnansweredEarlierMove(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.env.Attempt = 2
	f.env.PresetOps = []store.Op{shiftOp(1, OpShiftAlias, "shift-alias:901:s1", "intended")}
	f.lam.fns["orders-fn"].before["lambda:GetAlias"] = []error{refusal(403, "AccessDeniedException")}
	f.want(f.run(), "failed")
	if f.alias("orders-fn") != "7" {
		t.Errorf("alias = %s", f.alias("orders-fn"))
	}
}

// T1: a revert operation is recorded but the checkpoint never said "reverting"
// (it could not be saved): the takeover still finishes the revert, never moves on.
func TestShiftARecordedRevertWithoutACheckpointIsFinishedNotAbandoned(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.env.Attempt = 2
	f.env.PresetOps = []store.Op{
		shiftOp(1, OpShiftAlias, "shift-alias:901:s1", "done"),
		shiftOp(2, OpRevertAlias, "revert-alias:901:revert", "done"),
	}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "an earlier attempt was putting the aliases back") || len(f.moves("orders-fn")) != 0 {
		t.Errorf("short %q, moves %v", out.FailureShort, f.moves("orders-fn"))
	}
}

// T2: a move recorded as made while the alias is not where it left it ends the
// leg instead of carrying on to the next step.
func TestShiftMoveRecordedDoneButNotInPlaceEndsTheLeg(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.env.Attempt = 2
	f.env.PresetOps = []store.Op{shiftOp(1, OpShiftAlias, "shift-alias:901:s1", "done")}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "not where this run moved it") || len(f.moves("orders-fn")) != 0 {
		t.Errorf("short %q, moves %v", out.FailureShort, f.moves("orders-fn"))
	}
}

// T3: the operations are ahead of the checkpoint: the takeover resumes at the
// step the operations show, with no revert and no move repeated.
func TestShiftTakeoverResumesAtTheStepTheOperationsShowWhenTheCheckpointIsBehind(t *testing.T) {
	f := newShiftFix(t, "orders-fn")
	f.step.Lambda.Check = nil
	f.env.Attempt = 2
	f.env.PresetOps = []store.Op{
		shiftOp(1, OpShiftAlias, "shift-alias:901:s1", "done"),
		shiftOp(2, OpShiftAlias, "shift-alias:901:s2", "done"),
	}
	lam := f.lam.fns["orders-fn"]
	lam.routing["live"] = map[string]float64{"8": 0.5}
	f.env.Resumed, _ = json.Marshal(shiftCheckpoint{Started: t0, Versions: map[string]string{"orders-fn": "8"}, Step: 1, StepStarted: t0})
	f.want(f.run(), "succeeded")
	if got := f.moves("orders-fn"); !sameStrings(got, []string{"8"}) {
		t.Errorf("moves = %v, want only the last move", got)
	}
}

// T4: some aliases on the new version and others on the old one: nothing is changed.
func TestShiftFailsWithoutChangesWhenOnlySomeAliasesAreOnTheNewVersion(t *testing.T) {
	f := newShiftFix(t, "fn-a", "fn-b")
	f.lam.fns["fn-a"].aliases["live"] = "8"
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "some aliases are on the new version already") || len(f.moves("fn-a"))+len(f.moves("fn-b")) != 0 || len(f.env.OpsSnapshot()) != 0 {
		t.Errorf("short %q", out.FailureShort)
	}
}
