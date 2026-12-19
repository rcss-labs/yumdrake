package resolve_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// fakeCloudWatch answers DescribeAlarms for the alarms it has: metric alarms
// and composite alarms, 100 names at most per call, as CloudWatch does.
type fakeCloudWatch struct {
	mu        sync.Mutex
	metric    map[string]bool
	composite map[string]bool
	calls     int
	widest    int
}

func (f *fakeCloudWatch) GetMetricData(context.Context, *cloudwatch.GetMetricDataInput, ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricDataOutput, error) {
	return &cloudwatch.GetMetricDataOutput{}, nil
}

func (f *fakeCloudWatch) DescribeAlarms(_ context.Context, in *cloudwatch.DescribeAlarmsInput, _ ...func(*cloudwatch.Options)) (*cloudwatch.DescribeAlarmsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.widest = max(f.widest, len(in.AlarmNames))
	out := &cloudwatch.DescribeAlarmsOutput{}
	for _, name := range in.AlarmNames {
		if f.metric[name] {
			out.MetricAlarms = append(out.MetricAlarms, cwtypes.MetricAlarm{AlarmName: aws.String(name)})
		}
		if f.composite[name] {
			out.CompositeAlarms = append(out.CompositeAlarms, cwtypes.CompositeAlarm{AlarmName: aws.String(name)})
		}
	}
	return out, nil
}

// withCloudWatch gives the harness a CloudWatch client with the metric alarms "api-5xx" and a composite "api-slo".
func withCloudWatch(h *lambdaHarness) *fakeCloudWatch {
	cw := &fakeCloudWatch{metric: map[string]bool{"api-5xx": true}, composite: map[string]bool{"api-slo": true}}
	previous := h.deps.Clients
	h.deps.Clients = func(cfg aws.Config) resolve.Clients {
		clients := previous(cfg)
		clients.CloudWatch = cw
		return clients
	}
	return cw
}

// withFunctions makes the service "orders" a several-function service (functions: a, b) whose functions are alike.
func withFunctions(h *lambdaHarness, names ...string) {
	delete(h.fn.fns, fnName)
	for _, name := range names {
		h.fn.fns[name] = &fakeFunction{
			packageType: lambdatypes.PackageTypeZip, state: lambdatypes.StateActive, lastUpdate: lambdatypes.LastUpdateStatusSuccessful,
			aliases: map[string]string{"live": "7", "canary": "6"}, versions: []string{"6", "7", "8"}, routing: map[string]map[string]float64{},
		}
	}
	useInventory(h.frontendHarness, spec.ServiceEnv{Lambda: &spec.LambdaBlock{Functions: names, Region: region}})
}

func lambdaAliasStep(to *spec.LambdaTarget, functions ...string) spec.Step {
	return spec.Step{Name: "point", Use: spec.ActionLambdaAlias, Group: "fns", Alias: "live", Lambda: &spec.LambdaStep{To: to, Functions: functions}}
}

func lambdaShiftStep(to *spec.LambdaTarget, check *spec.LambdaCheck, functions ...string) spec.Step {
	return spec.Step{Name: "shift", Use: spec.ActionLambdaShift, Group: "fns", Alias: "live",
		Lambda: &spec.LambdaStep{To: to, Steps: []int{50, 100}, Check: check, Functions: functions}}
}

func lambdaCheckStep(qualifier string, check *spec.LambdaCheck, functions ...string) spec.Step {
	return spec.Step{Name: "gate", Use: spec.ActionLambdaCheck, Group: "fns", Qualifier: qualifier, Lambda: &spec.LambdaStep{Check: check, Functions: functions}}
}

func toVersion(v string) *spec.LambdaTarget { return &spec.LambdaTarget{Version: v} }

