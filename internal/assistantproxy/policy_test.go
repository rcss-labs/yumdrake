package assistantproxy

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestPolicyFor(t *testing.T) {
	policy := store.AssistantPolicy{
		Default: store.LabelPolicy{Send: store.SendNone, Redact: false},
		Labels: map[string]store.LabelPolicy{
			"prod": {Send: store.SendBedrockOnly, Redact: true},
		},
	}
	if got := PolicyFor(policy, "prod"); got != (store.LabelPolicy{Send: store.SendBedrockOnly, Redact: true}) {
		t.Fatalf("listed label: got %+v", got)
	}
	if got := PolicyFor(policy, "dev"); got != (store.LabelPolicy{Send: store.SendNone, Redact: false}) {
		t.Fatalf("unlisted label: got %+v, want the default", got)
	}
	if got := PolicyFor(store.AssistantPolicy{}, "dev"); got != (store.LabelPolicy{Send: store.SendBedrockOnly, Redact: true}) {
		t.Fatalf("unlisted label with zero default: got %+v", got)
	}
}

func TestAllows(t *testing.T) {
	providers := []string{store.ProviderBedrock, store.ProviderAnthropic, store.ProviderOpenAI, store.ProviderGemini, store.ProviderFake}
	want := map[string]map[string]bool{
		store.SendNone:        {store.ProviderBedrock: false, store.ProviderAnthropic: false, store.ProviderOpenAI: false, store.ProviderGemini: false, store.ProviderFake: false},
		store.SendBedrockOnly: {store.ProviderBedrock: true, store.ProviderAnthropic: false, store.ProviderOpenAI: false, store.ProviderGemini: false, store.ProviderFake: false},
		store.SendAny:         {store.ProviderBedrock: true, store.ProviderAnthropic: true, store.ProviderOpenAI: true, store.ProviderGemini: true, store.ProviderFake: true},
	}
	for send, byProvider := range want {
		for _, provider := range providers {
			if got := Allows(send, provider); got != byProvider[provider] {
				t.Errorf("Allows(%q, %q) = %v, want %v", send, provider, got, byProvider[provider])
			}
		}
	}
	if Allows("", store.ProviderBedrock) {
		t.Error(`Allows("", "bedrock") = true, want false`)
	}
	if Allows("everything", store.ProviderBedrock) {
		t.Error(`Allows("everything", "bedrock") = true, want false`)
	}
}

func TestRefusal(t *testing.T) {
	if got, want := Refusal("prod", store.SendBedrockOnly, store.ProviderOpenAI),
		"prod data may only go to Bedrock; the assistant is set to OpenAI."; got != want {
		t.Errorf("bedrock_only refusal = %q, want %q", got, want)
	}
	if got, want := Refusal("prod", store.SendNone, store.ProviderBedrock),
		"prod data is not sent to any provider."; got != want {
		t.Errorf("none refusal = %q, want %q", got, want)
	}
}

func TestProviderWord(t *testing.T) {
	cases := map[string]string{
		store.ProviderBedrock:   "Bedrock",
		store.ProviderAnthropic: "the Anthropic API",
		store.ProviderOpenAI:    "OpenAI",
		store.ProviderGemini:    "Gemini",
		store.ProviderFake:      "the test provider",
	}
	for provider, want := range cases {
		if got := ProviderWord(provider); got != want {
			t.Errorf("ProviderWord(%q) = %q, want %q", provider, got, want)
		}
	}
}
