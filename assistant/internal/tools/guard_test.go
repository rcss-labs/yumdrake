package tools

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	guardHost = "db-prod-3.internal.example.com"
	guardKey  = "AKIAIOSFODNN7EXAMPLE" //nolint:gosec // AWS documentation example key, used to prove masking
)

func guardRows(label string, n int) []Row {
	rows := make([]Row, n)
	for i := range rows {
		rows[i] = Row{Label: label, Handles: []string{RunHandle(int64(i + 1))}, Fields: map[string]any{
			"host": guardHost, "key": guardKey, "state": "failed",
		}}
	}
	return rows
}

func guardWith(provider string, policy wire.Policy) Guard {
	return Guard{Policy: policy, Provider: provider, Redactor: redact.New(nil)}
}

func guardField(t *testing.T, row Row, name string) string {
	t.Helper()
	s, _ := row.Fields[name].(string)
	return s
}

func TestPolicyDropsRowsAndCountsThem(t *testing.T) {
	g := guardWith("openai", wire.Policy{Labels: map[string]wire.LabelPolicy{
		"prod": {Send: "bedrock_only", Redact: true},
		"dev":  {Send: "any"},
	}})
	res := g.Apply(Result{Rows: append(guardRows("dev", 2), guardRows("prod", 3)...)})
	if len(res.Rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(res.Rows))
	}
	want := []Hidden{{Label: "prod", Count: 3, Reason: "data policy"}}
	if !reflect.DeepEqual(res.Hidden, want) {
		t.Fatalf("hidden = %+v", res.Hidden)
	}
	if !reflect.DeepEqual(res.Notes, []string{"3 prod rows hidden: data policy"}) {
		t.Fatalf("notes = %v", res.Notes)
	}
}

func TestPolicySingularRowNote(t *testing.T) {
	g := guardWith("openai", wire.Policy{})
	res := g.Apply(Result{Rows: guardRows(UnknownLabel, 1)})
	if len(res.Notes) != 1 || res.Notes[0] != "1 unlabelled environment row hidden: data policy" {
		t.Fatalf("notes = %v", res.Notes)
	}
}

func TestOneRedactLabelRedactsTheWholeResult(t *testing.T) {
	g := guardWith("bedrock", wire.Policy{Labels: map[string]wire.LabelPolicy{
		"dev":     {Send: "any"},
		"staging": {Send: "any", Redact: true},
	}})
	res := g.Apply(Result{Rows: append(guardRows("dev", 1), guardRows("staging", 1)...)})
	for _, row := range res.Rows {
		if strings.Contains(guardField(t, row, "host"), "example.com") {
			t.Fatalf("host not masked on %s row: %v", row.Label, row.Fields)
		}
	}
}

func TestNoRedactLabelStillStripsCredentials(t *testing.T) {
	g := guardWith("bedrock", wire.Policy{Labels: map[string]wire.LabelPolicy{"dev": {Send: "any"}}})
	res := g.Apply(Result{Rows: guardRows("dev", 1), Notes: []string{"key " + guardKey}})
	row := res.Rows[0]
	if strings.Contains(guardField(t, row, "key"), guardKey) || strings.Contains(res.Notes[0], guardKey) {
		t.Fatalf("credential kept: %v %v", row.Fields, res.Notes)
	}
	if guardField(t, row, "host") != guardHost {
		t.Fatalf("host should stay without redact: %v", row.Fields)
	}
}

func TestUnknownAndMissingLabelsGetTheDefault(t *testing.T) {
	g := guardWith("openai", wire.Policy{Default: wire.LabelPolicy{Send: "any"}, Labels: map[string]wire.LabelPolicy{}})
	res := g.Apply(Result{Rows: append(guardRows(UnknownLabel, 1), guardRows("nolabelrow", 1)...)})
	if len(res.Rows) != 2 {
		t.Fatalf("default any should keep both, got %d", len(res.Rows))
	}
	zero := guardWith("openai", wire.Policy{})
	if got := zero.Apply(Result{Rows: guardRows("x", 1)}); len(got.Rows) != 0 {
		t.Fatal("zero default must read as bedrock_only")
	}
	bedrock := guardWith("bedrock", wire.Policy{})
	got := bedrock.Apply(Result{Rows: guardRows("x", 1)})
	if len(got.Rows) != 1 || strings.Contains(guardField(t, got.Rows[0], "host"), "example.com") {
		t.Fatalf("zero default reads redact true: %v", got.Rows)
	}
}

