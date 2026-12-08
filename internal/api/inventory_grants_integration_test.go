//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// grantedToken is a token for a new user who holds exactly the given actions.
func (h *harness) grantedToken(label string, actions ...string) string {
	h.t.Helper()
	user := h.newUser(label)
	for _, action := range actions {
		h.grant(user.ID, action)
	}
	token, _ := h.newToken(user.ID)
	return token
}

func (h *harness) getJSON(token, path string, want int) map[string]any {
	h.t.Helper()
	code, raw := h.doRaw("GET", path, token, nil)
	if code != want {
		h.t.Fatalf("GET %s = %d, want %d (body %s)", path, code, want, raw)
	}
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	return decoded
}

func TestInventoryIsReducedWithoutViewInventory(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	plain := h.grantedToken("noinventory")
	viewer := h.grantedToken("inventoryviewer", "view_inventory")
	manager := h.grantedToken("inventorymanager", "manage_inventory")

	reduced := h.getJSON(plain, "/api/v1/inventory", http.StatusOK)
	if envs, _ := reduced["environments"].([]any); len(envs) != 5 {
		t.Errorf("reduced environments = %v, want the 5 names the other pages need", reduced["environments"])
	}
	if accounts, _ := reduced["accounts"].([]any); len(accounts) == 0 {
		t.Errorf("reduced accounts = %v, want the accounts", reduced["accounts"])
	}
	if reduced["commit"] != "c1" {
		t.Errorf("reduced commit = %v, want c1", reduced["commit"])
	}
	if services, _ := reduced["services"].([]any); len(services) != 0 {
		t.Errorf("reduced services = %v, want none (blocks, vars and source are for view_inventory)", reduced["services"])
	}
	if reduced["source"] != "" {
		t.Errorf("reduced source = %q, want empty", reduced["source"])
	}
	if reduced["rejected"] != nil || reduced["sync_error"] != "" || reduced["activated_at"] != nil || reduced["checked_at"] != nil {
		t.Errorf("reduced inventory leaks sync detail: %v", reduced)
	}

	for name, token := range map[string]string{"view_inventory": viewer, "manage_inventory": manager, "admin": h.adminToken} {
		full := h.getJSON(token, "/api/v1/inventory", http.StatusOK)
		if services, _ := full["services"].([]any); len(services) != 2 {
			t.Errorf("%s: services = %v, want the 2 of the fixture", name, full["services"])
		}
		if full["source"] == "" {
			t.Errorf("%s: source is empty, want accounts.yaml", name)
		}
		if full["checked_at"] == nil {
			t.Errorf("%s: checked_at missing", name)
		}
	}
}

func TestServicePageHidesInventoryDetailWithoutViewInventory(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	plain := h.grantedToken("nopage")
	viewer := h.grantedToken("pageviewer", "view_inventory")

	page := h.getJSON(plain, "/api/v1/services/orders", http.StatusOK)
	service, _ := page["service"].(map[string]any)
	if service["name"] != "orders" || service["source"] != "" {
		t.Errorf("service without view_inventory = %v, want the name and no file text", service)
	}
	if blocks, _ := service["environments"].(map[string]any); len(blocks) != 0 {
		t.Errorf("service environments without view_inventory = %v, want none", blocks)
	}
	full := h.getJSON(viewer, "/api/v1/services/orders", http.StatusOK)
	service, _ = full["service"].(map[string]any)
	if blocks, _ := service["environments"].(map[string]any); len(blocks) == 0 || service["source"] == "" {
		t.Errorf("service with view_inventory = %v, want blocks and source", service)
	}
}

// The route table test only checks that a holder of the route's action is not
// refused; this one checks that the inventory routes answer such a holder, and
// refuse holders of neighbouring actions (view_inventory does not cover manage_inventory).
func TestInventoryRoutesAnswerTheirActionAndRefuseOthers(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	const detailPath, syncPath = "/api/v1/inventory/services/orders", "/api/v1/inventory/sync"
	for name, tc := range map[string]struct {
		method, path string
		actions      []string
		want         int
	}{
		"service detail without a grant":     {"GET", detailPath, nil, http.StatusForbidden},
		"service detail with other grants":   {"GET", detailPath, []string{"manage_connections", "view_secrets"}, http.StatusForbidden},
		"service detail with view_inventory": {"GET", detailPath, []string{"view_inventory"}, http.StatusOK},
		"sync without a grant":               {"POST", syncPath, nil, http.StatusForbidden},
		"sync with view_inventory":           {"POST", syncPath, []string{"view_inventory"}, http.StatusForbidden},
		"sync with manage_connections":       {"POST", syncPath, []string{"manage_connections"}, http.StatusForbidden},
		"sync with manage_inventory":         {"POST", syncPath, []string{"manage_inventory"}, http.StatusOK},
	} {
		rec := h.send(sent{method: tc.method, path: tc.path, bearer: h.grantedToken("invroute", tc.actions...)})
		if rec.Code != tc.want {
			t.Errorf("%s: %s, want %d", name, failure(rec), tc.want)
			continue
		}
		if tc.want == http.StatusOK && tc.method == "GET" && decodeObject(t, rec)["source"] == "" {
			t.Errorf("%s: source is empty, want the service file", name)
		}
	}
}

// view_inventory and manage_inventory are ordinary global actions: a manage_access
// holder may hand out what they hold (manage_inventory covers view_inventory),
// nothing more. The secrets actions are admin-only.
func TestDelegatingInventoryAndSecretsGrants(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	group, err := store.CreateGroup(ctx, h.pool, "delegation-target", false)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	delegate := h.grantedToken("delegate", "manage_access", "manage_inventory", "view_secrets")
	post := func(action string) int {
		rec := h.send(sent{method: "POST", path: "/api/v1/admin/grants", bearer: delegate,
			body: map[string]any{"group_id": group.ID, "action": action}})
		return rec.Code
	}
	if code := post("view_inventory"); code != http.StatusCreated {
		t.Errorf("grant view_inventory while holding manage_inventory: %d, want 201", code)
	}
	if code := post("manage_inventory"); code != http.StatusCreated {
		t.Errorf("grant manage_inventory while holding it: %d, want 201", code)
	}
	if code := post("view_secrets"); code != http.StatusForbidden {
		t.Errorf("grant view_secrets as a non-admin: %d, want 403", code)
	}
	other := h.grantedToken("delegateview", "manage_access", "view_inventory")
	rec := h.send(sent{method: "POST", path: "/api/v1/admin/grants", bearer: other,
		body: map[string]any{"group_id": group.ID, "action": "manage_inventory"}})
	if rec.Code != http.StatusForbidden {
		t.Errorf("grant manage_inventory while holding only view_inventory: %d, want 403", rec.Code)
	}
}
