//go:build integration

package sync

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func decodeAuditDetail(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var detail map[string]any
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatalf("audit detail %s: %v", raw, err)
	}
	return detail
}

type renameAudit struct {
	actor  string
	detail map[string]any
}

func (h *harness) renameAudit() []renameAudit {
	h.t.Helper()
	entries, err := store.ListAudit(context.Background(), h.pool, store.AuditFilter{Limit: 200})
	if err != nil {
		h.t.Fatal(err)
	}
	var out []renameAudit
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Action == "folder.rename" {
			out = append(out, renameAudit{entries[i].Actor, decodeAuditDetail(h.t, entries[i].Detail)})
		}
	}
	return out
}

func (h *harness) namesOf(ids ...int64) []string {
	h.t.Helper()
	var out []string
	for _, id := range ids {
		out = append(out, strings.Join(h.folderPathOf(id), "/"))
	}
	return out
}

func TestFolderTakesTheCapitalsOfItsJobFilesAtEveryLevel(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	id := h.addJob(jobPath)
	h.pushJob(jobPath, "j1", withFolder(t, "Backend/Payments"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	h.placeAs(id)
	job := h.job(id)
	payments := job.FolderID
	var backend int64
	folders, _ := store.ListFolders(context.Background(), h.pool)
	for _, f := range folders {
		if f.ID == payments {
			backend = f.ParentID
		}
	}
	grant, err := store.CreateGroup(context.Background(), h.pool, "ops", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateGrant(context.Background(), h.pool, store.Grant{GroupID: grant.ID, Action: "run", FolderID: payments}); err != nil {
		t.Fatal(err)
	}

	// Capitals of the nested level.
	h.pushJob(jobPath, "j2", withFolder(t, "Backend/PAYMENTS"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	if got := h.job(id); got.FolderID != payments || got.PendingFolder != "" || !got.Runnable {
		t.Fatalf("job after a capitals-only change: %+v", got)
	}
	if got, want := h.namesOf(payments), []string{"Backend/PAYMENTS"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("nested folder = %v, want %v", got, want)
	}
	// Capitals of the top level.
	h.pushJob(jobPath, "j3", withFolder(t, "BACKEND/PAYMENTS"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	if got, want := h.namesOf(backend, payments), []string{"BACKEND", "BACKEND/PAYMENTS"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("folders = %v, want %v", got, want)
	}
	if got := h.job(id).FolderID; got != payments {
		t.Fatalf("job folder id = %d, want the same %d", got, payments)
	}
	grants, err := store.ListGrants(context.Background(), h.pool)
	if err != nil || len(grants) != 1 || grants[0].FolderID != payments {
		t.Fatalf("grants = %+v, %v; want the one grant still on folder %d", grants, err, payments)
	}

	audit := h.renameAudit()
	if len(audit) != 2 {
		t.Fatalf("folder.rename entries = %+v, want 2", audit)
	}
	if a := audit[0]; a.actor != "system" || a.detail["from"] != "Payments" || a.detail["to"] != "PAYMENTS" || a.detail["path"] != "Backend/PAYMENTS" {
		t.Errorf("first rename audit = %+v", a)
	}
	if a := audit[1]; a.detail["from"] != "Backend" || a.detail["to"] != "BACKEND" || a.detail["path"] != "BACKEND" {
		t.Errorf("second rename audit = %+v", a)
	}

	// Nothing differs any more: another round writes and audits nothing.
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	if n := len(h.renameAudit()); n != 2 {
		t.Fatalf("audit after a quiet round has %d renames, want 2", n)
	}
}

// A name that is wrong from before this rule is fixed on the first round
// although no commit is new.
func TestExistingWrongFolderNameIsFixedWithoutANewCommit(t *testing.T) {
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
	folder := h.job(id).FolderID
	if _, err := h.pool.Exec(context.Background(), "UPDATE folders SET name = 'BACKend' WHERE id = $1", folder); err != nil {
		t.Fatal(err)
	}
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	if got := h.namesOf(folder); got[0] != "Backend" {
		t.Fatalf("folder = %v, want Backend", got)
	}
	if n := len(h.renameAudit()); n != 1 {
		t.Fatalf("folder.rename entries = %d, want 1", n)
	}
}

func TestSingleJobSyncAlsoAlignsFolderNames(t *testing.T) {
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
	h.pushJob(jobPath, "j2", withFolder(t, "BACKEND"))
	if err := h.engine.SyncJob(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := h.namesOf(h.job(id).FolderID); got[0] != "BACKEND" {
		t.Fatalf("folder = %v, want BACKEND", got)
	}
}

// Two jobs in one folder that spell it differently: the name does not flip
// whatever the order, both jobs warn, both stay runnable, and the folder is
// aligned once the files agree.
func TestFolderIsNotRenamedWhileJobFilesSpellItDifferently(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	first := h.addJob(jobPath)
	second := h.addJob(jobPath2)
	h.src.put(jobsRepo, "j1", jobPath, withFolder(t, "Backend"))
	h.src.put(jobsRepo, "j1", jobPath2, []byte(strings.Replace(string(withFolder(t, "Backend")), "job: deploy-backend", "job: other", 1)))
	h.src.setHead(jobsRepo, "main", "j1")
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	h.placeAs(first)
	h.placeAs(second)
	folder := h.job(first).FolderID
	if h.job(second).FolderID != folder {
		t.Fatal("both jobs should be in one folder")
	}

	h.src.put(jobsRepo, "j2", jobPath, withFolder(t, "BACKEND"))
	h.src.put(jobsRepo, "j2", jobPath2, []byte(strings.Replace(string(withFolder(t, "backend")), "job: deploy-backend", "job: other", 1)))
	h.src.setHead(jobsRepo, "main", "j2")
	for range 3 {
		if err := h.syncAll(); err != nil {
			t.Fatal(err)
		}
		if got := h.namesOf(folder); got[0] != "Backend" {
			t.Fatalf("folder = %v while the files disagree, want it unchanged", got)
		}
	}
	if n := len(h.renameAudit()); n != 0 {
		t.Fatalf("folder.rename entries = %d, want none", n)
	}
	folders, _ := store.ListFolders(context.Background(), h.pool)
	jobs, _ := store.ListJobSources(context.Background(), h.pool)
	conflicts, err := FolderNameConflicts(folders, jobs)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{first, second} {
		problems := conflicts[id]
		if len(problems) != 1 || !problems[0].Warning || problems[0].File != h.job(id).Path {
			t.Fatalf("job %d warnings = %+v, want one warning on its file", id, problems)
		}
		for _, want := range []string{`"BACKEND"`, `"backend"`, jobPath, jobPath2} {
			if !strings.Contains(problems[0].Message, want) {
				t.Errorf("warning %q does not mention %s", problems[0].Message, want)
			}
		}
		if got := h.job(id); !got.Runnable {
			t.Errorf("job %d is not runnable", id)
		}
	}

	// Both files agree: the folder follows them, the warning is gone.
	h.src.put(jobsRepo, "j3", jobPath, withFolder(t, "BACKEND"))
	h.src.put(jobsRepo, "j3", jobPath2, []byte(strings.Replace(string(withFolder(t, "BACKEND")), "job: deploy-backend", "job: other", 1)))
	h.src.setHead(jobsRepo, "main", "j3")
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	if got := h.namesOf(folder); got[0] != "BACKEND" {
		t.Fatalf("folder = %v, want BACKEND once the files agree", got)
	}
	folders, _ = store.ListFolders(context.Background(), h.pool)
	jobs, _ = store.ListJobSources(context.Background(), h.pool)
	if conflicts, _ := FolderNameConflicts(folders, jobs); len(conflicts) != 0 {
		t.Fatalf("conflicts after the files agree: %+v", conflicts)
	}
}

// A file whose job is not in the folder it names must not rename that folder.
func TestFileOfAJobThatIsNotInTheFolderDoesNotRenameIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	first := h.addJob(jobPath)
	second := h.addJob(jobPath2)
	other := func(folder string) []byte {
		return []byte(strings.Replace(string(withFolder(t, folder)), "job: deploy-backend", "job: other", 1))
	}
	h.src.put(jobsRepo, "j1", jobPath, withFolder(t, "Backend"))
	h.src.put(jobsRepo, "j1", jobPath2, other("Frontend"))
	h.src.setHead(jobsRepo, "main", "j1")
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	h.placeAs(first)
	h.placeAs(second)
	frontend := h.job(second).FolderID

	// The second job's file now names Backend (a pending move) in other letters,
	// and the first job's file spells it BACKEND.
	h.src.put(jobsRepo, "j2", jobPath, withFolder(t, "Backend"))
	h.src.put(jobsRepo, "j2", jobPath2, other("BACKEND"))
	h.src.setHead(jobsRepo, "main", "j2")
	for range 2 {
		if err := h.syncAll(); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.job(second); got.FolderID != frontend || got.PendingFolder != "BACKEND" {
		t.Fatalf("second job = folder %d pending %q, want pinned in %d with pending BACKEND", got.FolderID, got.PendingFolder, frontend)
	}
	if got := h.namesOf(h.job(first).FolderID, frontend); !reflect.DeepEqual(got, []string{"Backend", "Frontend"}) {
		t.Fatalf("folders = %v, want Backend and Frontend unchanged", got)
	}
	if n := len(h.renameAudit()); n != 0 {
		t.Fatalf("folder.rename entries = %d, want none", n)
	}
	folders, _ := store.ListFolders(context.Background(), h.pool)
	jobs, _ := store.ListJobSources(context.Background(), h.pool)
	if conflicts, _ := FolderNameConflicts(folders, jobs); len(conflicts) != 0 {
		t.Fatalf("a pending move must not count as a conflict: %+v", conflicts)
	}
}
