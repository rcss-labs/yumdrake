package spec

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// withInputs puts an inputs block (already indented under "inputs:") into a job file.
func withInputs(inputs, groups, steps string) string {
	return strings.Replace(jobYAML(groups, steps), "groups:\n", "inputs:\n"+inputs+"groups:\n", 1)
}

const specExampleInputs = `  workers:
    title: Number of workers
    type: integer
    min: 0
    max: 20
    default: 4
  clear_cdn:
    title: Also clear the CDN
    type: boolean
    default: false
  reason:
    title: Why
    type: text
    required: true
    max_length: 200
  tier:
    type: choice
    options: [small, large]
    default: small
`

func TestInputsParseTheDesignExample(t *testing.T) {
	steps := "  - {name: resize, use: asg-action, group: site, do: set, desired: \"{input.workers}\"}\n" +
		"  - {name: invalidate, use: cf-invalidation, group: site, distribution: \"arn:aws:cloudfront::111111111111:distribution/E1\", when: '{input.clear_cdn} == \"true\"'}\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(withInputs(specExampleInputs, siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if len(job.Inputs) != 4 || job.Inputs[0].Name != "workers" || job.Inputs[3].Name != "tier" {
		t.Fatalf("inputs in declaration order, got %+v", job.Inputs)
	}
	workers := job.Inputs[0]
	if workers.Type != "integer" || workers.Title != "Number of workers" || workers.Default == nil || *workers.Default != "4" ||
		workers.Min == nil || *workers.Min != 0 || workers.Max == nil || *workers.Max != 20 {
		t.Errorf("workers = %+v", workers)
	}
	if tier := job.Inputs[3]; tier.Title != "tier" || !reflect.DeepEqual(tier.Options, []string{"small", "large"}) {
		t.Errorf("a title defaults to the name; tier = %+v", tier)
	}
	if reason := job.Inputs[2]; !reason.Required || reason.MaxLength != 200 {
		t.Errorf("reason = %+v", reason)
	}
	if cdn := job.Inputs[1]; cdn.Default == nil || *cdn.Default != "false" {
		t.Errorf("clear_cdn = %+v", cdn)
	}
	if job.Inputs[2].Default != nil || job.Inputs[2].MaxLength != 200 {
		t.Errorf("reason has no default")
	}
}

