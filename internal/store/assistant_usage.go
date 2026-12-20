package store

import (
	"context"
	"fmt"
	"time"
)

// assistantUsageOutcomes lists every request outcome; the totals always carry all of them.
var assistantUsageOutcomes = []string{OutcomeOpen, OutcomeDone, OutcomeError, OutcomeCancelled, OutcomeBudget, OutcomeTimeout}

// assistantCardKinds is the order AssistantCardUsageFor reports the kinds in.
var assistantCardKinds = []string{CardRun, CardRerunFailed, CardCancel}

// AssistantUsageTotalsFor sums the requests that started in p.
func AssistantUsageTotalsFor(ctx context.Context, db DBTX, p AssistantPeriod) (AssistantUsageTotals, error) {
	var totals AssistantUsageTotals
	err := db.QueryRow(ctx, `SELECT COUNT(*),
       COALESCE(SUM(units_in), 0)::bigint,
       COALESCE(SUM(units_out), 0)::bigint,
       COALESCE(SUM(cost_micros), 0)::bigint,
       COUNT(DISTINCT user_id) FILTER (WHERE user_id <> 0),
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch from ended_at - started_at))
                FILTER (WHERE ended_at IS NOT NULL), 0)::float8,
       COALESCE(percentile_cont(0.9) WITHIN GROUP (ORDER BY extract(epoch from ended_at - started_at))
                FILTER (WHERE ended_at IS NOT NULL), 0)::float8,
       COALESCE(MAX(units_in + units_out), 0)::bigint
FROM assistant_requests WHERE started_at >= $1 AND started_at < $2`, dbTime(p.From), dbTime(p.To)).Scan(
		&totals.Answers, &totals.UnitsIn, &totals.UnitsOut, &totals.CostMicros, &totals.ActivePeople,
		&totals.MedianSeconds, &totals.P90Seconds, &totals.MaxUnitsAnswer)
	if err != nil {
		return AssistantUsageTotals{}, fmt.Errorf("assistant usage totals: %w", mapError(err))
	}

	totals.Outcomes = make(map[string]int64, len(assistantUsageOutcomes))
	for _, outcome := range assistantUsageOutcomes {
		totals.Outcomes[outcome] = 0
	}
	rows, err := db.Query(ctx, `SELECT outcome, COUNT(*) FROM assistant_requests
WHERE started_at >= $1 AND started_at < $2 GROUP BY outcome`, dbTime(p.From), dbTime(p.To))
	if err != nil {
		return AssistantUsageTotals{}, fmt.Errorf("assistant usage outcomes: %w", mapError(err))
	}
	defer rows.Close()
	for rows.Next() {
		var outcome string
		var count int64
		if err := rows.Scan(&outcome, &count); err != nil {
			return AssistantUsageTotals{}, fmt.Errorf("assistant usage outcomes: scan: %w", err)
		}
		totals.Outcomes[outcome] = count
	}
	if err := rows.Err(); err != nil {
		return AssistantUsageTotals{}, fmt.Errorf("assistant usage outcomes: %w", mapError(err))
	}
	return totals, nil
}

