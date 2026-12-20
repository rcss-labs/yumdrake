package provider_test

import (
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

func TestErrorDetailReadsTheProvidersReason(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"bedrock":   {`{"message":"Too many strict tools (22). The maximum number of strict tools supported is 20."}`, "Too many strict tools (22). The maximum number of strict tools supported is 20."},
		"anthropic": {`{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: too large"}}`, "max_tokens: too large"},
		"gemini":    {`{"error":{"code":400,"message":"Invalid model","status":"INVALID_ARGUMENT"}}`, "Invalid model"},
		"plain":     {"upstream   timed\nout", "upstream timed out"},
		"empty":     {"", ""},
		"no reason": {`{}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := provider.ErrorDetail(tc.body); got != tc.want {
				t.Errorf("ErrorDetail = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestErrorDetailMasksSecrets(t *testing.T) {
	for _, secret := range []string{
		"sk-ant-api03-abcdefghijklmnop", "sk-proj-abcdefghij123456", "AKIAABCDEFGHIJKLMNOP",
		"AIzaSyA1234567890abcdefghijklmnop", "Bearer abcdefghijklmnopqrstuvwxyz012345",
		"eyJhbGciOiJIUzI1NiJ9abcdefghijklmnopqrstuvwxyz0123456789",
	} {
		got := provider.ErrorDetail(`{"message":"Incorrect API key provided: ` + secret + `. Check it."}`)
		if strings.Contains(got, strings.TrimPrefix(secret, "Bearer ")) {
			t.Errorf("detail leaks %q: %q", secret, got)
		}
		if !strings.Contains(got, "Incorrect API key provided") {
			t.Errorf("detail lost the reason: %q", got)
		}
	}
}

func TestErrorDetailIsShort(t *testing.T) {
	got := provider.ErrorDetail(`{"message":"` + strings.Repeat("word ", 200) + `"}`)
	if len([]rune(got)) > provider.MaxDetail {
		t.Errorf("detail is %d runes, want at most %d", len([]rune(got)), provider.MaxDetail)
	}
}
