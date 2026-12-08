package spec

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	buildStep = `  - {name: build, use: run-code, group: site, image: "node:22.11-slim", code: "echo bundle=1 >> $YUMDRAKE_OUTPUTS", outputs: [bundle]}
`
	tellStep = `  - {name: tell, use: slack-message, group: site, channel: "#deploys", text: "built {steps.build.bundle}", needs: [build]}
`
)

func parseOutputsJob(t *testing.T, groups, steps string) Job {
	t.Helper()
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(groups, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	return job
}

func TestOutputsDeclaration(t *testing.T) {
	names := make([]string, 21)
	for i := range names {
		names[i] = fmt.Sprintf("n%d", i)
	}
	run := func(outputs string) string {
		return fmt.Sprintf("  - {name: build, use: run-code, group: site, image: \"node:22.11-slim\", code: x, outputs: %s}\n", outputs)
	}
	cases := []struct{ name, step, fragment string }{
		{"empty list", run("[]"), "outputs must not be empty"},
		{"21 names", run("[" + strings.Join(names, ", ") + "]"), "outputs has 21 entries, at most 20 are allowed"},
		{"upper case", run("[Bundle]"), `output name "Bundle" is invalid`},
		{"starts with a digit", run("[1x]"), `output name "1x" is invalid`},
		{"hyphen", run("[a-b]"), `output name "a-b" is invalid`},
		{"a dot", run("[a.b]"), `output name "a.b" is invalid`},
		{"empty name", run(`[""]`), "must not be empty"},
		{"repeated", run("[a, b, a]"), `output "a" is listed more than once`},
		{"not a list", run("bundle"), "outputs must be a list"},
		{"on another action", "  - {name: tell, use: slack-message, group: site, channel: \"#x\", text: t, outputs: [a]}\n", `outputs is only allowed on run-code steps, but step "tell" uses "slack-message"`},
		{"with cache", "  - {name: build, use: run-code, group: site, image: \"node:22.11-slim\", code: x, outputs: [a], cache: true}\n", "outputs cannot be used together with cache: true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, tc.step)))
			expectProblem(t, problems, tc.fragment)
		})
	}
	max := make([]string, 20)
	copy(max, names)
	job := parseOutputsJob(t, siteGroup, run("["+strings.Join(max, ", ")+"]"))
	if build, _ := job.Step("build"); len(build.Outputs) != 20 || build.Outputs[0] != "n0" {
		t.Errorf("outputs = %v", build.Outputs)
	}
	job = parseOutputsJob(t, siteGroup, run("[bundle, migration_no2]"))
	if build, _ := job.Step("build"); !slices.Equal(build.Outputs, []string{"bundle", "migration_no2"}) {
		t.Errorf("outputs = %v", build.Outputs)
	}
}

func TestOutputsAreKnownFieldsAndInTheSchemas(t *testing.T) {
	for _, kind := range []string{"Job", "Steps"} {
		if !slices.Contains(KnownFields(kind), "steps[].outputs") {
			t.Errorf("%s: steps[].outputs is not a known field", kind)
		}
	}
}

func TestOutputsMayBeReadInTheFourFields(t *testing.T) {
	cases := []struct {
		name, groups, steps string
		inventory           func(t *testing.T) Inventory
		field               string
	}{
		{"env of run-code", siteGroup, buildStep + `  - {name: tell, use: run-code, group: site, image: "node:22.11-slim", code: x, env: {BUNDLE: "{steps.build.bundle}"}, needs: [build]}` + "\n", func(t *testing.T) Inventory { return genericInventory(t, apiService, siteService) }, "env BUNDLE"},
		{"text of slack-message", siteGroup, buildStep + tellStep, func(t *testing.T) Inventory { return genericInventory(t, apiService, siteService) }, "text"},
		{"command of ecs-run-task", ecsGroup, strings.Replace(buildStep, "group: site", "group: backends", 1) + `  - {name: migrate, use: ecs-run-task, group: backends, command: [./manage, "--bundle={steps.build.bundle}"], needs: [build]}` + "\n", func(t *testing.T) Inventory { return genericInventory(t, apiService, siteService) }, "command[1]"},
		{"payload of lambda-invoke", fnGroup, strings.Replace(buildStep, "group: site", "group: fns", 1) + `  - {name: call, use: lambda-invoke, group: fns, payload: '{"bundle": "{steps.build.bundle}", "n": 1}', needs: [build]}` + "\n", func(t *testing.T) Inventory {
			return lambdaInventory(t, map[string]string{"orders": fnService})
		}, "payload"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job := parseOutputsJob(t, tc.groups, tc.steps)
			if problems := ValidateJob(job, tc.inventory(t)); len(problems) > 0 {
				t.Fatalf("validate: %v", problems)
			}
			reader := job.Steps[len(job.Steps)-1]
			refs := job.OutputRefs(reader)
			if len(refs) != 1 || refs[0].Step != "build" || refs[0].Name != "bundle" || refs[0].Field != tc.field {
				t.Errorf("refs = %+v, want build.bundle in %s", refs, tc.field)
			}
			if fields := reader.OutputFields(); !slices.Equal(fields, []string{tc.field}) {
				t.Errorf("output fields = %v", fields)
			}
		})
	}
	if len(parseOutputsJob(t, siteGroup, buildStep).OutputRefs(Step{Use: "verify"})) != 0 {
		t.Error("a step with no placeholder reads no output")
	}
}

