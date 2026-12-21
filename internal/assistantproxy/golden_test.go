package assistantproxy

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// goldenEnvelopeFile is the bytes both services must agree on; assistant/internal/wire holds the same file, and
// test/e2e checks that the two copies are identical.
const goldenEnvelopeFile = "../../test/e2e/testdata/assistant/envelope.golden.json"

func goldenEnvelope() Envelope {
	conversation := "11111111-2222-4333-8444-555555555555"
	return Envelope{
		RequestID:      "req-0001",
		User:           EnvelopeUser{ID: 7, Name: "Dana"},
		ConversationID: &conversation,
		Task:           TaskExplainFailure,
		Message:        "Why did run 42 fail?",
		Context:        PageContext{Page: "run", RunID: 42, Environment: "env-a", Service: "api"},
		DelegatedToken: "golden-token-not-a-real-credential",
		Provider:       store.ProviderFake,
		Model:          "fast-model",
		ProviderConfig: map[string]string{"region": "eu-west-1"},
		Policy: store.AssistantPolicy{
			Default: store.LabelPolicy{Send: store.SendNone, Redact: true},
			Labels: map[string]store.LabelPolicy{
				"dev":  {Send: store.SendAny},
				"prod": {Send: store.SendBedrockOnly, Redact: true},
			},
		},
		Cards:  true,
		Limits: Limits{MaxUnits: 20000, MaxToolCalls: 12},
	}
}

// goldenDigestFile is the digest request both services must agree on; assistant/internal/wire holds the same file.
const goldenDigestFile = "../../test/e2e/testdata/assistant/digest.golden.json"

func goldenDigestRequest() DigestRequest {
	return DigestRequest{
		RequestID:      "11111111-2222-4333-8444-000000000001",
		Provider:       store.ProviderBedrock,
		Model:          "fast-model",
		ProviderConfig: map[string]string{"region": "eu-west-1"},
		Policy: store.AssistantPolicy{
			Default: store.LabelPolicy{Send: store.SendBedrockOnly, Redact: true},
			Labels: map[string]store.LabelPolicy{
				"dev": {Send: store.SendAny},
			},
		},
		Labels:   []string{"dev", "prod"},
		Facts:    "Team #payments, 2026-12-05 to 2026-12-12.\nShipped: run 42, Payments API to prod-eu, api 1.4.2.\n",
		MaxUnits: 60000,
	}
}

