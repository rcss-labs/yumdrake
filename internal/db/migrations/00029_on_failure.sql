-- +goose Up
-- A job's on_failure steps are planned with the run but held back until the run
-- has failed: each step of a run says which phase it belongs to.
ALTER TABLE run_steps
    ADD COLUMN phase text NOT NULL DEFAULT 'run' CHECK (phase IN ('run', 'on_failure'));

-- failure_steps_started_at is when the run released its failure steps (the run
-- is then "running the steps for a failed run"). It is the marker that makes
-- the release happen once. restore_note says why an automatic restore could
-- not be created, in the words shown to people; empty when there is nothing to say.
ALTER TABLE runs
    ADD COLUMN failure_steps_started_at timestamptz,
    ADD COLUMN restore_note             text NOT NULL DEFAULT '';

-- A restore that a failed run asks for by itself is made on the requester's
-- behalf, not through the web, the command line or a schedule.
ALTER TABLE runs DROP CONSTRAINT runs_via_check;
ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN ('web', 'cli', 'schedule', 'on_failure'));

-- +goose Down
UPDATE runs SET via = 'web' WHERE via = 'on_failure';
ALTER TABLE runs DROP CONSTRAINT runs_via_check;
ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN ('web', 'cli', 'schedule'));
ALTER TABLE runs DROP COLUMN restore_note, DROP COLUMN failure_steps_started_at;
ALTER TABLE run_steps DROP COLUMN phase;
