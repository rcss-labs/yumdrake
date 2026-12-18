//go:build integration

package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestTerragruntSettingsDefaultsThenPutAndGet(t *testing.T) {
	h := newHarness(t)

	got := h.mustDo("GET", "/api/v1/settings/terragrunt", nil, http.StatusOK)
	if got["image"] != "" || len(got["other_images"].([]any)) != 0 || len(got["run_locations"].([]any)) != 0 {
		t.Fatalf("defaults = %v, want an empty image and empty lists", got)
	}
	if got["plan_retention"] != "run" || got["max_parallelism"] != float64(4) {
		t.Fatalf("defaults = %v, want run retention and parallelism 4", got)
	}

	digest := "ghcr.io/example/terragrunt@sha256:" + strings.Repeat("c", 64)
	put := h.mustDo("PUT", "/api/v1/settings/terragrunt", map[string]any{
		"image":                    " " + digest + " ",
		"other_images":             []string{},
		"run_locations":            []string{"prod-eu"},
		"plan_timeout_seconds":     1800,
		"approval_timeout_seconds": 86400,
		"apply_timeout_seconds":    3600,
		"max_parallelism":          8,
		"plan_retention":           "leg",
		"updated_by":               "someone else",
	}, http.StatusOK)
	if put["image"] != digest || put["max_parallelism"] != float64(8) || put["plan_retention"] != "leg" {
		t.Fatalf("PUT = %v", put)
	}
	if put["updated_by"] == "someone else" {
		t.Fatalf("PUT kept the client's updated_by: %v", put)
	}

	got = h.mustDo("GET", "/api/v1/settings/terragrunt", nil, http.StatusOK)
	if got["image"] != digest || got["plan_retention"] != "leg" {
		t.Fatalf("GET after PUT = %v", got)
	}
	if locations := got["run_locations"].([]any); len(locations) != 1 || locations[0] != "prod-eu" {
		t.Fatalf("run_locations after PUT = %v", locations)
	}

	entries := h.auditEntries()
	if len(entries) == 0 || entries[0].Action != "settings.terragrunt.update" {
		t.Fatalf("audit = %v, want a newest settings.terragrunt.update entry", h.auditActions())
	}
}

func TestTerragruntSettingsRejectsInvalidValuesWithTheProblem(t *testing.T) {
	h := newHarness(t)
	code, got := h.do("PUT", "/api/v1/settings/terragrunt", map[string]any{
		"image": "ghcr.io/example/terragrunt:1.0", "plan_timeout_seconds": 1800,
		"approval_timeout_seconds": 86400, "apply_timeout_seconds": 3600,
		"max_parallelism": 4, "plan_retention": "run",
	})
	const want = "image must be pinned by digest: repository@sha256:<64 hex characters>"
	if code != http.StatusBadRequest || errorCode(t, got) != "invalid" || errorMessage(got) != want {
		t.Fatalf("PUT = %d %v, want 400 invalid with %q", code, got, want)
	}
	if got := h.mustDo("GET", "/api/v1/settings/terragrunt", nil, http.StatusOK); got["image"] != "" {
		t.Fatalf("a refused PUT stored something: %v", got)
	}
	for _, action := range h.auditActions() {
		if action == "settings.terragrunt.update" {
			t.Fatalf("a refused PUT wrote an audit entry: %v", h.auditActions())
		}
	}
}

func TestTerragruntSettingsNeedManageConnections(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("viewer")
	token, _ := h.newToken(user.ID)
	body := map[string]any{"plan_timeout_seconds": 1800, "approval_timeout_seconds": 86400,
		"apply_timeout_seconds": 3600, "max_parallelism": 4, "plan_retention": "run"}

	if code, _ := h.doRaw("GET", "/api/v1/settings/terragrunt", token, nil); code != http.StatusForbidden {
		t.Fatalf("GET as a user without manage_connections = %d, want 403", code)
	}
	if code, _ := h.doRaw("PUT", "/api/v1/settings/terragrunt", token, body); code != http.StatusForbidden {
		t.Fatalf("PUT as a user without manage_connections = %d, want 403", code)
	}
	if got := h.mustDo("GET", "/api/v1/settings/terragrunt", nil, http.StatusOK); got["plan_retention"] != "run" {
		t.Fatalf("a refused PUT stored something: %v", got)
	}
}
