//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestFolderListShowsParentPathAndJobCounts(t *testing.T) {
	f := newRunFixture(t)
	ctx := context.Background()
	backend, _ := store.CreateFolder(ctx, f.pool, "Backend")
	payments, _ := store.CreateFolderUnder(ctx, f.pool, "Payments", backend.ID)
	if _, err := store.CreateFolder(ctx, f.pool, "Empty"); err != nil {
		t.Fatal(err)
	}
	if err := store.MoveJobSource(ctx, f.pool, f.jobID, payments.ID); err != nil {
		t.Fatal(err)
	}
	list := f.mustDo("GET", "/api/v1/folders", nil, http.StatusOK)
	got := map[string]map[string]any{}
	for _, entry := range list["folders"].([]any) {
		m := entry.(map[string]any)
		got[m["name"].(string)] = m
	}
	if m := got["Payments"]; m["parent_id"] != float64(backend.ID) || !reflect.DeepEqual(m["path"], []any{"Backend", "Payments"}) || m["job_count_total"] != float64(1) {
		t.Errorf("Payments = %v, want parent Backend, path [Backend Payments], 1 job", m)
	}
	if m := got["Backend"]; m["parent_id"] != nil || m["job_count_total"] != float64(1) {
		t.Errorf("Backend = %v, want no parent and 1 job counted from below", m)
	}
	if m := got["Empty"]; m["job_count_total"] != float64(0) {
		t.Errorf("Empty = %v, want 0 jobs", m)
	}
}

func TestGrantOnAParentFolderLetsAPersonRunAJobInASubfolder(t *testing.T) {
	f := newRunFixture(t)
	ctx := context.Background()
	backend, _ := store.CreateFolder(ctx, f.pool, "Backend")
	payments, _ := store.CreateFolderUnder(ctx, f.pool, "Payments", backend.ID)
	sibling, _ := store.CreateFolder(ctx, f.pool, "Sibling")
	if err := store.MoveJobSource(ctx, f.pool, f.jobID, payments.ID); err != nil {
		t.Fatal(err)
	}
	runPath := fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID)
	parentHolder := f.userWith("parentrunner", store.Grant{Action: "run", FolderID: backend.ID})
	childHolder := f.userWith("childrunner", store.Grant{Action: "run", FolderID: payments.ID})
	siblingHolder := f.userWith("siblingrunner", store.Grant{Action: "run", FolderID: sibling.ID})

	if code, body := f.post(parentHolder, runPath, selectionBody(prodEnvironment, false, "s1")); code != http.StatusCreated {
		t.Errorf("run grant on Backend, job in Backend/Payments = %d %v, want 201", code, body)
	}
	if code, body := f.post(childHolder, runPath, selectionBody(prodEnvironment, false, "s1")); code != http.StatusCreated {
		t.Errorf("run grant on Backend/Payments, job in it = %d %v, want 201", code, body)
	}
	if code, _ := f.post(siblingHolder, runPath, selectionBody(prodEnvironment, false, "s1")); code != http.StatusForbidden {
		t.Errorf("run grant on a sibling folder = %d, want 403", code)
	}
	// A grant on the child does not reach a job in the parent.
	if err := store.MoveJobSource(ctx, f.pool, f.jobID, backend.ID); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.post(childHolder, runPath, selectionBody(prodEnvironment, false, "s1")); code != http.StatusForbidden {
		t.Errorf("run grant on Backend/Payments, job in Backend = %d, want 403", code)
	}
}
