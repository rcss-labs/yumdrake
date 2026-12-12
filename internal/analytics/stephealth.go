package analytics

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// periodStart is the start of a period of days whole UTC days ending on now's date.
func periodStart(now time.Time, days int) time.Time {
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return today.AddDate(0, 0, -(days - 1))
}

const maxFailingRuns = 50

// countedLegs is the shared CTE of both queries: the counted legs of the
// period, each with the leg of its next attempt. Parameters: $1 label (” for
// any), $2 period start, $3 now, $4 environment (” for any), $5 step type and
// $6 service (NULL for any) and $7 channel (” for any). The next attempt is the next counted leg of the
// same (job, environment, step name, use, service) in run order; it has no
// change when the two runs share job commit, inventory commit and inputs, and
// the legs share version.
const countedLegs = `WITH r AS (
		SELECT id, job_id, environment, label, job_commit, inventory_commit, inputs,
			coalesce(started_at, created_at) AS ts
		FROM runs
		WHERE kind IN ('deploy', 'restore')
			AND coalesce(started_at, created_at) >= $2 AND coalesce(started_at, created_at) <= $3
			AND ($1::text = '' OR label = $1)
			AND ($4::text = '' OR environment = $4)
			AND ($7::text = '' OR job_snapshot->>'slack_channel' = $7)
	), c AS (
		SELECT l.id AS leg_id, r.id AS run_id, r.job_id, r.environment, r.label, s.name AS step, s.use, l.service,
			l.state, l.try, l.failure_short, l.finished_at, l.failed_tries_ns, s.retry_wait_ns,
			round(extract(epoch FROM l.finished_at - l.started_at) * 1000000000)::bigint AS dur_ns,
			lead(r.id) OVER w AS next_run_id,
			lead(l.state) OVER w AS next_state,
			lead(round(extract(epoch FROM l.finished_at - l.started_at) * 1000000000)::bigint) OVER w AS next_dur_ns,
			lead(l.try) OVER w AS next_try,
			(lead(r.job_commit) OVER w = r.job_commit
				AND lead(r.inventory_commit) OVER w = r.inventory_commit
				AND lead(r.inputs) OVER w = r.inputs
				AND lead(l.version) OVER w = l.version) AS next_same
		FROM r
		JOIN legs l ON l.run_id = r.id
		JOIN run_steps s ON s.id = l.step_id
		WHERE l.kind = 'step' AND s.phase = 'run' AND s.use <> 'run-job'
			AND l.state IN ('succeeded', 'failed')
			AND ($5::text IS NULL OR s.use = $5)
			AND ($6::text IS NULL OR l.service = $6)
		WINDOW w AS (PARTITION BY r.job_id, r.environment, s.name, s.use, l.service ORDER BY r.ts, r.id, l.id)
	)`

