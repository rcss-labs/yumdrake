package analytics

import (
	"context"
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

// LoadStepHealth computes the step health report. The principal is not used
// to scope it, as on the overview: every signed-in person may view every run.
//
// Contract stub: answers an empty report. Task T1 implements it.
func LoadStepHealth(ctx context.Context, db store.DBTX, _ auth.Principal, f StepHealthFilter, now time.Time) (StepHealth, error) {
	_, _ = ctx, db
	return StepHealth{From: periodStart(now, f.Days), To: now.UTC(), Rows: []StepHealthRow{}}, nil
}

// LoadFailingRuns lists the newest runs, at most f.Limit, in which the step
// type f.Use failed for f.Service in the period, newest leg end first.
//
// Contract stub: answers none. Task T1 implements it.
func LoadFailingRuns(ctx context.Context, db store.DBTX, _ auth.Principal, f FailingRunsFilter, now time.Time) ([]FailingRun, error) {
	_, _, _ = ctx, db, now
	return []FailingRun{}, nil
}
