package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

// recordingPricer answers one row per model and remembers the request.
type recordingPricer struct{ got []wire.PricesRequest }

func (p *recordingPricer) Prices(_ context.Context, req wire.PricesRequest) wire.PricesResult {
	p.got = append(p.got, req)
	rows := make([]wire.PriceRow, len(req.Models))
	for i, model := range req.Models {
		rows[i] = wire.PriceRow{Model: model, In: 1, Out: 5, Source: wire.PriceSourceOpenRouter, Found: true}
	}
	return wire.PricesResult{Prices: rows}
}

func pricesHandler(p Pricer) http.Handler {
	return New(Deps{SharedKey: testKey, Pricer: p}).Handler()
}

func TestPricesNeedsTheKey(t *testing.T) {
	pricer := &recordingPricer{}
	body := `{"provider":"anthropic","models":["claude-sonnet-5-5"]}`
	for _, auth := range []string{"", "Bearer wrong"} {
		rec := serveWithAuth(pricesHandler(pricer), http.MethodPost, "/v1/prices", auth, body)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("auth %q: status %d, want 401", auth, rec.Code)
		}
	}
	if len(pricer.got) != 0 {
		t.Fatal("the pricer ran without the key")
	}
}

func TestPricesAnswersOneRowPerRequestedModel(t *testing.T) {
	pricer := &recordingPricer{}
	body := `{"provider":"bedrock","models":["global.anthropic.claude-sonnet-5-5","anthropic.claude-haiku-5-5"],"provider_config":{"region":"eu-central-1"}}`
	rec := serveWithAuth(pricesHandler(pricer), http.MethodPost, "/v1/prices", "Bearer "+testKey, body)
	expectStatus(t, rec, http.StatusOK)
	var res wire.PricesResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Prices) != 2 || res.Prices[0].Model != "global.anthropic.claude-sonnet-5-5" || res.Prices[1].Model != "anthropic.claude-haiku-5-5" {
		t.Fatalf("prices = %+v", res.Prices)
	}
	if len(pricer.got) != 1 || pricer.got[0].ProviderConfig["region"] != "eu-central-1" {
		t.Fatalf("the pricer got %+v", pricer.got)
	}
}

func TestPricesRefusesABadRequest(t *testing.T) {
	many := make([]string, 11)
	for i := range many {
		many[i] = "m"
	}
	manyJSON, _ := json.Marshal(many)
	cases := map[string]string{
		"no provider":   `{"provider":"","models":["m"]}`,
		"no models":     `{"provider":"anthropic","models":[]}`,
		"too many":      `{"provider":"anthropic","models":` + string(manyJSON) + `}`,
		"empty model":   `{"provider":"anthropic","models":[""]}`,
		"unknown field": `{"provider":"anthropic","models":["m"],"extra":1}`,
		"trailing data": `{"provider":"anthropic","models":["m"]} {}`,
		"not json":      `nope`,
	}
	for name, body := range cases {
		pricer := &recordingPricer{}
		rec := serveWithAuth(pricesHandler(pricer), http.MethodPost, "/v1/prices", "Bearer "+testKey, body)
		if rec.Code != http.StatusBadRequest || len(pricer.got) != 0 {
			t.Errorf("%s: status %d, pricer calls %d", name, rec.Code, len(pricer.got))
		}
	}
}

func TestPricesWithoutAPricerIsNotFound(t *testing.T) {
	rec := serveWithAuth(pricesHandler(nil), http.MethodPost, "/v1/prices", "Bearer "+testKey, `{"provider":"anthropic","models":["m"]}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
}

func TestPricesBodyNeverEchoesTheKey(t *testing.T) {
	rec := serveWithAuth(pricesHandler(&recordingPricer{}), http.MethodPost, "/v1/prices", "Bearer "+testKey, `{"provider":"anthropic","models":["m"]}`)
	if strings.Contains(rec.Body.String(), testKey) {
		t.Fatal("the key is in the answer")
	}
}

func serveWithAuth(h http.Handler, method, target, auth, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
