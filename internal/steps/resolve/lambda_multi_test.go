package resolve_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const fnName2 = "orders-worker-prod"

// A service whose block names one function plans and restores exactly as it
// did before several functions existed: the pinned plan and its check names,
// statuses and words are compared with what the earlier behaviour produced.
func TestSingleFunctionLambdaPlansAreUnchanged(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live"), invokeStep(`{"a":1}`, "live")})
	h.world.objects[account]["builds/orders/1.2.3.zip"] = memObject{data: []byte("zip bytes"), versionID: "ver-1"}
	_, m := h.run(t, task)
	wantSteps := `[{"name":"deploy-fn","use":"lambda-deploy","from":"s3://builds/orders/1.2.3.zip","source":{"prefix":false,"count":1,"total_size":9,"objects":[{"key":"orders/1.2.3.zip","etag":"\"91e39f164925e8b875b65c81497a0106\"","version_id":"ver-1","size":9}]},"lambda":{"function":"orders-handler-prod","region":"eu-west-1","package_type":"Zip","code_sha256":"oldhash=","alias":"live","alias_version":"7","restorable":true}},{"name":"warm","use":"lambda-invoke","expect_text":"\"ok\":true","lambda":{"function":"orders-handler-prod","region":"eu-west-1","package_type":"Zip","restorable":false},"payload":"{\"a\":1}","qualifier":"live"}]`
	wantChecks := `[{"name":"function exists deploy-fn","service":"orders","status":"passed","detail":"function orders-handler-prod in eu-west-1: Zip, state Active, last update Successful"},{"name":"package type matches deploy-fn","service":"orders","status":"passed","detail":"the step gives a zip, as the function is deployed"},{"name":"alias exists deploy-fn","service":"orders","status":"passed","detail":"alias live points at version 7"},{"name":"restore possible deploy-fn","service":"orders","status":"passed","detail":"Restore points alias live back at version 7"},{"name":"function exists warm","service":"orders","status":"passed","detail":"function orders-handler-prod in eu-west-1: Zip, state Active, last update Successful"},{"name":"qualifier exists warm","service":"orders","status":"passed","detail":"orders-handler-prod:live exists"},{"name":"source readable deploy-fn","service":"orders","status":"passed","detail":"9 bytes, version ver-1"},{"name":"write permission","service":"orders","status":"not_verified","detail":"cannot be proven without writing; the first write is the proof"},{"name":"write permission","service":"plain","status":"not_verified","detail":"cannot be proven without writing; the first write is the proof"}]`
	if got := mustMarshal(t, serviceOf(t, m, "orders").Steps); got != wantSteps {
		t.Errorf("steps changed:\n got %s\nwant %s", got, wantSteps)
	}
	if got := mustMarshal(t, m.Checks); got != wantChecks {
		t.Errorf("checks changed:\n got %s\nwant %s", got, wantChecks)
	}

	rh, restore := lambdaRestoreHarness(t)
	_, rm := rh.run(t, restore)
	wantRestore := `[{"name":"restore-lambda-deploy-fn","use":"restore-lambda","restore_lambda":{"source_run":40,"source_step":"deploy-fn","function":"orders-handler-prod","region":"eu-west-1","alias":"live","back_to":"7","set_version":"8","alias_now":"8"}}]`
	wantRestoreChecks := `[{"name":"alias unchanged deploy-fn","service":"orders","status":"passed","detail":"alias live still points at version 8, which run #40 set"},{"name":"previous version exists deploy-fn","service":"orders","status":"passed","detail":"version 7 of orders-handler-prod exists; Restore points alias live back at it"}]`
	if got := mustMarshal(t, serviceOf(t, rm, "orders").Steps); got != wantRestore {
		t.Errorf("restore steps changed:\n got %s\nwant %s", got, wantRestore)
	}
	if got := mustMarshal(t, rm.Checks); got != wantRestoreChecks {
		t.Errorf("restore checks changed:\n got %s\nwant %s", got, wantRestoreChecks)
	}
}

func mustMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// newMultiLambdaHarness is the lambda harness whose service "orders" names two
// functions, fnName and fnName2, each with an alias "live" on version 7.
func newMultiLambdaHarness(t *testing.T, steps []spec.Step) (*lambdaHarness, queue.Claimed) {
	t.Helper()
	h, task := newLambdaHarness(t, steps)
	h.fn.fns[fnName2] = &fakeFunction{
		packageType: lambdatypes.PackageTypeZip, codeSHA: "otherhash=", state: lambdatypes.StateActive, lastUpdate: lambdatypes.LastUpdateStatusSuccessful,
		aliases: map[string]string{"live": "7"}, versions: []string{"6", "7"},
	}
	useInventory(h.frontendHarness, spec.ServiceEnv{
		ECRRepository: fnRepoURI,
		Vars:          map[string]string{"mode": "warm"},
		Lambda:        &spec.LambdaBlock{Functions: []string{fnName, fnName2}, Region: region},
	})
	h.world.objects[account]["builds/orders/1.2.3.zip"] = memObject{data: []byte("zip bytes"), versionID: "ver-1"}
	return h, task
}

func statusOf(t *testing.T, m manifest.Manifest, name string) string {
	t.Helper()
	c, ok := check(m, "orders", name)
	if !ok {
		t.Fatalf("no check %q in %+v", name, m.Checks)
	}
	return c.Status
}

func TestSeveralFunctionDeployPlansEveryFunctionInBlockOrder(t *testing.T) {
	h, task := newMultiLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := lambdaPlanOf(t, m)
	want := []manifest.PlannedLambda{
		{Function: fnName, Region: region, PackageType: "Zip", CodeSHA256: "oldhash=", Alias: "live", AliasVersion: "7", Restorable: true},
		{Function: fnName2, Region: region, PackageType: "Zip", CodeSHA256: "otherhash=", Alias: "live", AliasVersion: "7", Restorable: true},
	}
	if plan.Lambda != nil || !reflect.DeepEqual(plan.Lambdas, want) {
		t.Errorf("lambda %+v lambdas %+v, want %+v", plan.Lambda, plan.Lambdas, want)
	}
	if plan.Source == nil || plan.Source.Count != 1 {
		t.Errorf("source = %+v", plan.Source)
	}
	for _, base := range []string{"function exists", "package type matches", "alias exists", "restore possible"} {
		for _, fn := range []string{fnName, fnName2} {
			if got := statusOf(t, m, base+" deploy-fn "+fn); got != "passed" {
				t.Errorf("%s %s = %q", base, fn, got)
			}
		}
	}
	if got := statusOf(t, m, "source readable deploy-fn"); got != "passed" {
		t.Errorf("source readable = %q", got)
	}
	if h.fn.called("lambda:GetAlias") != 2 {
		t.Errorf("GetAlias calls = %d", h.fn.called("lambda:GetAlias"))
	}
}

func TestSeveralFunctionDeployFailsWhenOneFunctionIsMissingOrHasNoAlias(t *testing.T) {
	h, task := newMultiLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	delete(h.fn.fns, fnName2)
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "function exists deploy-fn "+fnName2)
	if out.State != "failed" || !ok || c.Status != "failed" {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	if got := statusOf(t, m, "function exists deploy-fn "+fnName); got != "passed" {
		t.Errorf("the other function = %q", got)
	}
	if plan := lambdaPlanOf(t, m); !plan.Unreadable {
		t.Errorf("plan must be unreadable: %+v", plan)
	}

	h, task = newMultiLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	delete(h.fn.fns[fnName2].aliases, "live")
	out, m = h.run(t, task)
	if out.State != "failed" || statusOf(t, m, "alias exists deploy-fn "+fnName2) != "failed" || statusOf(t, m, "alias exists deploy-fn "+fnName) != "passed" {
		t.Fatalf("state %q, checks %+v", out.State, m.Checks)
	}
}

func TestSeveralFunctionDeployNeedsOneKindOfPackage(t *testing.T) {
	h, task := newMultiLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	h.fn.fns[fnName2].packageType = lambdatypes.PackageTypeImage
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "package type matches deploy-fn")
	if out.State != "failed" || !ok || c.Status != "failed" {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	for _, word := range []string{fnName, fnName2, "Zip", "Image"} {
		if !strings.Contains(c.Detail, word) {
			t.Errorf("detail %q lacks %q", c.Detail, word)
		}
	}
}