func TestOutputUseRefusals(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	const plainStep = `  - {name: mid, use: run-code, group: site, image: "node:22.11-slim", code: x, needs: [build]}` + "\n"
	cases := []struct {
		name, groups, steps, fragment string // fragment "" means valid
	}{
		{"valid", siteGroup, buildStep + tellStep, ""},
		{"reader that needs the producer through another step", siteGroup, buildStep + plainStep + strings.Replace(tellStep, "needs: [build]", "needs: [mid]", 1), ""},
		{"does not need", siteGroup, buildStep + strings.Replace(tellStep, ", needs: [build]", "", 1), `step "tell" uses {steps.build.bundle}, but does not need step "build"`},
		{"needs another step only", siteGroup, buildStep + `  - {name: other, use: run-code, group: site, image: "node:22.11-slim", code: x}` + "\n" + strings.Replace(tellStep, "needs: [build]", "needs: [other]", 1), `step "tell" uses {steps.build.bundle}, but does not need step "build"`},
		{"unknown step", siteGroup, strings.Replace(tellStep, "{steps.build.bundle}", "{steps.nope.bundle}", 1), `step "tell" uses {steps.nope.bundle}, but there is no step "nope"`},
		{"undeclared name", siteGroup, buildStep + strings.Replace(tellStep, "{steps.build.bundle}", "{steps.build.other}", 1), `step "build" declares no output "other"`},
		{"producer declares none", siteGroup, strings.Replace(buildStep, ", outputs: [bundle]", "", 1) + tellStep, `step "build" declares no output "bundle"`},
		{"producer is not run-code", siteGroup, `  - {name: build, use: verify, group: site, url: "http://example.com"}` + "\n" + tellStep, `step "build" (verify) has no outputs`},
		{"producer in another group", bothGroup, buildStep + strings.Replace(tellStep, "group: site", "group: both", 1), `but step "build" is in group "site", not in group "both"`},
		{"producer skipped by its when where the reader runs", siteGroup, strings.Replace(buildStep, "outputs: [bundle]}", `outputs: [bundle], when: '{label} == "prod"'}`, 1) + tellStep, `step "tell" uses {steps.build.bundle}, but step "build", which writes it, is skipped by its when for service "site" in environment "dev-1"`},
		{"reader and producer with the same when", siteGroup, strings.Replace(buildStep, "outputs: [bundle]}", `outputs: [bundle], when: '{label} == "prod"'}`, 1) + strings.Replace(tellStep, "needs: [build]}", `needs: [build], when: '{label} == "prod"'}`, 1), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(tc.groups, tc.steps)))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want no problem, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

// outputShapes says how to write {steps.build.bundle} into each step field for
// the table below. A field of stepFields missing here fails the test, so a
// field added later has to be classified.
//
//nolint:gosec // field shapes, not credentials
var outputShapes = map[string]string{
	"needs": `["{steps.build.bundle}"]`, "keep": `["{steps.build.bundle}"]`, "last": `["{steps.build.bundle}"]`,
	"paths": `["{steps.build.bundle}"]`, "command": `["{steps.build.bundle}"]`,
	"env": `{X: "{steps.build.bundle}"}`, "secrets": `{X: "{steps.build.bundle}"}`, "headers": `{X-A: "{steps.build.bundle}"}`,
	"cache_control": `[{match: "*", value: "{steps.build.bundle}"}]`,
	"retry":         `{attempts: "{steps.build.bundle}"}`,
}

// readableOutputFields are the only (action, field) pairs that may read an output.
var readableOutputFields = map[string]string{"run-code": "env", "slack-message": "text", "ecs-run-task": "command", "lambda-invoke": "payload", "http-request": "body"}

func TestAnOutputCannotShapeThePlan(t *testing.T) {
	exempt := map[string]bool{"code": true, "outputs": true} // code is shell text that is never filled in
	// The refusal is by field, whoever produces the value: the table runs for a
	// run-code producer and for an action with a fixed output.
	producers := []struct{ name, step, ref string }{
		{"run-code", buildStep, "{steps.build.bundle}"},
		{"git-checkout", `  - {name: build, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: app}` + "\n", "{steps.build.commit}"},
	}
	tested := 0
	for _, producer := range producers {
		for _, field := range stepFields {
			if exempt[field] {
				continue
			}
			use := "verify"
			if uses := StepFieldUses(field); len(uses) > 0 {
				use = uses[0]
			}
			if readableOutputFields[use] == field {
				continue
			}
			t.Run(producer.name+"/"+field, func(t *testing.T) {
				value := strings.ReplaceAll(outputShapes[field], "{steps.build.bundle}", producer.ref)
				if value == "" {
					value = `"` + producer.ref + `"`
				}
				if field == "name" || field == "use" || field == "group" {
					value = `"` + producer.ref + `"`
				}
				base := map[string]string{"name": "tell", "use": use, "group": "site"}
				if _, own := base[field]; own {
					base[field] = value
				}
				step := fmt.Sprintf("  - {name: %s, use: %s, group: %s", base["name"], base["use"], base["group"])
				for _, key := range []string{field} {
					if key != "name" && key != "use" && key != "group" {
						step += fmt.Sprintf(", %s: %s", key, value)
					}
				}
				step += "}\n"
				_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, producer.step+step)))
				expectProblem(t, problems, fmt.Sprintf("%s cannot be used in %s: the value is not known when the run is planned", producer.ref, field))
			})
			tested++
		}
	}
	tested /= len(producers)
	if tested < 40 {
		t.Errorf("only %d fields were tested; stepFields lost entries?", tested)
	}
	// What the table skips on purpose: the pairs that may read an output, and code.
	for use, field := range readableOutputFields {
		if !slices.Contains(stepFields, field) || !slices.Contains(StepFieldUses(field), use) {
			t.Errorf("%s is not a field of %s", field, use)
		}
	}
	code := `  - {name: tell, use: run-code, group: site, image: "node:22.11-slim", code: "echo {steps.build.bundle}", needs: [build]}` + "\n"
	job := parseOutputsJob(t, siteGroup, buildStep+code)
	if step, _ := job.Step("tell"); step.Code != "echo {steps.build.bundle}" {
		t.Errorf("code = %q: it is shell text and is never filled in", step.Code)
	}
}

