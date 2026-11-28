//go:build integration

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// registerJobAt registers another job file of the fake jobs repository.
func (h *harness) registerJobAt(folderID int64, path string) map[string]any {
	h.t.Helper()
	return h.mustDo("POST", "/api/v1/jobs", map[string]any{
		"folder_id": folderID, "repo": jobsRepo, "branch": "main", "path": path,
	}, http.StatusCreated)
}

func TestJobAndServiceIncludeSource(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	folder := h.createFolder("Backends")
	id := int64(h.registerJob(folder)["id"].(float64))

	jobText := string(fixture(t, "jobs/deploy-backend.yaml"))
	job := h.mustDo("GET", fmt.Sprintf("/api/v1/jobs/%d", id), nil, http.StatusOK)
	if job["source"] != jobText {
		t.Errorf("job source = %q, want the file served by GitHub", job["source"])
	}
	service := h.mustDo("GET", "/api/v1/inventory/services/orders", nil, http.StatusOK)
	if want := string(fixture(t, "services/orders.yaml")); service["source"] != want {
		t.Errorf("service source = %q, want %q", service["source"], want)
	}

	// A newer commit with a problem must not replace the last good text.
	h.src.put(jobsRepo, "j2", jobPath, []byte("apiVersion: yumdrake/v1\nkind: Job\njob: deploy-backend\nbogus: true\n"))
	h.src.setHead(jobsRepo, "main", "j2")
	job = h.mustDo("POST", fmt.Sprintf("/api/v1/jobs/%d/sync", id), nil, http.StatusOK)
	if job["problems_commit"] != "j2" {
		t.Fatalf("problems_commit = %v, want j2 (the bad commit was read)", job["problems_commit"])
	}
	if job["source"] != jobText {
		t.Errorf("job source after a bad commit = %q, want the last good text", job["source"])
	}

	// A job that was never good has no text.
	h.src.put(jobsRepo, "j2", "jobs/broken.yaml", []byte("apiVersion: yumdrake/v1\nkind: Job\nbogus: true\n"))
	never := h.registerJobAt(folder, "jobs/broken.yaml")
	if source, present := never["source"]; !present || source != "" {
		t.Errorf("never-good job source = %#v, want the empty string", source)
	}

	// An inventory commit with a problem keeps the active service text.
	h.pushInventory("c2")
	h.src.put(invRepo, "c2", invPath+"/services/orders.yaml", []byte("apiVersion: yumdrake/v1\nkind: Service\nname: orders\nbogus: true\n"))
	h.mustDo("POST", "/api/v1/inventory/sync", nil, http.StatusOK)
	service = h.mustDo("GET", "/api/v1/inventory/services/orders", nil, http.StatusOK)
	if want := string(fixture(t, "services/orders.yaml")); service["source"] != want {
		t.Errorf("service source after a rejected commit = %q, want the active commit's text", service["source"])
	}
}

