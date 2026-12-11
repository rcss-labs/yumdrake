package store

import (
	"context"
	"fmt"
	"time"
)

// AssistantDayErrors counts the requests that ended in error on one local day;
// Day is 00:00 of that day in the period's zone.
type AssistantDayErrors struct {
	Day   time.Time
	Count int64
}

// AssistantErrorsByDay returns the local days of p that hold at least one
// request with outcome "error", oldest first.
func AssistantErrorsByDay(ctx context.Context, db DBTX, p AssistantPeriod) ([]AssistantDayErrors, error) {
	loc, err := time.LoadLocation(p.Zone)
	if err != nil {
		return nil, fmt.Errorf("assistant errors by day: %w: zone %q", ErrInvalid, p.Zone)
	}
	rows, err := db.Query(ctx, `SELECT date_trunc('day', started_at AT TIME ZONE $3::text), COUNT(*)::bigint
FROM assistant_requests
WHERE started_at >= $1 AND started_at < $2 AND outcome = 'error'
GROUP BY 1
ORDER BY 1`, dbTime(p.From), dbTime(p.To), p.Zone)
	if err != nil {
		return nil, fmt.Errorf("assistant errors by day: %w", mapError(err))
	}
	defer rows.Close()
	var days []AssistantDayErrors
	for rows.Next() {
		var local time.Time
		var d AssistantDayErrors
		if err := rows.Scan(&local, &d.Count); err != nil {
			return nil, fmt.Errorf("assistant errors by day: scan: %w", err)
		}
		d.Day = time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
		days = append(days, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistant errors by day: %w", mapError(err))
	}
	return days, nil
}