func TestAnOutputIsRefusedInEveryFieldOfEveryActionNotOnTheList(t *testing.T) {
	// The same value in each readable field of the wrong action: text is a field
	// of slack-message only, so on any other action it is refused as a field of
	// another action, and in a different field of the right action it is refused.
	for _, step := range []string{
		`  - {name: tell, use: slack-message, group: site, channel: "#{steps.build.bundle}", text: x, needs: [build]}`,
		`  - {name: tell, use: run-code, group: site, image: "n:{steps.build.bundle}", code: x, needs: [build]}`,
		`  - {name: tell, use: run-code, group: site, image: "n:1", code: x, path: "{steps.build.bundle}", needs: [build]}`,
		`  - {name: tell, use: verify, group: site, url: "http://x/{steps.build.bundle}", needs: [build]}`,
		`  - {name: tell, use: verify, group: site, url: "http://x", expect_text: "{steps.build.bundle}", needs: [build]}`,
		`  - {name: tell, use: lambda-invoke, group: site, qualifier: "{steps.build.bundle}", needs: [build]}`,
		`  - {name: tell, use: s3-publish, group: site, from: out, to: "s3://b/{steps.build.bundle}/", needs: [build]}`,
		`  - {name: tell, use: s3-action, group: site, do: get, from: "s3://b/k", to: out, from_account: "{steps.build.bundle}", needs: [build]}`,
		`  - {name: tell, use: asg-action, group: site, do: set, min: "{steps.build.bundle}", needs: [build]}`,
		`  - {name: tell, use: git-checkout, group: site, repo: a/b, ref: "{steps.build.bundle}", to: app, needs: [build]}`,
		`  - {name: tell, use: cf-invalidation, group: site, distribution: "arn:aws:cloudfront::111111111111:distribution/{steps.build.bundle}", needs: [build]}`,
		`  - {name: tell, use: ecr-promote, group: site, from: "{steps.build.bundle}", needs: [build]}`,
		`  - {name: tell, use: ecr-promote, group: site, from: a, tag: "{steps.build.bundle}", needs: [build]}`,
		`  - {name: tell, use: ecs-run-task, group: site, command: [x], container: "{steps.build.bundle}", needs: [build]}`,
		`  - {name: tell, use: ecs-restart, group: site, needs: [build], when: '{steps.build.bundle} == "a"'}`,
		`  - {name: tell, use: ecs-restart, group: site, needs: [build], timeout: "{steps.build.bundle}"}`,
		`  - {name: tell, use: github-workflow, group: site, repo: example-org/e2e, workflow: smoke.yaml, ref: "{steps.build.bundle}", needs: [build]}`,
		`  - {name: tell, use: github-workflow, group: site, repo: example-org/e2e, workflow: smoke.yaml, inputs: {a: "{steps.build.bundle}"}, needs: [build]}`,
		`  - {name: tell, use: github-workflow, group: site, repo: example-org/e2e, workflow: "{steps.build.bundle}", needs: [build]}`,
	} {
		_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, buildStep+step+"\n")))
		expectProblem(t, problems, "{steps.build.bundle} cannot be used in")
	}
}

