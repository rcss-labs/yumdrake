//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func (h *harness) createFolderUnder(name string, parentID int64) map[string]any {
	h.t.Helper()
	return h.mustDo("POST", "/api/v1/folders", map[string]any{"name": name, "parent_id": parentID}, http.StatusCreated)
}

func TestCreateSubfolderListsParentAndPath(t *testing.T) {
	h := newHarness(t)
	backendID := h.createFolder("Backend")
	payments := h.createFolderUnder("Payments", backendID)
	if payments["parent_id"] != float64(backendID) || !reflect.DeepEqual(payments["path"], []any{"Backend", "Payments"}) {
		t.Fatalf("created subfolder = %v, want parent_id %d and path [Backend Payments]", payments, backendID)
	}
	h.createFolderUnder("Payments", h.createFolder("Frontend")) // the same name under another parent is fine

	list := h.mustDo("GET", "/api/v1/folders", nil, http.StatusOK)
	top := map[string]any{}
	for _, f := range list["folders"].([]any) {
		entry := f.(map[string]any)
		if entry["id"] == float64(backendID) {
			top = entry
		}
	}
	if parent, present := top["parent_id"]; !present || parent != nil || !reflect.DeepEqual(top["path"], []any{"Backend"}) {
		t.Errorf("top-level folder = %v, want parent_id null and path [Backend]", top)
	}

	if code, body := h.do("POST", "/api/v1/folders", map[string]any{"name": "payments", "parent_id": backendID}); code != http.StatusConflict {
		t.Errorf("duplicate under the same parent = %d %v, want 409", code, body)
	}
	if code, body := h.do("POST", "/api/v1/folders", map[string]any{"name": "x", "parent_id": 999999}); code != http.StatusBadRequest || errorCode(t, body) != "invalid" {
		t.Errorf("unknown parent = %d %v, want 400 invalid", code, body)
	}
	var withParent int
	for _, entry := range h.auditEntries() {
		if entry.Action == "folder.create" && strings.Contains(string(entry.Detail), `"parent_id"`) {
			withParent++
		}
	}
	if withParent != 2 {
		t.Errorf("folder.create audit entries naming a parent = %d, want 2 (the refused creates write none)", withParent)
	}
}

func TestSubfolderCreationNeedsManageJobsOnTheParent(t *testing.T) {
	f := newRunFixture(t)
	ctx := context.Background()
	backend, _ := store.CreateFolder(ctx, f.pool, "Backend")
	payments, _ := store.CreateFolderUnder(ctx, f.pool, "Payments", backend.ID)
	frontend, _ := store.CreateFolder(ctx, f.pool, "Frontend")
	manager := f.userWith("foldermanager", store.Grant{Action: "manage_jobs", FolderID: backend.ID})
	plain := f.userWith("noaccess")

	create := func(token, name string, parent int64) int {
		body := map[string]any{"name": name}
		if parent != 0 {
			body["parent_id"] = parent
		}
		code, _ := f.post(token, "/api/v1/folders", body)
		return code
	}
	if code := create(manager, "Billing", backend.ID); code != http.StatusCreated {
		t.Errorf("manage_jobs on Backend creating under Backend = %d, want 201", code)
	}
	if code := create(manager, "Cards", payments.ID); code != http.StatusCreated {
		t.Errorf("manage_jobs on Backend creating under Backend/Payments = %d, want 201 (inherited)", code)
	}
	if code := create(manager, "Billing", frontend.ID); code != http.StatusForbidden {
		t.Errorf("manage_jobs on Backend creating under a sibling = %d, want 403", code)
	}
	if code := create(manager, "TopLevel", 0); code != http.StatusForbidden {
		t.Errorf("folder-scoped manage_jobs creating a top-level folder = %d, want 403", code)
	}
	if code := create(plain, "Nope", backend.ID); code != http.StatusForbidden {
		t.Errorf("a user without manage_jobs creating a subfolder = %d, want 403", code)
	}
	if code := create(f.adminToken, "ByAdmin", frontend.ID); code != http.StatusCreated {
		t.Errorf("admin creating a subfolder = %d, want 201", code)
	}
}

func TestMoveFolderIsAdminOnlyAndAudited(t *testing.T) {
	f := newRunFixture(t)
	a := int64(f.createFolder("A"))
	b := int64(f.createFolderUnder("B", a)["id"].(float64))
	c := int64(f.createFolderUnder("C", b)["id"].(float64))
	path := func(id int64) string { return fmt.Sprintf("/api/v1/folders/%d", id) }

	holder := f.userWith("movemanager", store.Grant{Action: "manage_jobs"})
	if code, raw := f.doRaw("PATCH", path(c), holder, map[string]any{"parent_id": nil}); code != http.StatusForbidden {
		t.Fatalf("move by a manage_jobs holder = %d %s, want 403", code, raw)
	}

	moved := f.mustDo("PATCH", path(c), map[string]any{"parent_id": nil}, http.StatusOK)
	if moved["parent_id"] != nil || !reflect.DeepEqual(moved["path"], []any{"C"}) {
		t.Fatalf("moved folder = %v, want top-level with path [C]", moved)
	}
	f.mustDo("PATCH", path(c), map[string]any{"parent_id": a}, http.StatusOK)

	code, body := f.do("PATCH", path(a), map[string]any{"parent_id": c})
	if code != http.StatusBadRequest || errorCode(t, body) != "invalid" || errorMessage(body) != "a folder cannot be moved inside itself" {
		t.Errorf("move into a descendant = %d %v, want 400 invalid with the cycle message", code, body)
	}
	if code, body := f.do("PATCH", path(999999), map[string]any{"parent_id": nil}); code != http.StatusNotFound {
		t.Errorf("move an unknown folder = %d %v, want 404", code, body)
	}
	if code, body := f.do("PATCH", path(c), map[string]any{"parent_id": 999999}); code != http.StatusBadRequest {
		t.Errorf("move under an unknown parent = %d %v, want 400", code, body)
	}
	if code, body := f.do("PATCH", path(c), map[string]any{}); code != http.StatusBadRequest {
		t.Errorf("move without parent_id = %d %v, want 400", code, body)
	}

	moves := 0
	for _, action := range f.auditActions() {
		if action == "folder.move" {
			moves++
		}
	}
	if moves != 2 {
		t.Errorf("folder.move audit entries = %d, want 2 (the refused moves write none)", moves)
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
