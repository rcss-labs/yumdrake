package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/palette"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/fake"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

func paletteHandler(p provider.Provider) http.Handler {
	return New(Deps{SharedKey: testKey, Palette: &palette.Runner{Providers: fixedProviders{p}}}).Handler()
}

func scriptedPalette() *fake.Provider {
	args := `{"choices":[{"job_id":"deploy","environment":"staging","inputs":[],"selection":[],"confidence":0.9}]}`
	return fake.New(fake.Scripts{Default: [][]provider.Event{{
		{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{ID: "t1", Name: "fill_run_form", Args: json.RawMessage(args)}},
		{Kind: provider.EventUsage, Usage: provider.Usage{In: 30, Out: 12}},
		{Kind: provider.EventStop, StopReason: provider.StopToolUse},
	}}}, "")
}

func paletteJSON(mutate func(map[string]any)) string {
	m := map[string]any{
		"request_id": validRequestID, "provider": "bedrock", "model": "m", "provider_config": map[string]string{},
		"policy": map[string]any{
			"default": map[string]any{"send": "bedrock_only", "redact": true},
			"labels":  map[string]any{"dev": map[string]any{"send": "any", "redact": false}},
		},
		"labels": []string{"dev"}, "text": "deploy to staging", "max_units": 5000,
		"jobs": []map[string]any{{
			"id": "deploy", "title": "Deploy",
			"environments": []map[string]any{{"name": "staging", "label": "dev"}},
			"inputs":       []map[string]any{}, "groups": []map[string]any{},
		}},
	}
	if mutate != nil {
		mutate(m)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestPaletteNeedsTheKey(t *testing.T) {
	ts := httptest.NewServer(paletteHandler(scriptedPalette()))
	defer ts.Close()
	for _, auth := range []string{"", "Bearer wrong"} {
		if status, _ := do(t, "POST", ts.URL+"/v1/palette", auth, paletteJSON(nil)); status != http.StatusUnauthorized {
			t.Errorf("auth %q: status %d, want 401", auth, status)
		}
	}
}

func TestPaletteRefusesABadRequest(t *testing.T) {
	manyLabels := make([]string, 101)
	manyJobs := make([]map[string]any, 201)
	for i := range manyJobs {
		manyJobs[i] = map[string]any{"id": "j", "environments": []map[string]any{{"name": "e"}}}
	}
	cases := map[string]string{
		"request id not a uuid": paletteJSON(func(m map[string]any) { m["request_id"] = "nope" }),
		"empty provider":        paletteJSON(func(m map[string]any) { m["provider"] = "" }),
		"empty model":           paletteJSON(func(m map[string]any) { m["model"] = "" }),
		"empty text":            paletteJSON(func(m map[string]any) { m["text"] = "" }),
		"text too long":         paletteJSON(func(m map[string]any) { m["text"] = strings.Repeat("é", 301) }),
		"no jobs":               paletteJSON(func(m map[string]any) { m["jobs"] = []any{} }),
		"too many jobs":         paletteJSON(func(m map[string]any) { m["jobs"] = manyJobs }),
		"job without id": paletteJSON(func(m map[string]any) {
			m["jobs"] = []map[string]any{{"id": "", "environments": []map[string]any{{"name": "e"}}}}
		}),
		"job without environment": paletteJSON(func(m map[string]any) {
			m["jobs"] = []map[string]any{{"id": "deploy", "environments": []map[string]any{}}}
		}),
		"zero units":      paletteJSON(func(m map[string]any) { m["max_units"] = 0 }),
		"too many labels": paletteJSON(func(m map[string]any) { m["labels"] = manyLabels }),
		"unknown field":   paletteJSON(func(m map[string]any) { m["extra"] = 1 }),
		"trailing data":   paletteJSON(nil) + " {}",
		"not json":        "nope",
	}
	for name, body := range cases {
		f := scriptedPalette()
		rec := serve(t, paletteHandler(f), http.MethodPost, "/v1/palette", body)
		if rec.Code != http.StatusBadRequest || len(f.Requests()) != 0 {
			t.Errorf("%s: status %d, provider calls %d", name, rec.Code, len(f.Requests()))
		}
	}
	// Requests at the limits are fine.
	ok := paletteJSON(func(m map[string]any) { m["text"] = strings.Repeat("é", 300); m["jobs"] = manyJobs[:200] })
	expectStatus(t, serve(t, paletteHandler(scriptedPalette()), http.MethodPost, "/v1/palette", ok), http.StatusOK)
}

func TestPaletteRefusesALabelThePolicyKeepsFromTheProvider(t *testing.T) {
	f := scriptedPalette()
	body := paletteJSON(func(m map[string]any) {
		m["provider"] = "openai"
		m["labels"] = []string{"dev", "prod"}
	})
	rec := serve(t, paletteHandler(f), http.MethodPost, "/v1/palette", body)
	expectStatus(t, rec, http.StatusForbidden)
	if strings.TrimSpace(rec.Body.String()) != "data policy" || len(f.Requests()) != 0 {
		t.Fatalf("body %q, provider calls %d", rec.Body.String(), len(f.Requests()))
	}
}

func TestPaletteAnswersTheResult(t *testing.T) {
	rec := serve(t, paletteHandler(scriptedPalette()), http.MethodPost, "/v1/palette", paletteJSON(nil))
	expectStatus(t, rec, http.StatusOK)
	var got wire.PaletteResult
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Outcome != wire.PaletteDone || got.UnitsIn != 30 || got.UnitsOut != 12 || len(got.Choices) != 1 ||
		got.Choices[0].JobID != "deploy" || got.Choices[0].Confidence != 0.9 {
		t.Fatalf("body %s", rec.Body.String())
	}
}