func TestLambdaAliasPlanPinsWhereTheAliasIsAndWhereItGoes(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaAliasStep(toVersion("6"))})
	out, m := h.run(t, task)
	plan := lambdaPlanOf(t, m)
	want := manifest.PlannedLambda{Function: fnName, Region: region, Alias: "live", AliasVersion: "7", TargetVersion: "6", Restorable: true}
	if out.State != "succeeded" || plan.Lambda == nil || plan.Lambdas != nil {
		t.Fatalf("state %q plan %+v", out.State, plan)
	}
	if got := *plan.Lambda; got.Function != want.Function || got.Region != want.Region || got.Alias != want.Alias ||
		got.AliasVersion != "7" || got.TargetVersion != "6" || got.InPlace || !got.Restorable {
		t.Errorf("plan lambda = %+v, want %+v", got, want)
	}
	for name, detail := range map[string]string{
		"function exists point":       "",
		"alias exists point":          "version 7",
		"target version exists point": "version 6",
		"restore possible point":      "Restore points alias live back at version 7",
	} {
		if c, ok := check(m, "orders", name); !ok || c.Status != "passed" || !strings.Contains(c.Detail, detail) {
			t.Errorf("check %q = %+v (%v), want passed with %q", name, c, ok, detail)
		}
	}
}

func TestLambdaAliasAlreadyThereIsInPlaceAndNotRestorable(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaAliasStep(toVersion("7"))})
	_, m := h.run(t, task)
	got := lambdaPlanOf(t, m).Lambda
	if !got.InPlace || got.Restorable || got.TargetVersion != "7" {
		t.Errorf("plan lambda = %+v", got)
	}
	if c, _ := check(m, "orders", "restore possible point"); c.Status != "not_verified" {
		t.Errorf("restore check = %+v", c)
	}
}

func TestLambdaAliasThatSplitsTrafficIsPlannedWithItsWeights(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaAliasStep(toVersion("7"))})
	h.fn.fns[fnName].routing = map[string]map[string]float64{"live": {"8": 0.1}}
	out, m := h.run(t, task)
	got := lambdaPlanOf(t, m).Lambda
	// 7 plus 10% on 8 is not "on 7 alone": the step resets it, so it is not in place.
	if out.State != "succeeded" || got.InPlace || !got.Restorable || got.AliasWeights["8"] != 0.1 {
		t.Fatalf("state %q plan lambda %+v", out.State, got)
	}
	if c, _ := check(m, "orders", "restore possible point"); !strings.Contains(c.Detail, "with weights") || !strings.Contains(c.Detail, "8") {
		t.Errorf("restore check = %+v", c)
	}
}

func TestLambdaAliasToAnotherAliasPinsItsVersion(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaAliasStep(&spec.LambdaTarget{Alias: "canary"})})
	h.fn.fns[fnName].aliases["canary"] = "6"
	_, m := h.run(t, task)
	got := lambdaPlanOf(t, m).Lambda
	if got.TargetVersion != "6" || got.TargetAlias != "canary" {
		t.Errorf("plan lambda = %+v", got)
	}
}

func TestLambdaAliasPlanFailsWithAClearText(t *testing.T) {
	cases := []struct {
		name      string
		to        *spec.LambdaTarget
		setup     func(h *lambdaHarness)
		checkName string
		want      string
	}{
		{"function missing", toVersion("6"), func(h *lambdaHarness) { delete(h.fn.fns, fnName) }, "function exists point", `function "orders-handler-prod" does not exist`},
		{"alias missing", toVersion("6"), func(h *lambdaHarness) { delete(h.fn.fns[fnName].aliases, "live") }, "alias exists point", `alias "live" does not exist`},
		{"version missing", toVersion("99"), func(*lambdaHarness) {}, "target version exists point", `version "99" does not exist`},
		{"target alias missing", &spec.LambdaTarget{Alias: "gone"}, func(*lambdaHarness) {}, "target alias exists point", `alias "gone" does not exist`},
		{"target alias splits", &spec.LambdaTarget{Alias: "canary"}, func(h *lambdaHarness) {
			h.fn.fns[fnName].aliases["canary"] = "6"
			h.fn.fns[fnName].routing = map[string]map[string]float64{"canary": {"7": 0.5}}
		}, "target alias exists point", "splits traffic"},
		{"denied", toVersion("6"), func(h *lambdaHarness) { h.fn.denied["lambda:GetAlias"] = true }, "alias exists point", "the deployment role needs lambda:GetAlias"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newLambdaHarness(t, []spec.Step{lambdaAliasStep(tc.to)})
			tc.setup(h)
			out, m := h.run(t, task)
			c, ok := check(m, "orders", tc.checkName)
			if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, tc.want) {
				t.Fatalf("state %q, check %+v (%v), want %q", out.State, c, ok, tc.want)
			}
		})
	}
}

