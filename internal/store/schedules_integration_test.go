//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func newSchedule(fx runFixture, name string, next time.Time) Schedule {
	return Schedule{
		Name: name, JobSourceID: fx.sourceID, Environment: "prod-eu",
		Selection: []byte(`{"app":{"version":"1.2.3","services":["a"]}}`),
		Kind:      "weekly", Weekdays: []int{1, 3}, LocalTime: "20:00", Timezone: "Europe/Berlin",
		State: "active", OwnerID: fx.userID, NextFireAt: &next,
	}
}

func TestScheduleRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	next := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)

	created, err := CreateSchedule(ctx, pool, newSchedule(fx, "Nightly", next))
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	got, err := GetSchedule(ctx, pool, created.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.Name != "Nightly" || got.JobSourceID != fx.sourceID || got.Environment != "prod-eu" || got.Kind != "weekly" ||
		!reflect.DeepEqual(got.Weekdays, []int{1, 3}) || got.LocalTime != "20:00" || got.Timezone != "Europe/Berlin" ||
		got.State != "active" || got.PauseReason != "" || got.OwnerID != fx.userID || got.OwnerName != "Requester" ||
		got.NextFireAt == nil || !got.NextFireAt.Equal(next) || got.LastFiring != nil {
		t.Errorf("GetSchedule = %+v", got)
	}
	if string(got.Selection) == "" || got.CreatedAt.IsZero() {
		t.Errorf("selection or created_at missing: %+v", got)
	}

	// Update changes everything an edit may change and keeps the id.
	got.Name = "Renamed"
	got.Kind, got.Weekdays, got.LocalTime = "once", nil, ""
	once := next.Add(24 * time.Hour)
	got.OnceAt, got.NextFireAt = &once, &once
	got.OwnerID = fx.userID
	updated, err := UpdateSchedule(ctx, pool, got)
	if err != nil {
		t.Fatalf("UpdateSchedule: %v", err)
	}
	if updated.Name != "Renamed" || updated.Kind != "once" || len(updated.Weekdays) != 0 || updated.OnceAt == nil || !updated.OnceAt.Equal(once) {
		t.Errorf("UpdateSchedule = %+v", updated)
	}

	if err := SetScheduleState(ctx, pool, created.ID, "paused", "owner disabled"); err != nil {
		t.Fatalf("SetScheduleState: %v", err)
	}
	again, _ := GetSchedule(ctx, pool, created.ID)
	if again.State != "paused" || again.PauseReason != "owner disabled" {
		t.Errorf("after pause = %q %q", again.State, again.PauseReason)
	}

	if _, err := GetSchedule(ctx, pool, 999999); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetSchedule unknown = %v, want ErrNotFound", err)
	}
	if err := SetScheduleState(ctx, pool, 999999, "paused", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetScheduleState unknown = %v, want ErrNotFound", err)
	}
	bad := newSchedule(fx, "", next)
	if _, err := CreateSchedule(ctx, pool, bad); !errors.Is(err, ErrInvalid) {
		t.Errorf("CreateSchedule with an empty name = %v, want ErrInvalid", err)
	}
	bad = newSchedule(fx, "no days", next)
	bad.Weekdays = nil
	if _, err := CreateSchedule(ctx, pool, bad); !errors.Is(err, ErrInvalid) {
		t.Errorf("weekly with no weekday = %v, want ErrInvalid", err)
	}

	n, err := CountSchedulesOwnedBy(ctx, pool, fx.userID)
	if err != nil || n != 1 {
		t.Errorf("CountSchedulesOwnedBy = %d, %v; want 1", n, err)
	}
}

