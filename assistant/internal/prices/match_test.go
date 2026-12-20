package prices

import "testing"

func TestNormalise(t *testing.T) {
	for in, want := range map[string]string{
		"global.anthropic.claude-sonnet-5-5":               "claudesonnet55",
		"anthropic.claude-sonnet-5-5":                      "claudesonnet55",
		"global.anthropic.claude-sonnet-5-5-20261001-v1:0": "claudesonnet55",
		"anthropic.claude-haiku-4-5-20251001-v1:0":         "claudehaiku45",
		"claude-sonnet-5.5":                                "claudesonnet55",
		"Claude Sonnet 5.5":                                "claudesonnet55",
		"claude-sonnet-5":                                  "claudesonnet5",
		"gpt-5":                                            "gpt5",
		"claude-opus-4-1-20250805":                         "claudeopus41",
	} {
		if got := Normalise(in); got != want {
			t.Errorf("Normalise(%q) = %q, want %q", in, got, want)
		}
	}
}
