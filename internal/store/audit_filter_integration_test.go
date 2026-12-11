//go:build integration

package store

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestListAuditFilters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := nanosecondNow()
	for _, e := range []AuditEntry{
		{At: now.Add(-72 * time.Hour), Actor: "a@x", Action: "run.create", TargetType: "run", TargetID: "7"},
		{At: now.Add(-48 * time.Hour), Actor: "a@x", Action: "assistant.ask"},
		{At: now.Add(-48 * time.Hour), Actor: "a@x", Action: "assistant.read", TargetType: "run", TargetID: "7"},
		{At: now.Add(-time.Hour), Actor: "b@x", Action: "run.cancel", TargetType: "run", TargetID: "7"},
		{At: now, Actor: "b@x", Action: "assistant.read", TargetType: "run", TargetID: "9"},
	} {
		if err := InsertAudit(ctx, pool, e); err != nil {
			t.Fatalf("InsertAudit: %v", err)
		}
	}
	rows, err := pool.Query(ctx, "SELECT id FROM audit_log ORDER BY id")
	if err != nil {
		t.Fatalf("read ids: %v", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan id: %v", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 5 {
		t.Fatalf("seeded %d entries, want 5", len(ids))
	}
	// entry maps the 1-based number of a seeded entry, oldest first, to its id.
	entry := func(n int) int64 { return ids[n-1] }
	idsOf := func(entries []AuditEntry) []int64 {
		out := make([]int64, 0, len(entries))
		for _, e := range entries {
			out = append(out, e.ID)
		}
		return out
	}

	cases := []struct {
		name   string
		filter AuditFilter
		want   []int
	}{
		{"action prefix", AuditFilter{Action: "assistant.", Limit: 10}, []int{5, 3, 2}},
		{"exact action", AuditFilter{Action: "assistant.read", Limit: 10}, []int{5, 3}},
		{"actor", AuditFilter{Actor: "b@x", Limit: 10}, []int{5, 4}},
		{"target", AuditFilter{TargetType: "run", TargetID: "7", Limit: 10}, []int{4, 3, 1}},
		{"since", AuditFilter{Since: now.Add(-36 * time.Hour), Limit: 10}, []int{5, 4}},
		{"no filter", AuditFilter{Limit: 10}, []int{5, 4, 3, 2, 1}},
	}
	for _, tc := range cases {
		entries, err := ListAudit(ctx, pool, tc.filter)
		if err != nil {
			t.Fatalf("%s: ListAudit: %v", tc.name, err)
		}
		want := make([]int64, 0, len(tc.want))
		for _, n := range tc.want {
			want = append(want, entry(n))
		}
		if !slices.Equal(idsOf(entries), want) {
			t.Errorf("%s: ids = %v, want %v", tc.name, idsOf(entries), want)
		}
	}

	first, err := ListAudit(ctx, pool, AuditFilter{Action: "assistant.", Actor: "a@x", Limit: 1})
	if err != nil || !slices.Equal(idsOf(first), []int64{entry(3)}) {
		t.Fatalf("first page = %v, %v; want [3]", idsOf(first), err)
	}
	next, err := ListAudit(ctx, pool, AuditFilter{Action: "assistant.", Actor: "a@x", Limit: 1, Before: entry(3)})
	if err != nil || !slices.Equal(idsOf(next), []int64{entry(2)}) {
		t.Fatalf("next page = %v, %v; want [2]", idsOf(next), err)
	}
}