func TestListSchedulesFiltersAndCarriesTheLastFiring(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	other := secondFixture(t, pool, fx)
	next := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)
	a, _ := CreateSchedule(ctx, pool, newSchedule(fx, "a", next))
	b := newSchedule(other, "b", next)
	b.Environment = "dev-01"
	b.State = "paused"
	bCreated, err := CreateSchedule(ctx, pool, b)
	if err != nil {
		t.Fatalf("CreateSchedule b: %v", err)
	}
	if err := RecordFiring(ctx, pool, ScheduleFiring{ScheduleID: a.ID, DueAt: next, FiredAt: next, Outcome: "missed", Reason: "late"}); err != nil {
		t.Fatalf("RecordFiring: %v", err)
	}
	second := next.Add(time.Minute)
	if err := RecordFiring(ctx, pool, ScheduleFiring{ScheduleID: a.ID, DueAt: second, FiredAt: second, Outcome: "refused", Reason: "no run"}); err != nil {
		t.Fatalf("RecordFiring: %v", err)
	}

	all, err := ListSchedules(ctx, pool, ScheduleFilter{})
	if err != nil || len(all) != 2 {
		t.Fatalf("ListSchedules = %d, %v; want 2", len(all), err)
	}
	byID := map[int64]Schedule{}
	for _, s := range all {
		byID[s.ID] = s
	}
	if lf := byID[a.ID].LastFiring; lf == nil || lf.Outcome != "refused" || lf.Reason != "no run" {
		t.Errorf("last firing of a = %+v, want the refused one", lf)
	}
	if byID[bCreated.ID].LastFiring != nil {
		t.Errorf("b has a last firing: %+v", byID[bCreated.ID].LastFiring)
	}
	if byID[a.ID].OwnerName != "Requester" {
		t.Errorf("owner name = %q", byID[a.ID].OwnerName)
	}
	for name, f := range map[string]ScheduleFilter{
		"job":         {JobSourceID: other.sourceID},
		"environment": {Environment: "dev-01"},
		"owner":       {OwnerID: other.userID},
		"state":       {State: "paused"},
	} {
		got, err := ListSchedules(ctx, pool, f)
		if err != nil || len(got) != 1 || got[0].ID != bCreated.ID {
			t.Errorf("filter %s = %+v, %v; want only b", name, got, err)
		}
	}
	none, err := ListSchedules(ctx, pool, ScheduleFilter{State: "done"})
	if err != nil || none == nil || len(none) != 0 {
		t.Errorf("empty list = %#v, %v; want a non-nil empty slice", none, err)
	}

	firings, err := ListFirings(ctx, pool, a.ID, 50)
	if err != nil || len(firings) != 2 || firings[0].Outcome != "refused" {
		t.Errorf("ListFirings = %+v, %v; want newest first", firings, err)
	}
	if limited, _ := ListFirings(ctx, pool, a.ID, 1); len(limited) != 1 {
		t.Errorf("ListFirings limit 1 = %d", len(limited))
	}
	if empty, err := ListFirings(ctx, pool, bCreated.ID, 50); err != nil || empty == nil {
		t.Errorf("ListFirings of none = %#v, %v; want a non-nil empty slice", empty, err)
	}
}

func TestClaimDueSchedulesReturnsOnlyDueActiveRowsOldestFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	now := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)
	mk := func(name, state string, next *time.Time) Schedule {
		s := newSchedule(fx, name, now)
		s.State, s.NextFireAt = state, next
		created, err := CreateSchedule(ctx, pool, s)
		if err != nil {
			t.Fatalf("CreateSchedule %s: %v", name, err)
		}
		return created
	}
	older, newer := now.Add(-2*time.Hour), now.Add(-time.Hour)
	future := now.Add(time.Hour)
	second := mk("newer due", "active", &newer)
	first := mk("older due", "active", &older)
	mk("not yet", "active", &future)
	mk("paused", "paused", &older)
	mk("done", "done", nil)
	exact := mk("exactly now", "active", &now)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	got, err := ClaimDueSchedules(ctx, tx, now, 10)
	if err != nil {
		t.Fatalf("ClaimDueSchedules: %v", err)
	}
	var ids []int64
	for _, s := range got {
		ids = append(ids, s.ID)
	}
	if want := []int64{first.ID, second.ID, exact.ID}; !reflect.DeepEqual(ids, want) {
		t.Errorf("claimed %v, want %v", ids, want)
	}
	limited, _ := ClaimDueSchedules(ctx, tx, now, 1)
	if len(limited) != 1 || limited[0].ID != first.ID {
		t.Errorf("limit 1 claimed %+v", limited)
	}
	skipping, err := ClaimDueSchedulesExcept(ctx, tx, now, 1, []int64{first.ID})
	if err != nil || len(skipping) != 1 || skipping[0].ID != second.ID {
		t.Errorf("claiming but %d gave %+v (%v), want %d", first.ID, skipping, err, second.ID)
	}
}

