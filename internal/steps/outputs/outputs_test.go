package outputs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// hostile are values a script could write: each one is data, never syntax.
var hostile = []string{
	"3fa9c1",
	`say "hi" and \ go`,
	`{steps.build.bundle}`,
	`{{steps.build.bundle}}`,
	`{input.name} {service} {version}`,
	`}{ "x": [1, 2 ] }`,
	"two words and 'single' quotes",
	"tab\there",
	"é😀 unicode",
	`$(rm -rf /) ; <!channel> <@U123|x>`,
	"a`b",
	"",
}

type values map[string]map[string]string

func (v values) source(_ context.Context, step string) (map[string]string, bool, error) {
	out, ok := v[step]
	return out, ok, nil
}

// planOf is what the plan holds for a step: the text of a field with the
// placeholders of vars filled in and the outputs kept (spec.Step.Expand).
func planOf(t *testing.T, step spec.Step, vars map[string]string) manifest.StepPlan {
	t.Helper()
	expanded, err := step.Expand(vars)
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	plan := manifest.StepPlan{Name: step.Name, Use: step.Use, FillIn: step.OutputFields()}
	switch step.Use {
	case "run-code":
		plan.Env = expanded.Env
	case "ecs-run-task":
		plan.Command = expanded.Command
	case "slack-message":
		plan.Text = expanded.Text
	case "lambda-invoke":
		plan.Payload = expanded.EffectivePayload()
	}
	return plan
}

func producer(value string) values { return values{"build": {"bundle": value}} }

func TestAValueIsInsertedAsDataInEnv(t *testing.T) {
	for _, value := range hostile {
		step := spec.Step{Name: "pack", Use: "run-code", Env: map[string]string{"HASH": "v-{steps.build.bundle}-{version}", "PLAIN": "x"}}
		plan := planOf(t, step, map[string]string{"version": "1.0 {{literal}}"})
		got, lines, err := Fill(context.Background(), plan, producer(value).source, nil)
		if err != nil {
			t.Fatalf("%q: %v", value, err)
		}
		if want := "v-" + value + "-1.0 {{literal}}"; got.Env["HASH"] != want {
			t.Errorf("env HASH = %q, want %q", got.Env["HASH"], want)
		}
		if got.Env["PLAIN"] != "x" || len(lines) != 1 {
			t.Errorf("env = %v, lines = %v", got.Env, lines)
		}
	}
}

func TestAValueStaysOneListItemInACommand(t *testing.T) {
	for _, value := range hostile {
		step := spec.Step{Name: "migrate", Use: "ecs-run-task", Command: []string{"bin/migrate", "--to", "{steps.build.bundle}", "--tag={steps.build.bundle}"}}
		plan := planOf(t, step, nil)
		got, _, err := Fill(context.Background(), plan, producer(value).source, nil)
		if err != nil {
			t.Fatalf("%q: %v", value, err)
		}
		if len(got.Command) != 4 || got.Command[2] != value || got.Command[3] != "--tag="+value {
			t.Errorf("command = %q for %q", got.Command, value)
		}
	}
}

// A value is JSON-escaped inside a string of a lambda-invoke payload or of an
// http-request body, so the text stays one valid JSON text.
func TestAValueInAJSONTextIsEscapedAndTheTextStaysValid(t *testing.T) {
	const jsonText = `{"bundle": "{steps.build.bundle}", "n": 1, "tags": ["a-{steps.build.bundle}"]}`
	cases := []struct {
		name  string
		plan  func(t *testing.T) manifest.StepPlan
		text  func(manifest.StepPlan) string
		check func(t *testing.T, got manifest.StepPlan, lines []string)
	}{
		{
			name: "lambda-invoke payload",
			plan: func(t *testing.T) manifest.StepPlan {
				return planOf(t, spec.Step{Name: "call", Use: "lambda-invoke", Payload: jsonText}, nil)
			},
			text: func(p manifest.StepPlan) string { return p.Payload },
		},
		{
			name: "http-request body",
			plan: func(*testing.T) manifest.StepPlan {
				return manifest.StepPlan{Name: "notify", Use: "http-request", Method: "POST", URL: "https://status.example.com/api", Body: jsonText, FillIn: []string{"body"}}
			},
			text: func(p manifest.StepPlan) string { return p.Body },
			check: func(t *testing.T, got manifest.StepPlan, lines []string) {
				if len(got.FillIn) != 0 || got.URL != "https://status.example.com/api" || got.Method != "POST" || len(lines) != 1 {
					t.Errorf("plan = %+v, lines = %v", got, lines)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, value := range hostile {
				got, lines, err := Fill(context.Background(), tc.plan(t), producer(value).source, nil)
				if err != nil {
					t.Fatalf("%q: %v", value, err)
				}
				text := tc.text(got)
				var decoded struct {
					Bundle string
					N      int
					Tags   []string
				}
				if err := json.Unmarshal([]byte(text), &decoded); err != nil {
					t.Fatalf("text %s is not JSON for %q: %v", text, value, err)
				}
				if decoded.Bundle != value || decoded.N != 1 || len(decoded.Tags) != 1 || decoded.Tags[0] != "a-"+value {
					t.Errorf("decoded %+v for %q (text %s): the value changed the shape of the JSON", decoded, value, text)
				}
				if tc.check != nil {
					tc.check(t, got, lines)
				}
			}
		})
	}
}

func TestAPayloadThatTheValueMakesTooLongFailsAndIsNotReturned(t *testing.T) {
	step := spec.Step{Name: "call", Use: "lambda-invoke", Payload: `{"a": "{steps.build.bundle}{steps.build.bundle}{steps.build.bundle}{steps.build.bundle}{steps.build.bundle}{steps.build.bundle}"}`}
	plan := planOf(t, step, nil)
	long := strings.Repeat("q", 1024)
	_, _, err := Fill(context.Background(), plan, producer(long).source, nil)
	if err == nil || !strings.Contains(err.Error(), "payload is") || strings.Contains(err.Error(), long) {
		t.Errorf("err = %v", err)
	}
}

func TestSlackTextGetsTheValueEscapedAsOtherValuesAre(t *testing.T) {
	escape := func(s string) string { return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s) }
	step := spec.Step{Name: "tell", Use: "slack-message", Text: "{service} built {steps.build.bundle}"}
	plan := planOf(t, step, map[string]string{"service": "web"})
	got, _, err := Fill(context.Background(), plan, producer("<!channel> & <@U1|x>").source, escape)
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "web built &lt;!channel&gt; &amp; &lt;@U1|x&gt;" {
		t.Errorf("text = %q", got.Text)
	}
}

