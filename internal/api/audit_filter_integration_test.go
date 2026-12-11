//go:build integration

package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestAuditListQueryParameters(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, e := range []store.AuditEntry{
		{At: now.Add(-72 * time.Hour), Actor: "a@x", Action: "run.create", TargetType: "run", TargetID: "7"},
		{At: now.Add(-48 * time.Hour), Actor: "a@x", Action: "assistant.ask"},
		{At: now.Add(-48 * time.Hour), Actor: "a@x", Action: "assistant.read", TargetType: "run", TargetID: "7"},
		{At: now.Add(-time.Hour), Actor: "b@x", Action: "run.cancel", TargetType: "run", TargetID: "7"},
		{At: now, Actor: "b@x", Action: "assistant.read", TargetType: "run", TargetID: "9"},
	} {
		if err := store.InsertAudit(ctx, h.pool, e); err != nil {
			t.Fatalf("InsertAudit: %v", err)
		}
	}
	rows, err := h.pool.Query(ctx, "SELECT id FROM audit_log ORDER BY id")
	if err != nil {
		t.Fatalf("read ids: %v", err)
	}
	var all []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan id: %v", err)
		}
		all = append(all, id)
	}
	rows.Close()
	seeded := all[len(all)-5:]

	auditor := h.newUser("auditor")
	h.grant(auditor.ID, "view_audit")
	token, _ := h.newToken(auditor.ID)
	get := func(path string) map[string]any {
		t.Helper()
		rec := h.send(sent{method: "GET", path: path, bearer: token})
		h.expect(rec, http.StatusOK, "")
		return decodeObject(t, rec)
	}
	idsOf := func(page map[string]any) []float64 {
		var out []float64
		for _, raw := range page["entries"].([]any) {
			out = append(out, raw.(map[string]any)["id"].(float64))
		}
		return out
	}

	filtered := get("/api/v1/admin/audit?action=assistant.&actor=a@x")
	if got := idsOf(filtered); len(got) != 2 || got[0] != float64(seeded[2]) || got[1] != float64(seeded[1]) {
		t.Errorf("filtered ids = %v, want [%d %d]", got, seeded[2], seeded[1])
	}
	plain := get("/api/v1/admin/audit")
	if _, ok := plain["next_before"]; !ok || len(idsOf(plain)) != 5 {
		t.Errorf("unfiltered page = %v, want 5 entries and next_before", plain)
	}
	for _, q := range []string{"action=Run%20Create", "since=x"} {
		h.expect(h.send(sent{method: "GET", path: "/api/v1/admin/audit?" + q, bearer: token}), http.StatusBadRequest, "invalid")
	}
}
