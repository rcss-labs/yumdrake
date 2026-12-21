package lambdadeploy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
)

const (
	fnA = "orders-a"
	fnB = "orders-b"
)

// multiFixture is the fixture of a service with several functions behind one
// client. Function b already has one more version than a, so their published
// versions differ: a publishes 8, b publishes 9.
type multiFixture struct {
	*fixture
	fns   *fakeLambdas
	names []string
}

func newMultiFixture(t *testing.T, names ...string) *multiFixture {
	t.Helper()
	if len(names) == 0 {
		names = []string{fnA, fnB}
	}
	f := newFixture(t)
	m := &multiFixture{fixture: f, fns: newFakeLambdas(names...), names: names}
	f.plan.Lambda = nil
	for i, name := range names {
		fake := m.fns.fns[name]
		fake.settleReads = 2
		for j := 0; j < i; j++ {
			fake.versions = append(fake.versions, fakeVersion{number: string(rune('8' + j)), sha: "x" + string(rune('a'+j))})
		}
		f.plan.Lambdas = append(f.plan.Lambdas, manifest.PlannedLambda{
			Function: name, Region: region, PackageType: "Zip", CodeSHA256: "oldsha=", Alias: "live", AliasVersion: "7", Restorable: true,
		})
	}
	f.client = m.fns
	return m
}

func (m *multiFixture) fn(name string) *fakeLambda { return m.fns.fns[name] }

func (m *multiFixture) aliasOf(name string) string { return m.fn(name).aliases["live"] }

// opKeys lists the keys of the recorded operations as "name=state key".
func (m *multiFixture) ops() []string {
	var out []string
	for _, op := range m.env.OpsSnapshot() {
		out = append(out, op.Name+"="+op.State+" "+op.Key)
	}
	return out
}

func (m *multiFixture) index(calls []string, call string) int {
	for i, c := range calls {
		if c == call {
			return i
		}
	}
	return -1
}

func TestSeveralFunctionsAreUpdatedAndPublishedBeforeAnyAliasMoves(t *testing.T) {
	m := newMultiFixture(t)
	out := m.run()
	m.want(out, "succeeded")
	calls := m.fns.calls()
	lastPublish := max(m.index(calls, "lambda:PublishVersion "+fnA), m.index(calls, "lambda:PublishVersion "+fnB))
	firstMove := min(m.index(calls, "lambda:UpdateAlias "+fnA), m.index(calls, "lambda:UpdateAlias "+fnB))
	if lastPublish < 0 || firstMove < 0 || lastPublish > firstMove {
		t.Errorf("a publish came after an alias move:\n%s", strings.Join(calls, "\n"))
	}
	if m.index(calls, "lambda:UpdateFunctionCode "+fnA) > m.index(calls, "lambda:UpdateFunctionCode "+fnB) ||
		m.index(calls, "lambda:UpdateAlias "+fnA) > m.index(calls, "lambda:UpdateAlias "+fnB) {
		t.Errorf("the functions were not taken in the order of the block:\n%s", strings.Join(calls, "\n"))
	}
	if m.aliasOf(fnA) != "8" || m.aliasOf(fnB) != "9" {
		t.Errorf("aliases a=%s b=%s", m.aliasOf(fnA), m.aliasOf(fnB))
	}
	want := []string{"update-code=done update-code:901:" + fnA, "publish-version=done publish-version:901:" + fnA,
		"update-code=done update-code:901:" + fnB, "publish-version=done publish-version:901:" + fnB,
		"update-alias=done update-alias:901:" + fnA, "update-alias=done update-alias:901:" + fnB}
	if got := strings.Join(m.ops(), "|"); got != strings.Join(want, "|") {
		t.Errorf("ops\n got %s\nwant %s", got, strings.Join(want, "|"))
	}
}