func TestAWhenCannotReadAnOutputEvenInAnInclude(t *testing.T) {
	file := stepsFileWith("", "  - {name: say, use: slack-message, group: backends, channel: \"#ops\", text: x, when: '{steps.say.a} == \"x\"'}\n")
	_, problems, _ := includeRun(t, "  - include: shared/s.yaml\n    as: s\n", map[string]string{sharedPath: file})
	expectProblem(t, problems, "cannot be used in when")
}

func TestAnInputDefaultCannotHoldAnOutput(t *testing.T) {
	for _, field := range []string{"default", "options"} {
		inputs := fmt.Sprintf("  x: {type: text, %s: \"{steps.build.bundle}\"}\n", field)
		if field == "options" {
			inputs = "  x: {type: choice, options: [a, \"{steps.build.bundle}\"], default: a}\n"
		}
		text := withInputs(inputs, siteGroup, buildStep)
		_, problems := ParseJob("jobs/frontend.yaml", []byte(text))
		expectProblem(t, problems, "must not contain braces")
	}
}

func TestExpandKeepsAnOutputForTheRunAndTreatsEveryOtherValueAsData(t *testing.T) {
	// A var that is itself written like an output, braces and quotes: it is
	// data and must come out as it is when the output is filled in later.
	values := map[string]string{"service": "{steps.build.bundle}", "env": "a{b}c", "label": "q\"uote", "version": "{{x}}"}
	outputs := map[string]map[string]string{"build": {"bundle": "BUNDLE"}}

	slack, err := Step{Use: "slack-message", Text: "{service} {{lit}} {env} {steps.build.bundle}"}.Expand(values)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := FillOutputs(slack.Text, outputs, FillPlain); err != nil || got != "{steps.build.bundle} {lit} a{b}c BUNDLE" {
		t.Errorf("text = %q, %v", got, err)
	}
	if !strings.Contains(slack.Text, "{steps.build.bundle}") {
		t.Errorf("the plan form %q must keep the placeholder", slack.Text)
	}

	run, err := Step{Use: "run-code", Env: map[string]string{"A": "{version}-{steps.build.bundle}", "B": "{env}"}}.Expand(values)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := FillOutputs(run.Env["A"], outputs, FillPlain); err != nil || got != "{{x}}-BUNDLE" {
		t.Errorf("env A = %q, %v", got, err)
	}
	if run.Env["B"] != "a{b}c" {
		t.Errorf("an env value with no output is filled in as before, got %q", run.Env["B"])
	}

	// An item that has no output of its own is not doubled, so a value that reads
	// as an output there is refused (it would be marked and filled in).
	if _, err := (Step{Use: "ecs-run-task", Command: []string{"./m", "--a={steps.build.bundle}", "{service}", "{{x}}"}}).Expand(values); err == nil {
		t.Fatal("an item whose value reads as an output was planned")
	}
	values["service"] = "svc"
	command, err := Step{Use: "ecs-run-task", Command: []string{"./m", "--a={steps.build.bundle}", "{service}", "{{x}}"}}.Expand(values)
	if err != nil {
		t.Fatal(err)
	}
	original := Step{Use: "ecs-run-task", Command: []string{"./m", "--a={steps.build.bundle}", "{service}", "{{x}}"}}
	if got := original.OutputFields(); !slices.Equal(got, []string{"command[1]"}) {
		t.Fatalf("output fields = %v: only an item that writes an output is filled in during the run", got)
	}
	filled := slices.Clone(command.Command)
	item, err := FillOutputs(filled[1], outputs, FillPlain)
	if err != nil {
		t.Fatal(err)
	}
	filled[1] = item
	if !slices.Equal(filled, []string{"./m", "--a=BUNDLE", "svc", "{x}"}) {
		t.Errorf("command = %q", filled)
	}

	// An item with no output is filled in at plan time, exactly as before.
	if got := command.Command[3]; got != "{x}" {
		t.Errorf("an item with no output = %q, want {x}", got)
	}

	// JSON: a var holding braces that are no output stays text; one that would
	// read as an output is refused at plan time.
	payload := `{"a": "{service}", "b": "{steps.build.bundle}"}`
	got, err := Step{Use: "lambda-invoke", Payload: payload}.Expand(map[string]string{"service": "{note}"})
	if err != nil {
		t.Fatal(err)
	}
	text, err := FillOutputs(got.Payload, outputs, FillJSON)
	if err != nil || text != `{"a": "{note}", "b": "BUNDLE"}` {
		t.Errorf("payload = %q, %v", text, err)
	}
	if _, err := (Step{Use: "lambda-invoke", Payload: payload}).Expand(map[string]string{"service": "{steps.build.bundle}"}); err == nil || !strings.Contains(err.Error(), "service") {
		t.Errorf("a var that reads as an output in a payload must be refused, got %v", err)
	}
}

