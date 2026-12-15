package analytics

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// countedLegs is the shared CTE of every step health query: the counted legs of the
// period, each with the leg of its next attempt. Parameters: $1 label (” for
// any), $2 period start, $3 now, $4 environment (” for any), $5 step type and
// $6 service (NULL for any), $7 channel (” for any) and $8 job (” for any). The next attempt is the next counted leg of the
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
			AND ($8::text = '' OR job_id = $8)
	), c AS (
		SELECT l.id AS leg_id, r.id AS run_id, r.job_id, r.environment, r.label, s.name AS step, s.use, l.service,
			r.ts AS run_ts, l.state, l.try, l.failure_short, l.finished_at, l.failed_tries_ns, s.retry_wait_ns,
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

// legMetrics adds to countedLegs the CTE m: each counted leg with its attempts,
// failed attempts, the retry it caused and what happened on its next attempt.
// outcome is ” (not retried, or it passed on the first try), passed_in_run,
// passed, failed_again or changed. retried_next: a failed leg whose next
// attempt had no change.
const legMetrics = `, m AS (
		SELECT *,
			(state = 'failed' AND coalesce(next_same, false)) AS retried_next,
			(state = 'failed' AND coalesce(next_same, false) AND next_state = 'succeeded') AS passed_next,
			greatest(try, 1) AS attempts,
			greatest(try, 1) - 1 + (state = 'failed')::int AS failed_attempts,
			CASE
				WHEN try > 1 AND state = 'succeeded' THEN 'passed_in_run'
				WHEN state <> 'failed' OR next_run_id IS NULL THEN ''
				WHEN NOT coalesce(next_same, false) THEN 'changed'
				WHEN next_state = 'succeeded' THEN 'passed'
				ELSE 'failed_again'
			END AS outcome
		FROM c
	)`

// aggregateQuery groups the counted legs by keys (a fixed list of columns of
// m, never user input) and computes the figures of StepStats for each group,
// so that medians and p90 are over the legs of the whole group. Parameters:
// those of countedLegs and $9, the most groups.
func aggregateQuery(keys string) string {
	return countedLegs + legMetrics + `, g AS (
		SELECT ` + keys + `,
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
				+ CASE WHEN passed_next AND next_try <= 1 THEN coalesce(next_dur_ns, 0) ELSE 0 END)::bigint AS lost_ns,
			count(DISTINCT service) FILTER (WHERE service <> '')::int AS services,
			count(DISTINCT job_id)::int AS jobs,
			max(CASE WHEN failed_attempts > 0 THEN finished_at END) AS last_failure
		FROM m GROUP BY ` + keys + `
	)
	SELECT ` + keys + `, attempts, failed_attempts, retried, passed, median_s::float8, p90_s::float8, lost_ns, services, jobs, last_failure
	FROM g
	ORDER BY lost_ns DESC, failed_attempts DESC, ` + keys + `
	LIMIT $9`
}

// group is one row of aggregateQuery: the values of its key columns and the figures.
type group struct {
	keys           []string
	stats          StepStats
	services, jobs int
	lastFailure    *time.Time
}

// loadGroups runs aggregateQuery for keys over the legs of the period that
// match f, use (nil for any) and service (nil for any).
func loadGroups(ctx context.Context, db store.DBTX, f StepHealthFilter, from, now time.Time, use, service *string, keys []string, limit int) ([]group, error) {
	rows, err := db.Query(ctx, aggregateQuery(strings.Join(keys, ", ")), f.Label, from, now, f.Environment, use, service, f.Channel, "", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []group
	for rows.Next() {
		g := group{keys: make([]string, len(keys))}
		var median, p90 *float64
		var lostNS int64
		dest := make([]any, 0, len(keys)+10)
		for i := range g.keys {
			dest = append(dest, &g.keys[i])
		}
		st := &g.stats
		dest = append(dest, &st.Attempts, &st.FailedAttempts, &st.Retried, &st.PassedOnRetry, &median, &p90, &lostNS, &g.services, &g.jobs, &g.lastFailure)
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		st.FailureRate = float64(st.FailedAttempts) / float64(st.Attempts)
		st.PassOnRetryRate = rate(st.PassedOnRetry, st.Retried)
		st.MedianDuration, st.P90Duration = seconds(median), seconds(p90)
		st.TimeLost = time.Duration(lostNS)
		st.Flaky = st.PassedOnRetry > 0
		if g.lastFailure != nil {
			utc := g.lastFailure.UTC()
			g.lastFailure = &utc
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// LoadStepHealth computes the step health report. The principal is not used
// to scope it, as on the overview: every signed-in person may view every run.
func LoadStepHealth(ctx context.Context, db store.DBTX, _ auth.Principal, f StepHealthFilter, now time.Time) (StepHealth, error) {
	if f.Days < 1 {
		return StepHealth{}, errors.New("step health: days must be at least 1")
	}
	now = now.UTC()
	from := periodStart(now, f.Days)
	out := StepHealth{From: from, To: now, Rows: []StepHealthRow{}}
	groups, err := loadGroups(ctx, db, f, from, now, nil, nil, []string{"use", "service"}, 200)
	if err != nil {
		return StepHealth{}, fmt.Errorf("step health: %w", err)
	}
	for _, g := range groups {
		st := g.stats
		out.Rows = append(out.Rows, StepHealthRow{
			Use: g.keys[0], Service: g.keys[1],
			Attempts: st.Attempts, FailedAttempts: st.FailedAttempts, FailureRate: st.FailureRate,
			Retried: st.Retried, PassedOnRetry: st.PassedOnRetry, PassOnRetryRate: st.PassOnRetryRate,
			MedianDuration: st.MedianDuration, P90Duration: st.P90Duration, TimeLost: st.TimeLost, Flaky: st.Flaky,
		})
	}
	return out, nil
}

// loadDaily counts the failed attempts of each UTC day of the period by step
// type, for the legs matching use (nil for any). The days are dense: every
// type that failed has an entry for each of the days, oldest first.
func loadDaily(ctx context.Context, db store.DBTX, f StepHealthFilter, from, now time.Time, use *string) (map[string][]DayCount, error) {
	const query = countedLegs + legMetrics + `
	SELECT use, (coalesce(finished_at, run_ts) AT TIME ZONE 'UTC')::date AS day,
		coalesce(sum(failed_attempts) FILTER (WHERE outcome NOT IN ('passed', 'passed_in_run')), 0)::int,
		coalesce(sum(failed_attempts) FILTER (WHERE outcome IN ('passed', 'passed_in_run')), 0)::int
	FROM m WHERE failed_attempts > 0
	GROUP BY use, day`
	rows, err := db.Query(ctx, query, f.Label, from, now, f.Environment, use, nil, f.Channel, "")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	days := dayCount(from, now)
	out := map[string][]DayCount{}
	for rows.Next() {
		var u string
		var date time.Time
		var failed, passed int
		if err := rows.Scan(&u, &date, &failed, &passed); err != nil {
			return nil, err
		}
		series, ok := out[u]
		if !ok {
			series = emptyDays(from, days)
			out[u] = series
		}
		if i := int(date.UTC().Sub(from).Hours() / 24); i >= 0 && i < days {
			series[i].Failed, series[i].PassedOnRetry = failed, passed
		}
	}
	return out, rows.Err()
}

// dayCount is the number of UTC dates from from (a midnight) to now.
func dayCount(from, now time.Time) int {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return int(today.Sub(from).Hours()/24) + 1
}

func emptyDays(from time.Time, days int) []DayCount {
	out := make([]DayCount, days)
	for i := range out {
		out[i].Date = from.AddDate(0, 0, i)
	}
	return out
}

func typeRow(g group, daily []DayCount) StepTypeRow {
	return StepTypeRow{StepStats: g.stats, Use: g.keys[0], Services: g.services, Jobs: g.jobs, Daily: daily}
}

// loadTypes is LoadStepTypes for the step type use only (nil for all).
func loadTypes(ctx context.Context, db store.DBTX, f StepHealthFilter, from, now time.Time, use *string) ([]StepTypeRow, []DayCount, error) {
	groups, err := loadGroups(ctx, db, f, from, now, use, nil, []string{"use"}, 1000)
	if err != nil {
		return nil, nil, err
	}
	daily, err := loadDaily(ctx, db, f, from, now, use)
	if err != nil {
		return nil, nil, err
	}
	days := dayCount(from, now)
	total := emptyDays(from, days)
	for _, series := range daily {
		for i, d := range series {
			total[i].Failed += d.Failed
			total[i].PassedOnRetry += d.PassedOnRetry
		}
	}
	rows := []StepTypeRow{}
	for _, g := range groups {
		series, ok := daily[g.keys[0]]
		if !ok {
			series = emptyDays(from, days)
		}
		rows = append(rows, typeRow(g, series))
	}
	return rows, total, nil
}

// LoadStepTypes computes the step health report with one row per step type:
// the figures over all its services and jobs, with its failed attempts per day.
func LoadStepTypes(ctx context.Context, db store.DBTX, _ auth.Principal, f StepHealthFilter, now time.Time) (StepTypes, error) {
	if f.Days < 1 {
		return StepTypes{}, errors.New("step types: days must be at least 1")
	}
	now = now.UTC()
	from := periodStart(now, f.Days)
	rows, daily, err := loadTypes(ctx, db, f, from, now, nil)
	if err != nil {
		return StepTypes{}, fmt.Errorf("step types: %w", err)
	}
	return StepTypes{From: from, To: now, Types: rows, Daily: daily}, nil
}

// breakdownKey is the column of m a breakdown groups by; ok is false for an unknown By.
func breakdownKey(by BreakdownBy) (key string, ok bool) {
	switch by {
	case ByService:
		return "service", true
	case ByJob:
		return "job_id", true
	}
	return "", false
}

const maxBreakdownGroups = 500

// LoadStepBreakdown splits one step type by service or by job.
func LoadStepBreakdown(ctx context.Context, db store.DBTX, _ auth.Principal, f StepBreakdownFilter, now time.Time) (StepBreakdown, error) {
	if f.Days < 1 {
		return StepBreakdown{}, errors.New("step breakdown: days must be at least 1")
	}
	key, ok := breakdownKey(f.By)
	if !ok {
		return StepBreakdown{}, fmt.Errorf("step breakdown: unknown grouping %q", f.By)
	}
	now = now.UTC()
	from := periodStart(now, f.Days)
	use := f.Use
	out := StepBreakdown{From: from, To: now, Use: use, By: f.By, Groups: []StepGroupRow{}}
	types, _, err := loadTypes(ctx, db, f.StepHealthFilter, from, now, &use)
	if err != nil {
		return StepBreakdown{}, fmt.Errorf("step breakdown: %w", err)
	}
	if len(types) > 0 {
		out.Summary = types[0]
	} else {
		out.Summary = StepTypeRow{Use: use, Daily: emptyDays(from, dayCount(from, now))}
	}
	groups, err := loadGroups(ctx, db, f.StepHealthFilter, from, now, &use, nil, []string{key}, maxBreakdownGroups)
	if err != nil {
		return StepBreakdown{}, fmt.Errorf("step breakdown: %w", err)
	}
	for _, g := range groups {
		out.Groups = append(out.Groups, StepGroupRow{StepStats: g.stats, Name: g.keys[0], LastFailure: g.lastFailure})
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

const maxFailingRuns = 50

// legRuns lists the counted legs of the step type use matching service (nil for
// any) and job ("" for any), newest leg end first, at most limit. With
// onlyFailing, only the legs with a failed attempt.
func legRuns(ctx context.Context, db store.DBTX, f StepHealthFilter, from, now time.Time, use string, service *string, job string, onlyFailing bool, limit int) ([]StepRun, error) {
	const query = countedLegs + legMetrics + `
	SELECT run_id, job_id, environment, label, step, service, try, state, failure_short, finished_at, dur_ns, outcome,
		CASE WHEN outcome IN ('passed', 'failed_again', 'changed') THEN next_run_id END
	FROM m
	WHERE NOT $10 OR failed_attempts > 0
	ORDER BY finished_at DESC NULLS LAST, leg_id DESC
	LIMIT $9`
	rows, err := db.Query(ctx, query, f.Label, from, now, f.Environment, use, service, f.Channel, job, limit, onlyFailing)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StepRun{}
	for rows.Next() {
		var r StepRun
		var finished *time.Time
		var durNS *int64
		var outcome string
		if err := rows.Scan(&r.RunID, &r.Job, &r.Environment, &r.Label, &r.Step, &r.Service, &r.Try, &r.State, &r.FailureShort, &finished, &durNS, &outcome, &r.RetryRunID); err != nil {
			return nil, err
		}
		if finished != nil {
			r.At = finished.UTC()
		}
		if durNS != nil {
			d := time.Duration(*durNS)
			r.Duration = &d
		}
		r.Retry = RetryOutcome(outcome)
		switch {
		case r.State == "failed":
			r.Outcome = OutcomeFailed
		case r.Try > 1:
			r.Outcome = OutcomePassedOnRetry
		default:
			r.Outcome = OutcomePassed
		}
		out = append(out, r)
	}
	return out, rows.Err()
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
	runs, err := legRuns(ctx, db, f.StepHealthFilter, periodStart(now, f.Days), now, f.Use, &f.Service, "", true, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("failing runs: %w", err)
	}
	out := make([]FailingRun, 0, len(runs))
	for _, r := range runs {
		out = append(out, FailingRun{
			RunID: r.RunID, Job: r.Job, Environment: r.Environment, Label: r.Label, Step: r.Step,
			Try: r.Try, State: r.State, FailureShort: r.FailureShort, At: r.At, Retry: r.Retry, RetryRunID: r.RetryRunID,
		})
	}
	return out, nil
}

// LoadStepRuns lists the newest runs, at most f.Limit, of the step type f.Use
// for one service (Name "" for a step not run per service) or one job, passing
// or not, with the summary of all of them in the period.
func LoadStepRuns(ctx context.Context, db store.DBTX, _ auth.Principal, f StepRunsFilter, now time.Time) (StepRuns, error) {
	if f.Days < 1 {
		return StepRuns{}, errors.New("step runs: days must be at least 1")
	}
	if f.Limit < 1 || f.Limit > MaxStepRuns {
		return StepRuns{}, fmt.Errorf("step runs: limit must be between 1 and %d", MaxStepRuns)
	}
	if _, ok := breakdownKey(f.By); !ok {
		return StepRuns{}, fmt.Errorf("step runs: unknown grouping %q", f.By)
	}
	if f.By == ByJob && f.Name == "" {
		return StepRuns{}, errors.New("step runs: a job name is required")
	}
	now = now.UTC()
	from := periodStart(now, f.Days)
	var service *string
	var job string
	if f.By == ByService {
		service = &f.Name
	} else {
		job = f.Name
	}
	runs, err := legRuns(ctx, db, f.StepHealthFilter, from, now, f.Use, service, job, false, f.Limit)
	if err != nil {
		return StepRuns{}, fmt.Errorf("step runs: %w", err)
	}
	const summaryQuery = countedLegs + legMetrics + `
	SELECT count(*)::int, (count(*) FILTER (WHERE state = 'failed'))::int,
		(count(*) FILTER (WHERE state = 'succeeded' AND try > 1))::int,
		coalesce(sum((try > 1 AND state = 'succeeded')::int + passed_next::int), 0) > 0,
		percentile_cont(0.5) WITHIN GROUP (ORDER BY dur_ns / 1e9) FILTER (WHERE dur_ns IS NOT NULL),
		percentile_cont(0.9) WITHIN GROUP (ORDER BY dur_ns / 1e9) FILTER (WHERE dur_ns IS NOT NULL)
	FROM m`
	var s StepRunsSummary
	var median, p90 *float64
	if err := db.QueryRow(ctx, summaryQuery, f.Label, from, now, f.Environment, f.Use, service, f.Channel, job).
		Scan(&s.Runs, &s.Failed, &s.PassedOnRetry, &s.Flaky, &median, &p90); err != nil {
		return StepRuns{}, fmt.Errorf("step runs: %w", err)
	}
	s.MedianDuration, s.P90Duration = seconds(median), seconds(p90)
	return StepRuns{Summary: s, Runs: runs}, nil
}
