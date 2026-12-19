package spec

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests of round 7: a lambda block with several functions, and the steps
// lambda-alias, lambda-shift and lambda-check (internal/spec/lambda_test.go
// holds the older single-function tests).

func serviceWithLambdaBlock(block string) []byte {
	return serviceWithBlockFor("orders", "    lambda:\n"+block)
}

func TestLambdaBlockWithSeveralFunctions(t *testing.T) {
	service, problems := ParseService("services/orders.yaml", serviceWithLambdaBlock("      functions: [orders-a, orders-b]\n      region: eu-central-1\n"))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	block := service.Environments["dev-1"].Lambda
	if block.Function != "" || !slices.Equal(block.Functions, []string{"orders-a", "orders-b"}) || !block.Multi() || block.Region != "eu-central-1" {
		t.Fatalf("block = %+v", block)
	}
	want := []string{"lambda:111111111111:eu-central-1:orders-a", "lambda:111111111111:eu-central-1:orders-b"}
	if got := block.LockResources("111111111111"); !slices.Equal(got, want) {
		t.Errorf("locks = %v, want %v", got, want)
	}
	one, problems := ParseService("services/orders.yaml", serviceWithLambdaBlock("      functions: [only]\n      region: eu-central-1\n"))
	if len(problems) > 0 || !one.Environments["dev-1"].Lambda.Multi() {
		t.Errorf("a list of one is still a functions block: %v %+v", problems, one.Environments["dev-1"].Lambda)
	}
}

