-- +goose Up
-- A job's requires entries are checked when a run is created and again when it
-- leaves the queue. requires_met pins, per entry and service, the earlier run
-- that satisfied it (engine.RequiresMet: entry, job, service, version, run_id,
-- environment, finished_at), for the plan, the run page and the audit entry.
ALTER TABLE runs
    ADD COLUMN requires_met jsonb NOT NULL DEFAULT '[]'::jsonb;

-- The requires check asks, for one job source and some environments, which
-- finished runs deployed a service at a version (store.RequiredAttempts) and
-- which finished run is the newest (store.RequiredRuns), and whether a restore
-- of such a run exists. These indexes keep those reads away from the job's whole history.
CREATE INDEX legs_service_version_idx ON legs (service, version) WHERE kind = 'step' AND version <> '';
CREATE INDEX runs_job_source_environment_idx ON runs (job_source_id, environment, id DESC);
CREATE INDEX runs_parent_run_idx ON runs (parent_run_id) WHERE parent_run_id IS NOT NULL;

-- +goose Down
DROP INDEX runs_parent_run_idx;
DROP INDEX runs_job_source_environment_idx;
DROP INDEX legs_service_version_idx;
ALTER TABLE runs DROP COLUMN requires_met;