func TestAFilledInSlackTextThatIsEmptyIsRefused(t *testing.T) {
	step := spec.Step{Name: "tell", Use: "slack-message", Text: "{steps.build.bundle}"}
	plan := planOf(t, step, nil)
	if _, _, err := Fill(context.Background(), plan, producer("").source, nil); err == nil || !strings.Contains(err.Error(), "text is empty") {
		t.Errorf("err = %v", err)
	}
}

func TestAMissingValueNamesTheStepAndTheOutputAndNeverRunsWithAnEmptyOne(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		source   Source
		wantErr  []string // substrings the error must name; none means the fill succeeds
		wantText string
	}{
		{name: "no leg", text: "built {steps.build.bundle}", source: values{}.source, wantErr: []string{`"build"`, `"bundle"`}},
		{name: "another output", text: "built {steps.build.bundle}", source: values{"build": {"other": "x"}}.source, wantErr: []string{`"build"`, `"bundle"`}},
		{name: "an output that was not stored", text: "answer {steps.call.result}, status {steps.call.status}", source: values{"call": {"status": "200"}}.source, wantErr: []string{`step "call"`, `"result"`}},
		{name: "an empty answer is a value", text: "answer {steps.call.result}, status {steps.call.status}", source: values{"call": {"status": "200", "result": ""}}.source, wantText: "answer , status 200"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := planOf(t, spec.Step{Name: "tell", Use: "slack-message", Text: tc.text}, nil)
			got, _, err := Fill(context.Background(), plan, tc.source, nil)
			if len(tc.wantErr) == 0 {
				if err != nil || got.Text != tc.wantText {
					t.Errorf("text %q, err %v, want text %q", got.Text, err, tc.wantText)
				}
				return
			}
			for _, want := range tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to name %s", err, want)
				}
			}
		})
	}
	boom := errors.New("database is down")
	if _, _, err := Fill(context.Background(), planOf(t, spec.Step{Name: "tell", Use: "slack-message", Text: "built {steps.build.bundle}"}, nil), func(context.Context, string) (map[string]string, bool, error) { return nil, false, boom }, nil); !errors.Is(err, boom) {
		t.Errorf("a read error was not returned: %v", err)
	}
}

func TestAPlanWithoutAMarkerIsReturnedAsItIs(t *testing.T) {
	plan := manifest.StepPlan{Name: "tell", Use: "slack-message", Text: "{{steps.a.b}} stays"}
	got, lines, err := Fill(context.Background(), plan, values{}.source, nil)
	if err != nil || got.Text != plan.Text || len(lines) != 0 {
		t.Errorf("got %+v %v %v", got, lines, err)
	}
}

func TestTheLogLinesNameTheFieldsAndCutALongValue(t *testing.T) {
	step := spec.Step{Name: "pack", Use: "run-code", Env: map[string]string{"HASH": "{steps.build.bundle}"}}
	plan := planOf(t, step, nil)
	_, lines, err := Fill(context.Background(), plan, producer(strings.Repeat("z", 1000)).source, nil)
	if err != nil || len(lines) != 1 || !strings.HasPrefix(lines[0], "Filled in env HASH: zzz") || len(lines[0]) > 400 {
		t.Errorf("lines = %q, %v", lines, err)
	}
}