var hostileValues = []string{
	`"`, `\`, `"}`, `\"`, `{`, `}`, `{{`, `}}`, `{steps.build.bundle}`, `{steps.build.other}`, `{input.x}`, `{service}`,
	"a\nb", "a\r\nb", "tab\there", "\u2028", "</script>", "$(id)", "`id`", "'; drop", "%s %d", "{\"k\":\"v\"}", "😀", "",
	strings.Repeat("x", 1024),
}

func TestFillOutputsInsertsAValueAsDataWhateverItHolds(t *testing.T) {
	for _, value := range hostileValues {
		outputs := map[string]map[string]string{"build": {"bundle": value, "other": "OTHER"}}
		plain, err := FillOutputs("pre {steps.build.bundle} post {{keep}} {steps.build.other}", outputs, FillPlain)
		if want := "pre " + value + " post {keep} OTHER"; err != nil || plain != want {
			t.Errorf("plain %q: got %q, %v", value, plain, err)
		}
		text := `{"k": "x {steps.build.bundle} y", "list": ["{steps.build.bundle}"], "n": 1, "{steps.build.other}": "z"}`
		filled, err := FillOutputs(text, outputs, FillJSON)
		if err != nil {
			t.Errorf("json %q: %v", value, err)
			continue
		}
		var parsed struct {
			K    string
			List []string
			N    int
			Z    string `json:"OTHER"`
		}
		if err := json.Unmarshal([]byte(filled), &parsed); err != nil {
			t.Errorf("json %q: the payload is not valid JSON (%v): %s", value, err, filled)
			continue
		}
		if parsed.K != "x "+value+" y" || len(parsed.List) != 1 || parsed.List[0] != value || parsed.N != 1 || parsed.Z != "z" {
			t.Errorf("json %q: parsed %+v", value, parsed)
		}
	}
}

func TestFillOutputsNeverReadsAFilledInValueAgain(t *testing.T) {
	outputs := map[string]map[string]string{"build": {"a": "{steps.build.b}", "b": "B"}}
	for _, mode := range []FillMode{FillPlain, FillJSON} {
		text := "{steps.build.a}|{steps.build.b}"
		if mode == FillJSON {
			text = `"{steps.build.a}|{steps.build.b}"`
		}
		got, err := FillOutputs(text, outputs, mode)
		if err != nil || !strings.Contains(got, "{steps.build.b}|B") {
			t.Errorf("mode %d: got %q, %v", mode, got, err)
		}
	}
}

func TestFillOutputsRefusals(t *testing.T) {
	outputs := map[string]map[string]string{"build": {"bundle": "v"}}
	cases := []struct {
		name, text string
		mode       FillMode
		fragment   string
	}{
		{"missing step", "{steps.nope.bundle}", FillPlain, "{steps.nope.bundle}"},
		{"missing name", "{steps.build.nope}", FillPlain, "{steps.build.nope}"},
		{"outside a JSON string", `{"k": {steps.build.bundle}}`, FillJSON, "inside a JSON string"},
		{"after a closed string", `{"k": "a"{steps.build.bundle}}`, FillJSON, "inside a JSON string"},
		{"other name left in plain text", "{service}", FillPlain, "{service}"},
	}
	for _, tc := range cases {
		_, err := FillOutputs(tc.text, outputs, tc.mode)
		if err == nil || !strings.Contains(err.Error(), tc.fragment) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.fragment)
		}
	}
	// A value never leaks into the error text.
	secretish := map[string]map[string]string{"build": {"bundle": "SENTINEL-VALUE"}}
	if _, err := FillOutputs(`{"k": {steps.build.bundle}}`, secretish, FillJSON); err == nil || strings.Contains(err.Error(), "SENTINEL-VALUE") {
		t.Errorf("error %v must not hold the value", err)
	}
}