func TestInputDeclarationRejections(t *testing.T) {
	many := ""
	for i := 0; i < 21; i++ {
		many += "  i" + strings.Repeat("a", i) + ": {type: boolean}\n"
	}
	options51 := "[" + strings.TrimSuffix(strings.Repeat("o, ", 51), ", ") + "]"
	cases := []struct{ name, inputs, fragment string }{
		{"21 inputs", many, "inputs has 21 entries, at most 20 are allowed"},
		{"bad name", "  Bad-Name: {type: text}\n", `input name "Bad-Name" is invalid`},
		{"type missing", "  x:\n    title: X\n", "type"},
		{"unknown type", "  x: {type: secret}\n", `must be one of text, integer, boolean, choice`},
		{"unknown field", "  x: {type: text, colour: red}\n", `unknown field "colour"`},
		{"integer without default or required", "  x: {type: integer}\n", `input "x": an integer input needs a default or required: true`},
		{"choice without default or required", "  x: {type: choice, options: [a, b]}\n", `input "x": a choice input needs a default or required: true`},
		{"min on text", "  x: {type: text, min: 1}\n", `input "x": min takes an integer input`},
		{"max_length on integer", "  x: {type: integer, required: true, max_length: 5}\n", `input "x": max_length takes a text input`},
		{"options on text", "  x: {type: text, options: [a, b]}\n", `input "x": options takes a choice input`},
		{"pattern on boolean", "  x: {type: boolean, pattern: a}\n", `input "x": pattern takes a text input`},
		{"choice without options", "  x: {type: choice, required: true}\n", `input "x": a choice input needs options`},
		{"one option", "  x: {type: choice, required: true, options: [a]}\n", `input "x": options has 1 entries, at least 2 are needed`},
		{"51 options", "  x: {type: choice, required: true, options: " + options51 + "}\n", `input "x": options has 51 entries, at most 50 are allowed`},
		{"duplicate option", "  x: {type: choice, required: true, options: [a, a]}\n", `input "x": option "a" is listed more than once`},
		{"option with brace", "  x: {type: choice, required: true, options: [a, \"b{\"]}\n", `input "x": option "b{" must not contain braces`},
		{"min above max", "  x: {type: integer, required: true, min: 5, max: 1}\n", `input "x": min 5 is above max 1`},
		{"default under min", "  x: {type: integer, min: 5, default: 1}\n", `input "x": default 1 is below min 5`},
		{"default over max", "  x: {type: integer, max: 5, default: 9}\n", `input "x": default 9 is above max 5`},
		{"integer default is text", "  x: {type: integer, default: \"four\"}\n", `input "x": default must be a whole number`},
		{"boolean default is text", "  x: {type: boolean, default: \"yes\"}\n", `input "x": default must be true or false`},
		{"default not an option", "  x: {type: choice, options: [a, b], default: c}\n", `input "x": default "c" is not one of the options`},
		{"max_length over the ceiling", "  x: {type: text, max_length: 501}\n", `max_length is 501, must be between 1 and 500`},
		{"default longer than max_length", "  x: {type: text, max_length: 3, default: abcd}\n", `input "x": default is 4 characters, at most 3 are allowed`},
		{"default with a brace", "  x: {type: text, default: \"a{b\"}\n", `input "x": default must not contain braces`},
		{"default with a control character", "  x: {type: text, default: \"a\\tb\"}\n", `input "x": default must not contain control characters`},
		{"default not matching the pattern", "  x: {type: text, pattern: '[a-z]+', default: ABC}\n", `input "x": default "ABC" does not match the pattern`},
		{"bad pattern", "  x: {type: text, pattern: '[a-'}\n", `input "x": pattern is not a valid regular expression`},
		{"title with a control character", "  x: {type: text, title: \"a\\tb\"}\n", "title must not contain control characters"},
		{"required is text", "  x: {type: text, required: \"yes\"}\n", "required must be a boolean"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(withInputs(tc.inputs, siteGroup, "  - {name: x, use: ecs-restart, group: site}\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestCheckInputs(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(withInputs(specExampleInputs+
		"  code:\n    type: text\n    pattern: '[A-Z]{3}'\n", siteGroup, "  - {name: x, use: ecs-restart, group: site}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	ok := func(name string, given, want map[string]string) {
		t.Helper()
		final, problems := job.CheckInputs(given)
		if len(problems) > 0 || !reflect.DeepEqual(final, want) {
			t.Errorf("%s: got %v, %v; want %v", name, final, problems, want)
		}
	}
	base := map[string]string{"reason": "because"}
	ok("defaults fill in", base, map[string]string{"workers": "4", "clear_cdn": "false", "reason": "because", "tier": "small", "code": ""})
	ok("given values win", map[string]string{"workers": "8", "clear_cdn": "true", "reason": "r", "tier": "large", "code": "ABC"},
		map[string]string{"workers": "8", "clear_cdn": "true", "reason": "r", "tier": "large", "code": "ABC"})

	bad := func(name string, given map[string]string, fragment string) {
		t.Helper()
		_, problems := job.CheckInputs(given)
		if !strings.Contains(strings.Join(problems, "\n"), fragment) {
			t.Errorf("%s: want a problem containing %q, got %v", name, fragment, problems)
		}
	}
	with := func(extra map[string]string) map[string]string {
		out := map[string]string{"reason": "because"}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	bad("missing required", map[string]string{}, `input "reason" is required`)
	bad("empty required", with(map[string]string{"reason": ""}), `input "reason" is required`)
	bad("unknown name", with(map[string]string{"nope": "1"}), `input "nope" is not an input of this job`)
	bad("integer not a number", with(map[string]string{"workers": "many"}), `input "workers" must be a whole number`)
	bad("integer padded", with(map[string]string{"workers": "04"}), `input "workers" must be a whole number`)
	bad("integer below min", with(map[string]string{"workers": "-1"}), `input "workers" is -1, must be between 0 and 20`)
	bad("integer above max", with(map[string]string{"workers": "21"}), `input "workers" is 21, must be between 0 and 20`)
	bad("boolean", with(map[string]string{"clear_cdn": "yes"}), `input "clear_cdn" must be true or false`)
	bad("not an option", with(map[string]string{"tier": "huge"}), `input "tier" must be one of small, large`)
	bad("too long", with(map[string]string{"reason": strings.Repeat("a", 201)}), `input "reason" is 201 characters, at most 200 are allowed`)
	bad("pattern", with(map[string]string{"code": "abc"}), `input "code" does not match the pattern [A-Z]{3}`)
	bad("pattern is the whole value", with(map[string]string{"code": "ABCD"}), `input "code" does not match the pattern`)
	// Review focus 1: a value can never form a placeholder or change a field's meaning.
	bad("open brace", with(map[string]string{"reason": "{run}"}), `input "reason" must not contain braces`)
	bad("close brace", with(map[string]string{"reason": "a}"}), `input "reason" must not contain braces`)
	bad("newline", with(map[string]string{"reason": "a\nb"}), `input "reason" must not contain control characters`)
	bad("escape", with(map[string]string{"reason": "a\x1b[0m"}), `input "reason" must not contain control characters`)
	bad("a brace in a choice", with(map[string]string{"tier": "{x}"}), `input "tier" must be one of`)

	jobWithout := Job{}
	if final, problems := jobWithout.CheckInputs(nil); len(final) != 0 || len(problems) != 0 {
		t.Errorf("a job without inputs: got %v, %v", final, problems)
	}
	if _, problems := jobWithout.CheckInputs(map[string]string{"x": "1"}); len(problems) == 0 {
		t.Error("a job without inputs refuses a given input")
	}
}

func TestSampleInputs(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(withInputs(
		"  a: {type: integer, min: 3, required: true}\n  b: {type: integer, default: 7}\n  c: {type: choice, options: [x, y], required: true}\n"+
			"  d: {type: boolean}\n  e: {type: text}\n  f: {type: text, default: hello}\n  g: {type: integer, required: true}\n",
		siteGroup, "  - {name: x, use: ecs-restart, group: site}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	want := map[string]string{"a": "3", "b": "7", "c": "x", "d": "false", "e": "a", "f": "hello", "g": "0"}
	if got := job.SampleInputs(); !reflect.DeepEqual(got, want) {
		t.Errorf("SampleInputs = %v, want %v", got, want)
	}
}

func TestInputPlaceholdersInFieldsAndWhen(t *testing.T) {
	envs, accountProblems := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	if len(accountProblems) > 0 {
		t.Fatalf("accounts: %v", accountProblems)
	}
	var services []Service
	for name, text := range map[string]string{"site": siteService, "jump": jumpService} {
		service, serviceProblems := ParseService("services/"+name+".yaml", []byte(text))
		if len(serviceProblems) > 0 {
			t.Fatalf("service %s: %v", name, serviceProblems)
		}
		services = append(services, service)
	}
	inv, inventoryProblems := BuildInventory("accounts.yaml", envs, services)
	if len(inventoryProblems) > 0 {
		t.Fatalf("inventory: %v", inventoryProblems)
	}
	const reasonText = "  reason: {type: text, required: true}\n"
	cases := []struct {
		name, inputs, steps, fragment string // fragment "" means valid
	}{
		{"in a field", specExampleInputs, "  - {name: resize, use: asg-action, group: box, do: set, desired: \"{input.workers}\"}\n", ""},
		{"in a field of text", reasonText, "  - {name: say, use: slack-message, group: site, channel: \"#ops\", text: \"deploying: {input.reason}\"}\n", ""},
		{"in when", specExampleInputs, "  - {name: x, use: verify, group: site, url: \"http://example.com\", when: '{input.clear_cdn} == \"true\"'}\n", ""},
		{"when with an input is maybe true", specExampleInputs, "  - {name: x, use: verify, group: site, url: \"http://example.com\", when: '{input.tier} == \"huge\"'}\n", ""},
		{"when that is never true without an input still reports", specExampleInputs, "  - {name: x, use: verify, group: site, url: \"http://example.com\", when: '{label} == \"Prod\"'}\n", `step "x" never runs`},
		{"unknown input", specExampleInputs, "  - {name: x, use: slack-message, group: site, channel: \"#ops\", text: \"{input.nope}\"}\n", `step "x": {input.nope} is not an input of this job`},
		{"unknown input in when", specExampleInputs, "  - {name: x, use: ecs-restart, group: site, when: '{input.nope} == \"a\"'}\n", `step "x": {input.nope} is not an input of this job`},
		{"other checks are made for a step with an input when", specExampleInputs, "  - {name: x, use: ecs-restart, group: site, when: '{input.clear_cdn} == \"true\"'}\n", `step "x" uses ecs-restart, but service "site" has no ecs_service`},
		{"text input that can never be a number", reasonText, "  - {name: resize, use: asg-action, group: box, do: set, desired: \"{input.reason}\"}\n", `desired "a" is not a whole number between 0 and 10000 once the placeholders are filled in`},
		{"text input that can never be an S3 location", reasonText, "  - {name: put, use: s3-action, group: site, do: put, from: workspace/a, to: \"s3://b/{input.reason}\"}\n", "once the placeholders are filled in"},
		{"account field", reasonText, "  - {name: del, use: s3-action, group: site, do: delete, target: \"s3://b/p/\", account: \"{input.reason}\"}\n", `account "{input.reason}": an account cannot depend on an input`},
		{"from_account", reasonText, "  - {name: get, use: s3-action, group: site, do: get, from: \"s3://b/p\", from_account: \"11111111{input.reason}\", to: out}\n", `from_account "11111111{input.reason}": an account cannot depend on an input`},
		{"from_account of ecr-promote", reasonText, "  - {name: promote, use: ecr-promote, group: site, from: apps/x, from_account: \"11111111{input.reason}\"}\n", `from_account "11111111{input.reason}": an account cannot depend on an input`},
		{"promote destination", reasonText, "  - {name: pub, use: s3-publish, group: site, from: out, to: \"s3://b/p/\", to_account: \"{input.reason}\"}\n", `to_account "{input.reason}": an account cannot depend on an input`},
		{"distribution account", reasonText, "  - {name: inv, use: cf-invalidation, group: site, distribution: \"arn:aws:cloudfront::{input.reason}:distribution/E1\"}\n", `an account cannot depend on an input`},
		{"whole distribution", reasonText, "  - {name: inv, use: cf-invalidation, group: site, distribution: \"{input.reason}\"}\n", `an account cannot depend on an input`},
		{"cf-origin distribution account", reasonText, "  - {name: sw, use: cf-origin, group: site, distribution: \"arn:aws:cloudfront::{input.reason}:distribution/E1\", behaviour: default, origin: green}\n", `an account cannot depend on an input`},
		{"cf-origin behaviour and origin take an input", reasonText, "  - {name: sw, use: cf-origin, group: site, distribution: \"arn:aws:cloudfront::111111111111:distribution/E1\", behaviour: \"{input.reason}\", origin: \"{input.reason}\"}\n", ""},
		// The newer actions have no account field at all, so an input cannot reach an account through them.
		{"ecs-scale has no account field", reasonText, "  - {name: x, use: ecs-scale, group: site, desired: 2, account: \"{input.reason}\"}\n", `account is only allowed on s3-action steps`},
		{"ecs-run-task has no account field", reasonText, "  - {name: x, use: ecs-run-task, group: site, command: [./run], account: \"{input.reason}\"}\n", `account is only allowed on s3-action steps`},
		{"events-rule has no account field", reasonText, "  - {name: x, use: events-rule, group: site, do: disable, account: \"{input.reason}\"}\n", `account is only allowed on s3-action steps`},
		{"retry may not take an input", reasonText, "  - {name: x, use: ecs-restart, group: site, retry: {attempts: \"{input.reason}\"}}\n", "attempts"},
		{"timeout may not take an input", reasonText, "  - {name: x, use: ecs-restart, group: site, timeout: \"{input.reason}\"}\n", "timeout"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(withInputs(tc.inputs, siteGroup+boxGroup, tc.steps)))
			if tc.fragment != "" && len(problems) > 0 {
				expectProblem(t, problems, tc.fragment)
				return
			}
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want no problem, got: %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestInputPlaceholderIsFilledFromTheValues(t *testing.T) {
	got, err := Substitute("n={input.workers} on {service}", map[string]string{"input.workers": "4", "service": "api"})
	if err != nil || got != "n=4 on api" {
		t.Errorf("Substitute = %q, %v", got, err)
	}
	if _, err := ParseTemplate("{input.}"); err == nil {
		t.Error("{input.} is an invalid placeholder")
	}
	if _, err := ParseTemplate("{input.Bad}"); err == nil {
		t.Error("{input.Bad} is an invalid placeholder")
	}
	if _, err := ParseTemplate("{foo.bar}"); err == nil {
		t.Error("only the input namespace may have a dot")
	}
	holds, err := mustCondition(t, `{input.clear_cdn} == "true"`).Holds(map[string]string{"input.clear_cdn": "true"})
	if err != nil || !holds {
		t.Errorf("Holds = %v, %v", holds, err)
	}
	values := PlaceholderValuesWithInputs(Environment{Name: "e"}, "s", nil, "1", "2", map[string]string{"workers": "4"})
	if values["input.workers"] != "4" || values["service"] != "s" {
		t.Errorf("values = %v", values)
	}
}

func mustCondition(t *testing.T, text string) Condition {
	t.Helper()
	c, err := ParseCondition(text)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestInputsAreInTheSchemaAndKnownFields(t *testing.T) {
	// the schema test walks KnownFields("Job") against schemas/job.schema.json; this pins the paths
	paths := KnownFields("Job")
	for _, want := range []string{"inputs", "inputs.*", "inputs.*.type", "inputs.*.options", "inputs.*.max_length"} {
		found := false
		for _, path := range paths {
			found = found || path == want
		}
		if !found {
			t.Errorf("KnownFields lacks %q", want)
		}
	}
}

func parseInputsJob(t *testing.T, inputs string) Job {
	t.Helper()
	job, problems := ParseJob("jobs/frontend.yaml", []byte(withInputs(inputs, siteGroup, "  - {name: x, use: ecs-restart, group: site}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	return job
}

func TestBooleanDefaultInAnyYAMLSpellingIsStoredAsTrueOrFalse(t *testing.T) {
	job := parseInputsJob(t, "  a: {type: boolean, default: True}\n  b: {type: boolean, default: FALSE}\n")
	final, problems := job.CheckInputs(nil)
	if len(problems) > 0 || final["a"] != "true" || final["b"] != "false" {
		t.Fatalf("got %v, %v; want a=true b=false", final, problems)
	}
}

func TestBooleanWithoutDefaultOrRequiredIsFalse(t *testing.T) {
	job := parseInputsJob(t, "  a: {type: boolean}\n")
	final, problems := job.CheckInputs(nil)
	if len(problems) > 0 || final["a"] != "false" {
		t.Fatalf("got %v, %v", final, problems)
	}
}

func TestSampleOfAnIntegerWithOnlyANegativeMaxIsInRange(t *testing.T) {
	job := parseInputsJob(t, "  a: {type: integer, max: -5, required: true}\n  b: {type: integer, max: 5, required: true}\n")
	got := job.SampleInputs()
	if got["a"] != "-5" || got["b"] != "0" {
		t.Errorf("samples = %v, want a=-5 b=0", got)
	}
}

func TestPatternIsCheckedOnItsOwn(t *testing.T) {
	// Wrapped as ^(?:abc)|(?:)$ this compiles, but alone it does not.
	_, problems := ParseJob("jobs/frontend.yaml", []byte(withInputs("  a: {type: text, pattern: 'abc)|(?:'}\n", siteGroup, "  - {name: x, use: ecs-restart, group: site}\n")))
	if len(problems) == 0 || !strings.Contains(problems.Error(), "pattern is not a valid regular expression") {
		t.Fatalf("problems = %v", problems)
	}
}

func TestInputsAreAnEmptyListNotNullForAJobWithoutInputs(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, "  - {name: x, use: ecs-restart, group: site}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	raw, err := json.Marshal(job)
	if err != nil || !strings.Contains(string(raw), `"inputs":[]`) {
		t.Fatalf("json = %s, %v", raw, err)
	}
}

// ---- {input.x} in a lambda-invoke payload (JSON text) ----

func payloadStep(payload string) Step {
	return Step{Name: "call", Use: "lambda-invoke", Group: "fns", Payload: payload}
}

func filledPayload(t *testing.T, payload string, values map[string]string) map[string]any {
	t.Helper()
	filled, err := payloadStep(payload).Expand(values)
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(filled.Payload), &parsed); err != nil {
		t.Fatalf("filled payload %q is not JSON: %v", filled.Payload, err)
	}
	return parsed
}

func TestAnInputInAPayloadIsFilledIn(t *testing.T) {
	got := filledPayload(t, `{"who": "{input.n}", "env": "{env}"}`, map[string]string{"input.n": "bob", "env": "dev"})
	if got["who"] != "bob" || got["env"] != "dev" {
		t.Errorf("payload = %v, want the literal {input.n} filled in", got)
	}
}

func TestATextInputInAPayloadStaysOneStringValue(t *testing.T) {
	hostile := `a","admin":true,"x":"` + "\\\n"
	got := filledPayload(t, `{"who": "{input.n}"}`, map[string]string{"input.n": hostile})
	if len(got) != 1 || got["who"] != hostile {
		t.Errorf("payload = %v, want the single key who holding the text as it was", got)
	}
}

func TestAnInputAfterAnEscapedQuoteIsStillInsideTheString(t *testing.T) {
	hostile := `x","admin":true,"y":"`
	got := filledPayload(t, `{"who": "\"{input.n}"}`, map[string]string{"input.n": hostile})
	if len(got) != 1 || got["who"] != `"`+hostile {
		t.Errorf("payload = %v, want the single key who holding a quote and the text as it was", got)
	}
}

func TestAnIntegerInputOutsideQuotesIsAJSONNumber(t *testing.T) {
	got := filledPayload(t, `{"count": {input.n}, "on": {input.flag}}`, map[string]string{"input.n": "7", "input.flag": "true"})
	if got["count"] != float64(7) || got["on"] != true {
		t.Errorf("payload = %#v, want a number and a boolean", got)
	}
}

func TestAPayloadInputIsCheckedWhenTheFilesAreRead(t *testing.T) {
	job := Job{Inputs: []Input{
		{Name: "text", Type: InputText}, {Name: "pick", Type: InputChoice, Options: []string{"a", "b"}},
		{Name: "n", Type: InputInteger}, {Name: "flag", Type: InputBoolean},
	}}
	problemsOf := func(payload string) string {
		job.Steps = []Step{payloadStep(payload)}
		var got []string
		validateInputUses(job, func(_ int, format string, args ...any) { got = append(got, fmt.Sprintf(format, args...)) })
		return strings.Join(got, "; ")
	}
	for _, ok := range []string{`{"a": "{input.text}"}`, `{"a": {input.n}, "b": {input.flag}}`, `{"a": "x{input.pick}y"}`} {
		if got := problemsOf(ok); got != "" {
			t.Errorf("%s: unexpected problem %q", ok, got)
		}
	}
	for payload, want := range map[string]string{
		`{"a": {input.text}}`:   `input "text" is a text input and must be inside quotes in the payload`,
		`{"a": {input.pick}}`:   `input "pick" is a choice input and must be inside quotes in the payload`,
		`{"a": "{input.nope}"}`: `{input.nope} is not an input of this job`,
	} {
		if got := problemsOf(payload); !strings.Contains(got, want) {
			t.Errorf("%s: problems %q lack %q", payload, got, want)
		}
	}
}
