//go:build integration

package store

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// totalValue reads one metric_totals row straight from the table (0 when the
// row does not exist), so these tests do not depend on CounterTotals.
func totalValue(t *testing.T, pool *pgxpool.Pool, name, kind, state, environment string, le float64) float64 {
	t.Helper()
	var v float64
	err := pool.QueryRow(context.Background(),
		`SELECT coalesce(sum(value), 0) FROM metric_totals WHERE name = $1 AND kind = $2 AND state = $3 AND environment = $4 AND le = $5`,
		name, kind, state, environment, le).Scan(&v)
	if err != nil {
		t.Fatalf("read total %s: %v", name, err)
	}
	return v
}

// finishAfter starts a run at t0 and ends it in state after d.
func finishAfter(t *testing.T, pool *pgxpool.Pool, fx runFixture, d time.Duration, state string) Run {
	t.Helper()
	ctx := context.Background()
	run := fx.insert(t, pool, "queued")
	t0 := time.Now().UTC().Truncate(time.Second)
	if err := UpdateRunState(ctx, pool, run.ID, "running", "", t0); err != nil {
		t.Fatalf("start run: %v", err)
	}
	if err := UpdateRunState(ctx, pool, run.ID, state, "", t0.Add(d)); err != nil {
		t.Fatalf("finish run: %v", err)
	}
	return run
}

func TestRunFinishedAddsToTotalsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "queued")
	now := time.Now().UTC()

	if err := UpdateRunState(ctx, pool, run.ID, "running", "", now); err != nil {
		t.Fatal(err)
	}
	if got := totalValue(t, pool, TotalRunsFinished, "deploy", "running", "prod-eu", 0); got != 0 {
		t.Fatalf("moving to running added %v to runs_finished", got)
	}
	if err := UpdateRunState(ctx, pool, run.ID, "succeeded", "", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := totalValue(t, pool, TotalRunsFinished, "deploy", "succeeded", "prod-eu", 0); got != 1 {
		t.Fatalf("runs_finished = %v, want 1", got)
	}
	if err := UpdateRunState(ctx, pool, run.ID, "succeeded", "", now.Add(time.Minute)); !errors.Is(err, ErrRunFinal) {
		t.Fatalf("second finish = %v, want ErrRunFinal", err)
	}
	if got := totalValue(t, pool, TotalRunsFinished, "deploy", "succeeded", "prod-eu", 0); got != 1 {
		t.Fatalf("runs_finished after a refused second finish = %v, want 1", got)
	}
	if err := UpdateRunState(ctx, pool, run.ID+1_000_000, "failed", "", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown run = %v, want ErrNotFound", err)
	}
}

func TestRunDurationBucketAndSum(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	for _, seconds := range []float64{5, 10, 10.5, 20000} {
		finishAfter(t, pool, fx, time.Duration(seconds*float64(time.Second)), "succeeded")
	}
	// Ends without ever running: counted as finished, in no bucket.
	never := fx.insert(t, pool, "queued")
	if err := UpdateRunState(context.Background(), pool, never.ID, "cancelled", "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		le   float64
		want float64
	}{{10, 2}, {30, 1}, {math.Inf(1), 1}, {60, 0}} {
		if got := totalValue(t, pool, TotalRunDurationBucket, "deploy", "", "", c.le); got != c.want {
			t.Errorf("bucket le=%v = %v, want %v", c.le, got, c.want)
		}
	}
	if got := totalValue(t, pool, TotalRunDurationSum, "deploy", "", "", 0); got != 20025.5 {
		t.Errorf("duration sum = %v, want 20025.5", got)
	}
	var buckets float64
	if err := pool.QueryRow(context.Background(), `SELECT coalesce(sum(value), 0) FROM metric_totals WHERE name = $1`, TotalRunDurationBucket).Scan(&buckets); err != nil {
		t.Fatal(err)
	}
	if buckets != 4 {
		t.Errorf("bucket count = %v, want 4 (the run that never ran is in none)", buckets)
	}
	if got := totalValue(t, pool, TotalRunsFinished, "deploy", "cancelled", "prod-eu", 0); got != 1 {
		t.Errorf("runs_finished cancelled = %v, want 1", got)
	}
	if got := totalValue(t, pool, TotalRunsFinished, "deploy", "succeeded", "prod-eu", 0); got != 4 {
		t.Errorf("runs_finished succeeded = %v, want 4", got)
	}
}

func TestTotalsRollBackWithTheRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "queued")
	now := time.Now().UTC()
	if err := UpdateRunState(ctx, pool, run.ID, "running", "", now); err != nil {
		t.Fatal(err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := UpdateRunState(ctx, tx, run.ID, "failed", "", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM metric_totals`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("metric_totals has %d rows after a rollback, want 0", rows)
	}
	got, _ := GetRun(ctx, pool, run.ID)
	if got.State != "running" {
		t.Fatalf("run state after rollback = %q, want running", got.State)
	}
}

func TestConcurrentFinishesDoNotDeadlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	const n = 20
	runs := make([]Run, n)
	now := time.Now().UTC()
	for i := range runs {
		runs[i] = fx.insert(t, pool, "queued")
		if err := UpdateRunState(ctx, pool, runs[i].ID, "running", "", now); err != nil {
			t.Fatal(err)
		}
	}
	errs := make(chan error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range runs {
		wg.Add(1)
		go func(id int64, seconds int) {
			defer wg.Done()
			<-start
			tx, err := pool.Begin(ctx)
			if err != nil {
				errs <- err
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := UpdateRunState(ctx, tx, id, "succeeded", "", now.Add(time.Duration(seconds)*time.Second)); err != nil {
				errs <- err
				return
			}
			errs <- tx.Commit(ctx)
		}(runs[i].ID, 1+i*3)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a concurrent finish failed: %v", err)
		}
	}
	if got := totalValue(t, pool, TotalRunsFinished, "deploy", "succeeded", "prod-eu", 0); got != n {
		t.Fatalf("runs_finished = %v, want %d", got, n)
	}
	var buckets float64
	if err := pool.QueryRow(ctx, `SELECT sum(value) FROM metric_totals WHERE name = $1`, TotalRunDurationBucket).Scan(&buckets); err != nil {
		t.Fatal(err)
	}
	if buckets != n {
		t.Fatalf("bucket total = %v, want %d", buckets, n)
	}
}

func TestNotificationFailuresAddToTotals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	failures := func() float64 { return totalValue(t, pool, TotalNotificationFailures, "", "", "", 0) }

	// One message per run: a run's later messages wait for its earlier one.
	for i := 0; i < 2; i++ {
		run := fx.insert(t, pool, "planned")
		if err := EnqueueNotification(ctx, pool, notif(run.ID, "succeeded", now)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ClaimDueNotifications(ctx, pool, now, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("claim: %v, %d rows", err, len(got))
	}
	if err := MarkNotificationRetry(ctx, pool, got[0].ID, "again", now.Add(time.Minute), false); err != nil {
		t.Fatal(err)
	}
	if failures() != 0 {
		t.Fatalf("a retry that is not final added %v", failures())
	}
	if err := MarkNotificationRetry(ctx, pool, got[1].ID, "gave up", now, true); err != nil {
		t.Fatal(err)
	}
	if failures() != 1 {
		t.Fatalf("a given-up message gave %v, want 1", failures())
	}
	// A message that is no longer pending is ErrNotFound and adds nothing.
	if err := MarkNotificationRetry(ctx, pool, got[1].ID, "gave up", now, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second give-up = %v, want ErrNotFound", err)
	}
	if failures() != 1 {
		t.Fatalf("after a refused give-up the total is %v, want 1", failures())
	}

	// Three more pending messages, all expired at once.
	for i := 0; i < 3; i++ {
		other := fx.insert(t, pool, "planned")
		if err := EnqueueNotification(ctx, pool, notif(other.ID, "succeeded", now)); err != nil {
			t.Fatal(err)
		}
	}
	// The first message (retried, still pending) expires with the three new ones.
	n, err := ExpireStaleNotifications(ctx, pool, now.Add(time.Hour), now, "too old")
	if err != nil {
		t.Fatal(err)
	}
	if failures() != 1+float64(n) || n != 4 {
		t.Fatalf("expired %d, total = %v, want total 1+%d", n, failures(), n)
	}
	// Nothing left to expire: the total stays.
	before := failures()
	if n, err := ExpireStaleNotifications(ctx, pool, now.Add(time.Hour), now, "too old"); err != nil || n != 0 {
		t.Fatalf("second expiry = %d, %v", n, err)
	}
	if failures() != before {
		t.Fatalf("an expiry of nothing changed the total to %v", failures())
	}
}

func TestEventTotalsSurvivePruning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		if err := RecordEvent(ctx, pool, "aws_throttled", now.Add(-8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := RecordEvent(ctx, pool, "sync_failed", now.Add(-8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := RecordEvent(ctx, pool, "aws_throttled", now); err != nil {
			t.Fatal(err)
		}
	}
	eventCount := func(kind string) float64 {
		totals, err := CounterTotals(ctx, pool)
		if err != nil {
			t.Fatalf("CounterTotals: %v", err)
		}
		for _, m := range totals {
			if m.Name == TotalEvents && m.Kind == kind {
				return m.Value
			}
		}
		t.Fatalf("no events row for %s in %+v", kind, totals)
		return 0
	}
	if got := eventCount("aws_throttled"); got != 5 {
		t.Fatalf("before pruning = %v, want 5", got)
	}
	deleted, err := PruneEvents(ctx, pool, now.Add(-7*24*time.Hour))
	if err != nil || deleted != 4 {
		t.Fatalf("PruneEvents = %d, %v; want 4, nil", deleted, err)
	}
	if got := eventCount("aws_throttled"); got != 5 {
		t.Fatalf("after pruning = %v, want 5", got)
	}
	if got := eventCount("sync_failed"); got != 1 {
		t.Fatalf("sync_failed after pruning = %v, want 1", got)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM system_events WHERE kind = 'aws_throttled'`).Scan(&left); err != nil || left != 2 {
		t.Fatalf("rows left = %d, %v; want 2", left, err)
	}
	if got := totalValue(t, pool, TotalEventsPruned, "aws_throttled", "", "", 0); got != 3 {
		t.Fatalf("events_pruned = %v, want 3", got)
	}
	// A second prune with nothing to delete leaves the base alone.
	if deleted, err := PruneEvents(ctx, pool, now.Add(-7*24*time.Hour)); err != nil || deleted != 0 {
		t.Fatalf("second PruneEvents = %d, %v", deleted, err)
	}
	if got := eventCount("aws_throttled"); got != 5 {
		t.Fatalf("after a second prune = %v, want 5", got)
	}
}

func TestCounterTotalsListsEveryEventKindAtZero(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	totals, err := CounterTotals(context.Background(), pool)
	if err != nil {
		t.Fatalf("CounterTotals: %v", err)
	}
	if len(totals) != len(EventKinds) {
		t.Fatalf("got %d rows, want %d: %+v", len(totals), len(EventKinds), totals)
	}
	seen := map[string]bool{}
	for _, m := range totals {
		if m.Name != TotalEvents || m.Value != 0 || m.Kind == "" {
			t.Errorf("unexpected row %+v", m)
		}
		seen[m.Kind] = true
	}
	for _, kind := range EventKinds {
		if !seen[kind] {
			t.Errorf("no row for event kind %s", kind)
		}
	}
}

func TestCounterTotalsReturnsStoredRowsOrdered(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	finishAfter(t, pool, fx, 5*time.Second, "succeeded")
	finishAfter(t, pool, fx, 50*time.Second, "failed")
	totals, err := CounterTotals(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	want := []MetricTotal{
		{Name: TotalEvents, Kind: "aws_throttled"}, {Name: TotalEvents, Kind: "lease_expired"},
		{Name: TotalEvents, Kind: "log_persist_failed"}, {Name: TotalEvents, Kind: "sync_failed"},
		{Name: TotalRunDurationBucket, Kind: "deploy", LE: 10, Value: 1},
		{Name: TotalRunDurationBucket, Kind: "deploy", LE: 60, Value: 1},
		{Name: TotalRunDurationSum, Kind: "deploy", Value: 55},
		{Name: TotalRunsFinished, Kind: "deploy", State: "failed", Environment: "prod-eu", Value: 1},
		{Name: TotalRunsFinished, Kind: "deploy", State: "succeeded", Environment: "prod-eu", Value: 1},
	}
	if len(totals) != len(want) {
		t.Fatalf("got %d rows, want %d: %+v", len(totals), len(want), totals)
	}
	for i := range want {
		if totals[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, totals[i], want[i])
		}
	}
}

func TestTotalsSurviveDeletingTheJobSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	finishAfter(t, pool, fx, 5*time.Second, "succeeded")
	if _, err := DeleteJobSource(ctx, pool, fx.sourceID); err != nil {
		t.Fatalf("DeleteJobSource: %v", err)
	}
	var runs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM runs`).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("runs left = %d, %v; want 0", runs, err)
	}
	if got := totalValue(t, pool, TotalRunsFinished, "deploy", "succeeded", "prod-eu", 0); got != 1 {
		t.Fatalf("runs_finished after deleting the job source = %v, want 1", got)
	}
}

func TestRunnerRoleHasNoRightOnMetricTotals(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	has := func(role, privilege string) bool {
		var ok bool
		if err := pool.QueryRow(context.Background(), `SELECT has_table_privilege($1, 'public.metric_totals', $2)`, role, privilege).Scan(&ok); err != nil {
			t.Fatalf("has_table_privilege(%s, %s): %v", role, privilege, err)
		}
		return ok
	}
	for _, p := range []string{"SELECT", "INSERT", "UPDATE"} {
		if has("yumdrake_runner", p) {
			t.Errorf("runner role has %s on metric_totals", p)
		}
		if !has("yumdrake_orchestrator", p) {
			t.Errorf("orchestrator role lacks %s on metric_totals", p)
		}
	}
}