func TestSeveralFunctionsReportTheirVersionsInTheOrderOfTheBlock(t *testing.T) {
	m := newMultiFixture(t)
	out := m.run()
	m.want(out, "succeeded")
	hash := zipHash(t, folderFiles)
	if len(out.Outputs) != 2 || out.Outputs["versions"] != `{"orders-a":"8","orders-b":"9"}` || out.Outputs["code_sha256"] != hash {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if _, has := out.Outputs["version"]; has {
		t.Errorf("a several-function leg has no single version: %v", out.Outputs)
	}
	res := m.result(out)
	if res.Function != "" || res.Version != "" || len(res.Functions) != 2 {
		t.Fatalf("result = %+v", res)
	}
	for i, want := range []FunctionResult{
		{Function: fnA, Alias: "live", Version: "8", PreviousVersion: "7", CodeSHA256: hash, State: "succeeded"},
		{Function: fnB, Alias: "live", Version: "9", PreviousVersion: "7", CodeSHA256: hash, State: "succeeded"},
	} {
		if res.Functions[i] != want {
			t.Errorf("function %d = %+v, want %+v", i, res.Functions[i], want)
		}
	}
	versions, err := PublishedVersions(out.Result)
	if err != nil || versions[fnA] != "8" || versions[fnB] != "9" {
		t.Errorf("PublishedVersions = %v (%v)", versions, err)
	}
}

func TestSeveralFunctionsWithoutAnAliasPublishAndMoveNothing(t *testing.T) {
	m := newMultiFixture(t)
	for i := range m.plan.Lambdas {
		m.plan.Lambdas[i].Alias, m.plan.Lambdas[i].AliasVersion, m.plan.Lambdas[i].Restorable = "", "", false
	}
	out := m.run()
	m.want(out, "succeeded")
	if len(m.published()) != 0 || m.fn(fnA).called("lambda:UpdateAlias") != 0 || m.fn(fnB).called("lambda:UpdateAlias") != 0 {
		t.Errorf("alias moved")
	}
	if out.Outputs["versions"] != `{"orders-a":"8","orders-b":"9"}` {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestSeveralFunctionsOneOfWhichAlreadyHoldsThePackage(t *testing.T) {
	m := newMultiFixture(t)
	m.fn(fnA).codeSHA = zipHash(t, folderFiles)
	out := m.run()
	m.want(out, "succeeded")
	res := m.result(out)
	if !res.Functions[0].Unchanged || res.Functions[1].Unchanged {
		t.Errorf("unchanged flags = %v %v", res.Functions[0].Unchanged, res.Functions[1].Unchanged)
	}
	if m.fn(fnA).called("lambda:UpdateFunctionCode") != 0 || m.fn(fnB).called("lambda:UpdateFunctionCode") != 1 {
		t.Errorf("updates a=%d b=%d", m.fn(fnA).called("lambda:UpdateFunctionCode"), m.fn(fnB).called("lambda:UpdateFunctionCode"))
	}
	if m.aliasOf(fnA) == "7" || m.aliasOf(fnB) != "9" {
		t.Errorf("aliases a=%s b=%s", m.aliasOf(fnA), m.aliasOf(fnB))
	}
}

func TestSeveralFunctionsWithoutAnAliasSayWhichWereUpToDateAndWhichUpdated(t *testing.T) {
	m := newMultiFixture(t)
	for i := range m.plan.Lambdas {
		m.plan.Lambdas[i].Alias, m.plan.Lambdas[i].AliasVersion, m.plan.Lambdas[i].Restorable = "", "", false
	}
	m.fn(fnA).codeSHA = zipHash(t, folderFiles)
	out := m.run()
	m.want(out, "succeeded")
	log := m.log()
	short := shortHash(zipHash(t, folderFiles))
	for _, want := range []string{
		"Package hash " + short + " equals the function's current CodeSha256 " + short + ": same code, upload skipped.",
		"Package hash " + short + " differs from the function's current CodeSha256 oldsha=: updating the code.",
		"The code of " + fnB + " is updated and a version of it is published.",
		"The code of " + fnA + " was already up to date (same hash).",
		"The step has no alias, so no alias was moved and nothing can be restored.",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, fnA+", "+fnB+" is updated") || strings.Contains(log, "The code of "+fnA+" is updated") {
		t.Errorf("log claims the unchanged function was updated:\n%s", log)
	}
}

func TestAnAliasMovedSincePlanningStopsSeveralFunctionsBeforeAnyChange(t *testing.T) {
	m := newMultiFixture(t)
	m.fn(fnB).aliases["live"] = "6"
	out := m.run()
	m.want(out, "failed")
	if !strings.Contains(out.FailureShort, fnB) || !strings.Contains(out.FailureShort, "nothing was changed") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if len(m.fn(fnA).updates) != 0 || len(m.ops()) != 0 {
		t.Errorf("something was changed: %v", m.ops())
	}
}

func TestAFailedSecondAliasMoveMovesTheFirstAliasBack(t *testing.T) {
	m := newMultiFixture(t)
	m.fn(fnB).before["lambda:UpdateAlias"] = []error{refusal(403, "AccessDeniedException")}
	out := m.run()
	m.want(out, "failed")
	if m.aliasOf(fnA) != "7" || m.aliasOf(fnB) != "7" {
		t.Errorf("aliases a=%s b=%s, want both back on 7", m.aliasOf(fnA), m.aliasOf(fnB))
	}
	for _, want := range []string{fnB, "AccessDeniedException", "the alias of " + fnA + " was moved back"} {
		if !strings.Contains(out.FailureShort, want) {
			t.Errorf("FailureShort %q lacks %q", out.FailureShort, want)
		}
	}
	m.noRawAWSText(out)
	if !contains(m.ops(), "revert-alias=done revert-alias:901:"+fnA) {
		t.Errorf("ops = %v", m.ops())
	}
	for _, op := range m.env.OpsSnapshot() {
		if op.Name != OpRevertAlias {
			continue
		}
		var intent map[string]string
		if err := json.Unmarshal(op.Intent, &intent); err != nil || intent["function"] != fnA || intent["alias"] != "live" || intent["from"] != "8" || intent["to"] != "7" || intent["region"] != region {
			t.Errorf("revert intent = %v (%v)", intent, err)
		}
	}
	res := m.result(out)
	states := []string{res.Functions[0].State, res.Functions[1].State}
	if states[0] != "moved back" || states[1] != "failed" {
		t.Errorf("states = %v", states)
	}
}

func TestAnAliasSomebodyElseMovedDuringTheMovesMovesTheFirstAliasBack(t *testing.T) {
	m := newMultiFixture(t)
	m.fn(fnB).onUpdateAlias = func(f *fakeLambda) { f.setAlias("live", "6") }
	out := m.run()
	m.want(out, "failed")
	if m.aliasOf(fnA) != "7" || m.aliasOf(fnB) != "6" {
		t.Errorf("aliases a=%s b=%s: b is the other deployer's and must be left", m.aliasOf(fnA), m.aliasOf(fnB))
	}
	if !strings.Contains(out.FailureShort, fnB) || !strings.Contains(out.FailureShort, "the alias of "+fnA+" was moved back") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestTheFirstAliasMoveFailingMovesNothingBack(t *testing.T) {
	m := newMultiFixture(t)
	m.fn(fnA).before["lambda:UpdateAlias"] = []error{refusal(403, "AccessDeniedException")}
	out := m.run()
	m.want(out, "failed")
	if strings.Contains(strings.Join(m.ops(), " "), OpRevertAlias) || m.fn(fnB).called("lambda:UpdateAlias") != 0 {
		t.Errorf("ops = %v", m.ops())
	}
	if !strings.Contains(out.FailureShort, fnA) || !strings.Contains(out.FailureShort, "no alias was moved") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestAFailedCompensationIsUnknownAndSaysWhereEachAliasIs(t *testing.T) {
	m := newMultiFixture(t)
	m.fn(fnB).before["lambda:UpdateAlias"] = []error{refusal(403, "AccessDeniedException")}
	m.fn(fnA).before["lambda:UpdateAlias"] = []error{nil, refusal(403, "AccessDeniedException")} // the move passes, the move back does not
	out := m.run()
	m.want(out, "unknown")
	if m.aliasOf(fnA) != "8" {
		t.Errorf("alias a = %s", m.aliasOf(fnA))
	}
	for _, want := range []string{fnA, "could not be moved back", "version 8"} {
		if !strings.Contains(out.FailureShort, want) {
			t.Errorf("FailureShort %q lacks %q", out.FailureShort, want)
		}
	}
	if st := m.result(out).Functions[0].State; st != "unknown" {
		t.Errorf("state of a = %q", st)
	}
}

func TestACancelDuringTheAliasMovesMovesTheMovedAliasesBack(t *testing.T) {
	m := newMultiFixture(t)
	m.env.AfterDo = func(e *runnertest.Env) {
		for _, op := range e.OpsSnapshot() {
			if op.Name == OpUpdateAlias && op.State == "done" {
				e.SetCancel(true)
			}
		}
	}
	out := m.run()
	m.want(out, "cancelled")
	if m.aliasOf(fnA) != "7" || m.aliasOf(fnB) != "7" || m.fn(fnB).called("lambda:UpdateAlias") != 0 {
		t.Errorf("aliases a=%s b=%s, b updates %d", m.aliasOf(fnA), m.aliasOf(fnB), m.fn(fnB).called("lambda:UpdateAlias"))
	}
	if !contains(m.ops(), "revert-alias=done revert-alias:901:"+fnA) {
		t.Errorf("ops = %v", m.ops())
	}
	if !strings.Contains(out.FailureShort, "the alias of "+fnA+" was moved back") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestACancelBetweenFunctionsStopsBeforeTheNextChange(t *testing.T) {
	m := newMultiFixture(t)
	m.env.AfterDo = func(e *runnertest.Env) {
		for _, op := range e.OpsSnapshot() {
			if op.Name == OpPublishVersion && op.State == "done" {
				e.SetCancel(true)
			}
		}
	}
	out := m.run()
	m.want(out, "cancelled")
	if m.fn(fnB).called("lambda:UpdateFunctionCode") != 0 || m.fn(fnA).called("lambda:UpdateAlias") != 0 || m.aliasOf(fnA) != "7" {
		t.Errorf("b updates %d, a alias moves %d", m.fn(fnB).called("lambda:UpdateFunctionCode"), m.fn(fnA).called("lambda:UpdateAlias"))
	}
	if !strings.Contains(out.FailureShort, fnA) {
		t.Errorf("FailureShort = %q should name what was done", out.FailureShort)
	}
}

func TestACancelBeforeAnythingIsChangedEndsCancelled(t *testing.T) {
	m := newMultiFixture(t)
	m.env.Cancel = true
	m.want(m.run(), "cancelled")
	if len(m.fns.calls()) != 0 {
		t.Errorf("calls = %v", m.fns.calls())
	}
}

// A crash between the two alias moves: the takeover finds a moved, reads b and moves it.
func TestATakeoverAfterACrashBetweenAliasMovesFinishesTheMoves(t *testing.T) {
	m := newMultiFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	m.ctx = ctx
	// The runner dies as b's move is sent: the call never goes through.
	m.fn(fnB).onUpdateAlias = func(*fakeLambda) { cancel() }
	m.fn(fnB).before["lambda:UpdateAlias"] = []error{context.Canceled}
	m.want(m.run(), "unknown")
	if m.aliasOf(fnA) != "8" || m.aliasOf(fnB) != "7" {
		t.Fatalf("after the crash a=%s b=%s", m.aliasOf(fnA), m.aliasOf(fnB))
	}
	m.fn(fnB).onUpdateAlias = nil
	m.ctx = context.Background()
	m.env.Attempt++
	updatesBefore := m.fn(fnA).called("lambda:UpdateFunctionCode") + m.fn(fnB).called("lambda:UpdateFunctionCode")
	out := m.run()
	m.want(out, "succeeded")
	if m.aliasOf(fnA) != "8" || m.aliasOf(fnB) != "9" {
		t.Errorf("aliases a=%s b=%s", m.aliasOf(fnA), m.aliasOf(fnB))
	}
	if got := m.fn(fnA).called("lambda:UpdateFunctionCode") + m.fn(fnB).called("lambda:UpdateFunctionCode"); got != updatesBefore {
		t.Errorf("the takeover updated the code again")
	}
	if m.fn(fnA).called("lambda:UpdateAlias") != 1 || m.fn(fnA).called("lambda:PublishVersion") != 1 || m.fn(fnB).called("lambda:PublishVersion") != 1 {
		t.Errorf("a alias moves %d, publishes a=%d b=%d", m.fn(fnA).called("lambda:UpdateAlias"), m.fn(fnA).called("lambda:PublishVersion"), m.fn(fnB).called("lambda:PublishVersion"))
	}
	if out.Outputs["versions"] != `{"orders-a":"8","orders-b":"9"}` {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

// A crash while a's alias move was unanswered: the takeover reads it back and does not repeat it.
func TestATakeoverAfterAnUnansweredAliasMoveOfTheFirstFunctionDoesNotRepeatIt(t *testing.T) {
	m := newMultiFixture(t)
	m.fn(fnA).after["lambda:UpdateAlias"] = []error{errDropped}
	m.want(m.run(), "unknown")
	m.env.Attempt++
	m.want(m.run(), "succeeded")
	if m.fn(fnA).called("lambda:UpdateAlias") != 1 || m.aliasOf(fnA) != "8" || m.aliasOf(fnB) != "9" {
		t.Errorf("a alias moves %d, aliases a=%s b=%s", m.fn(fnA).called("lambda:UpdateAlias"), m.aliasOf(fnA), m.aliasOf(fnB))
	}
}

// A crash after a was moved and b's move was refused, before a was moved back:
// the takeover reaches the same failure and moves a back.
func TestATakeoverAfterAFailedMoveStillMovesTheFirstAliasBack(t *testing.T) {
	m := newMultiFixture(t)
	m.fn(fnB).before["lambda:UpdateAlias"] = []error{refusal(403, "AccessDeniedException")}
	ctx, cancel := context.WithCancel(context.Background())
	m.ctx = ctx
	m.env.AfterDo = func(e *runnertest.Env) {
		for _, op := range e.OpsSnapshot() {
			if op.Name == OpUpdateAlias && op.State == "failed" {
				cancel()
			}
		}
	}
	out := m.run()
	if m.aliasOf(fnA) != "8" || contains(m.ops(), "revert-alias=done revert-alias:901:"+fnA) {
		t.Fatalf("setup: outcome %q, a=%s, ops %v", out.State, m.aliasOf(fnA), m.ops())
	}
	m.env.AfterDo, m.ctx = nil, context.Background()
	m.env.Attempt++
	out = m.run()
	m.want(out, "failed")
	if m.aliasOf(fnA) != "7" || m.fn(fnA).called("lambda:UpdateAlias") != 2 {
		t.Errorf("a = %s, moves of a %d", m.aliasOf(fnA), m.fn(fnA).called("lambda:UpdateAlias"))
	}
}

// A crash during the move back: the takeover finishes the compensation and never moves forward again.
func TestATakeoverAfterACrashDuringTheMoveBackFinishesItAndFails(t *testing.T) {
	m := newMultiFixture(t)
	m.fn(fnB).before["lambda:UpdateAlias"] = []error{refusal(403, "AccessDeniedException")}
	m.fn(fnA).after["lambda:UpdateAlias"] = []error{nil, errDropped} // the move back goes through, its answer is lost
	m.want(m.run(), "unknown")
	if m.aliasOf(fnA) != "7" {
		t.Fatalf("a = %s", m.aliasOf(fnA))
	}
	m.env.Attempt++
	out := m.run()
	m.want(out, "failed")
	if m.aliasOf(fnA) != "7" || m.aliasOf(fnB) != "7" || m.fn(fnA).called("lambda:UpdateAlias") != 2 {
		t.Errorf("a=%s b=%s, moves of a %d", m.aliasOf(fnA), m.aliasOf(fnB), m.fn(fnA).called("lambda:UpdateAlias"))
	}
	if !strings.Contains(out.FailureShort, "the alias of "+fnA+" was moved back") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

// A takeover after the first function's update was recorded done does not send it again,
// and the checkpoint keeps each function's own hash and version.
func TestATakeoverInTheCodePhaseContinuesEachFunctionFromItsOwnRecord(t *testing.T) {
	m := newMultiFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	m.ctx = ctx
	m.env.AfterDo = func(e *runnertest.Env) {
		for _, op := range e.OpsSnapshot() {
			if op.Name == OpPublishVersion && op.State == "done" {
				cancel()
			}
		}
	}
	m.want(m.run(), "unknown")
	var saved struct {
		Package   string                    `json:"package"`
		Functions map[string]map[string]any `json:"functions"`
	}
	if err := json.Unmarshal(m.env.Resumed, &saved); err != nil || saved.Package == "" || saved.Functions[fnA]["version"] != "8" || saved.Functions[fnB]["version"] != nil {
		t.Fatalf("checkpoint %s (%v)", m.env.Resumed, err)
	}
	m.env.AfterDo, m.ctx = nil, context.Background()
	m.env.Attempt++
	out := m.run()
	m.want(out, "succeeded")
	if m.fn(fnA).called("lambda:UpdateFunctionCode") != 1 || m.fn(fnB).called("lambda:UpdateFunctionCode") != 1 || m.fn(fnA).called("lambda:PublishVersion") != 1 {
		t.Errorf("updates a=%d b=%d, publishes a=%d", m.fn(fnA).called("lambda:UpdateFunctionCode"), m.fn(fnB).called("lambda:UpdateFunctionCode"), m.fn(fnA).called("lambda:PublishVersion"))
	}
	if m.aliasOf(fnA) != "8" || m.aliasOf(fnB) != "9" {
		t.Errorf("aliases a=%s b=%s", m.aliasOf(fnA), m.aliasOf(fnB))
	}
}

// One function's code being replaced by somebody else stops the leg before any alias moves.
func TestAFunctionWhoseCodeWasReplacedStopsSeveralFunctionsBeforeTheAliases(t *testing.T) {
	m := newMultiFixture(t)
	m.fn(fnB).settleSHA = "theirs="
	out := m.run()
	m.want(out, "failed")
	if m.aliasOf(fnA) != "7" || m.aliasOf(fnB) != "7" || !strings.Contains(out.FailureShort, fnB) {
		t.Errorf("a=%s b=%s %q", m.aliasOf(fnA), m.aliasOf(fnB), out.FailureShort)
	}
	if m.fn(fnA).called("lambda:UpdateAlias") != 0 {
		t.Errorf("an alias was moved")
	}
}

func TestSeveralFunctionsWithAnUnreadablePlanAreNotRun(t *testing.T) {
	m := newMultiFixture(t)
	m.plan.Lambdas[1].Function = fnA // two entries for one function
	m.want(m.run(), "failed")
	if len(m.fns.calls()) != 0 {
		t.Errorf("calls = %v", m.fns.calls())
	}
}

func TestASingleFunctionLegKeepsItsKeysAndOutputs(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(), "succeeded")
	for _, key := range []string{"update-code:901", "publish-version:901", "update-alias:901"} {
		if !contains(f.env.DoKeys(), key) {
			t.Errorf("key %s missing from %v", key, f.env.DoKeys())
		}
	}
}
