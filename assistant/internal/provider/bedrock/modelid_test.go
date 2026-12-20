package bedrock

import "testing"

func TestValidateModelID(t *testing.T) {
	accepted := []string{
		"anthropic.claude-haiku-5-5",
		"anthropic.claude-sonnet-5-5",
		"anthropic.claude-opus-5-5",
		"anthropic.claude-sonnet-4-5-20250929-v1:0",
		// Current Claude models are offered on Bedrock only through inference profiles; the operator may
		// choose the global one.
		"global.anthropic.claude-haiku-5-5",
		"global.anthropic.claude-sonnet-5-5",
	}
	for _, id := range accepted {
		if err := ValidateModelID(id); err != nil {
			t.Errorf("ValidateModelID(%q) = %v, want nil", id, err)
		}
	}
	refused := []string{
		"us.anthropic.claude-sonnet-5-5",
		"eu.anthropic.x",
		"apac.anthropic.x",
		"jp.anthropic.x",
		"arn:aws:bedrock:eu-central-1::foundation-model/anthropic.x",
		"arn:aws:bedrock:eu-central-1:123456789012:inference-profile/eu.anthropic.x",
		"claude-sonnet-5-5",
		"anthropic.",
		"anthropic.x/../y",
		"anthropic.x y",
		"global.anthropic.",
		"global.claude-sonnet-5-5",
		"global.global.anthropic.x",
		"global.anthropic.x y",
		"arn:aws:bedrock:us-east-1:123456789012:inference-profile/global.anthropic.x",
		"",
	}
	for _, id := range refused {
		if err := ValidateModelID(id); err == nil {
			t.Errorf("ValidateModelID(%q) = nil, want an error", id)
		}
	}
}