// LoadStepHealth computes the step health report. The principal is not used
// to scope it, as on the overview: every signed-in person may view every run.
func LoadStepHealth(ctx context.Context, db store.DBTX, _ auth.Principal, f StepHealthFilter, now time.Time) (StepHealth, error) {
	if f.Days < 1 {
		return StepHealth{}, errors.New("step health: days must be at least 1")
	}
	now = now.UTC()
	from := periodStart(now, f.Days)
	out := StepHealth{From: from, To: now, Rows: []StepHealthRow{}}

	// retried_next: a failed leg whose next attempt had no change.
	const query = countedLegs + `, d AS (
		SELECT *,
			(state = 'failed' AND coalesce(next_same, false)) AS retried_next,
			(state = 'failed' AND coalesce(next_same, false) AND next_state = 'succeeded') AS passed_next,
			greatest(try, 1) AS attempts,
			greatest(try, 1) - 1 + (state = 'failed')::int AS failed_attempts
		FROM c
	), g AS (
		SELECT use, service,
			sum(attempts)::int AS attempts,
			sum(failed_attempts)::int AS failed_attempts,
			sum((try > 1)::int + retried_next::int)::int AS retried,
			sum((try > 1 AND state = 'succeeded')::int + passed_next::int)::int AS passed,
			percentile_cont(0.5) WITHIN GROUP (ORDER BY dur_ns / 1e9) FILTER (WHERE dur_ns IS NOT NULL) AS median_s,
			percentile_cont(0.9) WITHIN GROUP (ORDER BY dur_ns / 1e9) FILTER (WHERE dur_ns IS NOT NULL) AS p90_s,
			sum(CASE WHEN state = 'failed' THEN coalesce(dur_ns, 0) ELSE 0 END
				+ failed_tries_ns
				+ (greatest(try, 1) - 1) * retry_wait_ns
				+ CASE WHEN try > 1 AND state = 'succeeded' THEN coalesce(dur_ns, 0) ELSE 0 END
				-- a next attempt that passed on a later try already counts its passing try on its own leg
				+ CASE WHEN passed_next AND next_try <= 1 THEN coalesce(next_dur_ns, 0) ELSE 0 END)::bigint AS lost_ns
		FROM d GROUP BY use, service
	)
	SELECT use, service, attempts, failed_attempts, retried, passed, median_s::float8, p90_s::float8, lost_ns
	FROM g
	ORDER BY lost_ns DESC, failed_attempts DESC, use, service
	LIMIT 200`
	rows, err := db.Query(ctx, query, f.Label, from, now, f.Environment, nil, nil, f.Channel)
	if err != nil {
		return StepHealth{}, fmt.Errorf("step health: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r StepHealthRow
		var median, p90 *float64
		var lostNS int64
		if err := rows.Scan(&r.Use, &r.Service, &r.Attempts, &r.FailedAttempts, &r.Retried, &r.PassedOnRetry, &median, &p90, &lostNS); err != nil {
			return StepHealth{}, fmt.Errorf("step health: %w", err)
		}
		r.FailureRate = float64(r.FailedAttempts) / float64(r.Attempts)
		r.PassOnRetryRate = rate(r.PassedOnRetry, r.Retried)
		r.MedianDuration, r.P90Duration = seconds(median), seconds(p90)
		r.TimeLost = time.Duration(lostNS)
		r.Flaky = r.PassedOnRetry > 0
		out.Rows = append(out.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return StepHealth{}, fmt.Errorf("step health: %w", err)
	}
	return out, nil
}

// LoadStepHealthLabels lists the distinct labels, sorted, of the runs
// LoadStepHealth counts for f and now: the same kinds, window, label,
// environment and channel, whatever the state of the run.
func LoadStepHealthLabels(ctx context.Context, db store.DBTX, f StepHealthFilter, now time.Time) ([]string, error) {
	if f.Days < 1 {
		return nil, errors.New("step health labels: days must be at least 1")
	}
	now = now.UTC()
	from := periodStart(now, f.Days)
	rows, err := db.Query(ctx, `SELECT DISTINCT label FROM runs
		WHERE kind IN ('deploy', 'restore')
			AND coalesce(started_at, created_at) >= $2 AND coalesce(started_at, created_at) <= $3
			AND ($1::text = '' OR label = $1)
			AND ($4::text = '' OR environment = $4)
			AND ($5::text = '' OR job_snapshot->>'slack_channel' = $5)
		ORDER BY label`, f.Label, from, now, f.Environment, f.Channel)
	if err != nil {
		return nil, fmt.Errorf("step health labels: %w", err)
	}
	defer rows.Close()
	var labels []string
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			return nil, fmt.Errorf("step health labels: %w", err)
		}
		labels = append(labels, label)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("step health labels: %w", err)
	}
	return labels, nil
}

// LoadFailingRuns lists the newest runs, at most f.Limit, in which the step
// type f.Use failed for f.Service in the period, newest leg end first.
func LoadFailingRuns(ctx context.Context, db store.DBTX, _ auth.Principal, f FailingRunsFilter, now time.Time) ([]FailingRun, error) {
	if f.Days < 1 {
		return nil, errors.New("failing runs: days must be at least 1")
	}
	if f.Limit < 1 || f.Limit > maxFailingRuns {
		return nil, fmt.Errorf("failing runs: limit must be between 1 and %d", maxFailingRuns)
	}
	now = now.UTC()
	from := periodStart(now, f.Days)

	const query = countedLegs + `, o AS (
		SELECT run_id, job_id, environment, label, step, try, state, failure_short, finished_at, leg_id, next_run_id,
			CASE
				WHEN try > 1 AND state = 'succeeded' THEN 'passed_in_run'
				WHEN state <> 'failed' OR next_run_id IS NULL THEN ''
				WHEN NOT coalesce(next_same, false) THEN 'changed'
				WHEN next_state = 'succeeded' THEN 'passed'
				ELSE 'failed_again'
			END AS outcome
		FROM c
		WHERE state = 'failed' OR try > 1
	)
	SELECT run_id, job_id, environment, label, step, try, state, failure_short, finished_at, outcome,
		CASE WHEN outcome IN ('passed', 'failed_again', 'changed') THEN next_run_id END
	FROM o
	ORDER BY finished_at DESC NULLS LAST, leg_id DESC
	LIMIT $8`
	rows, err := db.Query(ctx, query, f.Label, from, now, f.Environment, f.Use, f.Service, f.Channel, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("failing runs: %w", err)
	}
	defer rows.Close()
	out := []FailingRun{}
	for rows.Next() {
		var r FailingRun
		var finished *time.Time
		var outcome string
		if err := rows.Scan(&r.RunID, &r.Job, &r.Environment, &r.Label, &r.Step, &r.Try, &r.State, &r.FailureShort, &finished, &outcome, &r.RetryRunID); err != nil {
			return nil, fmt.Errorf("failing runs: %w", err)
		}
		if finished != nil {
			r.At = finished.UTC()
		}
		r.Retry = RetryOutcome(outcome)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failing runs: %w", err)
	}
	return out, nil
}
