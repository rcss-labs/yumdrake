package digest

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/analytics"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// teamRunsWhere picks the team's deploys and restores of the period: $1
// channel, $2 from, $3 to, on a runs table aliased r.
const teamRunsWhere = `r.kind IN ('deploy', 'restore')
	AND r.job_snapshot->>'slack_channel' = $1
	AND coalesce(r.finished_at, r.created_at) >= $2 AND coalesce(r.finished_at, r.created_at) < $3`

// LoadFacts reads what happened to the team of channel in [from, to).
func LoadFacts(ctx context.Context, db store.DBTX, channel string, from, to time.Time) (Facts, error) {
	facts := Facts{Channel: channel, From: from, To: to}
	if err := loadRuns(ctx, db, &facts); err != nil {
		return Facts{}, err
	}
	if err := loadDrift(ctx, db, &facts); err != nil {
		return Facts{}, err
	}
	if err := loadSteps(ctx, db, &facts); err != nil {
		return Facts{}, err
	}
	return facts, nil
}

func loadRuns(ctx context.Context, db store.DBTX, facts *Facts) error {
	rows, err := db.Query(ctx, `SELECT r.id FROM runs r WHERE `+teamRunsWhere+`
			AND (r.state IN `+store.FinalRunStatesSQL+` OR r.state = 'needs_reconciliation')
			-- needs_reconciliation is not final, but the digest tells it as a failure
			AND NOT (r.kind = 'restore' AND r.state IN ('rejected', 'expired', 'invalidated'))
			-- a restore that never ran is not a restore of the week
		ORDER BY coalesce(r.finished_at, r.created_at) DESC, r.id DESC`, facts.Channel, facts.From, facts.To)
	if err != nil {
		return fmt.Errorf("digest facts: list runs: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("digest facts: list runs: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("digest facts: list runs: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	reasons, err := firstFailures(ctx, db, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		run, err := store.GetRun(ctx, db, id)
		if err != nil {
			return fmt.Errorf("digest facts: run %d: %w", id, err)
		}
		fact := RunFact{
			RunID: run.ID, Job: jobTitle(run), Environment: run.Environment, Label: run.Label,
			State: run.State, Versions: engine.VersionsSummary(run), FinishedAt: finishedOrCreated(run),
		}
		failed := run.State == "failed" || run.State == "partially_succeeded" || run.State == "needs_reconciliation"
		if failed {
			fact.Reason = reasons[id]
			if fact.Reason == "" {
				fact.Reason = run.EndReason
			}
		}
		switch {
		case run.Kind == "restore":
			facts.Restores = append(facts.Restores, fact)
		case run.State == "succeeded":
			facts.Shipped = append(facts.Shipped, fact)
		case failed:
			facts.Failed = append(facts.Failed, fact)
		}
	}
	return nil
}

// firstFailures maps each run to its first failed step leg, worded like the
// failure lines of the run's Slack message: "<step> <service>: <failure_short>".
// Steps that run after a failure do not count: they are not the cause.
func firstFailures(ctx context.Context, db store.DBTX, runIDs []int64) (map[int64]string, error) {
	rows, err := db.Query(ctx, `SELECT DISTINCT ON (l.run_id) l.run_id, s.name, l.service, l.failure_short
		FROM legs l JOIN run_steps s ON s.id = l.step_id
		WHERE l.run_id = ANY($1) AND l.kind = 'step' AND s.phase = $2 AND l.state IN ('failed', 'unknown')
		ORDER BY l.run_id, s.position, l.id`, runIDs, store.PhaseRun)
	if err != nil {
		return nil, fmt.Errorf("digest facts: failed legs: %w", err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var runID int64
		var step, service, short string
		if err := rows.Scan(&runID, &step, &service, &short); err != nil {
			return nil, fmt.Errorf("digest facts: failed legs: %w", err)
		}
		reason := step
		if service != "" {
			reason += " " + service
		}
		if short != "" {
			reason += ": " + short
		}
		out[runID] = reason
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("digest facts: failed legs: %w", err)
	}
	return out, nil
}

func jobTitle(run store.Run) string {
	var snapshot struct {
		Title string `json:"title"`
	}
	// An unreadable snapshot falls back to the job id.
	if err := json.Unmarshal(run.JobSnapshot, &snapshot); err != nil || strings.TrimSpace(snapshot.Title) == "" {
		return run.JobID
	}
	return snapshot.Title
}

func finishedOrCreated(run store.Run) time.Time {
	if run.FinishedAt != nil {
		return run.FinishedAt.UTC()
	}
	return run.CreatedAt.UTC()
}

func loadDrift(ctx context.Context, db store.DBTX, facts *Facts) error {
	rows, err := db.Query(ctx, `SELECT r.id, coalesce(nullif(r.job_snapshot->>'title', ''), r.job_id), r.environment, r.label,
			l.service, coalesce(l.finished_at, r.finished_at, r.created_at) AS at
		FROM legs l JOIN runs r ON r.id = l.run_id
		WHERE `+teamRunsWhere+` AND l.kind = 'revalidate' AND l.state = 'failed' AND l.failure_short = $4
		ORDER BY at DESC, l.id DESC`, facts.Channel, facts.From, facts.To, engine.RevalidateDriftReason)
	if err != nil {
		return fmt.Errorf("digest facts: drift: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d DriftFact
		if err := rows.Scan(&d.RunID, &d.Job, &d.Environment, &d.Label, &d.Service, &d.At); err != nil {
			return fmt.Errorf("digest facts: drift: %w", err)
		}
		d.At = d.At.UTC()
		facts.Drift = append(facts.Drift, d)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("digest facts: drift: %w", err)
	}
	return nil
}

func loadSteps(ctx context.Context, db store.DBTX, facts *Facts) error {
	// The report counts whole UTC days: the last 7, the one of To included.
	filter := analytics.StepHealthFilter{Channel: facts.Channel, Days: 7}
	health, err := analytics.LoadStepHealth(ctx, db, auth.Principal{}, filter, facts.To)
	if err != nil {
		return fmt.Errorf("digest facts: %w", err)
	}
	// The report counts runs of any label and state, so their labels must
	// reach the data policy check too.
	facts.StepLabels, err = analytics.LoadStepHealthLabels(ctx, db, filter, facts.To)
	if err != nil {
		return fmt.Errorf("digest facts: %w", err)
	}
	var slow []analytics.StepHealthRow
	for _, row := range health.Rows {
		if row.P90Duration != nil {
			slow = append(slow, row)
		}
		if row.Flaky && len(facts.FlakySteps) < MaxSteps {
			facts.FlakySteps = append(facts.FlakySteps, stepFact(row))
		}
	}
	sort.SliceStable(slow, func(i, j int) bool { return *slow[i].P90Duration > *slow[j].P90Duration })
	for _, row := range slow {
		if len(facts.SlowSteps) == MaxSteps {
			break
		}
		facts.SlowSteps = append(facts.SlowSteps, stepFact(row))
	}
	return nil
}

func stepFact(row analytics.StepHealthRow) StepFact {
	fact := StepFact{
		Use: row.Use, Service: row.Service, Attempts: row.Attempts, FailedAttempts: row.FailedAttempts,
		PassedOnRetry: row.PassedOnRetry, TimeLost: row.TimeLost,
	}
	if row.P90Duration != nil {
		fact.P90 = *row.P90Duration
	}
	return fact
}
