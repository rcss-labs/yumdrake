//go:build integration

package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func (h *harness) registeredJob() {
	h.t.Helper()
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	h.registerJob()
}

func TestChangeJobSourcePointsTheJobAtAnotherFile(t *testing.T) {
	h := newHarness(t)
	h.registeredJob()
	h.src.put(jobsRepo, "j1", "jobs/moved.yaml", fixture(t, "jobs/deploy-backend.yaml"))

	got := h.mustDo("PUT", "/api/v1/jobs/deploy-backend",
		map[string]any{"repo": jobsRepo, "branch": "main", "path": "jobs/moved.yaml"}, http.StatusOK)
	if got["path"] != "jobs/moved.yaml" || got["job_id"] != "deploy-backend" || got["runnable"] != true {
		t.Fatalf("after the change = path %v, job_id %v, runnable %v", got["path"], got["job_id"], got["runnable"])
	}
	if again := h.mustDo("GET", "/api/v1/jobs/deploy-backend", nil, http.StatusOK); again["path"] != "jobs/moved.yaml" {
		t.Errorf("GET after the change = %v", again["path"])
	}
	entries := h.auditEntries()
	if len(entries) == 0 || entries[0].Action != "job.source_change" {
		t.Fatalf("audit = %v, want a newest job.source_change entry", h.auditActions())
	}
	// The old place is free again.
	h.src.put(jobsRepo, "j1", jobPath, jobFileWithID(t, "second"))
	h.mustDo("POST", "/api/v1/jobs", map[string]any{"repo": jobsRepo, "branch": "main", "path": jobPath}, http.StatusCreated)
}

func TestChangeJobSourceToAFileWithAnotherIdRenamesTheJob(t *testing.T) {
	h := newHarness(t)
	h.registeredJob()
	h.src.put(jobsRepo, "j1", "jobs/v2.yaml", jobFileWithID(t, "deploy-backend-v2"))

	got := h.mustDo("PUT", "/api/v1/jobs/deploy-backend",
		map[string]any{"repo": jobsRepo, "branch": "main", "path": "jobs/v2.yaml"}, http.StatusOK)
	if got["job_id"] != "deploy-backend-v2" {
		t.Fatalf("job_id after the change = %v, want deploy-backend-v2", got["job_id"])
	}
	h.mustDo("GET", "/api/v1/jobs/deploy-backend-v2", nil, http.StatusOK)
	h.mustDo("GET", "/api/v1/jobs/deploy-backend", nil, http.StatusNotFound)
	if n := h.jobSourceCount(); n != 1 {
		t.Errorf("%d job sources, want the one renamed job", n)
	}
}

func TestChangeJobSourceRefusals(t *testing.T) {
	h := newHarness(t)
	h.registeredJob()
	h.src.put(jobsRepo, "j1", "jobs/other.yaml", jobFileWithID(t, "other"))
	h.registerJobAt("jobs/other.yaml")
	h.src.put(jobsRepo, "j1", "jobs/copy-of-other.yaml", jobFileWithID(t, "other"))
	h.src.put(jobsRepo, "j1", "jobs/no-id.yaml", []byte("apiVersion: yumdrake/v1\nkind: Job\ntitle: nameless\n"))

	for name, tc := range map[string]struct {
		body map[string]any
		want int
	}{
		"a repository that is not owner/name": {map[string]any{"repo": "nope", "branch": "main", "path": "jobs/x.yaml"}, http.StatusBadRequest},
		"no path":                             {map[string]any{"repo": jobsRepo, "branch": "main", "path": " "}, http.StatusBadRequest},
		"a file without a job id":             {map[string]any{"repo": jobsRepo, "branch": "main", "path": "jobs/no-id.yaml"}, http.StatusUnprocessableEntity},
		"the file of another job":             {map[string]any{"repo": jobsRepo, "branch": "main", "path": "jobs/other.yaml"}, http.StatusConflict},
		"a file with another job's id":        {map[string]any{"repo": jobsRepo, "branch": "main", "path": "jobs/copy-of-other.yaml"}, http.StatusConflict},
	} {
		if code, got := h.do("PUT", "/api/v1/jobs/deploy-backend", tc.body); code != tc.want || errorMessage(got) == "" {
			t.Errorf("%s: PUT = %d %v, want %d with a message", name, code, got, tc.want)
		}
	}
	if got := h.mustDo("GET", "/api/v1/jobs/deploy-backend", nil, http.StatusOK); got["path"] != jobPath {
		t.Errorf("a refused change moved the job to %v", got["path"])
	}
	h.mustDo("PUT", "/api/v1/jobs/no-such-job", map[string]any{"repo": jobsRepo, "branch": "main", "path": "jobs/moved.yaml"}, http.StatusNotFound)
}