func TestLabelLessRowsAlwaysPass(t *testing.T) {
	g := guardWith("openai", wire.Policy{Default: wire.LabelPolicy{Send: "none", Redact: true}})
	res := g.Apply(Result{Rows: guardRows("", 1)})
	if len(res.Rows) != 1 || len(res.Hidden) != 0 {
		t.Fatalf("label-less row dropped: %+v", res)
	}
	row := res.Rows[0]
	if strings.Contains(guardField(t, row, "host"), "example.com") || strings.Contains(guardField(t, row, "key"), guardKey) {
		t.Fatalf("label-less alone follows the policy's redaction, got %v", row.Fields)
	}
	lax := guardWith("openai", wire.Policy{Default: wire.LabelPolicy{Send: "any"}})
	if got := lax.Apply(Result{Rows: guardRows("", 1)}).Rows[0]; guardField(t, got, "host") != guardHost {
		t.Fatalf("no redaction asked: host should stay, got %v", got.Fields)
	}
	g2 := guardWith("openai", wire.Policy{Labels: map[string]wire.LabelPolicy{"p": {Send: "any", Redact: true}}})
	both := g2.Apply(Result{Rows: append(guardRows("", 1), guardRows("p", 1)...)})
	if strings.Contains(guardField(t, both.Rows[0], "host"), "example.com") {
		t.Fatal("a redacting row must redact the label-less row too")
	}
}

func TestSendNoneDropsEvenForBedrock(t *testing.T) {
	g := guardWith("bedrock", wire.Policy{Labels: map[string]wire.LabelPolicy{"prod": {Send: "none"}}})
	if res := g.Apply(Result{Rows: guardRows("prod", 2)}); len(res.Rows) != 0 || res.Hidden[0].Count != 2 {
		t.Fatalf("got %+v", res)
	}
	odd := guardWith("bedrock", wire.Policy{Labels: map[string]wire.LabelPolicy{"prod": {Send: "weird"}}})
	if res := odd.Apply(Result{Rows: guardRows("prod", 1)}); len(res.Rows) != 0 {
		t.Fatal("unknown send value must not allow")
	}
}

type guardStubTool struct{ res Result }

func (s guardStubTool) Def() provider.ToolDef { return provider.ToolDef{Name: "stub"} }
func (s guardStubTool) Run(context.Context, json.RawMessage) (Result, Status, error) {
	return s.res, StatusOK, nil
}

func guardStubRows() []Row {
	return []Row{
		{Label: "dev", Handles: []string{LogHandle(1, 2, 3)}, Fields: map[string]any{"text": "boom " + guardKey, "seq": int64(3)}},
		{Label: "prod", Handles: []string{LogHandle(1, 2, 4)}, Fields: map[string]any{"text": "secret prod line"}},
		{Label: "dev", Handles: []string{ConfigHandle(1, "api", "app.env", "POOL")}, Fields: map[string]any{"key": "POOL", "change": "changed"}},
		{Handles: []string{DocHandle("guide", "intro")}, Fields: map[string]any{"snippet": "read this"}},
		{Label: "dev", Handles: []string{RunHandle(9)}, Fields: map[string]any{"job": "deploy", "state": "failed"}},
	}
}

func TestCitesComeFromRemainingRowsOnly(t *testing.T) {
	g := guardWith("openai", wire.Policy{Labels: map[string]wire.LabelPolicy{"dev": {Send: "any"}, "prod": {Send: "none"}}})
	tool := Guarded([]Tool{guardStubTool{Result{Rows: guardStubRows()}}}, g)[0]
	_, cites, _, status := tool.Run(context.Background(), nil)
	if status != StatusOK {
		t.Fatal(status)
	}
	if _, ok := cites[LogHandle(1, 2, 4)]; ok {
		t.Fatal("dropped row cited")
	}
	log := cites[LogHandle(1, 2, 3)]
	if log.Kind != "log" || log.Seq != 3 || strings.Contains(log.Quote, guardKey) || !strings.HasPrefix(log.Quote, "boom") {
		t.Fatalf("log cite = %+v", log)
	}
	if c := cites[ConfigHandle(1, "api", "app.env", "POOL")]; c.Kind != "config" || !strings.Contains(c.Quote, "POOL") || !strings.Contains(c.Quote, "changed") {
		t.Fatalf("cfg cite = %+v", c)
	}
	if c := cites[DocHandle("guide", "intro")]; c.Quote != "read this" {
		t.Fatalf("doc cite = %+v", c)
	}
	if c := cites[RunHandle(9)]; c.Kind != "run" || !strings.Contains(c.Quote, "deploy") || !strings.Contains(c.Quote, "failed") {
		t.Fatalf("run cite = %+v", c)
	}
}

