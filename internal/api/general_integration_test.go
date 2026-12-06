//go:build integration

package api

import (
	"net/http"
	"testing"
)

func TestGeneralSettingsDefaultsAndUpdate(t *testing.T) {
	h := newHarness(t)

	got := h.mustDo("GET", "/api/v1/settings/general", nil, http.StatusOK)
	if got["week_start"] != "sunday" || got["default_timezone"] != "UTC" {
		t.Fatalf("defaults = %v, want sunday and UTC", got)
	}

	put := h.mustDo("PUT", "/api/v1/settings/general",
		map[string]any{"week_start": "monday", "default_timezone": "Asia/Jerusalem"}, http.StatusOK)
	if put["week_start"] != "monday" || put["default_timezone"] != "Asia/Jerusalem" {
		t.Fatalf("PUT = %v", put)
	}
	got = h.mustDo("GET", "/api/v1/settings/general", nil, http.StatusOK)
	if got["week_start"] != "monday" || got["default_timezone"] != "Asia/Jerusalem" {
		t.Fatalf("GET after PUT = %v", got)
	}

	// The Add job defaults are empty until set, and are trimmed when stored.
	if got["default_job_repo"] != "" || got["default_job_branch"] != "" {
		t.Fatalf("job defaults before they are set = %v, want empty", got)
	}
	h.mustDo("PUT", "/api/v1/settings/general", map[string]any{
		"week_start": "monday", "default_timezone": "UTC",
		"default_job_repo": " example-org/deploy ", "default_job_branch": "dev",
	}, http.StatusOK)
	got = h.mustDo("GET", "/api/v1/settings/general", nil, http.StatusOK)
	if got["default_job_repo"] != "example-org/deploy" || got["default_job_branch"] != "dev" {
		t.Fatalf("job defaults after PUT = %v", got)
	}

	entries := h.auditEntries()
	if len(entries) == 0 || entries[0].Action != "settings.general.update" {
		t.Fatalf("audit = %v, want a newest settings.general.update entry", h.auditActions())
	}
}

func TestGeneralSettingsReadableByAnySignedInUserButWritableOnlyByAdmins(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("viewer")
	token, _ := h.newToken(user.ID)

	if code, _ := h.doRaw("GET", "/api/v1/settings/general", token, nil); code != http.StatusOK {
		t.Fatalf("GET as plain user = %d, want 200", code)
	}
	body := map[string]any{"week_start": "monday", "default_timezone": "UTC"}
	if code, _ := h.doRaw("PUT", "/api/v1/settings/general", token, body); code != http.StatusForbidden {
		t.Fatalf("PUT as plain user = %d, want 403", code)
	}
	if code, _ := h.doRaw("GET", "/api/v1/settings/general", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("GET anonymous = %d, want 401", code)
	}
	if got := h.mustDo("GET", "/api/v1/settings/general", nil, http.StatusOK); got["week_start"] != "sunday" {
		t.Fatalf("a refused PUT stored something: %v", got)
	}

	h.grant(user.ID, "manage_connections")
	if code, _ := h.doRaw("PUT", "/api/v1/settings/general", token, body); code != http.StatusOK {
		t.Fatalf("PUT with manage_connections = %d, want 200", code)
	}
}

func TestGeneralSettingsRejectInvalidValues(t *testing.T) {
	h := newHarness(t)
	for name, body := range map[string]any{
		"bad week start":   map[string]any{"week_start": "friday", "default_timezone": "UTC"},
		"empty week start": map[string]any{"week_start": "", "default_timezone": "UTC"},
		"empty zone":       map[string]any{"week_start": "monday", "default_timezone": ""},
		"unknown zone":     map[string]any{"week_start": "monday", "default_timezone": "Mars/Olympus"},
		"bad job repo":     map[string]any{"week_start": "monday", "default_timezone": "UTC", "default_job_repo": "no-owner"},
		"missing fields":   map[string]any{},
	} {
		code, got := h.do("PUT", "/api/v1/settings/general", body)
		if code != http.StatusBadRequest || errorCode(t, got) != "invalid" || errorMessage(got) == "" {
			t.Errorf("%s: PUT = %d %v, want 400 invalid with a message", name, code, got)
		}
	}
	if got := h.mustDo("GET", "/api/v1/settings/general", nil, http.StatusOK); got["week_start"] != "sunday" {
		t.Fatalf("a refused PUT stored something: %v", got)
	}
}