func TestLambdaBlockRefusals(t *testing.T) {
	long := make([]string, 20)
	for i := range long {
		long[i] = strings.Repeat("f", 40) + string(rune('a'+i))
	}
	many := make([]string, 21)
	for i := range many {
		many[i] = "f" + string(rune('a'+i))
	}
	cases := []struct{ name, block, fragment string }{
		{"both forms", "      function: a\n      functions: [b]\n      region: eu-central-1\n", "function or functions, not both"},
		{"empty list", "      functions: []\n      region: eu-central-1\n", "lambda.functions must not be empty"},
		{"more than 20", "      functions: [" + strings.Join(many, ", ") + "]\n      region: eu-central-1\n", "lambda.functions has 21 entries, at most 20 are allowed"},
		{"duplicate", "      functions: [a, b, a]\n      region: eu-central-1\n", `lambda.functions names "a" twice`},
		{"bad name", "      functions: [a, 'b:live']\n      region: eu-central-1\n", `lambda.functions "b:live" is invalid`},
		{"not a list", "      functions: a\n      region: eu-central-1\n", "lambda.functions must be a list"},
		{"versions output would not fit", "      functions: [" + strings.Join(long, ", ") + "]\n      region: eu-central-1\n", "versions output"},
		{"neither", "      region: eu-central-1\n", `missing required field "function"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseService("services/orders.yaml", serviceWithLambdaBlock(tc.block))
			expectProblem(t, problems, tc.fragment)
		})
	}
	// 20 short names fit.
	short := make([]string, 20)
	for i := range short {
		short[i] = "orders-handler-" + string(rune('a'+i))
	}
	if _, problems := ParseService("services/orders.yaml", serviceWithLambdaBlock("      functions: ["+strings.Join(short, ", ")+"]\n      region: eu-central-1\n")); len(problems) > 0 {
		t.Errorf("20 short names refused: %v", problems)
	}
}

func TestFunctionNamesAreUniqueAcrossServicesAndForms(t *testing.T) {
	envs, _ := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	build := func(first, second string) Problems {
		var parsed []Service
		for name, block := range map[string]string{"orders": first, "other": second} {
			service, problems := ParseService("services/"+name+".yaml", serviceWithBlockFor(name, "    lambda:\n"+block))
			if len(problems) > 0 {
				t.Fatal(problems)
			}
			parsed = append(parsed, service)
		}
		_, problems := BuildInventory("accounts.yaml", envs, parsed)
		return problems
	}
	const region = "      region: eu-central-1\n"
	expectProblem(t, build("      functions: [a, shared]\n"+region, "      function: shared\n"+region), `name the same Lambda function in environment "dev-1"`)
	expectProblem(t, build("      functions: [a, shared]\n"+region, "      functions: [shared, z]\n"+region), `name the same Lambda function in environment "dev-1"`)
	if problems := build("      functions: [a, b]\n"+region, "      function: c\n"+region); len(problems) > 0 {
		t.Errorf("distinct functions refused: %v", problems)
	}
}

// parseLambdaSteps parses steps of the fns group.
func parseLambdaSteps(steps string) (Job, Problems) {
	return ParseJob("jobs/fns.yaml", []byte(jobYAML(fnGroup, steps)))
}

func lambdaStepOf(t *testing.T, step string) Step {
	t.Helper()
	job, problems := parseLambdaSteps("  - " + step + "\n")
	if len(problems) > 0 {
		t.Fatalf("parse %s: %v", step, problems)
	}
	return job.Steps[0]
}

func TestLambdaAliasStepParses(t *testing.T) {
	step := lambdaStepOf(t, "{name: s, use: lambda-alias, group: fns, alias: live, to: {version: 41}}")
	if step.Alias != "live" || step.Lambda == nil || step.Lambda.To == nil || *step.Lambda.To != (LambdaTarget{Version: "41"}) || step.Lambda.Functions != nil || step.Approvers != nil {
		t.Errorf("step = %+v lambda = %+v", step, step.Lambda)
	}
	if got := lambdaStepOf(t, `{name: s, use: lambda-alias, group: fns, alias: live, to: {version: "7"}}`).Lambda.To; *got != (LambdaTarget{Version: "7"}) {
		t.Errorf("quoted version = %+v", got)
	}
	if got := lambdaStepOf(t, "{name: s, use: lambda-alias, group: fns, alias: live, to: {alias: staging}}").Lambda.To; *got != (LambdaTarget{Alias: "staging"}) {
		t.Errorf("alias target = %+v", got)
	}
	subset := lambdaStepOf(t, "{name: s, use: lambda-alias, group: fns, alias: live, to: {version: 2}, functions: [a, b], approve: {groups: [ops]}}")
	if !slices.Equal(subset.Lambda.Functions, []string{"a", "b"}) || subset.Approvers == nil || subset.Approvers.Groups[0] != "ops" {
		t.Errorf("subset = %+v approvers %+v", subset.Lambda, subset.Approvers)
	}
	one := lambdaStepOf(t, "{name: s, use: lambda-alias, group: fns, alias: live, to: {version: 2}, function: a}")
	if !slices.Equal(one.Lambda.Functions, []string{"a"}) {
		t.Errorf("function: = %+v", one.Lambda)
	}
}

func TestLambdaAliasStepRefusals(t *testing.T) {
	const head = "{name: s, use: lambda-alias, group: fns"
	cases := []struct{ name, step, fragment string }{
		{"no alias", head + ", to: {version: 1}}", `missing required field "alias"`},
		{"no to", head + ", alias: live}", `missing required field "to"`},
		{"alias with a placeholder", head + `, alias: "{env}", to: {version: 1}}`, `alias "{env}" is invalid`},
		{"to is not a mapping", head + ", alias: live, to: 41}", "to must be a mapping"},
		{"to is empty", head + ", alias: live, to: {}}", "to needs exactly one of version, alias"},
		{"to has both", head + ", alias: live, to: {version: 1, alias: staging}}", "to takes exactly one of version, alias"},
		{"version zero", head + ", alias: live, to: {version: 0}}", "to.version"},
		{"version negative", head + ", alias: live, to: {version: -3}}", "to.version"},
		{"version text", head + ", alias: live, to: {version: abc}}", "to.version"},
		{"version $LATEST", head + `, alias: live, to: {version: "$LATEST"}}`, "to.version"},
		{"version with a placeholder", head + `, alias: live, to: {version: "{v}"}}`, "to.version"},
		{"to alias the same as alias", head + ", alias: live, to: {alias: live}}", "must differ from alias"},
		{"to alias that is a number", head + `, alias: live, to: {alias: "12"}}`, `alias "12" is invalid`},
		{"to step is for lambda-shift", head + ", alias: live, to: {step: deploy}}", "to.step is only allowed on lambda-shift"},
		{"unknown to key", head + ", alias: live, to: {versions: 1}}", `unknown field "versions" in to`},
		{"function and functions", head + ", alias: live, to: {version: 1}, function: a, functions: [b]}", "function or functions, not both"},
		{"functions duplicate", head + ", alias: live, to: {version: 1}, functions: [a, a]}", `functions names "a" twice`},
		{"functions empty", head + ", alias: live, to: {version: 1}, functions: []}", "functions must not be empty"},
		{"function bad name", head + ", alias: live, to: {version: 1}, function: 'a:b'}", `function "a:b" is invalid`},
		{"function with a placeholder", head + `, alias: live, to: {version: 1}, function: "{x}"}`, `function "{x}" is invalid`},
		{"more than 20 functions", head + ", alias: live, to: {version: 1}, functions: [" + numberedNames(21) + "]}", "functions has 21 entries, at most 20 are allowed"},
		{"allow_failure", head + ", alias: live, to: {version: 1}, allow_failure: true}", "allow_failure"},
		{"payload", head + ", alias: live, to: {version: 1}, payload: '{}'}", "payload is only allowed on lambda-invoke"},
		{"steps belong to lambda-shift", head + ", alias: live, to: {version: 1}, steps: [100]}", "steps is only allowed on lambda-shift"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseLambdaSteps("  - " + tc.step + "\n")
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func numberedNames(n int) string {
	names := make([]string, n)
	for i := range names {
		names[i] = "f" + strings.Repeat("x", i)
	}
	return strings.Join(names, ", ")
}

func TestLambdaShiftStepParses(t *testing.T) {
	step := lambdaStepOf(t, "{name: s, use: lambda-shift, group: fns, alias: live, to: {version: 9}, steps: [10, 50, 100]}")
	l := step.Lambda
	if step.Alias != "live" || l == nil || *l.To != (LambdaTarget{Version: "9"}) || !slices.Equal(l.Steps, []int{10, 50, 100}) || l.Interval != 0 || l.EffectiveInterval() != 5*time.Minute || l.Check != nil {
		t.Errorf("step = %+v lambda = %+v", step, l)
	}
	if got := step.EffectiveShiftTimeout(); got != 2*(5*time.Minute+LambdaMetricsLag)+15*time.Minute {
		t.Errorf("default timeout = %v", got)
	}
	full := lambdaStepOf(t, `{name: s, use: lambda-shift, group: fns, alias: live, to: {alias: staging}, steps: [100], interval: 10m, function: a,
    check: {max_error_rate: 1.5, max_throttles: 0, max_p99_ms: 800, max_iterator_age_ms: 60000, alarms: [orders-5xx, orders-latency], allow_insufficient_data: true, min_invocations: 0},
    approve: {users: [a@example.org]}, timeout: 40m}`)
	c := full.Lambda.Check
	if full.Lambda.Interval != 10*time.Minute || full.Timeout != 40*time.Minute || c == nil || *c.MaxErrorRate != 1.5 || *c.MaxThrottles != 0 || *c.MaxP99Ms != 800 ||
		*c.MaxIteratorAgeMs != 60000 || !slices.Equal(c.Alarms, []string{"orders-5xx", "orders-latency"}) || !c.AllowInsufficientData || *c.MinInvocations != 0 || c.Window != 0 || c.Wait {
		t.Errorf("full = %+v check = %+v", full, c)
	}
	if full.Approvers == nil || !slices.Equal(full.Lambda.Functions, []string{"a"}) || full.EffectiveShiftTimeout() != 40*time.Minute {
		t.Errorf("full = %+v", full)
	}
	// The smallest accepted timeout: (steps-1) * (interval + 2m) + 1m.
	if got := lambdaStepOf(t, "{name: s, use: lambda-shift, group: fns, alias: live, to: {version: 9}, steps: [50, 100], timeout: 8m}"); got.Timeout != 8*time.Minute {
		t.Errorf("timeout = %v", got.Timeout)
	}
	// An alias target and a step target.
	if got := lambdaStepOf(t, "{name: s, use: lambda-shift, group: fns, alias: live, to: {alias: staging}, steps: [100]}").Lambda.To; *got != (LambdaTarget{Alias: "staging"}) {
		t.Errorf("to = %+v", got)
	}
	if got := lambdaStepOf(t, "{name: s, use: lambda-shift, group: fns, alias: live, to: {step: deploy}, steps: [100]}").Lambda.To; *got != (LambdaTarget{Step: "deploy"}) {
		t.Errorf("to = %+v", got)
	}
}

func TestLambdaShiftStepRefusals(t *testing.T) {
	const head = "{name: s, use: lambda-shift, group: fns, alias: live, to: {version: 9}"
	cases := []struct{ name, step, fragment string }{
		{"no steps", head + "}", `missing required field "steps"`},
		{"no alias", "{name: s, use: lambda-shift, group: fns, to: {version: 9}, steps: [100]}", `missing required field "alias"`},
		{"no to", "{name: s, use: lambda-shift, group: fns, alias: live, steps: [100]}", `missing required field "to"`},
		{"empty steps", head + ", steps: []}", "steps must not be empty"},
		{"more than 10 steps", head + ", steps: [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 100]}", "steps has 11 entries, at most 10 are allowed"},
		{"not ascending", head + ", steps: [50, 10, 100]}", "strictly ascending"},
		{"repeated", head + ", steps: [50, 50, 100]}", "strictly ascending"},
		{"last is not 100", head + ", steps: [10, 50]}", "last entry of steps must be 100"},
		{"zero", head + ", steps: [0, 100]}", "steps entry is 0, must be between 1 and 100"},
		{"over 100", head + ", steps: [101]}", "steps entry is 101, must be between 1 and 100"},
		{"not a number", head + ", steps: [ten, 100]}", "steps entry must be a whole number"},
		{"not a list", head + ", steps: 100}", "steps must be a list"},
		{"interval seconds", head + ", steps: [100], interval: 30s}", "interval must be whole minutes between 1m and 1h"},
		{"interval fraction", head + ", steps: [100], interval: 90s}", "interval must be whole minutes between 1m and 1h"},
		{"interval over 1h", head + ", steps: [100], interval: 2h}", "interval must be whole minutes between 1m and 1h"},
		{"check without a condition", head + ", steps: [100], check: {min_invocations: 5}}", "check needs at least one of max_error_rate"},
		{"empty check", head + ", steps: [100], check: {}}", "check needs at least one of max_error_rate"},
		{"window in check", head + ", steps: [100], check: {max_p99_ms: 5, window: 5m}}", "window is not allowed in a lambda-shift check"},
		{"wait in check", head + ", steps: [100], check: {max_p99_ms: 5, wait: true}}", "wait is not allowed in a lambda-shift check"},
		{"unknown check key", head + ", steps: [100], check: {max_p99_ms: 5, max_cost: 1}}", `unknown field "max_cost" in check`},
		{"error rate over 100", head + ", steps: [100], check: {max_error_rate: 101}}", "max_error_rate"},
		{"error rate negative", head + ", steps: [100], check: {max_error_rate: -1}}", "max_error_rate"},
		{"error rate text", head + ", steps: [100], check: {max_error_rate: low}}", "max_error_rate must be a number"},
		{"throttles negative", head + ", steps: [100], check: {max_throttles: -1}}", "max_throttles"},
		{"throttles fraction", head + ", steps: [100], check: {max_throttles: 1.5}}", "max_throttles must be a whole number"},
		{"p99 zero", head + ", steps: [100], check: {max_p99_ms: 0}}", "max_p99_ms"},
		{"iterator age zero", head + ", steps: [100], check: {max_iterator_age_ms: 0}}", "max_iterator_age_ms"},
		{"min_invocations negative", head + ", steps: [100], check: {max_p99_ms: 5, min_invocations: -1}}", "min_invocations"},
		{"allow_insufficient_data text", head + ", steps: [100], check: {alarms: [a], allow_insufficient_data: maybe}}", "allow_insufficient_data must be a boolean"},
		{"no alarms", head + ", steps: [100], check: {alarms: []}}", "alarms must not be empty"},
		{"more than 10 alarms", head + ", steps: [100], check: {alarms: [" + numberedNames(11) + "]}}", "alarms has 11 entries, at most 10 are allowed"},
		{"empty alarm name", head + `, steps: [100], check: {alarms: [""]}}`, "alarms"},
		{"long alarm name", head + ", steps: [100], check: {alarms: [" + strings.Repeat("a", 256) + "]}}", "alarms"},
		{"alarm with a control character", head + `, steps: [100], check: {alarms: ["a\tb"]}}`, "alarms"},
		{"alarm with a placeholder", head + `, steps: [100], check: {alarms: ["{env}-errors"]}}`, "placeholder"},
		{"alarm named twice", head + ", steps: [100], check: {alarms: [a, a]}}", `alarms names "a" twice`},
		{"timeout too small", head + ", steps: [10, 50, 100], interval: 5m, timeout: 14m}", "timeout 14m0s is too short for 3 steps with an interval of 5m0s: it must be at least 15m0s"},
		{"max_error_rate at step level", head + ", steps: [100], max_error_rate: 1}", "max_error_rate is only allowed on lambda-check"},
		{"window at step level", head + ", steps: [100], window: 5m}", "window is only allowed on lambda-check"},
		{"wait at step level", head + ", steps: [100], wait: true}", "wait is only allowed on"},
		{"qualifier", head + ", steps: [100], qualifier: live}", "qualifier is only allowed on lambda-invoke and lambda-check"},
		{"allow_failure", head + ", steps: [100], allow_failure: true}", "allow_failure"},
		{"to step with a version", "{name: s, use: lambda-shift, group: fns, alias: live, to: {step: d, version: 3}, steps: [100]}", "to takes exactly one of version, alias, step"},
		{"to step name with a placeholder", "{name: s, use: lambda-shift, group: fns, alias: live, to: {step: '{x}'}, steps: [100]}", "to.step"},
		{"to alias the same as alias", "{name: s, use: lambda-shift, group: fns, alias: live, to: {alias: live}, steps: [100]}", "must differ from alias"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseLambdaSteps("  - " + tc.step + "\n")
			expectProblem(t, problems, tc.fragment)
		})
	}
	// The smallest timeout is accepted.
	if _, problems := parseLambdaSteps("  - " + head + ", steps: [10, 50, 100], interval: 5m, timeout: 15m}\n"); len(problems) > 0 {
		t.Errorf("minimum timeout refused: %v", problems)
	}
}

func TestLambdaCheckStepParses(t *testing.T) {
	step := lambdaStepOf(t, "{name: s, use: lambda-check, group: fns, max_error_rate: 2}")
	c := step.Lambda.Check
	if c == nil || *c.MaxErrorRate != 2 || c.Window != 0 || c.EffectiveWindow() != 5*time.Minute || c.Wait || step.Qualifier != "" || step.Lambda.To != nil || step.Lambda.Functions != nil {
		t.Errorf("step = %+v lambda = %+v check = %+v", step, step.Lambda, c)
	}
	full := lambdaStepOf(t, `{name: s, use: lambda-check, group: fns, qualifier: live, window: 10m, max_error_rate: 0, max_throttles: 3, max_p99_ms: 900, max_iterator_age_ms: 100,
    alarms: [a], allow_insufficient_data: true, min_invocations: 20, wait: true, timeout: 30m, functions: [x, y]}`)
	c = full.Lambda.Check
	if full.Qualifier != "live" || c.Window != 10*time.Minute || *c.MaxErrorRate != 0 || *c.MaxThrottles != 3 || *c.MaxP99Ms != 900 || *c.MaxIteratorAgeMs != 100 ||
		!c.AllowInsufficientData || c.EffectiveMinInvocations() != 20 || !c.Wait || full.Timeout != 30*time.Minute || !slices.Equal(full.Lambda.Functions, []string{"x", "y"}) {
		t.Errorf("full = %+v check = %+v", full, c)
	}
	if c := lambdaStepOf(t, "{name: s, use: lambda-check, group: fns, alarms: [a]}").Lambda.Check; c.EffectiveMinInvocations() != DefaultLambdaMinInvocations || c.MinInvocations != nil {
		t.Errorf("default min_invocations = %+v", c)
	}
	// A wait without a timeout keeps the default, for the executor to apply.
	if got := lambdaStepOf(t, "{name: s, use: lambda-check, group: fns, alarms: [a], wait: true}"); got.Timeout != 0 {
		t.Errorf("timeout = %v", got.Timeout)
	}
	if got := lambdaStepOf(t, "{name: s, use: lambda-check, group: fns, alarms: [a], wait: false}").Lambda.Check; got.Wait {
		t.Error("wait: false must not wait")
	}
	if class, err := (Step{Use: ActionLambdaCheck}).ChangeClass(); err != nil || class != ReadsOnly {
		t.Errorf("class = %q, %v", class, err)
	}
}

func TestLambdaCheckStepRefusals(t *testing.T) {
	const head = "{name: s, use: lambda-check, group: fns"
	cases := []struct{ name, step, fragment string }{
		{"no condition", head + "}", "lambda-check needs at least one of max_error_rate"},
		{"only min_invocations", head + ", min_invocations: 3}", "lambda-check needs at least one of max_error_rate"},
		{"window seconds", head + ", alarms: [a], window: 90s}", "window must be whole minutes between 1m and 1h"},
		{"window over 1h", head + ", alarms: [a], window: 90m}", "window must be whole minutes between 1m and 1h"},
		{"window under 1m", head + ", alarms: [a], window: 30s}", "window must be whole minutes between 1m and 1h"},
		{"timeout without wait", head + ", alarms: [a], timeout: 10m}", "timeout is only allowed with wait: true on lambda-check"},
		{"timeout with wait false", head + ", alarms: [a], wait: false, timeout: 10m}", "timeout is only allowed with wait: true on lambda-check"},
		{"wait not a boolean", head + ", alarms: [a], wait: 5m}", "wait must be a boolean"},
		{"error rate over 100", head + ", max_error_rate: 100.5}", "max_error_rate"},
		{"p99 negative", head + ", max_p99_ms: -5}", "max_p99_ms"},
		{"qualifier with a colon", head + ", alarms: [a], qualifier: 'a:b'}", `qualifier "a:b" is invalid`},
		{"check mapping", head + ", alarms: [a], check: {max_p99_ms: 5}}", "check is only allowed on lambda-shift"},
		{"to", head + ", alarms: [a], to: {version: 1}}", "to is only allowed on"},
		{"alias", head + ", alarms: [a], alias: live}", "alias is only allowed on"},
		{"steps", head + ", alarms: [a], steps: [100]}", "steps is only allowed on lambda-shift"},
		{"interval", head + ", alarms: [a], interval: 5m}", "interval is only allowed on lambda-shift"},
		{"function and functions", head + ", alarms: [a], function: a, functions: [b]}", "function or functions, not both"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseLambdaSteps("  - " + tc.step + "\n")
			expectProblem(t, problems, tc.fragment)
		})
	}
	// allow_failure is allowed on a check: it changes nothing.
	if _, problems := parseLambdaSteps("  - " + head + ", alarms: [a], allow_failure: true}\n"); len(problems) > 0 {
		t.Errorf("allow_failure on lambda-check refused: %v", problems)
	}
}

func TestLambdaInvokeFunctionSelector(t *testing.T) {
	step := lambdaStepOf(t, "{name: s, use: lambda-invoke, group: fns, function: orders-a, qualifier: live}")
	if step.Lambda == nil || !slices.Equal(step.Lambda.Functions, []string{"orders-a"}) {
		t.Errorf("lambda = %+v", step.Lambda)
	}
	if bare := lambdaStepOf(t, "{name: s, use: lambda-invoke, group: fns}"); bare.Lambda != nil {
		t.Errorf("a bare invoke must keep a nil Lambda: %+v", bare.Lambda)
	}
	for step, fragment := range map[string]string{
		"{name: s, use: lambda-invoke, group: fns, functions: [a, b]}": "functions is only allowed on lambda-alias and lambda-shift and lambda-check",
		"{name: s, use: lambda-invoke, group: fns, function: 'a:b'}":   `function "a:b" is invalid`,
		"{name: s, use: lambda-deploy, group: fns, function: a}":       "function is only allowed on",
	} {
		_, problems := parseLambdaSteps("  - " + step + "\n")
		expectProblem(t, problems, fragment)
	}
}

func TestTheNewLambdaStepsAreWiredLikeTheOthers(t *testing.T) {
	for _, use := range []string{ActionLambdaAlias, ActionLambdaShift, ActionLambdaCheck} {
		if !slices.Contains(Actions, use) {
			t.Errorf("%s is not in Actions", use)
		}
		step := Step{Use: use}
		if step.SelectorKind() != "lambda" || step.AppliesTo(ServiceEnv{}) || !step.AppliesTo(ServiceEnv{Lambda: &LambdaBlock{}}) {
			t.Errorf("%s must select through the lambda block", use)
		}
		if ActionNeedsVersion(use) || step.NeedsVersion() || step.DeploysImage() || step.UsesWorkspace() || NeedsApprove(use) {
			t.Errorf("%s needs no version, image, workspace or required approval", use)
		}
	}
	for _, use := range []string{ActionLambdaAlias, ActionLambdaShift} {
		if !slices.Contains(OptionalApproveSteps, use) || !slices.Contains(allowFailureRefused, use) || !slices.Contains(OnFailureForbiddenActions, use) {
			t.Errorf("%s must take an optional approval, refuse allow_failure and be refused in on_failure", use)
		}
		if class, err := (Step{Use: use}).ChangeClass(); err != nil || class != ChangesOwnAccountOnly {
			t.Errorf("%s class = %q, %v", use, class, err)
		}
	}
	if slices.Contains(OnFailureForbiddenActions, ActionLambdaCheck) || slices.Contains(allowFailureRefused, ActionLambdaCheck) {
		t.Error("lambda-check changes nothing: it may be in on_failure and may be allowed to fail")
	}
}

const lambdaPairService = `apiVersion: yumdrake/v1
kind: Service
name: pairs
environments:
  dev-1:
    lambda:
      functions: [pairs-a, pairs-b]
      region: eu-central-1