func TestSerialisationIsByteStable(t *testing.T) {
	g := guardWith("bedrock", wire.Policy{Default: wire.LabelPolicy{Send: "any"}})
	tool := Guarded([]Tool{guardStubTool{Result{Rows: guardStubRows(), Notes: []string{"n"}}}}, g)[0]
	first, _, _, _ := tool.Run(context.Background(), nil)
	for i := 0; i < 20; i++ {
		again, _, _, _ := tool.Run(context.Background(), nil)
		if again != first {
			t.Fatalf("not stable:\n%s\n%s", first, again)
		}
	}
	var decoded struct {
		Rows   []map[string]any `json:"rows"`
		Hidden []any            `json:"hidden"`
		Notes  []string         `json:"notes"`
	}
	if err := json.Unmarshal([]byte(first), &decoded); err != nil || len(decoded.Rows) != 5 || decoded.Hidden == nil {
		t.Fatalf("shape: %v %s", err, first)
	}
	if _, ok := decoded.Rows[0]["handles"]; !ok || strings.Contains(first, "\n") {
		t.Fatalf("handles or compactness: %s", first)
	}
}

func TestGuardTextPicksMode(t *testing.T) {
	g := guardWith("bedrock", wire.Policy{Labels: map[string]wire.LabelPolicy{"dev": {Send: "any"}, "stg": {Send: "any", Redact: true}}})
	in := "see " + guardHost + " " + guardKey
	if out := g.Text(in, "dev"); !strings.Contains(out, guardHost) || strings.Contains(out, guardKey) {
		t.Fatalf("dev: %q", out)
	}
	if out := g.Text(in, "dev", "stg"); strings.Contains(out, guardHost) {
		t.Fatalf("stg: %q", out)
	}
	if out := g.Text(in); strings.Contains(out, guardHost) {
		t.Fatalf("no label, any redacting: %q", out)
	}
}

// guardFillFake answers every read with a value whose strings all hold the poison.
type guardFillFake struct{}

func (guardFillFake) Get(_ context.Context, _ string, _ url.Values, into any) error {
	guardFill(reflect.ValueOf(into).Elem(), 0)
	return nil
}

func guardFill(v reflect.Value, depth int) {
	poison := guardHost + " " + guardKey
	if depth > 6 {
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(poison)
	case reflect.Int, reflect.Int64, reflect.Int32:
		v.SetInt(1)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Float64:
		v.SetFloat(1)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		guardFill(v.Elem(), depth+1)
	case reflect.Struct:
		if v.Type().String() == "time.Time" {
			return
		}
		for i := 0; i < v.NumField(); i++ {
			if v.Field(i).CanSet() {
				guardFill(v.Field(i), depth+1)
			}
		}
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		s := reflect.MakeSlice(v.Type(), 1, 1)
		guardFill(s.Index(0), depth+1)
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		if v.Type().Key().Kind() == reflect.String {
			e := reflect.New(v.Type().Elem()).Elem()
			guardFill(e, depth+1)
			m.SetMapIndex(reflect.ValueOf("k").Convert(v.Type().Key()), e)
		}
		v.Set(m)
	case reflect.Interface:
		v.Set(reflect.ValueOf(poison))
	}
}

type guardDocs struct{}

func (guardDocs) Search(string, int) []DocHit {
	return []DocHit{{Guide: "g", Heading: "h", HeadingID: "h", Snippet: guardHost + " " + guardKey, Link: "l"}}
}
func (guardDocs) Read(string, string) (DocSection, bool) {
	return DocSection{Guide: "g", Heading: "h", HeadingID: "h", Text: guardHost + " " + guardKey}, true
}

type guardLabels struct{}

func (guardLabels) LabelOf(context.Context, string) (string, error)   { return "prod", nil }
func (guardLabels) LabelOfRun(context.Context, int64) (string, error) { return "prod", nil }

func guardArgs(t *testing.T, schema json.RawMessage) json.RawMessage {
	t.Helper()
	var s struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type string `json:"type"`
			Enum []any  `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schema, &s); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{}
	for _, name := range s.Required {
		p := s.Properties[name]
		switch {
		case len(p.Enum) > 0:
			args[name] = p.Enum[0]
		case p.Type == "integer" || p.Type == "number":
			args[name] = 1
		case p.Type == "boolean":
			args[name] = true
		default:
			args[name] = "x"
		}
	}
	raw, _ := json.Marshal(args)
	return raw
}

func TestEveryToolResultPassesTheChokePoint(t *testing.T) {
	deps := Deps{API: guardFillFake{}, Docs: guardDocs{}, Labels: guardLabels{}, WebBase: "https://w"}
	g := guardWith("openai", wire.Policy{Default: wire.LabelPolicy{Send: "any", Redact: true}})
	withRows := 0
	for _, tool := range Guarded(All(deps), g) {
		name := tool.Def().Name
		out, _, _, _ := tool.Run(context.Background(), guardArgs(t, tool.Def().Schema))
		if strings.Contains(out, guardHost) || strings.Contains(out, guardKey) {
			t.Errorf("%s leaks: %s", name, out)
		}
		if !strings.HasPrefix(out, `{"rows":[]`) {
			withRows++
		}
	}
	if withRows < 8 {
		t.Fatalf("only %d tools produced rows: the fake is too weak to prove anything", withRows)
	}
}
