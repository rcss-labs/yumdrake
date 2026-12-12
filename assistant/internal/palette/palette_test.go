package palette

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/fake"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const realAccount = "123456789012"

type providers struct {
	prov provider.Provider
	err  error
}

func (p providers) For(context.Context, string, string, map[string]string) (provider.Provider, error) {
	return p.prov, p.err
}

type failingProvider struct{}

func (failingProvider) Stream(context.Context, provider.Request) (provider.Stream, error) {
	return nil, &provider.Error{Provider: "bedrock", Status: 500, Err: errors.New("secret body sk-123")}
}

func toolCall(args string) []provider.Event {
	return []provider.Event{
		{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{ID: "t1", Name: "fill_run_form", Args: json.RawMessage(args)}},
		{Kind: provider.EventUsage, Usage: provider.Usage{In: 100, Out: 20}},
		{Kind: provider.EventStop, StopReason: provider.StopToolUse},
	}
}

func script(events ...provider.Event) *fake.Provider {
	return fake.New(fake.Scripts{Default: [][]provider.Event{events}}, "")
}

func policy() wire.Policy {
	return wire.Policy{
		Default: wire.LabelPolicy{Send: "bedrock_only", Redact: true},
		Labels: map[string]wire.LabelPolicy{
			"prod": {Send: "any", Redact: true},
			"dev":  {Send: "any", Redact: false},
		},
	}
}

func request(labels []string, text string) wire.PaletteRequest {
	return wire.PaletteRequest{
		RequestID: "11111111-2222-4333-8444-000000000001", Provider: "bedrock", Model: "m",
		Policy: policy(), Labels: labels, Text: text, MaxUnits: 60000,
		Jobs: []wire.PaletteJob{{
			ID: "deploy", Title: "Deploy",
			Environments: []wire.PaletteEnvironment{{Name: "staging", Label: "dev"}},
			Inputs:       []wire.PaletteInput{{Name: "replicas", Title: "Replicas", Type: "integer"}},
			Groups:       []wire.PaletteGroup{{ID: "api", Label: "API", Services: []string{"web"}, NeedsVersion: true}},
		}},
	}
}

func run(t *testing.T, p provider.Provider, req wire.PaletteRequest) wire.PaletteResult {
	t.Helper()
	res, err := (&Runner{Providers: providers{prov: p}}).Palette(context.Background(), req)
	if err != nil {
		t.Fatalf("Palette: %v", err)
	}
	return res
}

func choiceJSON(job string, confidence string) string {
	return `{"job_id":"` + job + `","environment":"staging","inputs":[{"name":"replicas","value":"3"}],` +
		`"selection":[{"group":"api","version":"v1.2","services":["web"]}],"confidence":` + confidence + `}`
}

