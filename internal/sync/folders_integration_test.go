//go:build integration

package sync

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// withFolder is the valid fixture job with its folder line replaced.
func withFolder(t *testing.T, folder string) []byte {
	t.Helper()
	return []byte(strings.Replace(string(fixture(t, "jobs/deploy-backend.yaml")), "folder: Backend", "folder: "+folder, 1))
}

type folderAudit struct {
	action string
	detail map[string]any
}

func (h *harness) folderAudit() []folderAudit {
	h.t.Helper()
	entries, err := store.ListAudit(context.Background(), h.pool, 0, 200)
	if err != nil {
		h.t.Fatalf("ListAudit: %v", err)
	}
	var out []folderAudit
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Action != "folder.create" && entries[i].Action != "job.folder_change" {
			continue
		}
		var detail map[string]any
		if err := json.Unmarshal(entries[i].Detail, &detail); err != nil {
			h.t.Fatalf("audit detail %s: %v", entries[i].Detail, err)
		}
		if entries[i].Actor != "system" {
			h.t.Errorf("audit actor = %q, want system (the sync made the change)", entries[i].Actor)
		}
		out = append(out, folderAudit{entries[i].Action, detail})
	}
	return out
}

func (h *harness) folderPathOf(id int64) []string {
	h.t.Helper()
	folders, err := store.ListFolders(context.Background(), h.pool)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, f := range folders {
		if f.ID == id {
			return f.Path
		}
	}
	return nil
}

func TestSyncCreatesTheFoldersOfAJobsPathAndSetsItsFolder(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	id := h.addJob(jobPath)
	h.pushJob(jobPath, "j1", withFolder(t, "Backend/Payments"))
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	if path := h.folderPathOf(h.job(id).FolderID); !reflect.DeepEqual(path, []string{"Backend", "Payments"}) {
		t.Fatalf("job folder path = %v, want [Backend Payments]", path)
	}
	got := h.folderAudit()
	if len(got) != 3 || got[0].action != "folder.create" || got[0].detail["name"] != "Backend" ||
		got[1].action != "folder.create" || got[1].detail["name"] != "Payments" || got[1].detail["path"] != "Backend/Payments" ||
		got[2].action != "job.folder_change" || got[2].detail["from"] != "" || got[2].detail["to"] != "Backend/Payments" {
		t.Fatalf("audit = %+v, want two folder.create then job.folder_change from \"\" to Backend/Payments", got)
	}
}