func TestOutputRefOf(t *testing.T) {
	good := map[string][2]string{
		"steps.build.bundle":  {"build", "bundle"},
		"steps.build-web.a_1": {"build-web", "a_1"},
		"steps.0x.n":          {"0x", "n"},
		"steps." + strings.Repeat("a", 63) + ".n": {strings.Repeat("a", 63), "n"},
	}
	for text, want := range good {
		step, name, ok := OutputRefOf(text)
		if !ok || step != want[0] || name != want[1] {
			t.Errorf("OutputRefOf(%q) = %q, %q, %v", text, step, name, ok)
		}
	}
	for _, text := range []string{"steps.build", "steps..a", "steps.build.", "steps.Build.a", "steps.build.A", "steps.build.1a", "steps.a.b.c", "steps.-a.b", "steps.a b.c", "steps." + strings.Repeat("a", 64) + ".n", "step.build.a", "input.build.a", "steps"} {
		if _, _, ok := OutputRefOf(text); ok {
			t.Errorf("OutputRefOf(%q) is ok", text)
		}
	}
	if _, err := ParseTemplate("{steps.build.bundle}"); err != nil {
		t.Errorf("a template with an output: %v", err)
	}
	if _, err := ParseTemplate("{steps.build}"); err == nil {
		t.Error("{steps.build} has the wrong shape")
	}
}

func TestParseOutputsFile(t *testing.T) {
	declared := []string{"bundle", "number"}
	good := map[string]map[string]string{
		"bundle=3fa9c1\nnumber=42\n":                           {"bundle": "3fa9c1", "number": "42"},
		"number=42\nbundle=3fa9c1":                             {"bundle": "3fa9c1", "number": "42"}, // no final line break
		"bundle=a=b=c\nnumber=\n":                              {"bundle": "a=b=c", "number": ""},
		"bundle= padded \nnumber=1\r\n":                        {"bundle": " padded ", "number": "1"},
		"bundle={steps.x.y} \"q\" {\nnumber=😀\n":               {"bundle": "{steps.x.y} \"q\" {", "number": "😀"},
		"bundle=" + strings.Repeat("é", 1024) + "\nnumber=1\n": {"bundle": strings.Repeat("é", 1024), "number": "1"},
	}
	for text, want := range good {
		got, err := ParseOutputsFile(declared, []byte(text))
		if err != nil || len(got) != len(want) || got["bundle"] != want["bundle"] || got["number"] != want["number"] {
			t.Errorf("%q: got %v, %v", text, got, err)
		}
	}
	long := strings.Repeat("x", 1025)
	bad := []struct{ name, text, fragment string }{
		{"undeclared name", "bundle=1\nnumber=2\nextra=3\n", `line 3: "extra" is not a declared output`},
		{"missing name", "bundle=1\n", `output "number" was not written`},
		{"nothing written", "", `outputs "bundle", "number" were not written`},
		{"repeated name", "bundle=1\nnumber=2\nbundle=3\n", `line 3: output "bundle" is written twice (first on line 1)`},
		{"no equals sign", "bundle=1\nnumber 2\n", "line 2: expected name=value"},
		{"blank line", "bundle=1\n\nnumber=2\n", "line 2: expected name=value"},
		{"value too long", "bundle=" + long + "\nnumber=2\n", `line 1: the value of "bundle" is 1025 characters, at most 1024 are allowed`},
		{"control character", "bundle=a\x01b\nnumber=2\n", `line 1: the value of "bundle" holds a control character`},
		{"NUL", "bundle=a\x00b\nnumber=2\n", `line 1: the value of "bundle" holds a control character`},
		{"carriage return inside", "bundle=a\rb\nnumber=2\n", `line 1: the value of "bundle" holds a control character`},
		{"escape", "bundle=\x1b[31m\nnumber=2\n", "control character"},
		{"line separator", "bundle=a\u2028b\nnumber=2\n", "control character"},
		{"bidi override", "bundle=a\u202eb\nnumber=2\n", "control character"},
		{"invalid UTF-8", "bundle=a\xffb\nnumber=2\n", `line 1: the value of "bundle" is not valid text`},
		{"name with a space", "bundle =1\nnumber=2\n", "is not a declared output"},
		{"upper-case name", "Bundle=1\nnumber=2\n", "is not a declared output"},
		{"file over 16 KiB", "bundle=1\nnumber=" + strings.Repeat("x", 16*1024) + "\n", "the outputs file is larger than 16 KiB"},
	}
	for _, tc := range bad {
		got, err := ParseOutputsFile(declared, []byte(tc.text))
		if err == nil || !strings.Contains(err.Error(), tc.fragment) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.fragment)
		}
		if got != nil {
			t.Errorf("%s: a bad file must give no values, got %v", tc.name, got)
		}
	}
	// What a bad line says never repeats the text of the line.
	_, err := ParseOutputsFile(declared, []byte("hunter2-looks-like-a-secret\nbundle=1\nnumber=2\n"))
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("err = %v: a line without = must not be repeated", err)
	}
	_, err = ParseOutputsFile(declared, []byte("hunter2 secret=1\nbundle=1\nnumber=2\n"))
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("err = %v: an invalid name must not be repeated", err)
	}
	// A file of exactly 16 KiB is fine; one byte more is not.
	var names16 []string
	for i := range 16 {
		names16 = append(names16, fmt.Sprintf("n%02d", i))
	}
	build := func(lastValue int) []byte {
		var b strings.Builder
		for i, name := range names16 {
			size := 1019
			if i == 15 {
				size = lastValue
			}
			b.WriteString(name + "=" + strings.Repeat("a", size) + "\n")
		}
		return []byte(b.String())
	}
	if exact := build(1019); len(exact) != 16*1024 {
		t.Fatalf("test file is %d bytes", len(exact))
	} else if got, err := ParseOutputsFile(names16, exact); err != nil || len(got) != 16 {
		t.Errorf("a file of exactly 16 KiB: %v", err)
	}
	if _, err := ParseOutputsFile(names16, build(1020)); err == nil || !strings.Contains(err.Error(), "larger than 16 KiB") {
		t.Errorf("a file one byte over: %v", err)
	}
}

