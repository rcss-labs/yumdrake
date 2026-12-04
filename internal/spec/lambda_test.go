package spec

import (
	"strings"
	"testing"
)

const fnService = `apiVersion: yumdrake/v1
kind: Service
name: orders
versions:
  from: s3://build-bucket/{version}/{service}.zip
  account: "111111111111"
environments:
  dev-1:
    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/orders
    vars:
      quoted: 'say "hi"'
      mode: warm
    lambda:
      function: orders-handler-dev-1
      region: eu-central-1
`

const plainService = `apiVersion: yumdrake/v1
kind: Service
name: plain
environments:
  dev-1:
    vars:
      mode: warm
`

const fnGroup = "  fns:\n    services: [orders]\n"

func lambdaInventory(t *testing.T, services map[string]string) Inventory {
	t.Helper()
	envs, problems := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	var parsed []Service
	for name, text := range services {
		service, problems := ParseService("services/"+name+".yaml", []byte(text))
		if len(problems) > 0 {
			t.Fatalf("service %s: %v", name, problems)
		}
		parsed = append(parsed, service)
	}
	inv, problems := BuildInventory("accounts.yaml", envs, parsed)
	if len(problems) > 0 {
		t.Fatalf("inventory: %v", problems)
	}
	return inv
}

func TestServiceParsesALambdaBlockAlone(t *testing.T) {
	service, problems := ParseService("services/orders.yaml", []byte(fnService))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	env := service.Environments["dev-1"]
	if !env.HasLambda() || env.Lambda.Function != "orders-handler-dev-1" || env.Lambda.Region != "eu-central-1" || env.Lambda.Line == 0 {
		t.Fatalf("lambda = %+v", env.Lambda)
	}
	if env.HasECS() {
		t.Error("a function with an ECR repository but no ECS service is not an ECS service")
	}
	if got := env.Lambda.LockResource("111111111111"); got != "lambda:111111111111:eu-central-1:orders-handler-dev-1" {
		t.Errorf("lock = %q", got)
	}
	if (ServiceEnv{}).HasLambda() {
		t.Error("an empty environment has no function")
	}
}

func TestServiceRefusesBadLambdaBlocks(t *testing.T) {
	tests := []struct{ name, block, fragment string }{
		{"missing function", "    lambda:\n      region: eu-central-1\n", `missing required field "function"`},
		{"missing region", "    lambda:\n      function: f\n", `missing required field "region"`},
		{"bad region", "    lambda:\n      function: f\n      region: Europe\n", `lambda.region "Europe" is invalid`},
		{"an ARN is not a name", "    lambda:\n      function: arn:aws:lambda:eu-central-1:111111111111:function:f\n      region: eu-central-1\n", "lambda.function"},
		{"a qualifier is not part of the name", "    lambda:\n      function: f:live\n      region: eu-central-1\n", "lambda.function"},
		{"a name over 64 characters", "    lambda:\n      function: " + strings.Repeat("f", 65) + "\n      region: eu-central-1\n", "lambda.function"},
		{"unknown key", "    lambda:\n      function: f\n      region: eu-central-1\n      memory: 128\n", `unknown field "memory" in lambda`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, problems := ParseService("services/orders.yaml", serviceWithBlockFor("orders", tt.block))
			expectProblem(t, problems, tt.fragment)
		})
	}
}

func serviceWithBlockFor(name, block string) []byte {
	return []byte("apiVersion: yumdrake/v1\nkind: Service\nname: " + name + "\nenvironments:\n  dev-1:\n" + block)
}

func TestTwoServicesCannotNameTheSameFunction(t *testing.T) {
	envs, _ := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	var parsed []Service
	for _, name := range []string{"orders", "other"} {
		service, problems := ParseService("services/"+name+".yaml", serviceWithBlockFor(name, "    lambda:\n      function: shared\n      region: eu-central-1\n"))
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		parsed = append(parsed, service)
	}
	_, problems := BuildInventory("accounts.yaml", envs, parsed)
	expectProblem(t, problems, `services "orders" and "other" name the same Lambda function in environment "dev-1"`)
}

