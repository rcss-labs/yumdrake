-- +goose Up
-- What a run waited for, and from when to when. runs.wait_reason holds only
-- the current reason and is overwritten, so the run timeline could not show
-- past waits. store.UpdateRunState (the only writer of runs.state and
-- runs.wait_reason) closes the open wait and opens the next one in the same
-- transaction. Waits between the waves of a batched step are not stored: the
-- API derives them from the legs' times. Runs from before this migration have
-- no rows.
CREATE TABLE run_waits (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id     bigint      NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    kind       text        NOT NULL CHECK (kind IN ('approval', 'lock', 'freeze', 'capacity')),
    reason     text        NOT NULL DEFAULT '',
    started_at timestamptz NOT NULL,
    -- NULL while the run still waits.
    ended_at   timestamptz
);
CREATE INDEX run_waits_run_id_idx ON run_waits (run_id, started_at, id);
-- A run waits for one thing at a time.
CREATE UNIQUE INDEX run_waits_one_open_per_run_idx ON run_waits (run_id) WHERE ended_at IS NULL;

-- The orchestrator records waits as it moves runs and reads them for the API;
-- rows go only with their run (ON DELETE CASCADE). The runner never moves runs.
GRANT SELECT, INSERT, UPDATE ON run_waits TO yumdrake_orchestrator;

-- +goose Down
DROP TABLE run_waits;
