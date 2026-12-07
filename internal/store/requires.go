package store

import (
	"context"
	"fmt"
	"time"
)

// ServiceVersion is a service at a version: what a run is about to deploy.
type ServiceVersion struct{ Service, Version string }

// RequiredAttempt is the newest finished attempt of the required job to
// deploy Service at Version in Environment, with the facts that decide whether
// it satisfies a requires entry (see engine.checkRequires).
type RequiredAttempt struct {
	Environment, Service, Version string
	RunID                         int64
	State                         string
	FinishedAt                    time.Time
	// LegsSucceeded: every ordinary step leg of the service in the run
	// succeeded (a failed leg of an allow_failure step is ignored).
	LegsSucceeded bool
	// RunJobFailed: an ordinary leg without a service (a run-job leg) failed.
	RunJobFailed bool
	// RestoredBy is the id of a restore run of this run that includes the
	// service and has started or is still open; 0 for none.
	RestoredBy int64
}

// RequiredRun is the newest finished run of the required job in Environment,
// for an entry with same_version: false.
type RequiredRun struct {
	Environment string
	RunID       int64
	State       string
	FinishedAt  time.Time
	// RestoredBy is as in RequiredAttempt, for any service.
	RestoredBy int64
}

// restoreStartedOrOpenSQL selects, as rr, a restore run of the run c.run_id
// that has started or is still open: one that ended cancelled, rejected,
// expired, invalidated or failed before it started does not count.
const restoreStartedOrOpenSQL = `
	rr.kind = 'restore' AND rr.parent_run_id = c.run_id
	AND (rr.started_at IS NOT NULL OR rr.state NOT IN ` + FinalRunStatesSQL + `)`

// requiredAttemptsSQL takes the job source ($1), the environments ($2) and the wanted services ($3) and versions ($4, parallel).
// The legs join repeats the index predicate (a version that is not empty) so legs_service_version_idx can serve it.
const requiredAttemptsSQL = `
		WITH newest AS (
			SELECT DISTINCT ON (r.environment, w.service, w.version)
				r.environment, w.service, w.version, r.id AS run_id, r.state, r.finished_at
			FROM unnest($3::text[], $4::text[]) AS w(service, version)
			JOIN legs l ON l.service = w.service AND l.version = w.version AND l.version <> '' AND l.kind = 'step'
			JOIN run_steps st ON st.id = l.step_id AND st.phase = 'run'
			JOIN runs r ON r.id = l.run_id
			WHERE r.job_source_id = $1 AND r.environment = ANY($2) AND r.kind = 'deploy'
			  AND r.state IN ('succeeded', 'partially_succeeded', 'failed')
			ORDER BY r.environment, w.service, w.version, r.finished_at DESC, r.id DESC)
		SELECT c.environment, c.service, c.version, c.run_id, c.state, c.finished_at,
			NOT EXISTS (
				SELECT 1 FROM legs l JOIN run_steps st ON st.id = l.step_id AND st.phase = 'run'
				WHERE l.run_id = c.run_id AND l.kind = 'step' AND l.service = c.service
				  AND NOT (l.state = 'succeeded' OR (l.state = 'failed' AND st.allow_failure))),
			EXISTS (
				SELECT 1 FROM legs l JOIN run_steps st ON st.id = l.step_id AND st.phase = 'run'
				WHERE l.run_id = c.run_id AND l.kind = 'step' AND l.service = '' AND l.state = 'failed' AND NOT st.allow_failure),
			coalesce((SELECT rr.id FROM runs rr
				WHERE ` + restoreStartedOrOpenSQL + `
				  AND EXISTS (SELECT 1 FROM legs l WHERE l.run_id = rr.id AND l.kind = 'step' AND l.service = c.service)
				ORDER BY rr.id LIMIT 1), 0)
		FROM newest c
		ORDER BY c.environment, c.service, c.version`

// RequiredAttempts returns, per environment and wanted service at version, the
// newest finished deploy run (succeeded, partially_succeeded or failed; the one
// that finished last) of the job that has an ordinary step leg of the service
// at that version. It is bounded by the job source, the environments and the
// wanted pairs, which the indexes on runs (job source, environment) and legs
// (service, version) serve; it never scans the job's history.
func RequiredAttempts(ctx context.Context, db DBTX, jobSourceID int64, environments []string, wanted []ServiceVersion) ([]RequiredAttempt, error) {
	if len(environments) == 0 || len(wanted) == 0 {
		return nil, nil
	}
	services, versions := make([]string, len(wanted)), make([]string, len(wanted))
	for i, w := range wanted {
		services[i], versions[i] = w.Service, w.Version
	}
	rows, err := db.Query(ctx, requiredAttemptsSQL, jobSourceID, environments, services, versions)
	if err != nil {
		return nil, fmt.Errorf("required attempts: %w", err)
	}
	defer rows.Close()
	var out []RequiredAttempt
	for rows.Next() {
		var a RequiredAttempt
		if err := rows.Scan(&a.Environment, &a.Service, &a.Version, &a.RunID, &a.State, &a.FinishedAt,
			&a.LegsSucceeded, &a.RunJobFailed, &a.RestoredBy); err != nil {
			return nil, fmt.Errorf("required attempts: %w", err)
		}
		a.FinishedAt = a.FinishedAt.UTC()
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("required attempts: %w", err)
	}
	return out, nil
}

// RequiredRuns returns the newest finished deploy run of the job (the one that
// finished last) in each of the environments that has one.
func RequiredRuns(ctx context.Context, db DBTX, jobSourceID int64, environments []string) ([]RequiredRun, error) {
	if len(environments) == 0 {
		return nil, nil
	}
	rows, err := db.Query(ctx, `
		SELECT c.environment, c.run_id, c.state, c.finished_at,
			coalesce((SELECT rr.id FROM runs rr WHERE `+restoreStartedOrOpenSQL+` ORDER BY rr.id LIMIT 1), 0)
		FROM (
			SELECT DISTINCT ON (r.environment) r.environment, r.id AS run_id, r.state, r.finished_at
			FROM runs r
			WHERE r.job_source_id = $1 AND r.environment = ANY($2) AND r.kind = 'deploy'
			  AND r.state IN ('succeeded', 'partially_succeeded', 'failed')
			ORDER BY r.environment, r.finished_at DESC, r.id DESC) c
		ORDER BY c.environment`, jobSourceID, environments)
	if err != nil {
		return nil, fmt.Errorf("required runs: %w", err)
	}
	defer rows.Close()
	var out []RequiredRun
	for rows.Next() {
		var r RequiredRun
		if err := rows.Scan(&r.Environment, &r.RunID, &r.State, &r.FinishedAt, &r.RestoredBy); err != nil {
			return nil, fmt.Errorf("required runs: %w", err)
		}
		r.FinishedAt = r.FinishedAt.UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("required runs: %w", err)
	}
	return out, nil
}
