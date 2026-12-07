-- +goose Up
-- A job's requires entries are checked when a run is created and again when it
-- leaves the queue. requires_met pins, per entry and service, the earlier run
-- that satisfied it (engine.RequiresMet: entry, job, service, version, run_id,
-- environment, finished_at), for the plan, the run page and the audit entry.
ALTER TABLE runs
    ADD COLUMN requires_met jsonb NOT NULL DEFAULT '[]'::jsonb;

-- +goose Down
ALTER TABLE runs DROP COLUMN requires_met;