func TestSeveralFunctionDeployWithoutAliasSaysEachFunctionCannotBeRestored(t *testing.T) {
	h, task := newMultiLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "")})
	_, m := h.run(t, task)
	for _, fn := range []string{fnName, fnName2} {
		if got := statusOf(t, m, "restore possible deploy-fn "+fn); got != "not_verified" {
			t.Errorf("%s = %q", fn, got)
		}
	}
	if plan := lambdaPlanOf(t, m); len(plan.Lambdas) != 2 || plan.Lambdas[0].Restorable || plan.Lambdas[1].Restorable {
		t.Errorf("lambdas = %+v", plan.Lambdas)
	}
}

func invokeFunctions(functions ...string) spec.Step {
	step := invokeStep("", "")
	step.Lambda = &spec.LambdaStep{Functions: functions}
	return step
}

func TestInvokeOnASeveralFunctionServiceNamesOneFunction(t *testing.T) {
	h, task := newMultiLambdaHarness(t, []spec.Step{invokeFunctions(fnName2)})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := lambdaPlanOf(t, m)
	if plan.Lambda == nil || plan.Lambda.Function != fnName2 || plan.Lambdas != nil || statusOf(t, m, "function exists warm") != "passed" {
		t.Errorf("plan = %+v lambda %+v", plan, plan.Lambda)
	}
}

func TestInvokeOnASeveralFunctionServiceFailsWithoutExactlyOneKnownFunction(t *testing.T) {
	for name, step := range map[string]spec.Step{
		"none":    invokeStep("", ""),
		"two":     invokeFunctions(fnName, fnName2),
		"unknown": invokeFunctions("nobody"),
	} {
		h, task := newMultiLambdaHarness(t, []spec.Step{step})
		out, m := h.run(t, task)
		c, ok := check(m, "orders", "function exists warm")
		if out.State != "failed" || !ok || c.Status != "failed" {
			t.Errorf("%s: state %q, check %+v (%v)", name, out.State, c, ok)
		}
		if h.fn.called("lambda:Invoke") != 0 {
			t.Errorf("%s: invoked", name)
		}
	}
}

// multiRestoreHarness is a restore of a source run whose step "deploy-fn"
// moved both functions' aliases (7 -> 8), the sources given in the order given.
func multiRestoreHarness(t *testing.T, sources ...engine.LambdaSource) (*lambdaHarness, queue.Claimed) {
	t.Helper()
	h, task := newMultiLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	for _, fn := range h.fn.fns {
		fn.aliases["live"] = "8"
		fn.versions = []string{"6", "7", "8", "9"}
	}
	source := manifest.Manifest{RunID: sourceRunID, Environment: "prod-1", Label: "prod", AWSAccount: account,
		Services: []manifest.Service{{Name: "orders", Group: "fns", Steps: []manifest.StepPlan{{Name: "deploy-fn", Use: "lambda-deploy",
			Lambdas: []manifest.PlannedLambda{{Function: fnName, Region: region, Alias: "live"}, {Function: fnName2, Region: region, Alias: "live"}}}}}}}
	source.ID = manifest.Identity(source)
	h.deps.SourceRun = func(context.Context, int64) (store.Run, error) {
		return store.Run{ID: sourceRunID, Kind: "deploy", Manifest: mustJSON(t, source)}, nil
	}
	h.deps.RestoreScopes = func(context.Context, int64) (engine.RestoreScopes, error) {
		return engine.RestoreScopes{"orders": &engine.RestoreScope{Lambdas: sources}}, nil
	}
	restore := claimed(t, "prod", engine.Selection{"restore": {Services: map[string]string{"orders": ""}}})
	parent := int64(sourceRunID)
	restore.Run.Kind, restore.Run.ParentRunID = "restore", &parent
	restore.Run.JobSnapshot = task.Run.JobSnapshot
	return h, restore
}

func movedSource(step, function, use string) engine.LambdaSource {
	return engine.LambdaSource{Step: step, Use: use, Function: function, Region: region, Alias: "live", From: "7", To: "8"}
}

