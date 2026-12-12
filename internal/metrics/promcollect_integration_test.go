//go:build integration

package metrics

import (
	"context"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// promFamily returns the family with the given name, failing the test when it is missing.
func promFamily(t *testing.T, families []Family, name string) Family {
	t.Helper()
	for _, f := range families {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("family %s is missing", name)
	return Family{}
}

// seriesValue returns the value of the series of f with exactly the given labels.
func seriesValue(t *testing.T, f Family, labels ...Label) float64 {
	t.Helper()
	for _, s := range f.Series {
		if slices.Equal(s.Labels, labels) {
			return s.Value
		}
	}
	t.Fatalf("%s has no series %v", f.Name, labels)
	return 0
}

func TestCollectPromOnAnEmptyDatabase(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	families, err := CollectProm(context.Background(), pool, time.Now().UTC(), "v1")
	if err != nil {
		t.Fatalf("CollectProm: %v", err)
	}
	if len(families) != 20 {
		t.Fatalf("got %d families, want 20", len(families))
	}
	for _, target := range []string{"s3", "cloudwatch", "webhook"} {
		for _, name := range []string{"yumdrake_audit_stream_pending", "yumdrake_audit_stream_lag_seconds"} {
			if got := seriesValue(t, promFamily(t, families, name), Label{"target", target}); got != 0 {
				t.Errorf("%s{target=%q} = %v, want 0 on an empty database", name, target, got)
			}
		}
	}
	if got := seriesValue(t, promFamily(t, families, "yumdrake_audit_chain_lag_seconds")); got != 0 {
		t.Errorf("yumdrake_audit_chain_lag_seconds = %v, want 0 on an empty database", got)
	}
	for _, name := range []string{"yumdrake_sync_age_seconds", "yumdrake_runs_finished_total"} {
		if got := promFamily(t, families, name); len(got.Series) != 0 {
			t.Errorf("%s has %d series, want none on an empty database", name, len(got.Series))
		}
	}
	if got := seriesValue(t, promFamily(t, families, "yumdrake_build_info"), Label{"version", "v1"}); got != 1 {
		t.Errorf("yumdrake_build_info = %v, want 1", got)
	}
	for _, name := range []string{"yumdrake_legs", "yumdrake_runs"} {
		for _, s := range promFamily(t, families, name).Series {
			if s.Value != 0 {
				t.Errorf("%s %v = %v, want 0", name, s.Labels, s.Value)
			}
		}
	}
	if n := len(promFamily(t, families, "yumdrake_legs").Series); n != 3 {
		t.Errorf("yumdrake_legs has %d series, want 3", n)
	}
	if n := len(promFamily(t, families, "yumdrake_runs").Series); n != 7 {
		t.Errorf("yumdrake_runs has %d series, want 7", n)
	}
	for _, name := range []string{
		"yumdrake_oldest_queued_leg_age_seconds", "yumdrake_runners_active", "yumdrake_runner_slots",
		"yumdrake_runner_slots_busy", "yumdrake_runner_utilization_ratio", "yumdrake_notifications_pending",
		"yumdrake_lease_expirations_total", "yumdrake_log_persistence_failures_total",
		"yumdrake_aws_throttles_total", "yumdrake_sync_failures_total", "yumdrake_notification_failures_total",
	} {
		if got := promFamily(t, families, name).Series; len(got) != 1 || got[0].Value != 0 {
			t.Errorf("%s = %v, want one series at 0", name, got)
		}
	}
	for _, kind := range []string{"deploy", "restore"} {
		h := histogramFor(t, promFamily(t, families, "yumdrake_run_duration_seconds"), Label{"kind", kind})
		if len(h.Counts) != 12 || slices.ContainsFunc(h.Counts, func(c uint64) bool { return c != 0 }) || h.Sum != 0 {
			t.Errorf("run duration %s = counts %v sum %v, want 12 zero counts and sum 0", kind, h.Counts, h.Sum)
		}
	}
	if err := WriteText(io.Discard, families); err != nil {
		t.Errorf("WriteText refused the result: %v", err)
	}
}

func histogramFor(t *testing.T, f Family, labels ...Label) Histogram {
	t.Helper()
	for _, h := range f.Histograms {
		if slices.Equal(h.Labels, labels) {
			return h
		}
	}
	t.Fatalf("%s has no histogram %v", f.Name, labels)
	return Histogram{}
}

func TestCollectProm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	f := newFixture(t, pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	ago := func(d time.Duration) *time.Time { return ptr(now.Add(-d)) }

	// The live run and its legs: two queued (the older 90 s old), one claimed, one running.
	live := f.run(t, "running", ago(5*time.Second), nil)
	f.leg(t, live.ID, "queued", ago(90*time.Second))
	f.leg(t, live.ID, "queued", ago(10*time.Second))
	f.leg(t, live.ID, "claimed", ago(20*time.Second))
	f.leg(t, live.ID, "running", ago(30*time.Second))
	f.run(t, "waiting_approval", nil, nil)

	// Three runs finish through UpdateRunState: two succeeded in prod (durations 20 s and 400 s), one failed in staging (no start).
	finish := func(environment, state string, startedAgo time.Duration) {
		t.Helper()
		var started *time.Time
		if startedAgo > 0 {
			started = ago(startedAgo)
		}
		r := f.run(t, "running", started, nil)
		if _, err := pool.Exec(ctx, `UPDATE runs SET environment = $2 WHERE id = $1`, r.ID, environment); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateRunState(ctx, pool, r.ID, state, "", now); err != nil {
			t.Fatalf("UpdateRunState %s: %v", state, err)
		}
	}
	finish("prod", "succeeded", 20*time.Second)
	finish("prod", "succeeded", 400*time.Second)
	finish("staging", "failed", 0)

	for _, r := range []struct {
		id    string
		slots int
		busy  int
	}{{"a", 4, 2}, {"b", 4, 1}} {
		if err := store.UpsertRunner(ctx, pool, store.RunnerInfo{ID: r.id, Version: "v", Concurrency: r.slots, Busy: r.busy, StartedAt: now.Add(-time.Hour), LastSeenAt: now.Add(-10 * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	// A distinct count per event kind, so a family fed from the wrong kind is caught.
	for kind, count := range map[string]int{"lease_expired": 1, "log_persist_failed": 2, "aws_throttled": 3, "sync_failed": 4} {
		for range count {
			if err := store.RecordEvent(ctx, pool, kind, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Five notifications give up, through the store path that counts them.
	for i := range 5 {
		if err := store.EnqueueNotification(ctx, pool, store.Notification{RunID: live.ID, Kind: fmt.Sprintf("gave-up-%d", i), Channel: "#gave-up", Payload: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	var giveUpIDs []int64
	rows, err := pool.Query(ctx, `SELECT id FROM notifications WHERE kind LIKE 'gave-up-%'`)
	if err != nil {
		t.Fatal(err)
	}
	if giveUpIDs, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
		t.Fatal(err)
	}
	for _, id := range giveUpIDs {
		if err := store.MarkNotificationRetry(ctx, pool, id, "slack said no", now, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.EnqueueNotification(ctx, pool, store.Notification{RunID: live.ID, Kind: "started", Channel: "#deploys", Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE job_sources SET checked_at = $1 WHERE id = $2`, now.Add(-4000*time.Second), f.sourceID); err != nil {
		t.Fatal(err)
	}

	families, err := CollectProm(ctx, pool, now, "v1")
	if err != nil {
		t.Fatalf("CollectProm: %v", err)
	}
	gauge := func(name string, labels ...Label) float64 {
		t.Helper()
		return seriesValue(t, promFamily(t, families, name), labels...)
	}
	for name, want := range map[string]float64{
		"yumdrake_oldest_queued_leg_age_seconds":  90,
		"yumdrake_runners_active":                 2,
		"yumdrake_runner_slots":                   8,
		"yumdrake_runner_slots_busy":              3,
		"yumdrake_runner_utilization_ratio":       0.5, // 2 queued + 1 claimed + 1 running over 8 slots
		"yumdrake_notifications_pending":          1,
		"yumdrake_sync_age_seconds":               4000,
		"yumdrake_lease_expirations_total":        1,
		"yumdrake_log_persistence_failures_total": 2,
		"yumdrake_aws_throttles_total":            3,
		"yumdrake_sync_failures_total":            4,
		"yumdrake_notification_failures_total":    5,
	} {
		if got := gauge(name); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	for state, want := range map[string]float64{"queued": 2, "claimed": 1, "running": 1} {
		if got := gauge("yumdrake_legs", Label{"state", state}); got != want {
			t.Errorf("yumdrake_legs{state=%q} = %v, want %v", state, got, want)
		}
	}
	for state, want := range map[string]float64{"waiting_approval": 1, "running": 1, "queued": 0, "resolving": 0} {
		if got := gauge("yumdrake_runs", Label{"state", state}); got != want {
			t.Errorf("yumdrake_runs{state=%q} = %v, want %v", state, got, want)
		}
	}
	if got := gauge("yumdrake_runs_finished_total", Label{"kind", "deploy"}, Label{"state", "succeeded"}, Label{"environment", "prod"}); got != 2 {
		t.Errorf("runs_finished_total succeeded/prod = %v, want 2", got)
	}
	if got := gauge("yumdrake_runs_finished_total", Label{"kind", "deploy"}, Label{"state", "failed"}, Label{"environment", "staging"}); got != 1 {
		t.Errorf("runs_finished_total failed/staging = %v, want 1", got)
	}
	h := histogramFor(t, promFamily(t, families, "yumdrake_run_duration_seconds"), Label{"kind", "deploy"})
	if h.Counts[1] != 1 || h.Counts[5] != 1 || h.Sum != 420 {
		t.Errorf("deploy duration counts %v sum %v, want one run in the 30 s bucket, one in the 600 s bucket and sum 420", h.Counts, h.Sum)
	}
	if got := histogramFor(t, promFamily(t, families, "yumdrake_run_duration_seconds"), Label{"kind", "restore"}); got.Sum != 0 {
		t.Errorf("restore duration sum = %v, want 0", got.Sum)
	}
}

func TestCollectPromAuditStream(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }

	// An event committed 20 s ago that the sealer has not chained yet.
	if err := store.InsertAudit(ctx, pool, store.AuditEntry{At: ago(20 * time.Second), Action: "test.audit"}); err != nil {
		t.Fatalf("InsertAudit: %v", err)
	}
	// Two events waiting for s3, 30 s and 10 s old; one event already delivered to webhook.
	payload := []byte(`{"seq":1}`)
	for _, age := range []time.Duration{30 * time.Second, 10 * time.Second} {
		if err := store.EnqueueAuditDelivery(ctx, pool, "s3", payload, ago(age)); err != nil {
			t.Fatalf("EnqueueAuditDelivery s3: %v", err)
		}
	}
	if err := store.EnqueueAuditDelivery(ctx, pool, "webhook", payload, ago(5*time.Second)); err != nil {
		t.Fatalf("EnqueueAuditDelivery webhook: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE notifications SET state = 'sent', sent_at = $1 WHERE kind = 'audit:webhook'`, now); err != nil {
		t.Fatal(err)
	}

	families, err := CollectProm(ctx, pool, now, "v1")
	if err != nil {
		t.Fatalf("CollectProm: %v", err)
	}
	if got := seriesValue(t, promFamily(t, families, "yumdrake_audit_chain_lag_seconds")); got != 20 {
		t.Errorf("audit_chain_lag_seconds = %v, want 20", got)
	}
	pending := promFamily(t, families, "yumdrake_audit_stream_pending")
	lag := promFamily(t, families, "yumdrake_audit_stream_lag_seconds")
	for target, want := range map[string]struct{ pending, lag float64 }{
		"s3":         {2, 30},
		"cloudwatch": {0, 0},
		"webhook":    {0, 0},
	} {
		if got := seriesValue(t, pending, Label{"target", target}); got != want.pending {
			t.Errorf("audit_stream_pending{target=%q} = %v, want %v", target, got, want.pending)
		}
		if got := seriesValue(t, lag, Label{"target", target}); got != want.lag {
			t.Errorf("audit_stream_lag_seconds{target=%q} = %v, want %v", target, got, want.lag)
		}
	}
}

func TestCollectPromFollowsTheCatalogOrder(t *testing.T) {
	t.Parallel()
	families, err := CollectProm(context.Background(), newPool(t), time.Now().UTC(), "v1")
	if err != nil {
		t.Fatalf("CollectProm: %v", err)
	}
	if len(families) != len(PromCatalog) {
		t.Fatalf("got %d families, want %d", len(families), len(PromCatalog))
	}
	for i, def := range PromCatalog {
		got := families[i]
		if got.Name != def.Name || got.Help != def.Help || got.Kind != def.Kind {
			t.Errorf("family %d = %s %q %s, want %s %q %s", i, got.Name, got.Help, got.Kind, def.Name, def.Help, def.Kind)
		}
	}
}

func TestCollectPromCountersNeverGoDown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	f := newFixture(t, pool)
	now := time.Now().UTC().Truncate(time.Microsecond)

	r := f.run(t, "running", ptr(now.Add(-20*time.Second)), nil)
	if err := store.UpdateRunState(ctx, pool, r.ID, "succeeded", "", now); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordEvent(ctx, pool, "aws_throttled", now); err != nil {
		t.Fatal(err)
	}
	before, err := CollectProm(ctx, pool, now, "v1")
	if err != nil {
		t.Fatalf("CollectProm before: %v", err)
	}

	if _, err := store.PruneEvents(ctx, pool, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteJobSource(ctx, pool, f.sourceID); err != nil {
		t.Fatalf("DeleteJobSource: %v", err)
	}
	after, err := CollectProm(ctx, pool, now, "v1")
	if err != nil {
		t.Fatalf("CollectProm after: %v", err)
	}

	if got := seriesValue(t, promFamily(t, before, "yumdrake_aws_throttles_total")); got != 1 {
		t.Fatalf("aws_throttles_total before pruning = %v, want 1", got)
	}
	for _, old := range before {
		if old.Kind != PromCounter && old.Kind != PromHistogram {
			continue
		}
		cur := promFamily(t, after, old.Name)
		for _, s := range old.Series {
			if v := seriesValue(t, cur, s.Labels...); v < s.Value {
				t.Errorf("%s %v went from %v to %v", old.Name, s.Labels, s.Value, v)
			}
		}
		for _, h := range old.Histograms {
			grown := histogramFor(t, cur, h.Labels...)
			for i := range h.Counts {
				if grown.Counts[i] < h.Counts[i] {
					t.Errorf("%s %v bucket %d went from %d to %d", old.Name, h.Labels, i, h.Counts[i], grown.Counts[i])
				}
			}
			if grown.Sum < h.Sum {
				t.Errorf("%s %v sum went from %v to %v", old.Name, h.Labels, h.Sum, grown.Sum)
			}
		}
	}
	if got := seriesValue(t, promFamily(t, after, "yumdrake_aws_throttles_total")); got != 1 {
		t.Errorf("aws_throttles_total after pruning = %v, want 1", got)
	}
	if got := seriesValue(t, promFamily(t, after, "yumdrake_runs_finished_total"), Label{"kind", "deploy"}, Label{"state", "succeeded"}, Label{"environment", "prod-eu"}); got != 1 {
		t.Errorf("runs_finished_total after deleting the job = %v, want 1", got)
	}
}
