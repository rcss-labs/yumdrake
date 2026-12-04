-- +goose Up
-- A job's on_success and always steps are planned with the run like its
-- on_failure steps and held back until the run has finished its ordinary steps:
-- the phase of a run step now has two more values, and the run records when it
-- released each of the two new phases (the marker that makes a release happen
-- once, as failure_steps_started_at does for on_failure).
ALTER TABLE run_steps DROP CONSTRAINT run_steps_phase_check;
ALTER TABLE run_steps
    ADD CONSTRAINT run_steps_phase_check CHECK (phase IN ('run', 'on_failure', 'on_success', 'always'));

ALTER TABLE runs
    ADD COLUMN success_steps_started_at timestamptz,
    ADD COLUMN always_steps_started_at  timestamptz;

-- +goose Down
ALTER TABLE runs DROP COLUMN always_steps_started_at, DROP COLUMN success_steps_started_at;
-- Steps of the two phases cannot stay: the older check does not know them. They
-- become failure steps, which the older code holds back and never runs for a run
-- that has ended.
UPDATE run_steps SET phase = 'on_failure' WHERE phase IN ('on_success', 'always');
ALTER TABLE run_steps DROP CONSTRAINT run_steps_phase_check;
ALTER TABLE run_steps
    ADD CONSTRAINT run_steps_phase_check CHECK (phase IN ('run', 'on_failure'));