// ---- the leg ----

func manifestWith(t *testing.T, services ...manifest.Service) []byte {
	t.Helper()
	data, err := json.Marshal(manifest.Manifest{ID: "abc", Services: services})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type reader struct {
	calls  []string
	values map[string]map[string]string // "step/service" to outputs
}

func (r *reader) LegOutputs(_ context.Context, step, service string) (map[string]string, bool, error) {
	r.calls = append(r.calls, step+"/"+service)
	out, ok := r.values[step+"/"+service]
	return out, ok, nil
}

func claimedFor(service, step string, raw []byte) queue.Claimed {
	return queue.Claimed{
		Leg:  store.Leg{Kind: "step", Service: service},
		Run:  store.Run{Manifest: raw},
		Step: &store.RunStep{Name: step},
	}
}

func TestForLegFillsOnlyTheStepAndServiceOfTheLeg(t *testing.T) {
	reads := func() manifest.StepPlan {
		return manifest.StepPlan{Name: "pack", Use: "run-code", FillIn: []string{"env HASH"}, Env: map[string]string{"HASH": "{steps.build.bundle}"}}
	}
	raw := manifestWith(t,
		manifest.Service{Name: "web", Steps: []manifest.StepPlan{{Name: "build", Use: "run-code"}, reads()}},
		manifest.Service{Name: "api", Steps: []manifest.StepPlan{reads()}},
	)
	r := &reader{values: map[string]map[string]string{"build/web": {"bundle": "web-1"}, "build/api": {"bundle": "api-9"}}}
	got, lines, err := ForLeg(context.Background(), r, claimedFor("web", "pack", raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	var m manifest.Manifest
	if err := json.Unmarshal(got.Run.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != "abc" || m.Services[0].Steps[1].Env["HASH"] != "web-1" || len(m.Services[0].Steps[1].FillIn) != 0 {
		t.Errorf("the service's step = %+v", m.Services[0].Steps[1])
	}
	if m.Services[1].Steps[0].Env["HASH"] != "{steps.build.bundle}" {
		t.Errorf("another service's step was changed: %+v", m.Services[1].Steps[0])
	}
	if len(r.calls) != 1 || r.calls[0] != "build/web" || len(lines) != 1 {
		t.Errorf("reads = %v, lines = %v: the values must come from the producing leg of the same service", r.calls, lines)
	}
}

func TestForLegLeavesAStepWithoutAMarkerAsItIsAndReadsNothing(t *testing.T) {
	raw := manifestWith(t, manifest.Service{Name: "web", Steps: []manifest.StepPlan{{Name: "pack", Use: "run-code", Env: map[string]string{"A": "x"}}}})
	r := &reader{}
	got, _, err := ForLeg(context.Background(), r, claimedFor("web", "pack", raw), nil)
	if err != nil || string(got.Run.Manifest) != string(raw) || len(r.calls) != 0 {
		t.Errorf("err = %v, changed = %v, reads = %v", err, string(got.Run.Manifest) != string(raw), r.calls)
	}
	if got, _, err := ForLeg(context.Background(), r, queue.Claimed{Leg: store.Leg{Kind: "resolve"}, Run: store.Run{Manifest: raw}}, nil); err != nil || string(got.Run.Manifest) != string(raw) {
		t.Errorf("a leg with no step: %v", err)
	}
}

// A step that reads an output its producing leg did not give fails when its own
// leg starts (outputs.Fill, run by ForLeg), instead of reading an empty string.
func TestAReaderOfAnOutputALegDidNotGiveFails(t *testing.T) {
	cases := []struct {
		use, read string
		given     map[string]string
	}{
		{"lambda-alias", "versions", map[string]string{"version": "9", "previous": "7"}},
		{"lambda-alias", "previous", map[string]string{"versions": `{"a":"9"}`}},
		{"lambda-shift", "version", map[string]string{"versions": `{"a":"9"}`}},
		{"lambda-deploy", "version", map[string]string{"versions": `{"a":"3"}`, "code_sha256": "x"}},
		{"lambda-check", "p99_ms", map[string]string{"invocations": "5", "errors": "0", "throttles": "0"}},
	}
	for _, tc := range cases {
		t.Run(tc.use+" "+tc.read, func(t *testing.T) {
			stored, _ := Settle(tc.use, "", tc.given, nil)
			plan := planOf(t, spec.Step{Name: "tell", Use: "slack-message", Text: "got {steps.produce." + tc.read + "}"}, nil)
			_, _, err := Fill(context.Background(), plan, values{"produce": stored}.source, nil)
			if err == nil || !strings.Contains(err.Error(), `"produce"`) || !strings.Contains(err.Error(), `"`+tc.read+`"`) {
				t.Errorf("err = %v, want it to name the step and %q", err, tc.read)
			}
		})
	}
}
