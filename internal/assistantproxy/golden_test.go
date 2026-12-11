package assistantproxy

import (
	"bytes"
	"encoding/json"
	"os"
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
		Context:        PageContext{Page: "run", RunID: 42, Environment: "env-a"},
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
