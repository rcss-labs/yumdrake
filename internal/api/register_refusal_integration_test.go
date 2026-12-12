//go:build integration

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// refusalDetail decodes the detail of the one job.register_refused entry the
// test expects, and fails the test unless there is exactly one.
func refusalDetail(t *testing.T, h *harness) (store.AuditEntry, map[string]any) {
	t.Helper()
	entries := h.auditWith("job.register_refused")
	if len(entries) != 1 {
		t.Fatalf("job.register_refused entries = %d, want 1 (audit %v)", len(entries), h.auditActions())
	}
	var detail map[string]any
	if err := json.Unmarshal(entries[0].Detail, &detail); err != nil {
		t.Fatalf("detail %s: %v", entries[0].Detail, err)
	}
	return entries[0], detail
}

func TestRefusedJobRegistrationIsAudited(t *testing.T) {
	t.Run("a file already registered answers 409", func(t *testing.T) {
		h := newHarness(t)
		h.pushInventory("c1")
		h.setInventorySource()
		h.pushJob("j1")
		h.registerJob()

		code, body := h.do("POST", "/api/v1/jobs", map[string]any{"repo": jobsRepo, "branch": "main", "path": jobPath})
		if code != http.StatusConflict {
			t.Fatalf("second registration = %d %v, want 409", code, body)
		}
		entry, detail := refusalDetail(t, h)
		if entry.TargetType != "job_source" || entry.TargetID != "" {
			t.Errorf("target = %s %q, want job_source with no id", entry.TargetType, entry.TargetID)
		}
		if detail["repo"] != jobsRepo || detail["branch"] != "main" || detail["path"] != jobPath {
			t.Errorf("detail repo/branch/path = %v/%v/%v", detail["repo"], detail["branch"], detail["path"])
		}
		if detail["status"] != float64(http.StatusConflict) || detail["reason"] != errorMessage(body) {
			t.Errorf("detail status/reason = %v/%q, want 409/%q", detail["status"], detail["reason"], errorMessage(body))
		}
		if detail["job_id"] != "deploy-backend" {
			t.Errorf("detail job_id = %v, want deploy-backend", detail["job_id"])
		}
	})

	t.Run("a file without a job id answers 422 and has no job_id", func(t *testing.T) {
		h := newHarness(t)
		h.pushInventory("c1")
		h.setInventorySource()
		h.src.put(jobsRepo, "j1", "jobs/no-id.yaml", []byte("apiVersion: yumdrake/v1\nkind: Job\ntitle: nameless\n"))
		h.src.setHead(jobsRepo, "main", "j1")

		code, body := h.do("POST", "/api/v1/jobs", map[string]any{"repo": jobsRepo, "branch": "main", "path": "jobs/no-id.yaml"})
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("registration = %d %v, want 422", code, body)
		}
		_, detail := refusalDetail(t, h)
		if detail["status"] != float64(http.StatusUnprocessableEntity) || detail["reason"] != errorMessage(body) {
			t.Errorf("detail status/reason = %v/%q, want 422/%q", detail["status"], detail["reason"], errorMessage(body))
		}
		if _, ok := detail["job_id"]; ok {
			t.Errorf("detail has job_id %v, want none for a file with no id", detail["job_id"])
		}
	})

	t.Run("GitHub unreachable answers 503 and is not audited as a refusal", func(t *testing.T) {
		h := newHarness(t)
		h.pushInventory("c1")
		h.setInventorySource()
		h.pushJob("j1")
		h.src.setErr(errors.New("github unreachable"))

		code, body := h.do("POST", "/api/v1/jobs", map[string]any{"repo": jobsRepo, "branch": "main", "path": jobPath})
		if code != http.StatusServiceUnavailable {
			t.Fatalf("registration with GitHub unreachable = %d %v, want 503", code, body)
		}
		if n := len(h.auditWith("job.register_refused")); n != 0 {
			t.Fatalf("job.register_refused entries = %d, want 0 for a failure that is not a refusal (audit %v)", n, h.auditActions())
		}
	})

	// No 403 case: manage_jobs cannot be limited to a folder, so a caller that
	// passes the route gate may manage jobs in every folder and the handler's
	// folder refusal cannot be reached.

	t.Run("an unprotected branch answers 400 for a non-admin", func(t *testing.T) {
		h := newHarness(t)
		h.pushInventory("c1")
		h.setInventorySource()
		h.pushJob("j1")
		h.src.setProtected(jobsRepo, "main", false)
		_, token := h.userWithGrant("job-manager", store.Grant{Action: "manage_jobs"})

		rec := h.send(sent{method: "POST", path: "/api/v1/jobs", bearer: token,
			body: map[string]any{"repo": jobsRepo, "branch": "main", "path": jobPath}})
		h.expect(rec, http.StatusBadRequest, "invalid")
		_, detail := refusalDetail(t, h)
		if detail["status"] != float64(http.StatusBadRequest) || detail["reason"] != errorMessage(decodeObject(t, rec)) {
			t.Errorf("detail status/reason = %v/%q, want 400 and the answer's message", detail["status"], detail["reason"])
		}
		if _, ok := detail["job_id"]; ok {
			t.Errorf("detail has job_id %v, want none before the file is read", detail["job_id"])
		}
	})
}

func TestSuccessfulJobRegistrationWritesNoRefusal(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	h.registerJob()
	if n := len(h.auditWith("job.register_refused")); n != 0 {
		t.Fatalf("job.register_refused entries after a successful registration = %d, want 0", n)
	}
	if n := len(h.auditWith("job.register")); n != 1 {
		t.Fatalf("job.register entries = %d, want 1", n)
	}
}
