package metrics

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// legStates are the states the legs gauge reports, in order.
var legStates = []string{"queued", "claimed", "running"}

// runStates are the states of runs that have not finished, in the order of
// the runs check constraint; the runs gauge reports each of them.
var runStates = []string{"resolving", "planned", "waiting_approval", "queued", "running", "cancelling", "needs_reconciliation"}

// durationKinds are the kinds the run duration histogram always reports.
var durationKinds = []string{"deploy", "restore"}

// CollectProm reads the families of PromCatalog from the database, all in one
// read-only REPEATABLE READ transaction, so every value is from the same
// moment. It returns every family of the catalogue, in catalogue order; a
// family with no series is returned empty (WriteText leaves it out).
func CollectProm(ctx context.Context, pool *pgxpool.Pool, now time.Time, version string) ([]Family, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("collect prometheus metrics: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	families, err := readFamilies(ctx, tx, now, version)
	if err != nil {
		return nil, fmt.Errorf("collect prometheus metrics: %w", err)
	}
	return families, nil
}

// readFamilies computes the value of every family by name, then lays them out
// in catalogue order with the catalogue's help and kind.
func readFamilies(ctx context.Context, tx pgx.Tx, now time.Time, version string) ([]Family, error) {
	legs, err := countByState(ctx, tx, `SELECT state, count(*) FROM legs WHERE state = ANY($1) GROUP BY state`, legStates)
	if err != nil {
		return nil, fmt.Errorf("legs: %w", err)
	}
	runs, err := countByState(ctx, tx, `SELECT state, count(*) FROM runs WHERE state = ANY($1) GROUP BY state`, runStates)
	if err != nil {
		return nil, fmt.Errorf("runs: %w", err)
	}
	oldestAge, err := oldestQueuedAge(ctx, tx, now)
	if err != nil {
		return nil, err
	}
	runners, err := store.ListRunners(ctx, tx, now.Add(-store.RunnerGoneAfter))
	if err != nil {
		return nil, err
	}
	slots, busy := 0, 0
	for _, r := range runners {
		slots += r.Concurrency
		busy += r.Busy
	}
	pending, _, _, err := store.NotificationStats(ctx, tx)
	if err != nil {
		return nil, err
	}
	syncAge, hasSync, err := oldestSyncAge(ctx, tx, now)
	if err != nil {
		return nil, err
	}
	totals, err := store.CounterTotals(ctx, tx)
	if err != nil {
		return nil, err
	}

	values := map[string]Family{}
	set := func(name string, series []Series) { values[name] = Family{Series: series} }

	set("yumdrake_build_info", []Series{{Labels: []Label{{"version", version}}, Value: 1}})
	set("yumdrake_legs", labelledSeries("state", legStates, legs))
	set("yumdrake_oldest_queued_leg_age_seconds", singleSeries(oldestAge))
	set("yumdrake_runs", labelledSeries("state", runStates, runs))
	set("yumdrake_runners_active", singleSeries(float64(len(runners))))
	set("yumdrake_runner_slots", singleSeries(float64(slots)))
	set("yumdrake_runner_slots_busy", singleSeries(float64(busy)))
	demand := legs["queued"] + legs["claimed"] + legs["running"]
	set("yumdrake_runner_utilization_ratio", singleSeries(utilization(demand, slots)/100))
	set("yumdrake_notifications_pending", singleSeries(float64(pending)))
	if hasSync {
		set("yumdrake_sync_age_seconds", singleSeries(syncAge))
	} else {
		set("yumdrake_sync_age_seconds", nil)
	}

	events := map[string]float64{}
	var notificationFailures float64
	var finished []Series
	histograms := map[string]*Histogram{}
	for _, kind := range durationKinds {
		histograms[kind] = &Histogram{
			Labels: []Label{{"kind", kind}},
			Bounds: store.RunDurationBuckets,
			Counts: make([]uint64, len(store.RunDurationBuckets)+1),
		}
	}
	for _, m := range totals {
		switch m.Name {
		case store.TotalEvents:
			events[m.Kind] += m.Value
		case store.TotalNotificationFailures:
			notificationFailures += m.Value
		case store.TotalRunsFinished:
			finished = append(finished, Series{
				Labels: []Label{{"kind", m.Kind}, {"state", m.State}, {"environment", m.Environment}},
				Value:  m.Value,
			})
		case store.TotalRunDurationBucket:
			h, ok := histograms[m.Kind]
			if !ok {
				continue
			}
			idx, err := bucketIndex(m.LE)
			if err != nil {
				return nil, err
			}
			h.Counts[idx] += uint64(m.Value)
		case store.TotalRunDurationSum:
			if h, ok := histograms[m.Kind]; ok {
				h.Sum += m.Value
			}
		}
	}
	set("yumdrake_runs_finished_total", finished)
	durationFamily := make([]Histogram, 0, len(durationKinds))
	for _, kind := range durationKinds {
		durationFamily = append(durationFamily, *histograms[kind])
	}
	values["yumdrake_run_duration_seconds"] = Family{Histograms: durationFamily}
	set("yumdrake_lease_expirations_total", singleSeries(events["lease_expired"]))
	set("yumdrake_log_persistence_failures_total", singleSeries(events["log_persist_failed"]))
	set("yumdrake_aws_throttles_total", singleSeries(events["aws_throttled"]))
	set("yumdrake_sync_failures_total", singleSeries(events["sync_failed"]))
	set("yumdrake_notification_failures_total", singleSeries(notificationFailures))

	chainLag, err := auditChainLag(ctx, tx, now)
	if err != nil {
		return nil, err
	}
	set("yumdrake_audit_chain_lag_seconds", singleSeries(chainLag))
	var auditPending, auditLag []Series
	for _, target := range auditTargets {
		n, wait, err := auditStreamWait(ctx, tx, now, target)
		if err != nil {
			return nil, err
		}
		labels := []Label{{"target", target}}
		auditPending = append(auditPending, Series{Labels: labels, Value: float64(n)})
		auditLag = append(auditLag, Series{Labels: labels, Value: wait})
	}
	set("yumdrake_audit_stream_pending", auditPending)
	set("yumdrake_audit_stream_lag_seconds", auditLag)

	if len(values) != len(PromCatalog) {
		return nil, fmt.Errorf("%d families have values, want %d", len(values), len(PromCatalog))
	}
	out := make([]Family, 0, len(PromCatalog))
	for _, def := range PromCatalog {
		v, ok := values[def.Name]
		if !ok {
			return nil, fmt.Errorf("family %s has no value", def.Name)
		}
		out = append(out, Family{Name: def.Name, Help: def.Help, Kind: def.Kind, Series: v.Series, Histograms: v.Histograms})
	}
	return out, nil
}

func singleSeries(v float64) []Series {
	return []Series{{Value: v}}
}

// labelledSeries returns one series per value, in order, 0 for a value with no row.
func labelledSeries(label string, values []string, counts map[string]int) []Series {
	out := make([]Series, 0, len(values))
	for _, v := range values {
		out = append(out, Series{Labels: []Label{{label, v}}, Value: float64(counts[v])})
	}
	return out
}

// bucketIndex is the slot of a histogram bound: its position among the
// bounds, or the +Inf slot after the last one.
func bucketIndex(le float64) (int, error) {
	if math.IsInf(le, 1) {
		return len(store.RunDurationBuckets), nil
	}
	if i := slices.Index(store.RunDurationBuckets, le); i >= 0 {
		return i, nil
	}
	return 0, fmt.Errorf("run duration bucket %v is not one of the bounds", le)
}

// countByState returns the number of rows per state for the states listed.
func countByState(ctx context.Context, tx pgx.Tx, query string, states []string) (map[string]int, error) {
	rows, err := tx.Query(ctx, query, states)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int, len(states))
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return nil, err
		}
		out[state] = n
	}
	return out, rows.Err()
}

// oldestQueuedAge is how long the oldest queued leg has waited; 0 when none is queued.
func oldestQueuedAge(ctx context.Context, tx pgx.Tx, now time.Time) (float64, error) {
	_, oldest, err := store.QueueStats(ctx, tx, now)
	if err != nil {
		return 0, err
	}
	if oldest == nil {
		return 0, nil
	}
	return max(now.Sub(*oldest).Seconds(), 0), nil
}

// oldestSyncAge is the age of the oldest last check among the inventory and the
// job sources that have been checked; false when none has.
func oldestSyncAge(ctx context.Context, tx pgx.Tx, now time.Time) (float64, bool, error) {
	var oldest *time.Time
	err := tx.QueryRow(ctx,
		`SELECT min(checked_at) FROM (
			SELECT checked_at FROM inventory_status UNION ALL SELECT checked_at FROM job_sources
		 ) AS sources WHERE checked_at IS NOT NULL`).Scan(&oldest)
	if err != nil {
		return 0, false, fmt.Errorf("sync age: %w", err)
	}
	if oldest == nil {
		return 0, false, nil
	}
	return max(now.Sub(*oldest).Seconds(), 0), true, nil
}
