package config

import (
	"fmt"
	"strings"
	"testing"
)

const testAssistantKey = "assistant-test-shared-key-0123456789" // 36 characters; a test value only

func assistantEnv(extra map[string]string) func(string) string {
	env := requiredEnv()
	for k, v := range extra {
		env[k] = v
	}
	return envFrom(env)
}

func TestAssistantConfig(t *testing.T) {
	cases := []struct {
		name      string
		env       map[string]string
		wantErr   string
		wantURL   string
		wantKeyOK bool
	}{
		{name: "neither set", env: nil},
		{name: "only the URL", env: map[string]string{"YUMDRAKE_ASSISTANT_URL": "http://assistant:8090"}, wantErr: "YUMDRAKE_ASSISTANT_SHARED_KEY"},
		{name: "only the key", env: map[string]string{"YUMDRAKE_ASSISTANT_SHARED_KEY": testAssistantKey}, wantErr: "YUMDRAKE_ASSISTANT_URL"},
		{name: "ftp scheme", env: map[string]string{"YUMDRAKE_ASSISTANT_URL": "ftp://assistant", "YUMDRAKE_ASSISTANT_SHARED_KEY": testAssistantKey}, wantErr: "YUMDRAKE_ASSISTANT_URL"},
		{name: "URL with a path", env: map[string]string{"YUMDRAKE_ASSISTANT_URL": "http://assistant:8090/x", "YUMDRAKE_ASSISTANT_SHARED_KEY": testAssistantKey}, wantErr: "YUMDRAKE_ASSISTANT_URL"},
		{name: "valid URL and key", env: map[string]string{"YUMDRAKE_ASSISTANT_URL": "http://assistant:8090", "YUMDRAKE_ASSISTANT_SHARED_KEY": testAssistantKey}, wantURL: "http://assistant:8090", wantKeyOK: true},
		{name: "key of 31 characters", env: map[string]string{"YUMDRAKE_ASSISTANT_URL": "http://assistant:8090", "YUMDRAKE_ASSISTANT_SHARED_KEY": strings.Repeat("k", 31)}, wantErr: "YUMDRAKE_ASSISTANT_SHARED_KEY"},
		{name: "allow fake yes", env: map[string]string{"YUMDRAKE_ASSISTANT_ALLOW_FAKE": "yes"}, wantErr: "YUMDRAKE_ASSISTANT_ALLOW_FAKE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadOrchestrator(assistantEnv(tc.env))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("LoadOrchestrator() error = %v, want one naming %s", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadOrchestrator() error = %v, want none", err)
			}
			if cfg.AssistantURL != tc.wantURL {
				t.Errorf("AssistantURL = %q, want %q", cfg.AssistantURL, tc.wantURL)
			}
			if tc.wantKeyOK && cfg.AssistantSharedKey.Reveal() != testAssistantKey {
				t.Errorf("AssistantSharedKey not loaded")
			}
			if !tc.wantKeyOK && (cfg.AssistantSharedKey != "" || cfg.AssistantAllowFake) {
				t.Errorf("assistant settings = key %q, allow fake %v; want zero values", cfg.AssistantSharedKey, cfg.AssistantAllowFake)
			}
		})
	}
}

func TestAssistantSecretsAreNotPrinted(t *testing.T) {
	cfg, err := LoadOrchestrator(assistantEnv(map[string]string{
		"YUMDRAKE_ASSISTANT_URL":        "http://assistant:8090",
		"YUMDRAKE_ASSISTANT_SHARED_KEY": testAssistantKey,
	}))
	if err != nil {
		t.Fatalf("LoadOrchestrator() error = %v", err)
	}
	for _, format := range []string{"%v", "%+v"} {
		if out := fmt.Sprintf(format, cfg); strings.Contains(out, testAssistantKey) {
			t.Errorf("fmt %s of the config contains the shared key", format)
		}
	}
}