func TestPaletteSendsTheToolWithAForcedChoice(t *testing.T) {
	f := script(toolCall(`{"choices":[]}`)...)
	run(t, f, request([]string{"dev"}, "deploy to staging"))
	reqs := f.Requests()
	if len(reqs) != 1 || len(reqs[0].Tools) != 1 || reqs[0].Tools[0].Name != "fill_run_form" || reqs[0].ToolChoice != "fill_run_form" {
		t.Fatalf("request %+v, want one tool fill_run_form forced", reqs)
	}
	var schema map[string]any
	if err := json.Unmarshal(reqs[0].Tools[0].Schema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema["additionalProperties"] != false {
		t.Fatalf("schema %v, want additionalProperties false", schema)
	}
	if reqs[0].MaxOutput != 1000 {
		t.Fatalf("max output %d, want 1000", reqs[0].MaxOutput)
	}
	text := reqs[0].Messages[0].Parts[0].Text
	for _, want := range []string{"deploy to staging", "deploy", "staging", "replicas", "api", "web"} {
		if !strings.Contains(text, want) {
			t.Errorf("prompt lacks %q: %s", want, text)
		}
	}
}

func TestPaletteReturnsTheChoicesInOrder(t *testing.T) {
	f := script(toolCall(`{"choices":[` + choiceJSON("deploy", "0.9") + `,` + choiceJSON("other", "0.4") + `]}`)...)
	res := run(t, f, request([]string{"dev"}, "deploy"))
	if res.Outcome != wire.PaletteDone || len(res.Choices) != 2 || res.UnitsIn != 100 || res.UnitsOut != 20 {
		t.Fatalf("result %+v", res)
	}
	c := res.Choices[0]
	if c.JobID != "deploy" || c.Environment != "staging" || c.Confidence != 0.9 ||
		len(c.Inputs) != 1 || c.Inputs[0].Name != "replicas" || c.Inputs[0].Value != "3" ||
		len(c.Selection) != 1 || c.Selection[0].Group != "api" || c.Selection[0].Version != "v1.2" || c.Selection[0].Services[0] != "web" {
		t.Fatalf("choice %+v", c)
	}
	if res.Choices[1].JobID != "other" {
		t.Fatalf("second choice %+v", res.Choices[1])
	}
}

func TestPaletteKeepsAtMostThreeChoices(t *testing.T) {
	var parts []string
	for _, j := range []string{"a", "b", "c", "d", "e"} {
		parts = append(parts, choiceJSON(j, "0.5"))
	}
	res := run(t, script(toolCall(`{"choices":[`+strings.Join(parts, ",")+`]}`)...), request([]string{"dev"}, "x"))
	if len(res.Choices) != 3 || res.Choices[0].JobID != "a" || res.Choices[2].JobID != "c" {
		t.Fatalf("choices %+v", res.Choices)
	}
}

func TestPaletteRefusesALabelThePolicyKeepsFromTheProvider(t *testing.T) {
	f := script(toolCall(`{"choices":[]}`)...)
	req := request([]string{"dev", "other"}, "x")
	req.Provider = "openai"
	_, err := (&Runner{Providers: providers{prov: f}}).Palette(context.Background(), req)
	if !errors.Is(err, ErrDataPolicy) || len(f.Requests()) != 0 {
		t.Fatalf("err %v, provider calls %d", err, len(f.Requests()))
	}
}

func TestPaletteRefusesAnEnvironmentLabelMissingFromLabels(t *testing.T) {
	f := script(toolCall(`{"choices":[]}`)...)
	req := request(nil, "x")
	req.Policy.Labels["secret"] = wire.LabelPolicy{Send: "none"}
	req.Jobs[0].Environments[0].Label = "secret"
	_, err := (&Runner{Providers: providers{prov: f}}).Palette(context.Background(), req)
	if !errors.Is(err, ErrDataPolicy) || len(f.Requests()) != 0 {
		t.Fatalf("err %v, provider calls %d", err, len(f.Requests()))
	}
}

func TestPaletteRedactsTheWordsAndRestoresTheAnswer(t *testing.T) {
	f := script(toolCall(`{"choices":[{"job_id":"deploy","environment":"staging","inputs":[{"name":"account","value":"acct-1"}],` +
		`"selection":[{"group":"api","version":"acct-1","services":["acct-1"]}],"confidence":0.8}]}`)...)
	res := run(t, f, request([]string{"prod"}, "deploy for account "+realAccount))
	sent := f.Requests()[0].Messages[0].Parts[0].Text
	if strings.Contains(sent, realAccount) || !strings.Contains(sent, "acct-1") {
		t.Fatalf("the provider saw %q, want a masked account id", sent)
	}
	if len(res.Choices) != 1 || res.Choices[0].Inputs[0].Value != realAccount {
		t.Fatalf("result %+v, want the real id restored", res)
	}
	sel := res.Choices[0].Selection
	if len(sel) != 1 || sel[0].Version != realAccount || len(sel[0].Services) != 1 || sel[0].Services[0] != realAccount {
		t.Fatalf("selection %+v, want the real id restored in the version and service", sel)
	}
}

func TestPaletteWithoutAToolCallIsAnError(t *testing.T) {
	f := script(
		provider.Event{Kind: provider.EventTextDelta, Text: "sure"},
		provider.Event{Kind: provider.EventStop, StopReason: provider.StopEnd},
	)
	res := run(t, f, request([]string{"dev"}, "x"))
	if res.Outcome != wire.PaletteError || res.Error != "The assistant gave no usable answer." || len(res.Choices) != 0 {
		t.Fatalf("result %+v", res)
	}
}

func TestPaletteAProviderFailureIsAnError(t *testing.T) {
	res := run(t, failingProvider{}, request([]string{"dev"}, "x"))
	if res.Outcome != wire.PaletteError || res.Error != "The provider is not available. Check its settings." {
		t.Fatalf("result %+v", res)
	}
}

func TestPaletteRejectsUnknownFieldsInTheToolArguments(t *testing.T) {
	res := run(t, script(toolCall(`{"choices":[],"extra":1}`)...), request([]string{"dev"}, "x"))
	if res.Outcome != wire.PaletteError || len(res.Choices) != 0 {
		t.Fatalf("result %+v", res)
	}
	nested := `{"choices":[{"job_id":"a","environment":"b","inputs":[],"selection":[],"confidence":1,"why":"x"}]}`
	res = run(t, script(toolCall(nested)...), request([]string{"dev"}, "x"))
	if res.Outcome != wire.PaletteError {
		t.Fatalf("nested unknown field: result %+v", res)
	}
}

func TestPaletteClampsConfidence(t *testing.T) {
	args := `{"choices":[` + choiceJSON("a", "7") + `,` + choiceJSON("b", "-2") + `]}`
	res := run(t, script(toolCall(args)...), request([]string{"dev"}, "x"))
	if res.Choices[0].Confidence != 1 || res.Choices[1].Confidence != 0 {
		t.Fatalf("choices %+v", res.Choices)
	}
	if got := clamp(math.NaN()); got != 0 {
		t.Fatalf("clamp(NaN) = %v", got)
	}
}

func TestPaletteOverTheUnitLimitIsLimitUnits(t *testing.T) {
	req := request([]string{"dev"}, "x")
	req.MaxUnits = 50
	res := run(t, script(toolCall(`{"choices":[`+choiceJSON("a", "1")+`]}`)...), req)
	if res.Outcome != wire.PaletteLimitUnits || len(res.Choices) != 0 {
		t.Fatalf("result %+v", res)
	}
}

func TestPaletteRefusal(t *testing.T) {
	f := script(
		provider.Event{Kind: provider.EventTextDelta, Text: "no"},
		provider.Event{Kind: provider.EventUsage, Usage: provider.Usage{In: 5, Out: 1}},
		provider.Event{Kind: provider.EventStop, StopReason: provider.StopRefusal},
	)
	res := run(t, f, request([]string{"dev"}, "x"))
	if res.Outcome != wire.PaletteRefusal || res.UnitsIn != 5 || len(res.Choices) != 0 {
		t.Fatalf("result %+v", res)
	}
}