`

func TestLambdaStepsAgainstTheServicesFunctions(t *testing.T) {
	inv := lambdaInventory(t, map[string]string{"orders": fnService, "pairs": lambdaPairService})
	groups := map[string]string{"orders": "  fns:\n    services: [orders]\n", "pairs": "  fns:\n    services: [pairs]\n"}
	cases := []struct{ name, service, step, fragment string }{
		{"invoke on several functions needs function", "pairs", "{name: s, use: lambda-invoke, group: fns}", `step "s" uses lambda-invoke on service "pairs", which has several functions in environment "dev-1": name one with function:`},
		{"invoke names one", "pairs", "{name: s, use: lambda-invoke, group: fns, function: pairs-b}", ""},
		{"invoke names a function the service lacks", "pairs", "{name: s, use: lambda-invoke, group: fns, function: other}", `names function "other", which service "pairs" does not have in environment "dev-1"`},
		{"invoke on one function needs nothing", "orders", "{name: s, use: lambda-invoke, group: fns}", ""},
		{"invoke on one function may name it", "orders", "{name: s, use: lambda-invoke, group: fns, function: orders-handler-dev-1}", ""},
		{"alias subset of the functions", "pairs", "{name: s, use: lambda-alias, group: fns, alias: live, to: {version: 1}, functions: [pairs-a]}", ""},
		{"alias subset names a missing function", "pairs", "{name: s, use: lambda-alias, group: fns, alias: live, to: {version: 1}, functions: [pairs-a, nope]}", `names function "nope", which service "pairs" does not have`},
		{"check on every function", "pairs", "{name: s, use: lambda-check, group: fns, alarms: [a]}", ""},
		{"check on a one-function service", "orders", "{name: s, use: lambda-check, group: fns, alarms: [a]}", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/fns.yaml", []byte(jobYAML(groups[tc.service], "  - "+tc.step+"\n")))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want valid, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestLambdaStepsWithoutALambdaBlockAreRefused(t *testing.T) {
	inv := lambdaInventory(t, map[string]string{"plain": plainService})
	for _, use := range []string{"lambda-alias", "lambda-shift", "lambda-check"} {
		step := "{name: s, use: lambda-check, group: fns, alarms: [a]"
		switch use {
		case "lambda-alias":
			step = "{name: s, use: lambda-alias, group: fns, alias: live, to: {version: 1}"
		case "lambda-shift":
			step = "{name: s, use: lambda-shift, group: fns, alias: live, to: {version: 1}, steps: [100]"
		}
		job, problems := ParseJob("jobs/fns.yaml", []byte(jobYAML("  fns:\n    services: [plain]\n", "  - "+step+"}\n")))
		if len(problems) > 0 {
			t.Fatalf("%s parse: %v", use, problems)
		}
		expectProblem(t, ValidateJob(job, inv), "uses "+use+", but no service of group \"fns\" has a lambda block")
	}
}

func TestLambdaStepsOfAJob(t *testing.T) {
	inv := lambdaInventory(t, map[string]string{"orders": fnService, "pairs": lambdaPairService})
	const deploy = "  - {name: deploy, use: lambda-deploy, group: fns, from: \"s3://builds-bucket/k.zip\"}\n"
	const deployLive = "  - {name: deploy, use: lambda-deploy, group: fns, from: \"s3://builds-bucket/k.zip\", alias: live}\n"
	const deployCanary = "  - {name: deploy, use: lambda-deploy, group: fns, from: \"s3://builds-bucket/k.zip\", alias: canary}\n"
	cases := []struct{ name, groups, steps, fragment string }{
		{"shift to the step it needs", fnGroup,
			deploy + "  - {name: shift, use: lambda-shift, group: fns, alias: live, to: {step: deploy}, steps: [10, 100], needs: [deploy]}\n", ""},
		{"shift to the step it needs, with another alias", fnGroup,
			deployCanary + "  - {name: shift, use: lambda-shift, group: fns, alias: live, to: {step: deploy}, steps: [100], needs: [deploy]}\n", ""},
		{"shift to a step it does not need", fnGroup,
			deploy + "  - {name: shift, use: lambda-shift, group: fns, alias: live, to: {step: deploy}, steps: [100]}\n",
			`step "shift" shifts to the version of step "deploy", which it must list in needs`},
		{"shift to an unknown step", fnGroup,
			"  - {name: shift, use: lambda-shift, group: fns, alias: live, to: {step: nope}, steps: [100]}\n",
			`step "shift" shifts to step "nope", which is not a step of this job`},
		{"shift to a step that is not lambda-deploy", fnGroup,
			"  - {name: build, use: lambda-invoke, group: fns}\n  - {name: shift, use: lambda-shift, group: fns, alias: live, to: {step: build}, steps: [100], needs: [build]}\n",
			`step "shift" shifts to step "build", which uses lambda-invoke: it must be a lambda-deploy step`},
		{"shift to a deploy of another group", "  fns:\n    services: [orders]\n  other:\n    services: [pairs]\n",
			"  - {name: deploy, use: lambda-deploy, group: other, from: \"s3://builds-bucket/k.zip\"}\n  - {name: shift, use: lambda-shift, group: fns, alias: live, to: {step: deploy}, steps: [100], needs: [deploy]}\n",
			`step "deploy", which is of group "other", not "fns"`},
		{"shift to a deploy that moves the same alias", fnGroup,
			deployLive + "  - {name: shift, use: lambda-shift, group: fns, alias: live, to: {step: deploy}, steps: [100], needs: [deploy]}\n",
			`step "deploy" already moves alias "live"`},
		{"deploy and alias on one alias", fnGroup,
			deployLive + "  - {name: back, use: lambda-alias, group: fns, alias: live, to: {version: 1}, needs: [deploy]}\n",
			`steps "deploy" and "back" both move alias "live" of group "fns": one step may change an alias in a job`},
		{"alias and shift on one alias", fnGroup,
			"  - {name: one, use: lambda-alias, group: fns, alias: live, to: {version: 1}}\n  - {name: two, use: lambda-shift, group: fns, alias: live, to: {version: 2}, steps: [100], needs: [one]}\n",
			`steps "one" and "two" both move alias "live" of group "fns"`},
		{"two aliases", fnGroup,
			"  - {name: one, use: lambda-alias, group: fns, alias: live, to: {version: 1}}\n  - {name: two, use: lambda-alias, group: fns, alias: beta, to: {version: 2}}\n", ""},
		{"the same alias in two groups", "  fns:\n    services: [orders]\n  other:\n    services: [pairs]\n",
			"  - {name: one, use: lambda-alias, group: fns, alias: live, to: {version: 1}}\n  - {name: two, use: lambda-alias, group: other, alias: live, to: {version: 2}}\n", ""},
		{"the same alias on disjoint functions", "  fns:\n    services: [pairs]\n",
			"  - {name: one, use: lambda-alias, group: fns, alias: live, to: {version: 1}, function: pairs-a}\n  - {name: two, use: lambda-alias, group: fns, alias: live, to: {version: 2}, function: pairs-b}\n", ""},
		{"the same alias on overlapping functions", "  fns:\n    services: [pairs]\n",
			"  - {name: one, use: lambda-alias, group: fns, alias: live, to: {version: 1}, functions: [pairs-a, pairs-b]}\n  - {name: two, use: lambda-alias, group: fns, alias: live, to: {version: 2}, function: pairs-b}\n",
			`steps "one" and "two" both move alias "live"`},
		{"check beside a shift of the same alias", fnGroup,
			"  - {name: one, use: lambda-shift, group: fns, alias: live, to: {version: 2}, steps: [100]}\n  - {name: two, use: lambda-check, group: fns, qualifier: live, alarms: [a], needs: [one]}\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/fns.yaml", []byte(jobYAML(tc.groups, tc.steps)))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want valid, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

// A job that never used round 7 must read and marshal as it did: a single
// function service and the two older steps leave no new key in their JSON.
func TestSingleFunctionServiceAndOldLambdaStepsMarshalAsBefore(t *testing.T) {
	service, problems := ParseService("services/orders.yaml", []byte(fnService))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	env := service.Environments["dev-1"]
	got, err := json.Marshal(env.Lambda)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"function":"orders-handler-dev-1","region":"eu-central-1","line":14}`; string(got) != want {
		t.Errorf("block JSON = %s, want %s", got, want)
	}
	steps := `  - {name: deploy, use: lambda-deploy, group: fns, from: "s3://builds-bucket/{service}.zip", alias: live}
  - {name: warm, use: lambda-invoke, group: fns, payload: '{"a": 1}', qualifier: live}
`
	job, problems := parseLambdaSteps(steps)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	wants := map[string]string{
		"deploy": `{"name":"deploy","use":"lambda-deploy","group":"fns","max_parallel":0,"timeout":0,"needs":null,"line":13,"from":"s3://builds-bucket/{service}.zip","alias":"live"}`,
		"warm":   `{"name":"warm","use":"lambda-invoke","group":"fns","max_parallel":0,"timeout":0,"needs":null,"line":14,"payload":"{\"a\": 1}","qualifier":"live"}`,
	}
	for _, step := range job.Steps {
		data, err := json.Marshal(step)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != wants[step.Name] {
			t.Errorf("%s JSON = %s\nwant       %s", step.Name, data, wants[step.Name])
		}
	}
}