func TestDigestRequestMarshalsToTheGoldenBytes(t *testing.T) {
	want, err := os.ReadFile(goldenDigestFile)
	if err != nil {
		t.Fatalf("read the golden digest request: %v", err)
	}
	got, err := json.MarshalIndent(goldenDigestRequest(), "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got = append(got, '\n')
	if !bytes.Equal(got, want) {
		t.Fatalf("the digest request no longer marshals to the golden bytes:\n got: %s\nwant: %s", got, want)
	}
}

func TestEnvelopeMarshalsToTheGoldenBytes(t *testing.T) {
	want, err := os.ReadFile(goldenEnvelopeFile)
	if err != nil {
		t.Fatalf("read the golden envelope: %v", err)
	}
	got, err := json.MarshalIndent(goldenEnvelope(), "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got = append(got, '\n')
	if !bytes.Equal(got, want) {
		t.Fatalf("the envelope no longer marshals to the golden bytes:\n got: %s\nwant: %s", got, want)
	}
}

// goldenPaletteFile is the palette request both services must agree on; assistant/internal/wire holds the same file.
const goldenPaletteFile = "../../test/e2e/testdata/assistant/palette.golden.json"

// goldenPaletteResultFile is the palette answer both services must agree on; assistant/internal/wire holds the same file.
const goldenPaletteResultFile = "../../test/e2e/testdata/assistant/palette_result.golden.json"

func goldenPaletteRequest() PaletteRequest {
	minReplicas, maxReplicas := 1, 10
	return PaletteRequest{
		RequestID:      "11111111-2222-4333-8444-000000000002",
		Provider:       store.ProviderAnthropic,
		Model:          "claude-haiku-5-5",
		ProviderConfig: map[string]string{"key_secret": "yumdrake/assistant/anthropic"},
		Policy: store.AssistantPolicy{
			Default: store.LabelPolicy{Send: store.SendBedrockOnly, Redact: true},
			Labels: map[string]store.LabelPolicy{
				"qa": {Send: store.SendAny},
			},
		},
		Labels: []string{"qa"},
		Text:   "deploy web 1.4.2 to qa",
		Jobs: []PaletteJob{{
			ID:           "deploy-web",
			Title:        "Deploy web",
			Environments: []PaletteEnvironment{{Name: "qa", Label: "qa"}},
			Inputs: []PaletteInput{
				{Name: "ticket", Title: "Ticket", Type: "text"},
				{Name: "replicas", Title: "Replicas", Type: "integer", Min: &minReplicas, Max: &maxReplicas},
				{Name: "mode", Title: "Mode", Type: "choice", Options: []string{"fast", "safe"}},
			},
			Groups: []PaletteGroup{{ID: "apps", Label: "Apps", Services: []string{"web", "worker"}, NeedsVersion: true}},
		}},
		MaxUnits: 20000,
	}
}

func goldenPaletteResult() PaletteResult {
	return PaletteResult{
		Outcome: PaletteDone,
		Choices: []PaletteChoice{{
			JobID:       "deploy-web",
			Environment: "qa",
			Inputs:      []PaletteValue{{Name: "ticket", Value: "OPS-12"}},
			Selection:   []PaletteGroupChoice{{Group: "apps", Version: "1.4.2", Services: []string{"web"}}},
			Confidence:  0.92,
		}},
		UnitsIn:  1200,
		UnitsOut: 80,
	}
}

func TestPaletteRequestMarshalsToTheGoldenBytes(t *testing.T) {
	want, err := os.ReadFile(goldenPaletteFile)
	if err != nil {
		t.Fatalf("read the golden palette request: %v", err)
	}
	got, err := json.MarshalIndent(goldenPaletteRequest(), "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got = append(got, '\n')
	if !bytes.Equal(got, want) {
		t.Fatalf("the palette request no longer marshals to the golden bytes:\n got: %s\nwant: %s", got, want)
	}
}

func TestPaletteResultUnmarshalsFromTheGoldenBytes(t *testing.T) {
	golden, err := os.ReadFile(goldenPaletteResultFile)
	if err != nil {
		t.Fatalf("read the golden palette result: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(golden))
	decoder.DisallowUnknownFields()
	var got PaletteResult
	if err := decoder.Decode(&got); err != nil {
		t.Fatalf("the golden palette result has a field the orchestrator does not know: %v", err)
	}
	if !reflect.DeepEqual(got, goldenPaletteResult()) {
		t.Fatalf("the golden palette result decodes to\n got: %+v\nwant: %+v", got, goldenPaletteResult())
	}
}

// goldenPricesFile and goldenPricesResultFile are the price request and answer both services must agree on;
// assistant/internal/wire holds the same files.
const (
	goldenPricesFile       = "../../test/e2e/testdata/assistant/prices.golden.json"
	goldenPricesResultFile = "../../test/e2e/testdata/assistant/prices_result.golden.json"
)

func goldenPricesRequest() PricesRequest {
	return PricesRequest{
		Provider:       store.ProviderBedrock,
		Models:         []string{"global.anthropic.claude-sonnet-5-5", "anthropic.claude-haiku-5-5"},
		ProviderConfig: map[string]string{"region": "eu-central-1"},
	}
}

func goldenPricesResult() PricesResult {
	return PricesResult{Prices: []PriceRow{
		{Model: "global.anthropic.claude-sonnet-5-5", In: 2, Out: 10, Source: PriceSourceAWS, Rate: PriceRateGlobal, Found: true},
		{Model: "anthropic.claude-unknown-9", Source: PriceSourceAWS, Error: "no price found for this model"},
	}}
}

func TestPricesRequestMarshalsToTheGoldenBytes(t *testing.T) {
	assertMarshalsToGolden(t, goldenPricesFile, goldenPricesRequest())
}

func TestPricesResultMarshalsToTheGoldenBytes(t *testing.T) {
	assertMarshalsToGolden(t, goldenPricesResultFile, goldenPricesResult())
}

func assertMarshalsToGolden(t *testing.T, file string, value any) {
	t.Helper()
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read the golden file: %v", err)
	}
	got, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got = append(got, '\n')
	if !bytes.Equal(got, want) {
		t.Fatalf("no longer marshals to the golden bytes of %s:\n got: %s\nwant: %s", file, got, want)
	}
}
