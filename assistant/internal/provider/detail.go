package provider

import (
	"encoding/json"
	"regexp"
	"strings"
)

// MaxDetail is the most runes ErrorDetail returns.
const MaxDetail = 300

// secretShapes are the key and token forms a provider may echo back in an error ("Incorrect API key provided: ...").
var secretShapes = regexp.MustCompile(`(?i)\bbearer\s+\S+|\bsk-[a-z0-9_-]{4,}|\bAKIA[0-9A-Z]{16}\b|\bAIza[0-9a-z_-]{20,}|\b[a-z0-9+/_=-]{32,}`)

// ErrorDetail reads the reason out of a provider's error body: Bedrock's {"message"}, the Anthropic, OpenAI and
// Gemini {"error":{"message"}}, or plain text. It masks anything key-shaped, folds whitespace and cuts it short.
func ErrorDetail(body string) string {
	reason := strings.TrimSpace(body)
	var parsed struct {
		Message      string `json:"message"`
		MessageUpper string `json:"Message"`
		Error        struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(reason), &parsed) == nil {
		reason = firstNonEmpty(parsed.Error.Message, parsed.Message, parsed.MessageUpper)
	}
	reason = secretShapes.ReplaceAllString(reason, "[hidden]")
	reason = strings.Join(strings.Fields(reason), " ")
	if runes := []rune(reason); len(runes) > MaxDetail {
		reason = strings.TrimSpace(string(runes[:MaxDetail-1])) + "…"
	}
	return reason
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