func TestLambdaAliasOnSeveralFunctionsPlansEachWithItsOwnChecks(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaAliasStep(toVersion("6"))})
	withFunctions(h, "alpha", "beta")
	h.fn.fns["beta"].aliases["live"] = "6" // already there
	_, m := h.run(t, task)
	plan := serviceOf(t, m, "orders").Steps[0]
	if plan.Lambda != nil || len(plan.Lambdas) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	alpha, beta := plan.Lambdas[0], plan.Lambdas[1]
	if alpha.Function != "alpha" || alpha.AliasVersion != "7" || alpha.InPlace || !alpha.Restorable ||
		beta.Function != "beta" || beta.AliasVersion != "6" || !beta.InPlace || beta.Restorable {
		t.Errorf("lambdas = %+v", plan.Lambdas)
	}
	for _, name := range []string{"function exists point alpha", "alias exists point beta", "target version exists point beta", "restore possible point alpha"} {
		if _, ok := check(m, "orders", name); !ok {
			t.Errorf("no check %q in %+v", name, m.Checks)
		}
	}
	if _, ok := check(m, "orders", "alias exists point"); ok {
		t.Error("a several-function service must not have the plain check names")
	}
}

func TestLambdaStepSubsetPlansOnlyThoseFunctionsAndAMissingNameFails(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaAliasStep(toVersion("6"), "beta")})
	withFunctions(h, "alpha", "beta")
	_, m := h.run(t, task)
	if plan := serviceOf(t, m, "orders").Steps[0]; len(plan.Lambdas) != 1 || plan.Lambdas[0].Function != "beta" {
		t.Errorf("lambdas = %+v", plan.Lambdas)
	}

	h, task = newLambdaHarness(t, []spec.Step{lambdaAliasStep(toVersion("6"), "alpha", "gamma")})
	withFunctions(h, "alpha", "beta")
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "function exists point")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "gamma") {
		t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
	}
}

func TestLambdaShiftPlanPinsTheAliasAndTheTarget(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaShiftStep(toVersion("8"), nil)})
	h.fn.fns[fnName].versions = append(h.fn.fns[fnName].versions, "8")
	out, m := h.run(t, task)
	got := lambdaPlanOf(t, m).Lambda
	if out.State != "succeeded" || got.AliasVersion != "7" || got.TargetVersion != "8" || got.InPlace || !got.Restorable {
		t.Fatalf("state %q plan lambda %+v", out.State, got)
	}
	if c, ok := check(m, "orders", "alias on one version shift"); !ok || c.Status != "passed" {
		t.Errorf("check = %+v (%v)", c, ok)
	}
}

func TestLambdaShiftToTheVersionTheAliasHasIsInPlace(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaShiftStep(toVersion("7"), nil)})
	_, m := h.run(t, task)
	if got := lambdaPlanOf(t, m).Lambda; !got.InPlace || got.Restorable {
		t.Errorf("plan lambda = %+v", got)
	}
}

func TestLambdaShiftRefusesASplitAliasAndSaysHowToResetIt(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaShiftStep(toVersion("8"), nil)})
	h.fn.fns[fnName].versions = append(h.fn.fns[fnName].versions, "8")
	h.fn.fns[fnName].routing = map[string]map[string]float64{"live": {"8": 0.1}}
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "alias on one version shift")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "lambda-alias") {
		t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
	}
}

func TestLambdaShiftToAStepIsNotVerifiedAndLeavesTheVersionOpen(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaShiftStep(&spec.LambdaTarget{Step: "deploy-fn"}, nil)})
	out, m := h.run(t, task)
	got := lambdaPlanOf(t, m).Lambda
	if out.State != "succeeded" || got.TargetStep != "deploy-fn" || got.TargetVersion != "" || got.InPlace {
		t.Fatalf("state %q plan lambda %+v", out.State, got)
	}
	if c, ok := check(m, "orders", "target version shift"); !ok || c.Status != "not_verified" || !strings.Contains(c.Detail, "deploy-fn") {
		t.Errorf("check = %+v (%v)", c, ok)
	}
}