func TestClaimDueSchedulesSkipsARowAnotherTransactionHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	now := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)
	due := now.Add(-time.Minute)
	created, err := CreateSchedule(ctx, pool, newSchedule(fx, "due", due))
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	held, err := ClaimDueSchedules(ctx, holder, now, 10)
	if err != nil || len(held) != 1 || held[0].ID != created.ID {
		t.Fatalf("first claim = %+v, %v", held, err)
	}
	other, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = other.Rollback(ctx) }()
	got, err := ClaimDueSchedules(ctx, other, now, 10)
	if err != nil || len(got) != 0 {
		t.Errorf("second claim while the first holds the row = %+v, %v; want nothing", got, err)
	}
}

func TestRecordFiringAndSetNextFire(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	due := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)
	s, _ := CreateSchedule(ctx, pool, newSchedule(fx, "w", due))
	run := fx.insert(t, pool, "resolving")

	if err := RecordFiring(ctx, pool, ScheduleFiring{ScheduleID: s.ID, DueAt: due, FiredAt: due.Add(time.Second), Outcome: "created", RunID: &run.ID}); err != nil {
		t.Fatalf("RecordFiring: %v", err)
	}
	if err := RecordFiring(ctx, pool, ScheduleFiring{ScheduleID: s.ID, DueAt: due, FiredAt: due, Outcome: "exploded"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown outcome = %v, want ErrInvalid", err)
	}
	next := due.Add(7 * 24 * time.Hour)
	if err := SetNextFire(ctx, pool, s.ID, &next, "active", &run.ID); err != nil {
		t.Fatalf("SetNextFire: %v", err)
	}
	got, _ := GetSchedule(ctx, pool, s.ID)
	if got.NextFireAt == nil || !got.NextFireAt.Equal(next) || got.LastRunID == nil || *got.LastRunID != run.ID || got.State != "active" {
		t.Errorf("after SetNextFire = %+v", got)
	}
	if got.LastFiring == nil || got.LastFiring.Outcome != "created" || got.LastFiring.RunID == nil || *got.LastFiring.RunID != run.ID {
		t.Errorf("last firing = %+v", got.LastFiring)
	}

	// A firing that created nothing keeps the last run id.
	if err := SetNextFire(ctx, pool, s.ID, nil, "done", nil); err != nil {
		t.Fatalf("SetNextFire done: %v", err)
	}
	got, _ = GetSchedule(ctx, pool, s.ID)
	if got.NextFireAt != nil || got.State != "done" || got.LastRunID == nil || *got.LastRunID != run.ID {
		t.Errorf("after done = %+v, want no next time, state done, last run kept", got)
	}
}

func TestPauseSchedulesOwnedByPausesOnlyTheirActiveSchedules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	other := secondFixture(t, pool, fx)
	next := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)
	mine, _ := CreateSchedule(ctx, pool, newSchedule(fx, "mine", next))
	paused := newSchedule(fx, "already paused", next)
	paused.State = "paused"
	paused, _ = CreateSchedule(ctx, pool, paused)
	theirs, _ := CreateSchedule(ctx, pool, newSchedule(other, "theirs", next))

	ids, err := PauseSchedulesOwnedBy(ctx, pool, fx.userID, "owner disabled")
	if err != nil {
		t.Fatalf("PauseSchedulesOwnedBy: %v", err)
	}
	if !reflect.DeepEqual(ids, []int64{mine.ID}) {
		t.Errorf("paused ids = %v, want only %d (the one that was active)", ids, mine.ID)
	}
	if got, _ := GetSchedule(ctx, pool, mine.ID); got.State != "paused" || got.PauseReason != "owner disabled" {
		t.Errorf("mine = %q %q", got.State, got.PauseReason)
	}
	if got, _ := GetSchedule(ctx, pool, paused.ID); got.PauseReason != "" {
		t.Errorf("an already paused schedule got reason %q", got.PauseReason)
	}
	if got, _ := GetSchedule(ctx, pool, theirs.ID); got.State != "active" {
		t.Errorf("someone else's schedule is %q", got.State)
	}
	none, err := PauseSchedulesOwnedBy(ctx, pool, other.userID+1000, "x")
	if err != nil || none == nil || len(none) != 0 {
		t.Errorf("no schedules = %#v, %v; want a non-nil empty slice", none, err)
	}
}

