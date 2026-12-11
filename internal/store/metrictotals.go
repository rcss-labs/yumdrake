package store

import (
	"context"
	"errors"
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

// CounterTotals returns every cumulative counter: the metric_totals rows plus
// the event counts. Not written yet.
func CounterTotals(ctx context.Context, db DBTX) ([]MetricTotal, error) {
	return nil, errors.New("store: CounterTotals is not written yet")
}
