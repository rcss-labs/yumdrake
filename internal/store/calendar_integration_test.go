//go:build integration

package store

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestFreezesBetweenKeepsTheOnesThatOverlap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	day := func(month time.Month, d, h int) time.Time {
		return time.Date(2026, month, d, h, 0, 0, 0, time.UTC)
	}
	mk := func(created, expires time.Time) Freeze {
		t.Helper()
		f, err := CreateFreeze(ctx, pool, Freeze{Environment: "prod-eu", Reason: "r", CreatedBy: fx.userID, CreatedAt: created, ExpiresAt: expires})
		if err != nil {
			t.Fatalf("CreateFreeze: %v", err)
		}
		return f
	}
	a := mk(day(12, 1, 0), day(12, 3, 0))
	b := mk(day(12, 10, 0), day(12, 12, 0))
	c := mk(day(11, 20, 0), day(11, 25, 0))
	if err := LiftFreeze(ctx, pool, b.ID, fx.userID, day(12, 10, 12)); err != nil {
		t.Fatalf("LiftFreeze: %v", err)
	}

	ids := func(from, to time.Time) []int64 {
		t.Helper()
		got, err := FreezesBetween(ctx, pool, from, to, 0)
		if err != nil {
			t.Fatalf("FreezesBetween(%v, %v): %v", from, to, err)
		}
		out := []int64{}
		for _, f := range got {
			out = append(out, f.ID)
		}
		return out
	}
	if got, want := ids(day(12, 2, 0), day(12, 11, 0)), []int64{a.ID, b.ID}; !reflect.DeepEqual(got, want) {
		t.Errorf("[12-02, 12-11): got %v, want %v", got, want)
	}
	if got := ids(day(12, 10, 13), day(12, 15, 0)); len(got) != 0 {
		t.Errorf("[12-10 13:00, 12-15): got %v, want none (B was lifted at 12:00)", got)
	}
	if got, want := ids(day(11, 24, 0), day(12, 2, 0)), []int64{c.ID, a.ID}; !reflect.DeepEqual(got, want) {
		t.Errorf("[11-24, 12-02): got %v, want %v", got, want)
	}
}

func TestListRunsUntilIsExclusive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	day := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	var runs []Run
	for _, hour := range []int{10, 11, 12} {
		created, err := InsertRun(ctx, pool, fx.run("succeeded"), nil, nil)
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		if _, err := pool.Exec(ctx, "UPDATE runs SET created_at = $2 WHERE id = $1",
			created.ID, day.Add(time.Duration(hour)*time.Hour)); err != nil {
			t.Fatalf("set created_at: %v", err)
		}
		runs = append(runs, created)
	}

	got := listIDs(t, pool, RunFilter{Since: day.Add(10 * time.Hour), Until: day.Add(12 * time.Hour)})
	want := []int64{runs[1].ID, runs[0].ID}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Since 10:00 Until 12:00: got %v, want %v", got, want)
	}
}
