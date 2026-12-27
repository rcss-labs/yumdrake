//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// auditFixture seeds five entries and returns their ids, oldest first, with a token that may view the log.
func auditFixture(t *testing.T) (h *harness, token string, ids [5]int64) {
	h = newHarness(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, e := range []store.AuditEntry{
		{At: now.Add(-4 * time.Hour), Actor: "a@x", Action: "run.create", TargetType: "run", TargetID: "70"},
		{At: now.Add(-3 * time.Hour), Actor: "a@x", Action: "folder.create", TargetType: "folder", TargetID: "5"},
		{At: now.Add(-2 * time.Hour), Actor: "B@x", Action: "run.cancel", TargetType: "run", TargetID: "70"},
		{At: now.Add(-time.Hour), Actor: "c@x", Action: "user.update", TargetType: "user", TargetID: "100%_x"},
		{At: now, Actor: "c@x", Action: "login.failed"},
	} {
		if err := store.InsertAudit(ctx, h.pool, e); err != nil {
			t.Fatalf("InsertAudit: %v", err)
		}
	}
	rows, err := h.pool.Query(ctx, "SELECT id FROM audit_log ORDER BY id DESC LIMIT 5")
	if err != nil {
		t.Fatalf("read ids: %v", err)
	}
	defer rows.Close()
	for i := 4; rows.Next(); i-- {
		if err := rows.Scan(&ids[i]); err != nil {
			t.Fatalf("scan id: %v", err)
		}
	}
	auditor := h.newUser("auditor")
	h.grant(auditor.ID, "view_audit")
	token, _ = h.newToken(auditor.ID)
	return h, token, ids
}

func auditIDs(page map[string]any) string {
	var out []int64
	for _, raw := range page["entries"].([]any) {
		out = append(out, int64(raw.(map[string]any)["id"].(float64)))
	}
	return fmt.Sprint(out)
}

func TestAuditListFiltersSearchesAndTotals(t *testing.T) {
	h, token, id := auditFixture(t)
	get := func(query string) map[string]any {
		t.Helper()
		rec := h.send(sent{method: "GET", path: "/api/v1/admin/audit" + query, bearer: token})
		h.expect(rec, http.StatusOK, "")
		return decodeObject(t, rec)
	}
	want := func(query string, ids ...int64) map[string]any {
		t.Helper()
		page := get(query)
		if got := auditIDs(page); got != fmt.Sprint(ids) {
			t.Errorf("audit%s = %s, want %v", query, got, ids)
		}
		return page
	}
	want("?actor=a@x&actor=c@x", id[4], id[3], id[1], id[0])
	want("?target_type=run&target_type=user", id[3], id[2], id[0])
	want("?actor=c@x&target_type=run")
	// q is a case-insensitive substring over actor, action, target type and target id.
	want("?q=B@X", id[2])
	want("?q=CANCEL", id[2])
	want("?q=folder", id[1])
	want("?q=70", id[2], id[0])
	want("?q=%25_", id[3]) // % and _ are literal characters, not wildcards
	want("?q=nomatch")
	// total ignores paging, not filters.
	page := want("?limit=2", id[4], id[3])
	if page["total"] != float64(5) {
		t.Errorf("total = %v, want 5", page["total"])
	}
	if page := get("?target_type=run&limit=1"); page["total"] != float64(2) {
		t.Errorf("filtered total = %v, want 2", page["total"])
	}
	// Oldest first pages by after.
	page = want("?dir=asc&limit=2", id[0], id[1])
	if page["next_after"] != float64(id[1]) || page["next_before"] != nil {
		t.Errorf("asc page 1: next_after = %v next_before = %v, want %d and null", page["next_after"], page["next_before"], id[1])
	}
	page = want(fmt.Sprintf("?dir=asc&limit=2&after=%d", id[1]), id[2], id[3])
	if page["next_after"] != float64(id[3]) {
		t.Errorf("asc page 2: next_after = %v, want %d", page["next_after"], id[3])
	}
	page = want(fmt.Sprintf("?dir=asc&limit=2&after=%d", id[3]), id[4])
	if page["next_after"] != nil {
		t.Errorf("asc last page next_after = %v, want null", page["next_after"])
	}
	if page := get(""); page["next_after"] != nil {
		t.Errorf("desc next_after = %v, want null", page["next_after"])
	}
	for _, bad := range []string{"?dir=sideways", "?dir=asc&before=5", "?after=5", "?dir=asc&after=x", "?dir=asc&after=-1"} {
		h.expect(h.send(sent{method: "GET", path: "/api/v1/admin/audit" + bad, bearer: token}), http.StatusBadRequest, "invalid")
	}
}

func TestAuditFiltersListTheChoices(t *testing.T) {
	h, token, _ := auditFixture(t)
	rec := h.send(sent{method: "GET", path: "/api/v1/admin/audit/filters", bearer: token})
	h.expect(rec, http.StatusOK, "")
	got := decodeObject(t, rec)
	list := func(key string) string {
		var out []string
		for _, v := range got[key].([]any) {
			out = append(out, v.(string))
		}
		return fmt.Sprint(out)
	}
	if list("actors") != "[a@x B@x c@x]" || list("target_types") != "[folder run user]" {
		t.Errorf("filters = %v, want the actors and target types of the log, sorted, without the empty target type", got)
	}
	plain := h.newUser("plain")
	plainToken, _ := h.newToken(plain.ID)
	h.expect(h.send(sent{method: "GET", path: "/api/v1/admin/audit/filters", bearer: plainToken}), http.StatusForbidden, "")
}
