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

func TestSyncMovesAJobWhenItsFolderChangesInTheFileAndReusesFoldersIgnoringCase(t *testing.T) {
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
	if h.job(id).FolderID != before || len(h.folderAudit()) != 3 {
		t.Fatalf("a case-only change moved the job or audited again: folder %d (was %d), audit %+v", h.job(id).FolderID, before, h.folderAudit())
	}

	// A different folder moves the job on the next sync; the old folders stay.
	h.pushJob(jobPath, "j3", withFolder(t, "Backend/Billing"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	if path := h.folderPathOf(h.job(id).FolderID); !reflect.DeepEqual(path, []string{"Backend", "Billing"}) {
		t.Fatalf("job folder path = %v, want [Backend Billing]", path)
	}
	if path := h.folderPathOf(before); !reflect.DeepEqual(path, []string{"Backend", "Payments"}) {
		t.Fatalf("the emptied folder = %v, want it kept", path)
	}
	got := h.folderAudit()
	last := got[len(got)-1]
	if len(got) != 5 || got[3].action != "folder.create" || got[3].detail["name"] != "Billing" ||
		last.action != "job.folder_change" || last.detail["from"] != "Backend/Payments" || last.detail["to"] != "Backend/Billing" {
		t.Fatalf("audit = %+v, want folder.create Billing then job.folder_change Backend/Payments -> Backend/Billing", got)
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