func TestLambdaShiftChecksThatItsAlarmsExist(t *testing.T) {
	cases := []struct {
		name   string
		alarms []string
		status string
		want   string
	}{
		{"metric and composite alarms exist", []string{"api-5xx", "api-slo"}, "passed", "api-5xx"},
		{"one is missing", []string{"api-5xx", "nope"}, "failed", `"nope"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newLambdaHarness(t, []spec.Step{lambdaShiftStep(toVersion("8"), &spec.LambdaCheck{Alarms: tc.alarms})})
			h.fn.fns[fnName].versions = append(h.fn.fns[fnName].versions, "8")
			withCloudWatch(h)
			out, m := h.run(t, task)
			c, ok := check(m, "orders", "alarms exist shift")
			if !ok || c.Status != tc.status || !strings.Contains(c.Detail, tc.want) || (tc.status == "failed") != (out.State == "failed") {
				t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
			}
		})
	}
}

func TestLambdaCheckWithoutACloudWatchClientFails(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaCheckStep("", &spec.LambdaCheck{Alarms: []string{"api-5xx"}})})
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "alarms exist gate")
	if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != "this runner has no CloudWatch client" {
		t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
	}
}

func TestLambdaCheckPlanReadsTheFunctionTheQualifierAndTheAlarms(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaCheckStep("live", &spec.LambdaCheck{Alarms: []string{"api-5xx"}})})
	cw := withCloudWatch(h)
	out, m := h.run(t, task)
	plan := lambdaPlanOf(t, m)
	if out.State != "succeeded" || plan.Qualifier != "live" || plan.Lambda == nil || plan.Lambda.Qualifier != "live" || plan.Lambda.Restorable {
		t.Fatalf("state %q plan %+v lambda %+v", out.State, plan, plan.Lambda)
	}
	for _, name := range []string{"function exists gate", "qualifier exists gate", "alarms exist gate"} {
		if c, ok := check(m, "orders", name); !ok || c.Status != "passed" {
			t.Errorf("check %q = %+v (%v)", name, c, ok)
		}
	}
	if cw.calls == 0 {
		t.Error("the alarms were not read")
	}
}

func TestLambdaCheckPlanFailsForAMissingQualifier(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaCheckStep("gone", nil)})
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "qualifier exists gate")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, `"gone"`) {
		t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
	}
}

func TestLambdaCheckOnSeveralFunctionsSuffixesEveryCheck(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{lambdaCheckStep("live", &spec.LambdaCheck{Alarms: []string{"api-5xx"}})})
	withFunctions(h, "alpha", "beta")
	withCloudWatch(h)
	delete(h.fn.fns["beta"].aliases, "live")
	out, m := h.run(t, task)
	plan := serviceOf(t, m, "orders").Steps[0]
	if len(plan.Lambdas) != 2 || out.State != "failed" {
		t.Fatalf("state %q lambdas %+v", out.State, plan.Lambdas)
	}
	for name, status := range map[string]string{
		"function exists gate alpha": "passed", "qualifier exists gate alpha": "passed", "alarms exist gate alpha": "passed",
		"function exists gate beta": "passed", "qualifier exists gate beta": "failed", "alarms exist gate beta": "passed",
	} {
		if c, ok := check(m, "orders", name); !ok || c.Status != status {
			t.Errorf("check %q = %+v (%v), want %s", name, c, ok, status)
		}
	}
}

func TestLambdaAlarmsAreReadInGroupsOfAHundred(t *testing.T) {
	var names []string
	for i := 0; i < 150; i++ {
		names = append(names, "alarm-"+strings.Repeat("x", i%3)+string(rune('a'+i%26))+strings.Repeat("y", i/26))
	}
	h, task := newLambdaHarness(t, []spec.Step{lambdaCheckStep("", &spec.LambdaCheck{Alarms: names})})
	cw := withCloudWatch(h)
	for _, name := range names {
		cw.metric[name] = true
	}
	out, _ := h.run(t, task)
	if out.State != "succeeded" || cw.widest > 100 || cw.calls < 2 {
		t.Errorf("state %q, widest call %d names, %d calls", out.State, cw.widest, cw.calls)
	}
}
