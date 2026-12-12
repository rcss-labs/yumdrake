//go:build integration

package store

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestRenameJobInFreezesListsTheNewIdOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	mk := func(jobs ...string) Freeze {
		f, err := CreateFreeze(ctx, pool, Freeze{Environment: "prod", Jobs: jobs, Reason: "r", CreatedBy: fx.userID, CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
		if err != nil {
			t.Fatalf("CreateFreeze(%v): %v", jobs, err)
		}
		return f
	}

	both := mk("old", "new")
	beforeOld := mk("a", "old")
	lifted := mk("old")
	if err := LiftFreeze(ctx, pool, lifted.ID, fx.userID, now); err != nil {
		t.Fatalf("LiftFreeze: %v", err)
	}

	ids, err := RenameJobInFreezes(ctx, pool, "old", "new", now)
	if err != nil {
		t.Fatalf("RenameJobInFreezes: %v", err)
	}
	if !slices.Equal(sortedIDs(ids), sortedIDs([]int64{both.ID, beforeOld.ID})) {
		t.Fatalf("changed freezes = %v, want %d and %d", ids, both.ID, beforeOld.ID)
	}

	for _, tc := range []struct {
		name string
		id   int64
		want []string
	}{
		{"already lists the new id", both.ID, []string{"new"}},
		{"keeps its other job", beforeOld.ID, []string{"a", "new"}},
		{"lifted freeze is untouched", lifted.ID, []string{"old"}},
	} {
		got, err := GetFreeze(ctx, pool, tc.id)
		if err != nil || !slices.Equal(got.Jobs, tc.want) {
			t.Errorf("%s: jobs = %v, %v; want %v", tc.name, got.Jobs, err, tc.want)
		}
	}
}

func sortedIDs(ids []int64) []int64 {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}
