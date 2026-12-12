package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/digest"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/fake"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

type fixedProviders struct{ p provider.Provider }

func (f fixedProviders) For(context.Context, string, string, map[string]string) (provider.Provider, error) {
	return f.p, nil
}

func digestHandler(p provider.Provider) http.Handler {
	d := &digest.Runner{Providers: fixedProviders{p}}
	return New(Deps{SharedKey: testKey, Digester: d}).Handler()
}

func scriptedDigest(text string) *fake.Provider {
	return fake.New(fake.Scripts{Default: [][]provider.Event{{
		{Kind: provider.EventTextDelta, Text: text},
		{Kind: provider.EventUsage, Usage: provider.Usage{In: 30, Out: 12}},
		{Kind: provider.EventStop, StopReason: provider.StopEnd},
	}}}, "")
}

func digestJSON(mutate func(map[string]any)) string {
	m := map[string]any{
		"request_id": validRequestID, "provider": "bedrock", "model": "m", "provider_config": map[string]string{},
		"policy": map[string]any{
			"default": map[string]any{"send": "bedrock_only", "redact": true},
			"labels":  map[string]any{"dev": map[string]any{"send": "any", "redact": false}},
		},
		"labels": []string{"dev"}, "facts": "Shipped: run 42.", "max_units": 5000,
	}
	if mutate != nil {
		mutate(m)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestDigestNeedsTheKey(t *testing.T) {
	ts := httptest.NewServer(digestHandler(scriptedDigest("x")))
	defer ts.Close()
	for _, auth := range []string{"", "Bearer wrong"} {
		if status, _ := do(t, "POST", ts.URL+"/v1/digest", auth, digestJSON(nil)); status != http.StatusUnauthorized {
			t.Errorf("auth %q: status %d, want 401", auth, status)
		}
	}
}

func TestDigestRefusesABadRequest(t *testing.T) {
	many := make([]string, 101)
	cases := map[string]string{
		"request id not a uuid": digestJSON(func(m map[string]any) { m["request_id"] = "nope" }),
		"empty provider":        digestJSON(func(m map[string]any) { m["provider"] = "" }),
		"empty model":           digestJSON(func(m map[string]any) { m["model"] = "" }),
		"empty facts":           digestJSON(func(m map[string]any) { m["facts"] = "" }),
		"facts too long":        digestJSON(func(m map[string]any) { m["facts"] = strings.Repeat("é", 60001) }),
		"zero units":            digestJSON(func(m map[string]any) { m["max_units"] = 0 }),
		"too many labels":       digestJSON(func(m map[string]any) { m["labels"] = many }),
		"unknown field":         digestJSON(func(m map[string]any) { m["extra"] = 1 }),
		"trailing data":         digestJSON(nil) + " {}",
		"not json":              "nope",
	}
	for name, body := range cases {
		f := scriptedDigest("x")
		rec := serve(t, digestHandler(f), http.MethodPost, "/v1/digest", body)
		if rec.Code != http.StatusBadRequest || len(f.Requests()) != 0 {
			t.Errorf("%s: status %d, provider calls %d", name, rec.Code, len(f.Requests()))
		}
	}
	// A request at the facts limit is fine.
	ok := digestJSON(func(m map[string]any) { m["facts"] = strings.Repeat("é", 60000) })
	expectStatus(t, serve(t, digestHandler(scriptedDigest("x")), http.MethodPost, "/v1/digest", ok), http.StatusOK)
}

func TestDigestRefusesALabelThePolicyKeepsFromTheProvider(t *testing.T) {
	f := scriptedDigest("x")
	body := digestJSON(func(m map[string]any) {
		m["provider"] = "openai"
		m["policy"] = map[string]any{
			"default": map[string]any{"send": "bedrock_only", "redact": true},
			"labels":  map[string]any{"dev": map[string]any{"send": "any", "redact": false}},
		}
		m["labels"] = []string{"dev", "prod"}
	})
	rec := serve(t, digestHandler(f), http.MethodPost, "/v1/digest", body)
	expectStatus(t, rec, http.StatusForbidden)
	if strings.TrimSpace(rec.Body.String()) != "data policy" || len(f.Requests()) != 0 {
		t.Fatalf("body %q, provider calls %d", rec.Body.String(), len(f.Requests()))
	}
}

func TestDigestAnswersTheResult(t *testing.T) {
	rec := serve(t, digestHandler(scriptedDigest("*Shipped*\n• run 42")), http.MethodPost, "/v1/digest", digestJSON(nil))
	expectStatus(t, rec, http.StatusOK)
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"outcome": wire.DigestDone, "text": "*Shipped*\n• run 42", "units_in": 30.0, "units_out": 12.0, "error": ""}
	if len(got) != len(want) {
		t.Fatalf("body %v, want keys of %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}
