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
	"github.com/rcss-labs/yumdrake/internal/store"
)

// restoreFixture runs the restore-lambda executor: run #40 moved the alias
// "live" from version 7 to version 8, and it points at 8 now.
type restoreFixture struct {
	*fixture
	pin manifest.RestoreLambda
}

func newRestoreFixture(t *testing.T) *restoreFixture {
	t.Helper()
	f := newFixture(t)
	f.aws.aliases["live"] = "8"
	return &restoreFixture{fixture: f, pin: manifest.RestoreLambda{
		SourceRun: 40, SourceStep: "deploy-fn", Function: function, Region: region, Alias: "live", BackTo: "7", SetVersion: "8", AliasNow: "8",
	}}
}

func (f *restoreFixture) run() queue.Outcome {
	f.t.Helper()
	plan := manifest.StepPlan{Name: "restore-lambda-deploy-fn", Use: "restore-lambda", RestoreLambda: &f.pin}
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
		Clients:   func(aws.Config) Clients { return Clients{Lambda: f.aws} },
		PollEvery: 3 * time.Second, DefaultTimeout: 10 * time.Minute, Clock: f.clock,
	}
	return NewRestore(d).Execute(context.Background(), f.env, task)
}

func TestARestoreMovesTheAliasBackToTheVersionItPointedAtBefore(t *testing.T) {
	f := newRestoreFixture(t)
	out := f.run()
	f.want(out, "succeeded")
	if f.aws.aliases["live"] != "7" || f.aws.called("lambda:UpdateAlias") != 1 {
		t.Errorf("alias = %s, UpdateAlias calls %d", f.aws.aliases["live"], f.aws.called("lambda:UpdateAlias"))
	}
	ops := f.env.OpsSnapshot()
	if len(ops) != 1 || ops[0].Name != OpUpdateAlias || ops[0].State != "done" {
		t.Fatalf("ops = %+v", ops)
	}
	// A restore is itself restorable: the intent says what the move did.
	var intent map[string]string
	if err := json.Unmarshal(ops[0].Intent, &intent); err != nil || intent["from"] != "8" || intent["to"] != "7" || intent["alias"] != "live" || intent["function"] != function {
		t.Errorf("intent = %v (%v)", intent, err)
	}
	if res := f.result(out); res.Version != "7" || res.PreviousVersion != "8" {
		t.Errorf("result = %+v", res)
	}
}

// Review focus 3: an alias somebody moved since is left where it is, and the leg says why.
func TestARestoreLeavesAnAliasThatWasMovedSinceTheRun(t *testing.T) {
	f := newRestoreFixture(t)
	f.aws.aliases["live"] = "9"
	out := f.run()
	f.want(out, "failed")
	if f.aws.aliases["live"] != "9" || f.aws.called("lambda:UpdateAlias") != 0 {
		t.Errorf("alias = %s, UpdateAlias calls %d", f.aws.aliases["live"], f.aws.called("lambda:UpdateAlias"))
	}
	want := `alias "live" points at version 9 now, not at version 8 that run #40 set: it was changed since, so it was left as it is`
	if out.FailureShort != want {
		t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
	}
}

func TestARestoreWhoseAliasAlreadyPointsBackChangesNothing(t *testing.T) {
	f := newRestoreFixture(t)
	f.aws.aliases["live"] = "7"
	f.want(f.run(), "succeeded")
	if f.aws.called("lambda:UpdateAlias") != 0 || !strings.Contains(f.log(), "already points at version 7") {
		t.Errorf("calls %v\n%s", f.aws.calls, f.log())
	}
}

func TestAnUnansweredAliasMoveOfARestoreIsReadBackAndNotRepeated(t *testing.T) {
	f := newRestoreFixture(t)
	f.aws.after["lambda:UpdateAlias"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if f.aws.called("lambda:UpdateAlias") != 1 || f.aws.aliases["live"] != "7" {
		t.Errorf("UpdateAlias %d times, alias %s", f.aws.called("lambda:UpdateAlias"), f.aws.aliases["live"])
	}
}

func TestARestoreWithAnUnreadablePlanIsNotRun(t *testing.T) {
	f := newRestoreFixture(t)
	f.pin = manifest.RestoreLambda{}
	f.want(f.run(), "failed")
	if len(f.aws.calls) != 0 {
		t.Errorf("calls = %v", f.aws.calls)
	}
}

// The second guard: the alias moves between the check at the start and the check before the call.
func TestARestoreWhoseAliasMovesAfterTheFirstCheckMakesNoCall(t *testing.T) {
	f := newRestoreFixture(t)
	f.aws.onGetAlias = func(l *fakeLambda, n int) {
		if n == 2 { // the read before the move
			l.setAlias("live", "99")
		}
	}
	out := f.run()
	f.want(out, "failed")
	if f.aws.called("lambda:UpdateAlias") != 0 || f.aws.aliases["live"] != "99" {
		t.Errorf("UpdateAlias %d, alias %s", f.aws.called("lambda:UpdateAlias"), f.aws.aliases["live"])
	}
}

// The AWS refusal: the alias moves after the last read and before the call.
func TestARestoreWhoseAliasMovesBetweenTheReadAndTheCallIsRefusedByAWS(t *testing.T) {
	f := newRestoreFixture(t)
	f.aws.onUpdateAlias = func(l *fakeLambda) { l.setAlias("live", "99") }
	out := f.run()
	f.want(out, "failed")
	if f.aws.aliases["live"] != "99" || !strings.Contains(out.FailureShort, "left as it is") {
		t.Errorf("alias %s, %q", f.aws.aliases["live"], out.FailureShort)
	}
}

func TestARestoreMovesTheAliasWithTheRevisionItReadAt(t *testing.T) {
	f := newRestoreFixture(t)
	f.aws.aliasRevision["live"] = 4
	f.want(f.run(), "succeeded")
	if len(f.aws.aliasInputs) != 1 || aws.ToString(f.aws.aliasInputs[0].RevisionId) != "rev-4" || !f.aws.singleAttempt["lambda:UpdateAlias"] {
		t.Errorf("inputs = %+v, single %v", f.aws.aliasInputs, f.aws.singleAttempt)
	}
}

func TestARestoreOfAnAliasThatSplitsTrafficMakesNoCall(t *testing.T) {
	f := newRestoreFixture(t)
	f.aws.routing["live"] = map[string]float64{"6": 0.2}
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != splitMessage || f.aws.called("lambda:UpdateAlias") != 0 {
		t.Errorf("%q, UpdateAlias %d", out.FailureShort, f.aws.called("lambda:UpdateAlias"))
	}
}

// Takeover: an alias move of the restore that did not go through is sent once more, with a fresh revision.
func TestATakeoverOfARestoreMovesTheAliasWithAFreshRevision(t *testing.T) {
	f := newRestoreFixture(t)
	f.aws.before["lambda:UpdateAlias"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.aws.mu.Lock()
	f.aws.aliasRevision["live"] += 3
	f.aws.mu.Unlock()
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if last := f.aws.aliasInputs[len(f.aws.aliasInputs)-1]; aws.ToString(last.RevisionId) != "rev-3" || f.aws.aliases["live"] != "7" {
		t.Errorf("revision %s, alias %s", aws.ToString(last.RevisionId), f.aws.aliases["live"])
	}
}
