-- +goose Up
-- A run-job step starts another job's run and waits for it. The run it starts
-- is marked with the run and the leg that started it; the unique index on the
-- leg is what makes it one child per leg, whatever two orchestrators do at once.
-- The tree of jobs a run starts is planned and pinned when the run is created:
-- tree holds, for each run-job step of the run, the child job as it was then
-- (its definition, folder, selection and inputs) and its own children.
ALTER TABLE runs
    ADD COLUMN started_by_run_id bigint REFERENCES runs (id) ON DELETE SET NULL,
    ADD COLUMN started_by_leg_id bigint REFERENCES legs (id) ON DELETE SET NULL,
    ADD COLUMN tree jsonb NOT NULL DEFAULT '[]'::jsonb;
CREATE UNIQUE INDEX runs_started_by_leg_idx ON runs (started_by_leg_id) WHERE started_by_leg_id IS NOT NULL;
CREATE INDEX runs_started_by_run_idx ON runs (started_by_run_id) WHERE started_by_run_id IS NOT NULL;
ALTER TABLE runs DROP CONSTRAINT runs_via_check;
ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN ('web', 'cli', 'schedule', 'on_failure', 'trigger', 'run-job'));

-- +goose Down
-- The old check does not know the value; the run itself stays.
UPDATE runs SET via = 'web' WHERE via = 'run-job';
ALTER TABLE runs DROP CONSTRAINT runs_via_check;
ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN ('web', 'cli', 'schedule', 'on_failure', 'trigger'));
DROP INDEX runs_started_by_run_idx;
DROP INDEX runs_started_by_leg_idx;
ALTER TABLE runs DROP COLUMN tree, DROP COLUMN started_by_leg_id, DROP COLUMN started_by_run_id;
