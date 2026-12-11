package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/fake"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/registry"
)

const (
	testAnthropicModel = "claude-haiku-5-5"
	testKey            = "sk-livecheck-SECRET-value"
)

func envOf(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

// refusingBuilders fails the test if any provider is built: usage errors must stop before a call.
func refusingBuilders(t *testing.T) registry.Builders {
	t.Helper()
	return registry.Builders{
		Anthropic: func(string) provider.Provider {
			t.Error("a provider was built after a usage error")
			return nil
		},
	}
}

func toolCallEvents() [][]provider.Event {
	return [][]provider.Event{{
		{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{ID: "call_1", Name: "echo", Args: json.RawMessage(`{"text":"livecheck"}`)}},
		{Kind: provider.EventUsage, Usage: provider.Usage{In: 12, Out: 7}},
		{Kind: provider.EventStop, StopReason: provider.StopToolUse},
	}}
}

func textOnlyEvents() [][]provider.Event {
	return [][]provider.Event{{
		{Kind: provider.EventTextDelta, Text: "ready"},
		{Kind: provider.EventUsage, Usage: provider.Usage{In: 12, Out: 7}},
		{Kind: provider.EventStop, StopReason: provider.StopEnd},
	}}
}

func scripted(calls [][]provider.Event) provider.Provider {
	return fake.New(fake.Scripts{Default: calls}, "")
}

// errProvider fails the stream with an error that mentions the key, as a provider error might.
type errProvider struct{ err error }

func (e errProvider) Stream(context.Context, provider.Request) (provider.Stream, error) {
	return nil, e.err
}

func TestUsageErrors(t *testing.T) {
	cases := map[string]map[string]string{
		"no providers named": {},
		"unknown provider": {
			"LIVECHECK_PROVIDERS": "azure",
		},
		"missing model": {
			"LIVECHECK_PROVIDERS":                  "anthropic",
			"YUMDRAKE_ASSISTANT_ANTHROPIC_API_KEY": testKey,
		},
		"bedrock without region": {
			"LIVECHECK_PROVIDERS":     "bedrock",
			"LIVECHECK_BEDROCK_MODEL": "anthropic.claude-haiku-5-5",
		},
		"bedrock with a region-prefixed model": {
			"LIVECHECK_PROVIDERS":      "bedrock",
			"LIVECHECK_BEDROCK_MODEL":  "us.anthropic.claude-haiku-5-5",
			"LIVECHECK_BEDROCK_REGION": "eu-west-1",
		},
		"anthropic without a key": {
			"LIVECHECK_PROVIDERS":       "anthropic",
			"LIVECHECK_ANTHROPIC_MODEL": testAnthropicModel,
		},
	}
	for name, vars := range cases {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), nil, envOf(vars), &stdout, &stderr, refusingBuilders(t))
			if code != 2 {
				t.Fatalf("exit = %d, want 2; stderr: %s", code, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing before a usage error", stdout.String())
			}
		})
	}
}

func TestHelpPrintsUsageAndExitsZero(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"-h"}, envOf(nil), &stdout, &stderr, registry.Builders{})
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "LIVECHECK_PROVIDERS") {
		t.Errorf("usage does not name LIVECHECK_PROVIDERS: %s", stdout.String())
	}
}

func TestRunWithFakeBuilders(t *testing.T) {
	vars := map[string]string{
		"LIVECHECK_PROVIDERS":                  "anthropic",
		"LIVECHECK_ANTHROPIC_MODEL":            testAnthropicModel,
		"YUMDRAKE_ASSISTANT_ANTHROPIC_API_KEY": testKey,
	}
	cases := []struct {
		name     string
		calls    [][]provider.Event
		wantCode int
		wantLine string
	}{
		{"tool call and usage pass", toolCallEvents(), 0, "anthropic claude-haiku-5-5 ok 12 7\n"},
		{"no tool call fails", textOnlyEvents(), 1, "anthropic claude-haiku-5-5 failed 12 7\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			build := registry.Builders{Anthropic: func(string) provider.Provider { return scripted(tc.calls) }}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), nil, envOf(vars), &stdout, &stderr, build)
			if code != tc.wantCode {
				t.Fatalf("exit = %d, want %d; stderr: %s", code, tc.wantCode, stderr.String())
			}
			if stdout.String() != tc.wantLine {
				t.Errorf("stdout = %q, want %q", stdout.String(), tc.wantLine)
			}
		})
	}
}

func TestOutputNeverHoldsAKey(t *testing.T) {
	vars := map[string]string{
		"LIVECHECK_PROVIDERS":                  "anthropic",
		"LIVECHECK_ANTHROPIC_MODEL":            testAnthropicModel,
		"YUMDRAKE_ASSISTANT_ANTHROPIC_API_KEY": testKey,
	}
	providerErr := &provider.Error{Provider: "anthropic", Status: 401, Err: errors.New("rejected key " + testKey)}
	build := registry.Builders{Anthropic: func(string) provider.Provider { return errProvider{err: providerErr} }}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), nil, envOf(vars), &stdout, &stderr, build)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	for _, out := range []string{stdout.String(), stderr.String()} {
		if strings.Contains(out, testKey) {
			t.Errorf("output holds the key: %q", out)
		}
	}
	if !strings.Contains(stderr.String(), "HTTP 401") {
		t.Errorf("stderr should name the status, got %q", stderr.String())
	}
}
