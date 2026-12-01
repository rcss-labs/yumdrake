//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
	yumsync "github.com/rcss-labs/yumdrake/internal/sync"
)

// pushJobInFolder publishes the fixture job with its folder line replaced.
func (h *harness) pushJobInFolder(commit, folder string) {
	h.t.Helper()
	text := strings.Replace(string(fixture(h.t, "jobs/deploy-backend.yaml")), "folder: Backend", "folder: "+folder, 1)
	h.src.put(jobsRepo, commit, jobPath, []byte(text))
	h.src.setHead(jobsRepo, "main", commit)
}

// pollJobs runs the automatic sync loop's round once.
func (h *harness) pollJobs() {
	h.t.Helper()
	if err := h.deps.Engine.(*yumsync.Engine).SyncAll(context.Background()); err != nil {
		h.t.Fatalf("SyncAll: %v", err)
	}
}

// userWithGrant makes a user holding one grant of its own group and returns
// the user and a token.
func (h *harness) userWithGrant(label string, g store.Grant) (store.User, string) {
	h.t.Helper()
	ctx := context.Background()
	user := h.newUser(label)
	group, err := store.CreateGroup(ctx, h.pool, "g-"+uniqueEmail(h.t, label), false)
	if err != nil {
		h.t.Fatalf("CreateGroup: %v", err)
	}
	if err := store.SetManualMembership(ctx, h.pool, user.ID, group.ID, true); err != nil {
		h.t.Fatalf("SetManualMembership: %v", err)
	}
	g.GroupID = group.ID
	if _, err := store.CreateGrant(ctx, h.pool, g); err != nil {
		h.t.Fatalf("CreateGrant: %v", err)
	}
	token, _ := h.newToken(user.ID)
	return user, token
}

func TestAFileThatNamesAnotherFolderDoesNotMoveTheJobUntilSomeoneAcceptsIt(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	job := h.registerJob()
	id := int64(job["id"].(float64))
	if job["folder"] != "Backend" || job["pending_folder"] != "" {
		t.Fatalf("registered job = folder %v pending %v, want Backend and nothing pending", job["folder"], job["pending_folder"])
	}
	sandbox := h.createFolder("Sandbox")
	_, runnerToken := h.userWithGrant("sandbox-runner", store.Grant{Action: "run", FolderID: sandbox})
	runPath := fmt.Sprintf("/api/v1/jobs/%d/runs", id)
	runBody := map[string]any{"environment": "dev-02", "start": false, "selection": map[string]any{
		"backends": map[string]any{"version": "1.0", "services": map[string]string{"backend-api": ""}}}}

	// Whoever writes the file names Sandbox; the automatic sync applies the
	// rest of the file but leaves the job in Backend, with a notice.
	h.pushJobInFolder("j2", "Sandbox")
	h.pollJobs()
	got := h.mustDo("GET", fmt.Sprintf("/api/v1/jobs/%d", id), nil, http.StatusOK)
	if got["folder"] != "Backend" || got["pending_folder"] != "Sandbox" || got["commit"] != "j2" || got["runnable"] != true {
		t.Fatalf("job after the file named Sandbox = folder %v pending %v commit %v runnable %v; want Backend, Sandbox, j2, runnable",
			got["folder"], got["pending_folder"], got["commit"], got["runnable"])
	}
	if rec := h.send(sent{method: "POST", path: runPath, bearer: runnerToken, body: runBody}); rec.Code != http.StatusForbidden {
		t.Fatalf("a folder-only run grant on Sandbox started a run of a job still in Backend: %d", rec.Code)
	}

	// Someone who cannot manage jobs cannot accept the move.
	h.expect(h.send(sent{method: "POST", path: fmt.Sprintf("/api/v1/jobs/%d/sync", id), bearer: runnerToken}), http.StatusForbidden, "forbidden")

	// A person who may manage jobs in both folders presses Sync.
	_, managerToken := h.userWithGrant("manager", store.Grant{Action: "manage_jobs"})
	rec := h.send(sent{method: "POST", path: fmt.Sprintf("/api/v1/jobs/%d/sync", id), bearer: managerToken})
	h.expect(rec, http.StatusOK, "")
	moved := decodeObject(t, rec)
	move, _ := moved["folder_move"].(map[string]any)
	if moved["folder"] != "Sandbox" || moved["pending_folder"] != "" || move["status"] != "moved" {
		t.Fatalf("job after Sync = folder %v pending %v folder_move %v; want Sandbox, nothing pending, moved", moved["folder"], moved["pending_folder"], moved["folder_move"])
	}
	var actor string
	for _, e := range h.auditEntries() {
		if e.Action == "job.folder_change" {
			actor = e.Actor
		}
	}
	if actor == "" || actor == "system" {
		t.Fatalf("job.folder_change actor = %q, want the person who accepted the move", actor)
	}
	if rec := h.send(sent{method: "POST", path: runPath, bearer: runnerToken, body: runBody}); rec.Code == http.StatusForbidden {
		t.Fatalf("after the accepted move the Sandbox run grant should apply, got 403")
	}
}

func TestRegisteringAJobCreatesItsFolderAsTheCallerAndNeedsManageJobs(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	h.src.setProtected(jobsRepo, "main", true)
	body := map[string]any{"repo": jobsRepo, "branch": "main", "path": jobPath}

	// A person without manage_jobs is refused before anything is stored.
	_, runToken := h.userWithGrant("runner", store.Grant{Action: "run"})
	h.expect(h.send(sent{method: "POST", path: "/api/v1/jobs", bearer: runToken, body: body}), http.StatusForbidden, "forbidden")
	if n := h.jobSourceCount(); n != 0 {
		t.Fatalf("job sources after a refused registration = %d, want 0", n)
	}

	manager, managerToken := h.userWithGrant("manager", store.Grant{Action: "manage_jobs"})
	h.expect(h.send(sent{method: "POST", path: "/api/v1/jobs", bearer: managerToken, body: body}), http.StatusCreated, "")
	var createdBy string
	for _, e := range h.auditEntries() {
		if e.Action == "folder.create" {
			createdBy = e.Actor
		}
	}
	if createdBy != manager.Email {
		t.Fatalf("folder.create actor = %q, want the registering person %q", createdBy, manager.Email)
	}
}
