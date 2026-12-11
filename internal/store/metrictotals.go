package store

import (
	"context"
	"fmt"
)

// Names of the rows in metric_totals (and of CounterTotals' answer).
const (
	TotalRunsFinished         = "runs_finished"
	TotalRunDurationBucket    = "run_duration_bucket"
	TotalRunDurationSum       = "run_duration_sum"
	TotalEvents               = "events"        // only in CounterTotals' answer
	TotalEventsPruned         = "events_pruned" // only in the table
	TotalNotificationFailures = "notification_failures"
)

// RunDurationBuckets are the histogram's upper bounds in seconds; +Inf follows.
var RunDurationBuckets = []float64{10, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 14400}

// EventKinds are the kinds of system_events, in the order they are reported.
var EventKinds = []string{"lease_expired", "log_persist_failed", "aws_throttled", "sync_failed"}

// MetricTotal is one row of the cumulative counters.
type MetricTotal struct {
	Name, Kind, State, Environment string
	LE                             float64 // a bucket's upper bound; +Inf for the last
	Value                          float64
}

// CounterTotals returns every cumulative counter: the stored runs_finished,
// run_duration_bucket, run_duration_sum and notification_failures rows, and one
// TotalEvents row for each of EventKinds (all four, zero when none) holding the
// pruned base plus the live count of system_events. One statement, so the
// answer is a single snapshot even outside a transaction. Ordered by name,
// kind, state, environment, le.
func CounterTotals(ctx context.Context, db DBTX) ([]MetricTotal, error) {
	rows, err := db.Query(ctx,
		`SELECT name, kind, state, environment, le, value FROM (
			SELECT name, kind, state, environment, le, value FROM metric_totals
			WHERE name IN ($1, $2, $3, $4)
			UNION ALL
			SELECT $5, k.kind, '', '', 0::float8,
				coalesce(p.value, 0) + coalesce(c.n, 0)::float8
			FROM unnest($6::text[]) AS k(kind)
			LEFT JOIN metric_totals p ON p.name = $7 AND p.kind = k.kind AND p.state = '' AND p.environment = '' AND p.le = 0
			LEFT JOIN (SELECT kind, count(*) AS n FROM system_events GROUP BY kind) c ON c.kind = k.kind
		) t
		ORDER BY name COLLATE "C", kind COLLATE "C", state COLLATE "C", environment COLLATE "C", le`,
		TotalRunsFinished, TotalRunDurationBucket, TotalRunDurationSum, TotalNotificationFailures,
		TotalEvents, EventKinds, TotalEventsPruned)
	if err != nil {
		return nil, fmt.Errorf("counter totals: %w", mapError(err))
	}
	defer rows.Close()
	var totals []MetricTotal
	for rows.Next() {
		var m MetricTotal
		if err := rows.Scan(&m.Name, &m.Kind, &m.State, &m.Environment, &m.LE, &m.Value); err != nil {
			return nil, fmt.Errorf("counter totals: %w", mapError(err))
		}
		totals = append(totals, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("counter totals: %w", mapError(err))
	}
	return totals, nil
}
