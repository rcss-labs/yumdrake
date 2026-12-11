package assistantproxy

import (
	"fmt"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// PolicyFor returns the policy row of a label, the default for a label without
// a row, and bedrock_only with redaction when the default is unset.
func PolicyFor(p store.AssistantPolicy, label string) store.LabelPolicy {
	if row, ok := p.Labels[label]; ok {
		return row
	}
	if p.Default == (store.LabelPolicy{}) {
		return store.LabelPolicy{Send: store.SendBedrockOnly, Redact: true}
	}
	return p.Default
}

// Allows reports whether data with the given send value may reach the provider.
func Allows(send, provider string) bool {
	switch send {
	case store.SendAny:
		return true
	case store.SendBedrockOnly:
		return provider == store.ProviderBedrock
	default:
		return false
	}
}

// Refusal is the sentence shown when Allows says no for a label.
func Refusal(label, send, provider string) string {
	switch send {
	case store.SendBedrockOnly:
		return fmt.Sprintf("%s data may only go to Bedrock; the assistant is set to %s.", label, ProviderWord(provider))
	case store.SendNone:
		return fmt.Sprintf("%s data is not sent to any provider.", label)
	default:
		return ""
	}
}

// ProviderWord is the provider's name as it reads in a sentence.
func ProviderWord(provider string) string {
	switch provider {
	case store.ProviderBedrock:
		return "Bedrock"
	case store.ProviderAnthropic:
		return "the Anthropic API"
	case store.ProviderOpenAI:
		return "OpenAI"
	case store.ProviderGemini:
		return "Gemini"
	case store.ProviderFake:
		return "the test provider"
	default:
		return provider
	}
}