func TestIncludedStepsReadTheOutputsOfTheirOwnSteps(t *testing.T) {
	file := stepsFileWith("params: [msg]\n", `  - {name: build, use: run-code, group: backends, image: "node:22.11-slim", code: x, outputs: [bundle, number]}
  - {name: mid, use: run-code, group: backends, image: "node:22.11-slim", code: x, needs: [build], env: {A: "{steps.build.bundle}-{param.msg}", B: "{{steps.build.bundle}}"}}
  - {name: tell, use: slack-message, group: backends, channel: "#ops", text: "{steps.build.number} {steps.mid.nope}", needs: [mid]}
  - {name: ask, use: ecs-run-task, group: backends, command: ["--n={steps.build.number}", "{steps.mid.x}"], needs: [mid]}
  - {name: call, use: lambda-invoke, group: backends, payload: '{"a": "{steps.build.bundle}"}', needs: [mid]}
`)
	job, problems, _ := includeRun(t, "  - include: shared/s.yaml\n    as: s\n    with: {msg: hi}\n", map[string]string{sharedPath: file})
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if got := stepNames(job); !slices.Equal(got, []string{"s-build", "s-mid", "s-tell", "s-ask", "s-call"}) {
		t.Fatalf("steps = %v", got)
	}
	mid := stepNamed(t, job, "s-mid")
	if mid.Env["A"] != "{steps.s-build.bundle}-hi" || mid.Env["B"] != "{{steps.build.bundle}}" {
		t.Errorf("env = %v: the prefix goes in the placeholder, and an escaped literal is left alone", mid.Env)
	}
	if got := stepNamed(t, job, "s-tell").Text; got != "{steps.s-build.number} {steps.s-mid.nope}" {
		t.Errorf("text = %q", got)
	}
	if got := stepNamed(t, job, "s-ask").Command; !slices.Equal(got, []string{"--n={steps.s-build.number}", "{steps.s-mid.x}"}) {
		t.Errorf("command = %q", got)
	}
	if got := stepNamed(t, job, "s-call").Payload; got != `{"a": "{steps.s-build.bundle}"}` {
		t.Errorf("payload = %q", got)
	}
	if got := stepNamed(t, job, "s-build").Outputs; !slices.Equal(got, []string{"bundle", "number"}) {
		t.Errorf("outputs = %v", got)
	}
	refs := job.OutputRefs(stepNamed(t, job, "s-ask"))
	if len(refs) != 2 || refs[0].Step != "s-build" || refs[1].Step != "s-mid" {
		t.Errorf("refs = %+v", refs)
	}
}

