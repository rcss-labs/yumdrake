package lambdadeploy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// manyRestoreFixture runs restore-lambda for a deploy of run #40 that moved
// the alias "live" of two functions: a from 7 to 8, b from 7 to 9.
type manyRestoreFixture struct {
	*multiFixture
	pins []manifest.RestoreLambda
}

func newManyRestoreFixture(t *testing.T) *manyRestoreFixture {
	t.Helper()
	m := newMultiFixture(t)
	m.fn(fnA).aliases["live"], m.fn(fnB).aliases["live"] = "8", "9"
	return &manyRestoreFixture{multiFixture: m, pins: []manifest.RestoreLambda{
		{SourceRun: 40, SourceStep: "deploy-fn", Function: fnA, Region: region, Alias: "live", BackTo: "7", SetVersion: "8", AliasNow: "8"},
		{SourceRun: 40, SourceStep: "deploy-fn", Function: fnB, Region: region, Alias: "live", BackTo: "7", SetVersion: "9", AliasNow: "9"},
	}}
}

func (f *manyRestoreFixture) run() queue.Outcome {
	f.t.Helper()
	plan := manifest.StepPlan{Name: "restore-lambda-deploy-fn", Use: "restore-lambda", RestoreLambdas: f.pins}
	raw, err := json.Marshal(manifest.Manifest{ID: "m2", RunID: runID, AWSAccount: account,
		Services: []manifest.Service{{Name: "orders", Steps: []manifest.StepPlan{plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "orders", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw},
		Step: &store.RunStep{Name: "restore-lambda-deploy-fn", Use: "restore-lambda"},
	}
	d := Deps{
		AWS:       func(context.Context, string, string, string) (aws.Config, error) { return aws.Config{}, nil },
		Clients:   func(aws.Config) Clients { return Clients{Lambda: f.fns} },
		PollEvery: 3 * time.Second, DefaultTimeout: 10 * time.Minute, Clock: f.clock,
	}
	return NewRestore(d).Execute(f.ctx, f.env, task)
}

func TestARestoreOfSeveralFunctionsPutsEveryAliasBack(t *testing.T) {
	f := newManyRestoreFixture(t)
	out := f.run()
	f.want(out, "succeeded")
	if f.aliasOf(fnA) != "7" || f.aliasOf(fnB) != "7" {
		t.Errorf("aliases a=%s b=%s", f.aliasOf(fnA), f.aliasOf(fnB))
	}
	want := []string{"update-alias=done update-alias:901:" + fnA, "update-alias=done update-alias:901:" + fnB}
	if got := strings.Join(f.ops(), "|"); got != strings.Join(want, "|") {
		t.Errorf("ops\n got %s\nwant %s", got, strings.Join(want, "|"))
	}
	for i, op := range f.env.OpsSnapshot() {
		var intent map[string]string
		pin := f.pins[i]
		if err := json.Unmarshal(op.Intent, &intent); err != nil || intent["function"] != pin.Function || intent["from"] != pin.SetVersion || intent["to"] != "7" || intent["alias"] != "live" {
			t.Errorf("intent %d = %v (%v)", i, intent, err)
		}
	}
	res := f.result(out)
	if len(res.Functions) != 2 || res.Function != "" {
		t.Fatalf("result = %+v", res)
	}
	for i, pin := range f.pins {
		want := FunctionResult{Function: pin.Function, Alias: "live", Version: "7", PreviousVersion: pin.SetVersion, State: "succeeded"}
		if res.Functions[i] != want {
			t.Errorf("function %d = %+v, want %+v", i, res.Functions[i], want)
		}
	}
}

func TestARestoreOfSeveralFunctionsLeavesAnAliasSomebodyMovedAndRestoresTheOthers(t *testing.T) {
	f := newManyRestoreFixture(t)
	f.fn(fnA).aliases["live"] = "99"
	out := f.run()
	f.want(out, "failed")
	if f.aliasOf(fnA) != "99" || f.aliasOf(fnB) != "7" || f.fn(fnA).called("lambda:UpdateAlias") != 0 {
		t.Errorf("aliases a=%s b=%s, moves of a %d", f.aliasOf(fnA), f.aliasOf(fnB), f.fn(fnA).called("lambda:UpdateAlias"))
	}
	if !strings.Contains(out.FailureShort, fnA) || !strings.Contains(out.FailureShort, "left as it is") || strings.Contains(out.FailureShort, fnB) {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	res := f.result(out)
	if res.Functions[0].State != "left as it is" || res.Functions[1].State != "succeeded" {
		t.Errorf("states = %q, %q", res.Functions[0].State, res.Functions[1].State)
	}
}

func TestARestoreOfSeveralFunctionsWhoseAliasesAreBackAlreadyChangesNothing(t *testing.T) {
	f := newManyRestoreFixture(t)
	f.fn(fnA).aliases["live"], f.fn(fnB).aliases["live"] = "7", "7"
	f.want(f.run(), "succeeded")
	if f.fn(fnA).called("lambda:UpdateAlias")+f.fn(fnB).called("lambda:UpdateAlias") != 0 {
		t.Errorf("calls = %v", f.fns.calls())
	}
}

func TestARestoreOfSeveralFunctionsPutsBackTheWeightsOfASplit(t *testing.T) {
	f := newManyRestoreFixture(t)
	f.pins[1].BackToWeights = map[string]float64{"6": 0.25}
	f.want(f.run(), "succeeded")
	if len(f.fn(fnB).aliasInputs) != 1 {
		t.Fatalf("UpdateAlias inputs of b = %d", len(f.fn(fnB).aliasInputs))
	}
	in := f.fn(fnB).aliasInputs[0]
	if aws.ToString(in.FunctionVersion) != "7" || in.RoutingConfig == nil || in.RoutingConfig.AdditionalVersionWeights["6"] != 0.25 {
		t.Errorf("input = %+v", in)
	}
	if got := f.fn(fnB).routing["live"]; got["6"] != 0.25 {
		t.Errorf("routing of b = %v", got)
	}
	if f.fn(fnA).routing["live"] != nil || f.fn(fnA).aliasInputs[0].RoutingConfig != nil {
		t.Errorf("a was put back on one version: %+v", f.fn(fnA).aliasInputs[0])
	}
}

func TestARestoreOfOneFunctionPutsBackTheWeightsOfASplit(t *testing.T) {
	f := newRestoreFixture(t)
	f.pin.BackToWeights = map[string]float64{"6": 0.5}
	f.want(f.run(), "succeeded")
	if got := f.aws.routing["live"]; got["6"] != 0.5 || f.aws.aliases["live"] != "7" {
		t.Errorf("alias %s, routing %v", f.aws.aliases["live"], got)
	}
}

func TestAnUnansweredAliasMoveOfARestoreOfSeveralFunctionsIsReadBackAndNotRepeated(t *testing.T) {
	f := newManyRestoreFixture(t)
	f.fn(fnB).after["lambda:UpdateAlias"] = []error{errDropped}
	f.want(f.run(), "unknown")
	if f.aliasOf(fnA) != "7" {
		t.Fatalf("a = %s", f.aliasOf(fnA))
	}
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if f.fn(fnA).called("lambda:UpdateAlias") != 1 || f.fn(fnB).called("lambda:UpdateAlias") != 1 || f.aliasOf(fnB) != "7" {
		t.Errorf("moves a=%d b=%d, b = %s", f.fn(fnA).called("lambda:UpdateAlias"), f.fn(fnB).called("lambda:UpdateAlias"), f.aliasOf(fnB))
	}
}

func TestACancelledRestoreOfSeveralFunctionsStopsBeforeTheNextAlias(t *testing.T) {
	f := newManyRestoreFixture(t)
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	out := f.run()
	f.want(out, "cancelled")
	if f.aliasOf(fnA) != "7" || f.aliasOf(fnB) != "9" || !strings.Contains(out.FailureShort, fnA) {
		t.Errorf("a=%s b=%s %q", f.aliasOf(fnA), f.aliasOf(fnB), out.FailureShort)
	}
}

func TestARestoreOfSeveralFunctionsWithAnUnreadablePlanIsNotRun(t *testing.T) {
	f := newManyRestoreFixture(t)
	f.pins[1].BackTo = ""
	f.want(f.run(), "failed")
	if len(f.fns.calls()) != 0 {
		t.Errorf("calls = %v", f.fns.calls())
	}
}
