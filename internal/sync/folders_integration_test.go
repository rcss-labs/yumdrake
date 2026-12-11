//go:build integration

package sync

import (
	"context"
	"encoding/json"
	"fmt"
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
	actor  string
	detail map[string]any
}

func (h *harness) folderAudit() []folderAudit {
	h.t.Helper()
	entries, err := store.ListAudit(context.Background(), h.pool, store.AuditFilter{Limit: 200})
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
		out = append(out, folderAudit{entries[i].Action, entries[i].Actor, detail})
	}
	return out
}

// placeAs places a job that has no folder, as a person who may manage jobs in
// every folder and presses Sync; it returns that person's email.
func (h *harness) placeAs(id int64) string {
	h.t.Helper()
	ctx := context.Background()
	email := fmt.Sprintf("placer-%d@example.test", id)
	user, err := store.CreateLocalUser(ctx, h.pool, email, "placer", "local", "x")
	if err != nil {
		h.t.Fatal(err)
	}
	accept := MoveAcceptance{Actor: auth.Principal{UserID: user.ID, Email: user.Email}, MayMove: func(int64, int64) bool { return true }}
	if _, err := h.engine.SyncJobAcceptingMove(ctx, id, accept); err != nil {
		h.t.Fatalf("SyncJobAcceptingMove: %v", err)
	}
	return email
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

// A job with no folder is not placed by the automatic sync: the file is written
// by people who may not hold the permissions of the folder it names.
func TestSyncDoesNotPlaceAJobThatHasNoFolder(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	id := h.addJob(jobPath)
	h.pushJob(jobPath, "j1", withFolder(t, "Backend/Payments"))
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	got := h.job(id)
	if got.FolderID != 0 || got.PendingFolder != "Backend/Payments" || !got.Runnable || got.LastGoodCommit != "j1" {
		t.Fatalf("job after the automatic sync = folder %d, pending %q, runnable %v, commit %q; want no folder, pending Backend/Payments, runnable, j1",
			got.FolderID, got.PendingFolder, got.Runnable, got.LastGoodCommit)
	}
	if audit := h.folderAudit(); len(audit) != 0 || len(h.allFolderPaths()) != 0 {
		t.Fatalf("the automatic sync created folders or audited a placement: %+v, folders %v", audit, h.allFolderPaths())
	}
}

// A person who may manage jobs in every folder and presses Sync places it;
// the folders are created and audited as that person.
func TestManualSyncPlacesAJobThatHasNoFolderForSomeoneWhoMayManageJobsEverywhere(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	id := h.addJob(jobPath)
	h.pushJob(jobPath, "j1", withFolder(t, "Backend/Payments"))
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	ctx := context.Background()
	user, err := store.CreateLocalUser(ctx, h.pool, "placer@example.test", "placer", "local", "x")
	if err != nil {
		t.Fatal(err)
	}
	actor := auth.Principal{UserID: user.ID, Email: user.Email}

	// Not allowed everywhere: the job stays without a folder, with a reason.
	refused, err := h.engine.SyncJobAcceptingMove(ctx, id, MoveAcceptance{Actor: actor, MayMove: func(int64, int64) bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	if refused.Moved || refused.Pending != "Backend/Payments" || refused.Reason == "" || h.job(id).FolderID != 0 {
		t.Fatalf("refused acceptance = %+v, folder %d; want pending with a reason and no folder", refused, h.job(id).FolderID)
	}

	var asked [2]int64
	outcome, err := h.engine.SyncJobAcceptingMove(ctx, id, MoveAcceptance{Actor: actor, MayMove: func(from, to int64) bool { asked = [2]int64{from, to}; return true }})
	if err != nil {
		t.Fatal(err)
	}
	if !outcome.Moved || asked != [2]int64{0, 0} {
		t.Fatalf("outcome %+v, MayMove asked %v; want moved, asked about folder 0 and the top level", outcome, asked)
	}
	if got := h.job(id); got.PendingFolder != "" || !reflect.DeepEqual(h.folderPathOf(got.FolderID), []string{"Backend", "Payments"}) {
		t.Fatalf("after the accepted placement: folder path %v, pending %q", h.folderPathOf(got.FolderID), got.PendingFolder)
	}
	audit := h.folderAudit()
	if len(audit) != 3 || audit[0].action != "folder.create" || audit[1].action != "folder.create" ||
		audit[2].action != "job.folder_change" || audit[2].detail["from"] != "" || audit[2].detail["to"] != "Backend/Payments" {
		t.Fatalf("audit = %+v, want two folder.create then job.folder_change from \"\" to Backend/Payments", audit)
	}
	for _, entry := range audit {
		if entry.actor != user.Email {
			t.Errorf("%s audited as %q, want %q", entry.action, entry.actor, user.Email)
		}
	}
}

// The same attack the folder pin closes: a file that names a folder where
// someone holds only a folder grant must not hand them the job.
func TestAFolderOnlyRunGrantDoesNotReachAJobThatHadNoFolderWhenItsFileNamesTheFolder(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	id := h.addJob(jobPath)
	h.pushJob(jobPath, "j1", withFolder(t, "Payments")) // the job has no folder yet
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
	if job.FolderID != 0 || job.PendingFolder != "Sandbox" {
		t.Fatalf("job folder %d pending %q, want no folder with Sandbox pending", job.FolderID, job.PendingFolder)
	}
	if user.Can(auth.Run, auth.Target{FolderID: job.FolderID}) {
		t.Fatalf("a folder-only run grant on Sandbox reaches a job that has no folder")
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
	h.placeAs(id) // pin the job in the folder its file names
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
	h.placeAs(id) // pinned in Payments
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
	h.placeAs(id)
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
	entries, err := store.ListAudit(ctx, h.pool, store.AuditFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range entries {
		if e.Action == "job.folder_change" && e.Actor == user.Email {
			found = true
		}
		if (e.Action == "job.folder_change" || e.Action == "folder.create") && e.Actor != "system" && e.Actor != user.Email && !strings.HasPrefix(e.Actor, "placer-") {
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
	h.placeAs(id)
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