func TestSyncNeverMovesAPinnedJobAndKeepsCaseOnlyChangesQuiet(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	id := h.addJob(jobPath)
	h.pushJob(jobPath, "j1", withFolder(t, "Backend/Payments"))
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	before := h.job(id).FolderID

	// A new commit with the same folder in other letters changes nothing.
	h.pushJob(jobPath, "j2", withFolder(t, "backend/PAYMENTS"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	if got := h.job(id); got.FolderID != before || got.PendingFolder != "" || len(h.folderAudit()) != 3 {
		t.Fatalf("a case-only change moved the job, left a notice or audited again: %+v, audit %+v", got, h.folderAudit())
	}

	// A different folder does not move the job: it stays pinned, nothing is
	// created or audited, and the job notes what the file names.
	h.pushJob(jobPath, "j3", withFolder(t, "Backend/Billing"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	got := h.job(id)
	if got.FolderID != before || got.PendingFolder != "Backend/Billing" || !got.Runnable || got.LastGoodCommit != "j3" {
		t.Fatalf("job after the file named another folder = folder %d (was %d), pending %q, runnable %v, commit %q; want pinned, pending Backend/Billing, runnable, j3",
			got.FolderID, before, got.PendingFolder, got.Runnable, got.LastGoodCommit)
	}
	if n := len(h.folderAudit()); n != 3 {
		t.Fatalf("audit = %+v, want only the three entries of the first placement", h.folderAudit())
	}
	for _, f := range h.allFolderPaths() {
		if strings.HasSuffix(f, "Billing") {
			t.Fatalf("the folder the file names was created before anyone accepted the move: %v", h.allFolderPaths())
		}
	}

	// Naming the pinned folder again clears the notice.
	h.pushJob(jobPath, "j4", withFolder(t, "Backend/Payments"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	if got := h.job(id); got.PendingFolder != "" || got.FolderID != before {
		t.Fatalf("after the file named the pinned folder again: pending %q folder %d", got.PendingFolder, got.FolderID)
	}
}

func (h *harness) allFolderPaths() []string {
	h.t.Helper()
	folders, err := store.ListFolders(context.Background(), h.pool)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, f := range folders {
		out = append(out, strings.Join(f.Path, "/"))
	}
	return out
}

func TestAFolderOnlyRunGrantOnTheNamedFolderDoesNotReachAJobTheFileMoves(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	id := h.addJob(jobPath)
	h.pushJob(jobPath, "j1", withFolder(t, "Payments"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	sandbox, err := store.CreateFolder(context.Background(), h.pool, "Sandbox")
	if err != nil {
		t.Fatal(err)
	}
	user := auth.Principal{UserID: 7, Grants: []store.Grant{{Action: "run", FolderID: sandbox.ID}}}

	h.pushJob(jobPath, "j2", withFolder(t, "Sandbox"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	job := h.job(id)
	if user.Can(auth.Run, auth.Target{FolderID: job.FolderID}) {
		t.Fatalf("a folder-only run grant on Sandbox reaches the job after the file named Sandbox (job folder %d)", job.FolderID)
	}
	if job.FolderID == sandbox.ID || job.PendingFolder != "Sandbox" {
		t.Fatalf("job folder %d pending %q, want it still in Payments with Sandbox pending", job.FolderID, job.PendingFolder)
	}
}

func TestManualSyncMovesAPinnedJobOnlyForSomeoneWhoMayManageBothFolders(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	id := h.addJob(jobPath)
	h.pushJob(jobPath, "j1", withFolder(t, "Backend"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	pinned := h.job(id).FolderID
	h.pushJob(jobPath, "j2", withFolder(t, "Frontend"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	user, err := store.CreateLocalUser(ctx, h.pool, "mover@example.test", "mover", "local", "x")
	if err != nil {
		t.Fatal(err)
	}
	actor := auth.Principal{UserID: user.ID, Email: user.Email}

	// May manage jobs in the current folder only: the job stays, and the
	// outcome says why.
	onlyCurrent := MoveAcceptance{Actor: actor, MayMove: func(int64, int64) bool { return false }}
	outcome, err := h.engine.SyncJobAcceptingMove(ctx, id, onlyCurrent)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Moved || outcome.Pending != "Frontend" || outcome.Reason == "" {
		t.Fatalf("outcome = %+v, want pending Frontend with a reason", outcome)
	}
	if got := h.job(id); got.FolderID != pinned || got.PendingFolder != "Frontend" {
		t.Fatalf("job after a refused acceptance: folder %d pending %q", got.FolderID, got.PendingFolder)
	}

	// May manage jobs in both: the job moves, the folder is created, and the
	// audit names the person.
	var asked [2]int64
	both := MoveAcceptance{Actor: actor, MayMove: func(from, to int64) bool { asked = [2]int64{from, to}; return true }}
	outcome, err = h.engine.SyncJobAcceptingMove(ctx, id, both)
	if err != nil {
		t.Fatal(err)
	}
	got := h.job(id)
	if !outcome.Moved || got.PendingFolder != "" || got.FolderID == pinned || !reflect.DeepEqual(h.folderPathOf(got.FolderID), []string{"Frontend"}) {
		t.Fatalf("after an accepted move: outcome %+v, folder path %v, pending %q", outcome, h.folderPathOf(got.FolderID), got.PendingFolder)
	}
	if asked[0] != pinned {
		t.Fatalf("MayMove asked about from=%d, want the pinned folder %d", asked[0], pinned)
	}
	entries, err := store.ListAudit(ctx, h.pool, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range entries {
		if e.Action == "job.folder_change" && e.Actor == user.Email {
			found = true
		}
		if (e.Action == "job.folder_change" || e.Action == "folder.create") && e.Actor != "system" && e.Actor != user.Email {
			t.Errorf("unexpected actor %q on %s", e.Actor, e.Action)
		}
	}
	if !found {
		t.Fatalf("no job.folder_change audited with the accepting user as the actor: %+v", entries)
	}
}

func TestSyncKeepsTheFolderWhenTheNewCommitIsRejected(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	id := h.addJob(jobPath)
	h.pushJob(jobPath, "j1", withFolder(t, "Backend"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	before := h.job(id).FolderID
	h.pushJob(jobPath, "j2", []byte(strings.Replace(string(withFolder(t, "Elsewhere")), "job: deploy-backend", "job: Bad Id", 1)))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	if got := h.job(id).FolderID; got != before {
		t.Fatalf("folder after a rejected commit = %d, want %d", got, before)
	}
	for _, e := range h.folderAudit() {
		if e.detail["name"] == "Elsewhere" {
			t.Fatalf("a folder of a rejected commit was created: %+v", e)
		}
	}
}