func TestChangeAndDeleteJobNeedManageJobs(t *testing.T) {
	h := newHarness(t)
	h.registeredJob()
	user := h.newUser("viewer")
	token, _ := h.newToken(user.ID)
	body := map[string]any{"repo": jobsRepo, "branch": "main", "path": "jobs/moved.yaml"}

	if code, _ := h.doRaw("PUT", "/api/v1/jobs/deploy-backend", token, body); code != http.StatusForbidden {
		t.Errorf("PUT as a plain user = %d, want 403", code)
	}
	if code, _ := h.doRaw("DELETE", "/api/v1/jobs/deploy-backend", token, nil); code != http.StatusForbidden {
		t.Errorf("DELETE as a plain user = %d, want 403", code)
	}
	h.mustDo("GET", "/api/v1/jobs/deploy-backend", nil, http.StatusOK)
}

func TestDeleteJobRemovesItWithItsRunsAndFreesTheFile(t *testing.T) {
	h := newHarness(t)
	h.registeredJob()
	job, err := store.GetJobSourceByJobID(context.Background(), h.pool, "deploy-backend")
	if err != nil {
		t.Fatal(err)
	}
	run := h.insertRunOf(job, "running")

	// A run that has not ended blocks the delete.
	if code, got := h.do("DELETE", "/api/v1/jobs/deploy-backend", nil); code != http.StatusConflict || errorCode(t, got) != "conflict" {
		t.Fatalf("DELETE with a running run = %d %v, want 409 conflict", code, got)
	}
	h.mustDo("GET", "/api/v1/jobs/deploy-backend", nil, http.StatusOK)
	if _, err := h.pool.Exec(context.Background(), "UPDATE runs SET state = 'succeeded' WHERE id = $1", run); err != nil {
		t.Fatal(err)
	}

	if code, _ := h.doRaw("DELETE", "/api/v1/jobs/deploy-backend", h.adminToken, nil); code != http.StatusNoContent {
		t.Fatalf("DELETE = %d, want 204", code)
	}
	h.mustDo("GET", "/api/v1/jobs/deploy-backend", nil, http.StatusNotFound)
	if n := h.rowCount("SELECT count(*) FROM runs WHERE id = $1", run); n != 0 {
		t.Errorf("the job's run is still there")
	}
	entries := h.auditEntries()
	if len(entries) == 0 || entries[0].Action != "job.delete" {
		t.Fatalf("audit = %v, want a newest job.delete entry", h.auditActions())
	}
	h.mustDo("DELETE", "/api/v1/jobs/deploy-backend", nil, http.StatusNotFound)
	// The same file can be added again.
	h.registerJob()
}

// insertRunOf stores a run of the job in the given state and returns its id.
func (h *harness) insertRunOf(job store.JobSource, state string) int64 {
	h.t.Helper()
	ctx := context.Background()
	snapshot, ok, err := store.ActiveSnapshot(ctx, h.pool)
	if err != nil || !ok {
		h.t.Fatalf("ActiveSnapshot: %v, %v", ok, err)
	}
	user := h.newUser("requester")
	run, err := store.InsertRun(ctx, h.pool, store.Run{
		Kind: "deploy", JobSourceID: job.ID, JobID: job.JobID, JobSnapshot: []byte(`{}`), InventoryCommit: "c1", JobCommit: "j1",
		InventorySnapshotID: snapshot.ID, LockResources: []string{}, Environment: "dev-02", Label: "dev", AWSAccount: "111122223333",
		FolderID: job.FolderID, Selection: []byte(`{}`), State: state, RequestedBy: user.ID, Via: "web",
	}, nil, nil)
	if err != nil {
		h.t.Fatalf("InsertRun: %v", err)
	}
	return run.ID
}
