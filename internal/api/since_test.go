package api

import (
	"strings"
	"testing"
	"time"
)

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	good := map[string]time.Time{
		"7d":                   time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
		"90m":                  time.Date(2026, 12, 11, 8, 30, 0, 0, time.UTC),
		"2h":                   time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC),
		"2026-12-01T00:00:00Z": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	for raw, want := range good {
		got, err := parseSince(raw, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "7w", "0d", "-1d", "10001d", "d", "1.5d", "yesterday"} {
		if got, err := parseSince(raw, now); err == nil {
			t.Errorf("parseSince(%q) = %v, want an error", raw, got)
		}
	}
}

func TestAssistantAllowListNamesOnlyExistingGetRoutes(t *testing.T) {
	registered := map[string]bool{}
	for _, route := range (&server{}).routes() {
		registered[route.pattern] = true
	}
	if len(assistantAllowed) == 0 {
		t.Fatal("assistantAllowed is empty")
	}
	for pattern := range assistantAllowed {
		if !strings.HasPrefix(pattern, "GET ") {
			t.Errorf("%q is not a GET pattern", pattern)
		}
		if !registered[pattern] {
			t.Errorf("%q is not a route of routes()", pattern)
		}
	}
	// The routes the spec names are on the list and nothing is added without a decision.
	for _, pattern := range []string{
		"GET /api/v1/runs/{id}/log", "GET /api/v1/runs/{id}/blockers", "GET /api/v1/jobs/{id}/triggers", "GET /api/v1/jobs/{id}/triggers/{name}", "GET /api/v1/admin/audit",
		"GET /api/v1/services/{name}/live/health", "GET /api/v1/services/{name}/live/stopped-tasks", "GET /api/v1/services/{name}/live/logs",
	} {
		if !assistantAllowed[pattern] {
			t.Errorf("%q is missing from assistantAllowed", pattern)
		}
	}
	for _, pattern := range []string{
		"GET /api/v1/tokens", "GET /api/v1/jobs/{id}/config-branches", "GET /api/v1/runs/{id}/events", "GET /api/v1/system/health", "GET /api/v1/assistant/status", "POST /api/v1/auth/logout",
	} {
		if assistantAllowed[pattern] {
			t.Errorf("%q must not be on assistantAllowed", pattern)
		}
	}
	if len(assistantAllowed) != 29 {
		t.Errorf("assistantAllowed has %d patterns, want 29", len(assistantAllowed))
	}
}
