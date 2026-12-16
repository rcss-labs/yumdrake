package metrics

import (
	"context"
	"fmt"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// Collect reads the values of one sample from the database, with the standard
// 60 second window. See CollectWindow.
//
// Counters cover the window (now-window, now]: a row at exactly now-window
// belongs to the previous sample, one at now to this one. The window is the
// emit interval, so every event lands in exactly one sample. Counters
// (ExpiredLeases, RunsFinished, RunsFailed, LogPersistenceFailures,
// AWSThrottles, NotificationFailures) and RunDuration therefore count what
// happened in one interval: with a 10s interval a CloudWatch Sum over a 60s
// period is still the count for those 60 seconds, but a Maximum or Average of
// it is not. The other metrics are gauges read at the time of the sample and
// do not depend on the window.
//
//   - QueueDepth, OldestQueuedLegAge (0 when nothing is queued)
//   - ActiveRunners: runners seen within store.RunnerGoneAfter
//   - RunnerUtilization: legs queued, claimed or running as a percentage of
//     the slots (concurrency) of those runners; above 100 when legs wait.
//     Runner scaling tracks it. With no live runner it is 100 while any leg
//     waits (so scaling adds one) and 0 otherwise.
//   - ExpiredLeases, LogPersistenceFailures, AWSThrottles: system events in the
//     window (AWSThrottles: throttling answers AWS gave this service or a runner)
//   - RunsFinished, RunsFailed (failed or partially_succeeded), and one
//     RunDuration sample per finished run that has a start time
//   - NotificationFailures: notifications given up in the window;
//     NotificationsPending: all that are pending now. Both leave out the audit
//     stream's rows (kind audit:<target>), which are not Slack or webhook messages.
//   - AuditChainLag: how long the oldest audit event not yet in the hash chain
//     has waited; 0 when none waits
//   - AuditStreamPending: audit deliveries pending, all targets together
//   - AuditStreamLag: how long the oldest pending audit delivery has waited,
//     the largest over the targets; 0 when none waits
//   - SyncAge: the age of the oldest "last check" among the inventory and the
//     job sources that have been checked at least once; absent when none has
//     (a source never checked is not counted, it has no last sync to age)
func Collect(ctx context.Context, db store.DBTX, now time.Time) ([]Sample, error) {
	return CollectWindow(ctx, db, now, Interval)
}

// CollectWindow is Collect with a counter window of the given length, which
// must be the emit interval. The list of metrics below is the same.
func CollectWindow(ctx context.Context, db store.DBTX, now time.Time, window time.Duration) ([]Sample, error) {
	since := now.Add(-window)
	var samples []Sample
	add := func(name string, value float64, unit string) {
		samples = append(samples, Sample{Name: name, Value: value, Unit: unit})
	}

	queued, oldest, err := store.QueueStats(ctx, db, now)
	if err != nil {
		return nil, fmt.Errorf("collect metrics: %w", err)
	}
	age := 0.0
	if oldest != nil {
		age = now.Sub(*oldest).Seconds()
	}
	add("QueueDepth", float64(queued), "Count")
	add("OldestQueuedLegAge", age, "Seconds")

	runners, err := store.ListRunners(ctx, db, now.Add(-store.RunnerGoneAfter))
	if err != nil {
		return nil, fmt.Errorf("collect metrics: %w", err)
	}
	add("ActiveRunners", float64(len(runners)), "Count")

	slots := 0
	for _, r := range runners {
		slots += r.Concurrency
	}
	var inFlight int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM legs WHERE state IN ('claimed', 'running')`).Scan(&inFlight); err != nil {
		return nil, fmt.Errorf("collect metrics: legs in flight: %w", err)
	}
	add("RunnerUtilization", utilization(queued+inFlight, slots), "Percent")

	expired, err := store.CountEvents(ctx, db, "lease_expired", since)
	if err != nil {
		return nil, fmt.Errorf("collect metrics: %w", err)
	}
	add("ExpiredLeases", float64(expired), "Count")

	var finished, failed int
	err = db.QueryRow(ctx,
		`SELECT count(*), count(*) FILTER (WHERE state IN ('failed', 'partially_succeeded'))
		 FROM runs WHERE finished_at > $1 AND finished_at <= $2`, since, now).Scan(&finished, &failed)
	if err != nil {
		return nil, fmt.Errorf("collect metrics: runs finished: %w", err)
	}
	add("RunsFinished", float64(finished), "Count")
	add("RunsFailed", float64(failed), "Count")

	durations, err := runDurations(ctx, db, since, now)
	if err != nil {
		return nil, err
	}
	for _, d := range durations {
		add("RunDuration", d, "Seconds")
	}

	var oldestSync *time.Time
	err = db.QueryRow(ctx,
		`SELECT min(checked_at) FROM (
			SELECT checked_at FROM inventory_status UNION ALL SELECT checked_at FROM job_sources
		 ) AS sources WHERE checked_at IS NOT NULL`).Scan(&oldestSync)
	if err != nil {
		return nil, fmt.Errorf("collect metrics: sync age: %w", err)
	}
	if oldestSync != nil {
		add("SyncAge", max(now.Sub(*oldestSync).Seconds(), 0), "Seconds")
	}

	persist, err := store.CountEvents(ctx, db, "log_persist_failed", since)
	if err != nil {
		return nil, fmt.Errorf("collect metrics: %w", err)
	}
	add("LogPersistenceFailures", float64(persist), "Count")

	throttles, err := store.CountEvents(ctx, db, "aws_throttled", since)
	if err != nil {
		return nil, fmt.Errorf("collect metrics: %w", err)
	}
	add("AWSThrottles", float64(throttles), "Count")

	var notificationFailures, pending int
	err = db.QueryRow(ctx,
		`SELECT count(*) FILTER (WHERE failed_at > $1 AND failed_at <= $2), count(*) FILTER (WHERE state = 'pending')
		 FROM notifications WHERE kind NOT LIKE 'audit:%'`, since, now).Scan(&notificationFailures, &pending)
	if err != nil {
		return nil, fmt.Errorf("collect metrics: notifications: %w", err)
	}
	add("NotificationFailures", float64(notificationFailures), "Count")
	add("NotificationsPending", float64(pending), "Count")

	chainLag, err := auditChainLag(ctx, db, now)
	if err != nil {
		return nil, fmt.Errorf("collect metrics: %w", err)
	}
	add("AuditChainLag", chainLag, "Seconds")
	var auditPending int
	var auditLag float64
	for _, target := range auditTargets {
		n, wait, err := auditStreamWait(ctx, db, now, target)
		if err != nil {
			return nil, fmt.Errorf("collect metrics: %w", err)
		}
		auditPending += n
		auditLag = max(auditLag, wait)
	}
	add("AuditStreamPending", float64(auditPending), "Count")
	add("AuditStreamLag", auditLag, "Seconds")
	return samples, nil
}

// auditTargets are the audit stream targets, in the order their Prometheus
// families list them. The names are the suffixes of the outbox kinds
// (store.KindAuditPrefix + name); internal/auditstream is not imported here.
var auditTargets = []string{"s3", "cloudwatch", "webhook"}

// auditChainLag is how long the oldest audit event not yet in the hash chain
// has waited; 0 when none waits.
func auditChainLag(ctx context.Context, db store.DBTX, now time.Time) (float64, error) {
	var oldest *time.Time
	err := db.QueryRow(ctx,
		`SELECT min(a.at) FROM audit_unsealed u JOIN audit_log a ON a.id = u.audit_id`).Scan(&oldest)
	if err != nil {
		return 0, fmt.Errorf("audit chain lag: %w", err)
	}
	if oldest == nil {
		return 0, nil
	}
	return max(now.Sub(*oldest).Seconds(), 0), nil
}

// auditStreamWait returns how many audit deliveries to target are pending and
// how long the oldest of them has waited (0 when none is pending).
func auditStreamWait(ctx context.Context, db store.DBTX, now time.Time, target string) (int, float64, error) {
	var pending int
	var oldest *time.Time
	err := db.QueryRow(ctx,
		`SELECT count(*), min(created_at) FROM notifications WHERE state = 'pending' AND kind = $1`,
		store.KindAuditPrefix+target).Scan(&pending, &oldest)
	if err != nil {
		return 0, 0, fmt.Errorf("audit stream %s: %w", target, err)
	}
	if oldest == nil {
		return pending, 0, nil
	}
	return pending, max(now.Sub(*oldest).Seconds(), 0), nil
}

// utilization is demand legs over slots as a percentage. Without slots any
// demand counts as 100 so that scaling starts a runner.
func utilization(demand, slots int) float64 {
	if slots <= 0 {
		if demand > 0 {
			return 100
		}
		return 0
	}
	return 100 * float64(demand) / float64(slots)
}

// runDurations returns finished_at - started_at in seconds of the runs that
// finished in (since, until] and have a start time, oldest finish first.
func runDurations(ctx context.Context, db store.DBTX, since, until time.Time) ([]float64, error) {
	rows, err := db.Query(ctx,
		`SELECT extract(epoch FROM finished_at - started_at)::float8 FROM runs
		 WHERE finished_at > $1 AND finished_at <= $2 AND started_at IS NOT NULL
		 ORDER BY finished_at, id`, since, until)
	if err != nil {
		return nil, fmt.Errorf("collect metrics: run durations: %w", err)
	}
	defer rows.Close()
	var out []float64
	for rows.Next() {
		var d float64
		if err := rows.Scan(&d); err != nil {
			return nil, fmt.Errorf("collect metrics: run durations: %w", err)
		}
		out = append(out, max(d, 0))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collect metrics: run durations: %w", err)
	}
	return out, nil
}