func TestDeleteScheduleRemovesFiringsAndKeepsTheRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	due := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)
	s, _ := CreateSchedule(ctx, pool, newSchedule(fx, "w", due))
	r := fx.run("resolving")
	r.Via, r.ScheduleID = "schedule", &s.ID
	run, err := InsertRun(ctx, pool, r, nil, nil)
	if err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	if run.ScheduleID == nil || *run.ScheduleID != s.ID {
		t.Fatalf("run.ScheduleID = %v, want %d", run.ScheduleID, s.ID)
	}
	if err := RecordFiring(ctx, pool, ScheduleFiring{ScheduleID: s.ID, DueAt: due, FiredAt: due, Outcome: "created", RunID: &run.ID}); err != nil {
		t.Fatalf("RecordFiring: %v", err)
	}
	if err := SetNextFire(ctx, pool, s.ID, &due, "active", &run.ID); err != nil {
		t.Fatalf("SetNextFire: %v", err)
	}

	if err := DeleteSchedule(ctx, pool, s.ID); err != nil {
		t.Fatalf("DeleteSchedule: %v", err)
	}
	if err := DeleteSchedule(ctx, pool, s.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete = %v, want ErrNotFound", err)
	}
	var firings int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM schedule_firings WHERE schedule_id = $1", s.ID).Scan(&firings); err != nil || firings != 0 {
		t.Errorf("firings left = %d, %v", firings, err)
	}
	got, err := GetRun(ctx, pool, run.ID)
	if err != nil {
		t.Fatalf("the run is gone: %v", err)
	}
	if got.ScheduleID != nil || got.Via != "schedule" {
		t.Errorf("run after delete: schedule_id=%v via=%q; want nil and schedule", got.ScheduleID, got.Via)
	}
}

func TestDeleteUserRefusesAnOwnerOfASchedule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	owner := newScheduleOwnerOnly(t, pool, fx)
	if err := DeleteUser(ctx, pool, owner); !errors.Is(err, ErrUserHasHistory) {
		t.Errorf("DeleteUser of a schedule owner = %v, want ErrUserHasHistory", err)
	}
}

// newScheduleOwnerOnly returns a user whose only history is a schedule.
func newScheduleOwnerOnly(t *testing.T, pool *pgxpool.Pool, fx runFixture) int64 {
	t.Helper()
	ctx := context.Background()
	user, err := CreateLocalUser(ctx, pool, "owner-only@example.com", "Owner", "local", "")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	s := newSchedule(fx, "owned", time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC))
	s.OwnerID = user.ID
	if _, err := CreateSchedule(ctx, pool, s); err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	return user.ID
}

// secondFixture is another user with another job source in the same folder.
func secondFixture(t *testing.T, pool *pgxpool.Pool, fx runFixture) runFixture {
	t.Helper()
	ctx := context.Background()
	user, err := CreateLocalUser(ctx, pool, fmt.Sprintf("second-%d@example.com", time.Now().UnixNano()), "Second", "local", "")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	source, err := CreateJobSource(ctx, pool, JobSource{FolderID: fx.folderID, Repo: "acme/jobs", Branch: "main", Path: "second.yaml"})
	if err != nil {
		t.Fatalf("CreateJobSource: %v", err)
	}
	return runFixture{userID: user.ID, folderID: fx.folderID, sourceID: source.ID, snapshotID: fx.snapshotID}
}

func TestLockAndCountSchedulesOwnedByCountsEveryState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	next := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)
	for _, name := range []string{"a", "b"} {
		if _, err := CreateSchedule(ctx, pool, newSchedule(fx, name, next)); err != nil {
			t.Fatalf("CreateSchedule: %v", err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	got, err := LockAndCountSchedulesOwnedBy(ctx, tx, fx.userID)
	if err != nil || got != 2 {
		t.Errorf("LockAndCountSchedulesOwnedBy = %d, %v, want 2", got, err)
	}
	if _, err := LockScheduleForUpdate(ctx, tx, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("LockScheduleForUpdate of an unknown id = %v, want ErrNotFound", err)
	}
}