func TestIncludedStepsOutputRules(t *testing.T) {
	envs, services := validModel(t)
	inv, _ := BuildInventory(testAccountsFile, envs, services)
	producer := `  - {name: build, use: run-code, group: backends, image: "node:22.11-slim", code: x, outputs: [bundle]}` + "\n"
	cases := []struct {
		name, file, with, fragment string // fragment "" means valid
		parse                      bool   // the fragment is a parse problem
	}{
		{"reads its own step", stepsFileWith("", producer+`  - {name: tell, use: slack-message, group: backends, channel: "#ops", text: "{steps.build.bundle}", needs: [build]}`+"\n"), "", "", false},
		{"does not need it", stepsFileWith("", producer+`  - {name: tell, use: slack-message, group: backends, channel: "#ops", text: "{steps.build.bundle}"}`+"\n"), "", `step "s-tell" uses {steps.s-build.bundle}, but does not need step "s-build"`, false},
		{"a step of the job, not of the file", stepsFileWith("", `  - {name: tell, use: slack-message, group: backends, channel: "#ops", text: "{steps.deploy.bundle}"}`+"\n"), "", `reads {steps.deploy.bundle}, but "deploy" is not a step of the file`, true},
		{"a field that cannot read it", stepsFileWith("", producer+`  - {name: v, use: verify, group: backends, url: "http://x/{steps.build.bundle}", needs: [build]}`+"\n"), "", "{steps.build.bundle} cannot be used in url", true},
		{"a with value that is an output", stepsFileWith("params: [msg]\n", producer+`  - {name: tell, use: slack-message, group: backends, channel: "#ops", text: "{param.msg}", needs: [build]}`+"\n"), `{msg: "{steps.build.bundle}"}`, "{steps.build.bundle} cannot be used in a with value", true},
		{"a with value that finishes a step name", stepsFileWith("params: [msg]\n", producer+`  - {name: tell, use: slack-message, group: backends, channel: "#ops", text: "{steps.bui{param.msg}.bundle}", needs: [build]}`+"\n"), `{msg: ld}`, "a param cannot complete the name of a placeholder", true},
		{"a with value that finishes an output name", stepsFileWith("params: [msg]\n", producer+`  - {name: tell, use: slack-message, group: backends, channel: "#ops", text: "{steps.build.bun{param.msg}}", needs: [build]}`+"\n"), `{msg: dle}`, "is not valid once a param is filled in", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			with := ""
			if tc.with != "" {
				with = "    with: " + tc.with + "\n"
			}
			job, problems, _ := includeRun(t, "  - include: shared/s.yaml\n    as: s\n"+with, map[string]string{sharedPath: tc.file})
			if tc.parse {
				expectProblem(t, problems, tc.fragment)
				return
			}
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("validate: %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

// A value filled in at plan time must never join the text around it into an
// output placeholder: the fill would read it as one.
func TestAPlanTimeValueNeverCompletesAnOutputPlaceholderWithTheTextAroundIt(t *testing.T) {
	vars := map[string]string{"v": "{steps.other"}
	t.Run("payload", func(t *testing.T) {
		if _, err := (Step{Use: "lambda-invoke", Payload: `{"a":"{steps.build.bundle}","b":"{v}.secret}"}`}).Expand(vars); err == nil {
			t.Fatal("the payload was planned with a value that completes {steps.other.secret}")
		}
	})
	// A field that holds an output placeholder keeps its braces doubled, so the
	// joined text stays literal; a field that holds none is refused when the
	// value completes one, since it would be marked and filled in.
	withRef := map[string]Step{
		"slack text": {Use: "slack-message", Text: "{steps.build.bundle} {v}.secret}}"},
		"env":        {Use: "run-code", Env: map[string]string{"A": "{steps.build.bundle}{v}.secret}}"}},
		"command":    {Use: "ecs-run-task", Command: []string{"{steps.build.bundle}{v}.secret}}"}},
	}
	for name, step := range withRef {
		t.Run(name+" with an output in the field", func(t *testing.T) {
			expanded, err := step.Expand(vars)
			if err != nil {
				t.Fatal(err)
			}
			text := expanded.Text + expanded.Env["A"]
			if len(expanded.Command) > 0 {
				text = expanded.Command[0]
			}
			filled, err := FillOutputs(text, map[string]map[string]string{"build": {"bundle": "B"}}, FillPlain)
			if err != nil || filled != "B{steps.other.secret}" && filled != "B {steps.other.secret}" {
				t.Errorf("filled = %q, %v: the plan-time text must stay literal", filled, err)
			}
		})
	}
	withoutRef := map[string]Step{
		"env":     {Use: "run-code", Env: map[string]string{"A": "{v}.secret}}"}},
		"command": {Use: "ecs-run-task", Command: []string{"{v}.secret}}"}},
	}
	for name, step := range withoutRef {
		t.Run(name+" without an output in the field", func(t *testing.T) {
			expanded, err := step.Expand(vars)
			if err == nil {
				t.Fatalf("planned %+v with a value that completes {steps.other.secret}", expanded)
			}
		})
	}
}