func TestARestoreOfAStepThatMovedSeveralFunctionsPinsEachInBlockOrder(t *testing.T) {
	// The scope lists them in the order the store gave; the plan follows the block.
	h, task := multiRestoreHarness(t, movedSource("deploy-fn", fnName2, "lambda-deploy"), movedSource("deploy-fn", fnName, "lambda-deploy"))
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	steps := serviceOf(t, m, "orders").Steps
	if len(steps) != 1 || steps[0].Name != "restore-lambda-deploy-fn" || steps[0].RestoreLambda != nil || steps[0].Unreadable {
		t.Fatalf("steps = %+v", steps)
	}
	want := []manifest.RestoreLambda{
		{SourceRun: sourceRunID, SourceStep: "deploy-fn", Function: fnName, Region: region, Alias: "live", BackTo: "7", SetVersion: "8", AliasNow: "8"},
		{SourceRun: sourceRunID, SourceStep: "deploy-fn", Function: fnName2, Region: region, Alias: "live", BackTo: "7", SetVersion: "8", AliasNow: "8"},
	}
	if !reflect.DeepEqual(steps[0].RestoreLambdas, want) {
		t.Errorf("restore pins = %+v", steps[0].RestoreLambdas)
	}
	for _, fn := range []string{fnName, fnName2} {
		for _, base := range []string{"alias unchanged deploy-fn ", "previous version exists deploy-fn "} {
			if got := statusOf(t, m, base+fn); got != "passed" {
				t.Errorf("%s%s = %q", base, fn, got)
			}
		}
	}
}

func TestARestoreOfSeveralFunctionsNamesTheOneWhoseAliasMoved(t *testing.T) {
	h, task := multiRestoreHarness(t, movedSource("deploy-fn", fnName, "lambda-deploy"), movedSource("deploy-fn", fnName2, "lambda-deploy"))
	h.fn.fns[fnName2].aliases["live"] = "9"
	out, m := h.run(t, task)
	if out.State != "failed" || statusOf(t, m, "alias unchanged deploy-fn "+fnName2) != "failed" || statusOf(t, m, "alias unchanged deploy-fn "+fnName) != "passed" {
		t.Fatalf("state %q, checks %+v", out.State, m.Checks)
	}
	if steps := serviceOf(t, m, "orders").Steps; len(steps) != 1 || !steps[0].Unreadable {
		t.Errorf("steps = %+v", steps)
	}
}

func TestARestoreOfAStepThatMovedOneFunctionOfSeveralKeepsTheSingleForm(t *testing.T) {
	h, task := multiRestoreHarness(t, movedSource("promote", fnName2, "lambda-alias"))
	_, m := h.run(t, task)
	steps := serviceOf(t, m, "orders").Steps
	if len(steps) != 1 || steps[0].RestoreLambdas != nil || steps[0].RestoreLambda == nil || steps[0].RestoreLambda.Function != fnName2 {
		t.Fatalf("steps = %+v", steps)
	}
	if got := statusOf(t, m, "alias unchanged promote"); got != "passed" {
		t.Errorf("check = %q", got)
	}
}

func TestARestoreOfAWeightedAliasPinsTheWeightsAndChecksTheirVersions(t *testing.T) {
	source := movedSource("reset", fnName, "lambda-alias")
	source.FromWeights = map[string]float64{"9": 0.1}
	h, task := multiRestoreHarness(t, source)
	_, m := h.run(t, task)
	steps := serviceOf(t, m, "orders").Steps
	if len(steps) != 1 || steps[0].RestoreLambda == nil || !reflect.DeepEqual(steps[0].RestoreLambda.BackToWeights, map[string]float64{"9": 0.1}) || steps[0].Unreadable {
		t.Fatalf("steps = %+v", steps)
	}
	if got := statusOf(t, m, "previous version exists reset"); got != "passed" {
		t.Errorf("check = %q", got)
	}

	// The version the canary had is gone: the alias cannot be put back.
	h, task = multiRestoreHarness(t, source)
	h.fn.fns[fnName].versions = []string{"6", "7", "8"}
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "previous version exists reset")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "version 9") {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
}