func TestJobListIncludesServicesAndApprovalLabels(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	folder := h.createFolder("Backends")
	h.registerJob(folder) // two groups, two services, approval on prod

	lite := strings.Replace(string(fixture(t, "jobs/deploy-backend.yaml")), "job: deploy-backend", "job: deploy-lite", 1)
	if i, j := strings.Index(lite, "approval:"), strings.Index(lite, "notify:"); i < 0 || j < i {
		t.Fatal("fixture layout changed: no approval block before notify")
	} else {
		lite = lite[:i] + lite[j:]
	}
	h.src.put(jobsRepo, "j1", "jobs/lite.yaml", []byte(lite))
	h.registerJobAt(folder, "jobs/lite.yaml")

	h.src.put(jobsRepo, "j1", "jobs/broken.yaml", []byte("apiVersion: yumdrake/v1\nkind: Job\nbogus: true\n"))
	h.registerJobAt(folder, "jobs/broken.yaml")

	code, raw := h.doRaw("GET", "/api/v1/jobs", h.adminToken, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/jobs = %d", code)
	}
	body := string(raw)
	if got := strings.Count(body, `"approval_labels":[]`); got != 2 {
		t.Errorf(`"approval_labels":[] appears %d times, want 2 (no approval, never good): %s`, got, body)
	}
	if !strings.Contains(body, `"approval_labels":["prod"]`) {
		t.Errorf(`want "approval_labels":["prod"] for the approving job: %s`, body)
	}

	var list struct {
		Jobs []struct {
			Path           string   `json:"path"`
			Services       int      `json:"services"`
			ApprovalLabels []string `json:"approval_labels"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{jobPath: 2, "jobs/lite.yaml": 2, "jobs/broken.yaml": 0}
	if len(list.Jobs) != len(want) {
		t.Fatalf("jobs = %+v, want %d", list.Jobs, len(want))
	}
	for _, job := range list.Jobs {
		if job.Services != want[job.Path] {
			t.Errorf("%s services = %d, want %d", job.Path, job.Services, want[job.Path])
		}
	}
}

func TestInventorySourceRoundTrips(t *testing.T) {
	h := newHarness(t)

	empty := h.mustDo("GET", "/api/v1/admin/inventory-source", nil, http.StatusOK)
	for _, field := range []string{"repo", "branch", "path"} {
		if value, present := empty[field]; !present || value != "" {
			t.Errorf("%s with nothing stored = %#v, want the empty string", field, value)
		}
	}

	put := map[string]string{"repo": invRepo, "branch": "main", "path": invPath}
	h.mustDo("PUT", "/api/v1/admin/inventory-source", put, http.StatusOK)
	got := h.mustDo("GET", "/api/v1/admin/inventory-source", nil, http.StatusOK)
	for field, want := range put {
		if got[field] != want {
			t.Errorf("%s = %v, want %s", field, got[field], want)
		}
	}

	plain, _ := h.newToken(h.newUser("viewer").ID)
	if code, _ := h.doRaw("GET", "/api/v1/admin/inventory-source", plain, nil); code != http.StatusForbidden {
		t.Errorf("GET without manage_connections = %d, want 403", code)
	}
}

// Rows synced before migration 00005 have no text; the next sync at an
// unchanged head fills it from the same commit as the stored parsed form.
func TestSyncAtUnchangedHeadFillsMissingSource(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	id := int64(h.registerJob(h.createFolder("Backends"))["id"].(float64))
	ctx := context.Background()
	if _, err := h.pool.Exec(ctx, "UPDATE job_sources SET last_good_source = ''"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pool.Exec(ctx, "UPDATE inventory_snapshots SET sources = '{}'"); err != nil {
		t.Fatal(err)
	}

	job := h.mustDo("POST", fmt.Sprintf("/api/v1/jobs/%d/sync", id), nil, http.StatusOK)
	if want := string(fixture(t, "jobs/deploy-backend.yaml")); job["source"] != want {
		t.Errorf("job source after sync = %q, want the last good file text", job["source"])
	}
	h.mustDo("POST", "/api/v1/inventory/sync", nil, http.StatusOK)
	service := h.mustDo("GET", "/api/v1/inventory/services/orders", nil, http.StatusOK)
	if want := string(fixture(t, "services/orders.yaml")); service["source"] != want {
		t.Errorf("service source after sync = %q, want the active file text", service["source"])
	}
}

// The text is filled from the last good commit, never from a newer bad one.
func TestBackfillUsesTheLastGoodCommit(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	id := int64(h.registerJob(h.createFolder("Backends"))["id"].(float64))
	h.src.put(jobsRepo, "j2", jobPath, []byte("apiVersion: yumdrake/v1\nkind: Job\njob: deploy-backend\nbogus: true\n"))
	h.src.setHead(jobsRepo, "main", "j2")
	h.mustDo("POST", fmt.Sprintf("/api/v1/jobs/%d/sync", id), nil, http.StatusOK)
	if _, err := h.pool.Exec(context.Background(), "UPDATE job_sources SET last_good_source = ''"); err != nil {
		t.Fatal(err)
	}
	job := h.mustDo("POST", fmt.Sprintf("/api/v1/jobs/%d/sync", id), nil, http.StatusOK)
	if want := string(fixture(t, "jobs/deploy-backend.yaml")); job["source"] != want {
		t.Errorf("job source = %q, want the text of the last good commit j1", job["source"])
	}
}

// The backfill is best effort: an unreadable old commit must not fail the
// sync or record a sync error, and the fill is attempted once per process.
func TestBackfillFailureDoesNotBreakSync(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	id := int64(h.registerJob(h.createFolder("Backends"))["id"].(float64))
	ctx := context.Background()
	for _, stmt := range []string{"UPDATE job_sources SET last_good_source = ''", "UPDATE inventory_snapshots SET sources = '{}'"} {
		if _, err := h.pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	// GitHub no longer serves the old commits' files.
	h.src.mu.Lock()
	saved := h.src.files
	h.src.files = map[string][]byte{}
	h.src.mu.Unlock()

	job := h.mustDo("POST", fmt.Sprintf("/api/v1/jobs/%d/sync", id), nil, http.StatusOK)
	if job["source"] != "" || job["sync_error"] != "" {
		t.Errorf("job = source %q, sync_error %q; want an empty source and no sync error", job["source"], job["sync_error"])
	}
	inv := h.mustDo("POST", "/api/v1/inventory/sync", nil, http.StatusOK)
	if inv["sync_error"] != "" || inv["commit"] != "c1" {
		t.Errorf("inventory sync_error %q commit %v; want none and c1 kept", inv["sync_error"], inv["commit"])
	}

	// The files come back, but the one attempt per process is used up.
	h.src.mu.Lock()
	h.src.files = saved
	h.src.mu.Unlock()
	job = h.mustDo("POST", fmt.Sprintf("/api/v1/jobs/%d/sync", id), nil, http.StatusOK)
	if job["source"] != "" {
		t.Errorf("job source = %q, want it not re-read in the same process", job["source"])
	}
}

// A manage_jobs holder without administrator power may not move a job into
// a folder it can run in.
func TestManageJobsHolderCannotMoveAJob(t *testing.T) {
	f := newRunFixture(t)
	mine, err := store.CreateFolder(context.Background(), f.pool, "mine")
	if err != nil {
		t.Fatal(err)
	}
	holder := f.userWith("jobsholder", store.Grant{Action: "manage_jobs"}, store.Grant{Action: "run", FolderID: mine.ID})
	runPath := fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID)
	if code, _ := f.post(holder, runPath, selectionBody(prodEnvironment, true, "s1")); code != http.StatusForbidden {
		t.Fatalf("run another folder's job = %d, want 403 (control)", code)
	}
	jobPath := fmt.Sprintf("/api/v1/jobs/%d", f.jobID)
	if code, raw := f.doRaw("PATCH", jobPath, holder, map[string]any{"folder_id": mine.ID}); code != http.StatusForbidden {
		t.Fatalf("move by a non-admin = %d %s, want 403", code, raw)
	}
	var folder int64
	if err := f.pool.QueryRow(context.Background(), "SELECT folder_id FROM job_sources WHERE id = $1", f.jobID).Scan(&folder); err != nil || folder != f.folderID {
		t.Fatalf("folder after the refused move = %d (err %v), want %d", folder, err, f.folderID)
	}
	if code, _ := f.post(holder, runPath, selectionBody(prodEnvironment, true, "s1")); code != http.StatusForbidden {
		t.Errorf("run after the refused move = %d, want 403", code)
	}
	f.mustDo("PATCH", jobPath, map[string]any{"folder_id": mine.ID}, http.StatusOK) // an administrator may
}

func TestNonAdminRegistersOnlyProtectedBranches(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	folder := h.createFolder("Backends")
	holder, _ := h.newToken(func() int64 { u := h.newUser("holder"); h.grant(u.ID, "manage_jobs"); return u.ID }())
	register := func(token, branch string) (int, map[string]any) {
		code, raw := h.doRaw("POST", "/api/v1/jobs", token, map[string]any{
			"folder_id": folder, "repo": jobsRepo, "branch": branch, "path": jobPath})
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		return code, body
	}
	count := func() int {
		var n int
		if err := h.pool.QueryRow(context.Background(), "SELECT count(*) FROM job_sources").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	h.src.setHead(jobsRepo, "topic", "j1")

	if code, body := register(holder, "topic"); code != http.StatusBadRequest || !strings.Contains(errorMessage(body), "protect") {
		t.Fatalf("unprotected branch = %d %v, want 400 telling to protect it", code, body)
	}
	if count() != 0 {
		t.Fatal("a row was stored for an unprotected branch")
	}
	h.src.setProtected(jobsRepo, "main", true)
	if code, body := register(holder, "main"); code != http.StatusCreated {
		t.Fatalf("protected branch = %d %v, want 201", code, body)
	}
	if code, body := register(h.adminToken, "topic"); code != http.StatusCreated {
		t.Fatalf("admin on an unprotected branch = %d %v, want 201", code, body)
	}
}

func TestRegisterStoresNothingWhenGitHubFails(t *testing.T) {
	h := newHarness(t)
	h.pushJob("j1")
	folder := h.createFolder("Backends")
	u := h.newUser("holder")
	h.grant(u.ID, "manage_jobs")
	holder, _ := h.newToken(u.ID)
	h.src.setErr(errors.New("github unreachable"))
	code, raw := h.doRaw("POST", "/api/v1/jobs", holder, map[string]any{
		"folder_id": folder, "repo": jobsRepo, "branch": "main", "path": jobPath})
	if code == http.StatusCreated || code == http.StatusOK {
		t.Fatalf("register while GitHub fails = %d %s, want a failure", code, raw)
	}
	var n int
	if err := h.pool.QueryRow(context.Background(), "SELECT count(*) FROM job_sources").Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows stored = %d (err %v), want 0", n, err)
	}
}

func TestNonAdminRegisteringAMissingBranchIsToldSo(t *testing.T) {
	h := newHarness(t)
	folder := h.createFolder("Backends")
	u := h.newUser("holder")
	h.grant(u.ID, "manage_jobs")
	holder, _ := h.newToken(u.ID)
	register := func() (int, map[string]any) {
		code, raw := h.doRaw("POST", "/api/v1/jobs", holder, map[string]any{
			"folder_id": folder, "repo": jobsRepo, "branch": "gone", "path": jobPath})
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		return code, body
	}
	h.src.setBranchMissing(jobsRepo, "gone")
	if code, body := register(); code != http.StatusBadRequest || !strings.Contains(errorMessage(body), "not found") {
		t.Fatalf("missing branch = %d %v, want 400 saying the branch was not found", code, body)
	}
	// Control: any other GitHub failure stays 503.
	h.src.setErr(errors.New("github unreachable"))
	h.src.setBranchMissing(jobsRepo, "")
	if code, _ := register(); code != http.StatusServiceUnavailable {
		t.Fatalf("GitHub failure = %d, want 503", code)
	}
}