func TestLambdaStepsParse(t *testing.T) {
	steps := `  - {name: from-s3, use: lambda-deploy, group: fns, from: "s3://builds-{env}/{service}/{version}.zip", alias: live, timeout: 5m}
  - {name: co, use: git-checkout, group: fns, repo: example-org/orders-handler, ref: main, to: src}
  - {name: build, use: run-code, group: fns, image: "node:22.11-slim", code: npm run build, path: src, keep: [src/dist], needs: [co]}
  - {name: from-ws, use: lambda-deploy, group: fns, from: src/dist, alias: live, needs: [build]}
  - {name: from-image, use: lambda-deploy, group: fns}
  - {name: warm, use: lambda-invoke, group: fns, payload: '{"action": "warm", "env": "{env}"}', qualifier: live, expect_text: '"ok":true', timeout: 2m}
  - {name: bare, use: lambda-invoke, group: fns}
`
	job, problems := ParseJob("jobs/fns.yaml", []byte(jobYAML(fnGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	s3, _ := job.Step("from-s3")
	if s3.From != "s3://builds-{env}/{service}/{version}.zip" || s3.Alias != "live" || len(s3.WorkspaceReads()) != 0 || !s3.NeedsVersion() {
		t.Errorf("s3 form = %+v reads %v", s3, s3.WorkspaceReads())
	}
	ws, _ := job.Step("from-ws")
	if got := ws.WorkspaceReads(); len(got) != 1 || got[0] != "src/dist" || !ws.UsesWorkspace() || ws.NeedsVersion() {
		t.Errorf("workspace form reads %v uses %v needsVersion %v", got, ws.UsesWorkspace(), ws.NeedsVersion())
	}
	image, _ := job.Step("from-image")
	if image.From != "" || image.UsesWorkspace() || !image.NeedsVersion() {
		t.Errorf("image form = %+v", image)
	}
	warm, _ := job.Step("warm")
	if warm.Payload != `{"action": "warm", "env": "{env}"}` || warm.Qualifier != "live" || warm.ExpectText != `"ok":true` || warm.Timeout.String() != "2m0s" {
		t.Errorf("invoke = %+v", warm)
	}
	if warm.NeedsVersion() || warm.UsesWorkspace() {
		t.Error("lambda-invoke needs neither a version nor the workspace")
	}
	for _, use := range []string{"lambda-deploy", "lambda-invoke"} {
		if class, err := (Step{Use: use}).ChangeClass(); err != nil || class != ChangesOwnAccountOnly {
			t.Errorf("%s class = %q, %v", use, class, err)
		}
		if (Step{Use: use}).SelectorKind() != "lambda" || ActionNeedsECS(use) {
			t.Errorf("%s selects through the lambda block and needs no ECS", use)
		}
	}
	block := ServiceEnv{Lambda: &LambdaBlock{}}
	if !(Step{Use: "lambda-deploy"}).AppliesTo(block) || (Step{Use: "lambda-invoke"}).AppliesTo(ServiceEnv{}) || !(Step{Use: "verify"}).AppliesTo(ServiceEnv{}) {
		t.Error("AppliesTo must follow the lambda block for the two actions only")
	}
}

func TestLambdaStepParseRejections(t *testing.T) {
	cases := []struct{ name, step, fragment string }{
		{"alias on invoke", "{name: a, use: lambda-invoke, group: fns, alias: live}", "alias is only allowed on lambda-deploy"},
		{"payload on deploy", "{name: a, use: lambda-deploy, group: fns, payload: '{}'}", "payload is only allowed on lambda-invoke"},
		{"qualifier on deploy", "{name: a, use: lambda-deploy, group: fns, qualifier: live}", "qualifier is only allowed on lambda-invoke"},
		{"expect_text on deploy", "{name: a, use: lambda-deploy, group: fns, expect_text: x}", "expect_text is only allowed on verify and lambda-invoke"},
		{"to on deploy", "{name: a, use: lambda-deploy, group: fns, to: x}", "to is only allowed on"},
		{"alias that is a number", "{name: a, use: lambda-deploy, group: fns, alias: \"12\"}", `alias "12" is invalid`},
		{"alias with a colon", "{name: a, use: lambda-deploy, group: fns, alias: \"a:b\"}", `alias "a:b" is invalid`},
		{"alias with a placeholder", "{name: a, use: lambda-deploy, group: fns, alias: \"{env}\"}", `alias "{env}" is invalid`},
		{"from s3 with no key", "{name: a, use: lambda-deploy, group: fns, from: \"s3://bucket/\"}", "from"},
		{"from s3 folder", "{name: a, use: lambda-deploy, group: fns, from: \"s3://bucket/dir/\"}", "from"},
		{"from workspace path with a placeholder", "{name: a, use: lambda-deploy, group: fns, from: \"src/{env}\"}", "placeholder"},
		{"from workspace path escaping", "{name: a, use: lambda-deploy, group: fns, from: \"../x\"}", "workspace path"},
		{"payload not JSON when written out", "{name: a, use: lambda-invoke, group: fns, payload: \"{oops\"}", "payload is not valid JSON"},
		{"payload too long", "{name: a, use: lambda-invoke, group: fns, payload: '\"" + strings.Repeat("x", 6000) + "\"'}", "payload is 6002 characters, at most 6000 are allowed"},
		{"qualifier with a colon", "{name: a, use: lambda-invoke, group: fns, qualifier: \"a:b\"}", `qualifier "a:b" is invalid`},
		{"expect_text too long", "{name: a, use: lambda-invoke, group: fns, expect_text: '" + strings.Repeat("x", 1025) + "'}", "expect_text is 1025 bytes, at most 1024 are allowed"},
		{"invoke timeout over 15m", "{name: a, use: lambda-invoke, group: fns, timeout: 16m}", "timeout 16m0s is more than 15m on a lambda-invoke step"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/fns.yaml", []byte(jobYAML(fnGroup, "  - "+tc.step+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
	// 15 minutes is Lambda's own limit and is accepted.
	if _, problems := ParseJob("jobs/fns.yaml", []byte(jobYAML(fnGroup, "  - {name: a, use: lambda-invoke, group: fns, timeout: 15m}\n"))); len(problems) > 0 {
		t.Errorf("15m refused: %v", problems)
	}
}

func TestLambdaStepValidation(t *testing.T) {
	inv := lambdaInventory(t, map[string]string{"orders": fnService, "plain": plainService})
	mixed := "  fns:\n    services: [orders, plain]\n"
	onlyPlain := "  fns:\n    services: [plain]\n"
	cases := []struct {
		name, groups, step, fragment string // fragment "" means valid
	}{
		{"no service has the block", onlyPlain, "{name: a, use: lambda-deploy, group: fns, from: \"s3://b/k.zip\"}", `step "a" uses lambda-deploy, but no service of group "fns" has a lambda block in an environment the job may run in`},
		{"invoke without the block", onlyPlain, "{name: a, use: lambda-invoke, group: fns}", `step "a" uses lambda-invoke, but no service of group "fns" has a lambda block`},
		{"one service has the block", mixed, "{name: a, use: lambda-invoke, group: fns}", ""},
		{"valid payload", mixed, "{name: a, use: lambda-invoke, group: fns, payload: '{\"env\": \"{env}\", \"mode\": \"{mode}\"}'}", ""},
		{"a var holding a quote breaks the JSON and is refused", mixed, "{name: a, use: lambda-invoke, group: fns, payload: '{\"say\": \"{quoted}\"}'}", `payload is not valid JSON once the placeholders are filled in`},
		{"unknown placeholder", mixed, "{name: a, use: lambda-invoke, group: fns, payload: '{\"a\": \"{nope}\"}'}", "{nope}"},
		{"s3 from fills into a bucket and key", mixed, "{name: a, use: lambda-deploy, group: fns, from: \"s3://builds-{env}/{service}/{version}.zip\"}", ""},
		{"workspace from nobody writes", mixed, "{name: a, use: lambda-deploy, group: fns, from: src/dist}", `reads "src/dist"`},
		{"workspace from written by a step it needs", mixed, "{name: co, use: git-checkout, group: fns, repo: example-org/orders-handler, ref: main, to: src}\n  - {name: a, use: lambda-deploy, group: fns, from: src, needs: [co]}", ""},
		{"workspace from written by a step it does not need", mixed, "{name: co, use: git-checkout, group: fns, repo: example-org/orders-handler, ref: main, to: src}\n  - {name: a, use: lambda-deploy, group: fns, from: src}", `reads "src"`},
		{"image form needs a version for the group", mixed, "{name: a, use: lambda-deploy, group: fns}", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/fns.yaml", []byte(jobYAML(tc.groups, "  - "+tc.step+"\n")))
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
	job, _ := ParseJob("jobs/fns.yaml", []byte(jobYAML(mixed, "  - {name: a, use: lambda-deploy, group: fns}\n")))
	if !job.GroupNeedsVersion("fns") {
		t.Error("a function deployed from its image needs a version")
	}
	job, _ = ParseJob("jobs/fns.yaml", []byte(jobYAML(mixed, "  - {name: a, use: lambda-invoke, group: fns}\n")))
	if job.GroupNeedsVersion("fns") {
		t.Error("an invoke needs no version")
	}
}

func TestLambdaPayloadIsCheckedAfterFillingInForSize(t *testing.T) {
	step := Step{Use: "lambda-invoke", Payload: `{"a": "{big}"}`}
	filled, err := step.Expand(map[string]string{"big": strings.Repeat("x", 6000)})
	if err != nil {
		t.Fatal(err)
	}
	problems := filled.CheckExpanded()
	if len(problems) != 1 || !strings.Contains(problems[0], "payload is 6009 characters once the placeholders are filled in, at most 6000 are allowed") {
		t.Errorf("problems = %v", problems)
	}
}

func TestEmptyPayloadMeansAnEmptyObject(t *testing.T) {
	if got := (Step{Use: "lambda-invoke"}).EffectivePayload(); got != "{}" {
		t.Errorf("payload = %q", got)
	}
	if got := (Step{Use: "lambda-invoke", Payload: `[1]`}).EffectivePayload(); got != "[1]" {
		t.Errorf("payload = %q", got)
	}
	if got := (Step{Use: "lambda-invoke"}).EffectiveInvokeTimeout(); got.String() != "1m0s" {
		t.Errorf("invoke default timeout = %v", got)
	}
}

// A step that runs only for services with its block is not worked out for the
// others: a var only the service with the block has must not fail the rest.
func TestForeignChangesSkipStepsOfServicesWithoutTheBlock(t *testing.T) {
	inv := lambdaInventory(t, map[string]string{"orders": fnService, "plain": plainService})
	job, problems := ParseJob("jobs/fns.yaml", []byte(jobYAML("  fns:\n    services: [orders, plain]\n",
		"  - {name: a, use: lambda-invoke, group: fns, payload: '{\"say\": \"{quoted}\"}'}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	environment, _ := inv.Environment("dev-1")
	chosen := []ChosenService{{Group: "fns", Service: "orders"}, {Group: "fns", Service: "plain"}}
	if _, err := ForeignChanges(job, inv, environment, chosen); err != nil {
		t.Fatalf("ForeignChanges: %v", err)
	}
}

// when applies to the Lambda actions like to any other; retry does not: a call
// must never happen twice, and lambda-deploy takes over an unknown outcome by
// its own rules, so neither is on the retry list.
func TestWhenIsAcceptedOnLambdaStepsAndRetryIsNot(t *testing.T) {
	steps := "  - {name: ship, use: lambda-deploy, group: fns, from: \"s3://builds/{service}.zip\", alias: live, when: '{label} == \"prod\"'}\n" +
		"  - {name: warm, use: lambda-invoke, group: fns, when: '{label} == \"prod\"'}\n"
	job, problems := ParseJob("jobs/fns.yaml", []byte(jobYAML(fnGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	for _, name := range []string{"ship", "warm"} {
		if step, _ := job.Step(name); step.When == "" {
			t.Errorf("step %s lost its when: %+v", name, step)
		}
	}
	for use, line := range map[string]string{
		"lambda-deploy": "  - {name: a, use: lambda-deploy, group: fns, retry: {attempts: 3}}\n",
		"lambda-invoke": "  - {name: a, use: lambda-invoke, group: fns, retry: {attempts: 3}}\n",
	} {
		_, problems := ParseJob("jobs/fns.yaml", []byte(jobYAML(fnGroup, line)))
		want := "retry is not allowed on " + use + " steps: repeating them is not known to be safe"
		if len(problems) != 1 || !strings.Contains(problems[0].Message, want) {
			t.Errorf("%s: problems = %v, want %q", use, problems, want)
		}
	}
}