// AssistantDailyUsage returns every local day of p, oldest first; userIDs nil
// means everyone, otherwise only those people's requests count.
func AssistantDailyUsage(ctx context.Context, db DBTX, p AssistantPeriod, userIDs []int64) ([]AssistantDayUsage, error) {
	loc, err := time.LoadLocation(p.Zone)
	if err != nil {
		return nil, fmt.Errorf("assistant daily usage: %w: zone %q", ErrInvalid, p.Zone)
	}
	rows, err := db.Query(ctx, `WITH days AS (
  SELECT generate_series(
           date_trunc('day', $1::timestamptz AT TIME ZONE $3::text),
           date_trunc('day', ($2::timestamptz - interval '1 microsecond') AT TIME ZONE $3::text),
           interval '1 day') AS day
),
per_day AS (
  SELECT date_trunc('day', started_at AT TIME ZONE $3::text) AS day,
         COUNT(*) AS answers,
         SUM(units_in + units_out) AS units,
         SUM(cost_micros) AS cost_micros
  FROM assistant_requests
  WHERE started_at >= $1 AND started_at < $2
    AND ($4::bigint[] IS NULL OR user_id = ANY($4::bigint[]))
  GROUP BY 1
)
SELECT days.day, COALESCE(per_day.answers, 0)::bigint, COALESCE(per_day.units, 0)::bigint,
       COALESCE(per_day.cost_micros, 0)::bigint
FROM days LEFT JOIN per_day ON per_day.day = days.day
ORDER BY days.day`, dbTime(p.From), dbTime(p.To), p.Zone, userIDs)
	if err != nil {
		return nil, fmt.Errorf("assistant daily usage: %w", mapError(err))
	}
	defer rows.Close()
	var days []AssistantDayUsage
	for rows.Next() {
		var local time.Time
		var d AssistantDayUsage
		if err := rows.Scan(&local, &d.Answers, &d.Units, &d.CostMicros); err != nil {
			return nil, fmt.Errorf("assistant daily usage: scan: %w", err)
		}
		d.Day = time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
		days = append(days, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistant daily usage: %w", mapError(err))
	}
	return days, nil
}

// AssistantUsageByTask returns the tasks used in p, most cost first; userIDs
// as in AssistantDailyUsage.
func AssistantUsageByTask(ctx context.Context, db DBTX, p AssistantPeriod, userIDs []int64) ([]AssistantTaskUsage, error) {
	rows, err := db.Query(ctx, `SELECT task, COUNT(*), COALESCE(SUM(cost_micros), 0)::bigint
FROM assistant_requests
WHERE started_at >= $1 AND started_at < $2
  AND ($3::bigint[] IS NULL OR user_id = ANY($3::bigint[]))
GROUP BY task
ORDER BY SUM(cost_micros) DESC, task`, dbTime(p.From), dbTime(p.To), userIDs)
	if err != nil {
		return nil, fmt.Errorf("assistant usage by task: %w", mapError(err))
	}
	defer rows.Close()
	var tasks []AssistantTaskUsage
	for rows.Next() {
		var t AssistantTaskUsage
		if err := rows.Scan(&t.Task, &t.Answers, &t.CostMicros); err != nil {
			return nil, fmt.Errorf("assistant usage by task: scan: %w", err)
		}
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistant usage by task: %w", mapError(err))
	}
	return tasks, nil
}

// AssistantUsageByModel returns the use of each task and model in p, most cost
// first.
func AssistantUsageByModel(ctx context.Context, db DBTX, p AssistantPeriod) ([]AssistantModelUsage, error) {
	rows, err := db.Query(ctx, `SELECT task, model, COUNT(*), COALESCE(SUM(units_in), 0)::bigint,
       COALESCE(SUM(units_out), 0)::bigint, COALESCE(SUM(cost_micros), 0)::bigint
FROM assistant_requests
WHERE started_at >= $1 AND started_at < $2
GROUP BY task, model
ORDER BY SUM(cost_micros) DESC, task, model`, dbTime(p.From), dbTime(p.To))
	if err != nil {
		return nil, fmt.Errorf("assistant usage by model: %w", mapError(err))
	}
	defer rows.Close()
	var models []AssistantModelUsage
	for rows.Next() {
		var m AssistantModelUsage
		if err := rows.Scan(&m.Task, &m.Model, &m.Answers, &m.UnitsIn, &m.UnitsOut, &m.CostMicros); err != nil {
			return nil, fmt.Errorf("assistant usage by model: scan: %w", err)
		}
		models = append(models, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistant usage by model: %w", mapError(err))
	}
	return models, nil
}

// AssistantCardUsageFor returns run, rerun_failed and cancel, in that order,
// always all three.
func AssistantCardUsageFor(ctx context.Context, db DBTX, p AssistantPeriod) ([]AssistantCardUsage, error) {
	rows, err := db.Query(ctx, `SELECT kind, COUNT(*), COUNT(used_at), COUNT(opened_at)
FROM assistant_cards WHERE created_at >= $1 AND created_at < $2 GROUP BY kind`, dbTime(p.From), dbTime(p.To))
	if err != nil {
		return nil, fmt.Errorf("assistant card usage: %w", mapError(err))
	}
	defer rows.Close()
	byKind := make(map[string]AssistantCardUsage, len(assistantCardKinds))
	for rows.Next() {
		var c AssistantCardUsage
		if err := rows.Scan(&c.Kind, &c.Suggested, &c.Used, &c.Opened); err != nil {
			return nil, fmt.Errorf("assistant card usage: scan: %w", err)
		}
		byKind[c.Kind] = c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistant card usage: %w", mapError(err))
	}
	usage := make([]AssistantCardUsage, 0, len(assistantCardKinds))
	for _, kind := range assistantCardKinds {
		c := byKind[kind]
		c.Kind = kind
		usage = append(usage, c)
	}
	return usage, nil
}

// AssistantReadsByRoute counts the assistant.read audit entries in p by route,
// most first.
func AssistantReadsByRoute(ctx context.Context, db DBTX, p AssistantPeriod) ([]AssistantReadCount, error) {
	rows, err := db.Query(ctx, `SELECT COALESCE(detail->>'route', '') AS route, COUNT(*)
FROM audit_log
WHERE action = 'assistant.read' AND at >= $1 AND at < $2
GROUP BY 1
ORDER BY 2 DESC, 1`, dbTime(p.From), dbTime(p.To))
	if err != nil {
		return nil, fmt.Errorf("assistant reads by route: %w", mapError(err))
	}
	defer rows.Close()
	var reads []AssistantReadCount
	for rows.Next() {
		var r AssistantReadCount
		if err := rows.Scan(&r.Route, &r.Count); err != nil {
			return nil, fmt.Errorf("assistant reads by route: scan: %w", err)
		}
		reads = append(reads, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistant reads by route: %w", mapError(err))
	}
	return reads, nil
}
