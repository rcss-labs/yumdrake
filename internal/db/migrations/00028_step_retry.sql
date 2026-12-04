-- +goose Up
-- A step may say it is tried again when a leg fails (retry: {attempts, wait}).
-- The step keeps the rule it was planned with; the leg keeps which try it is on
-- and, while it waits for the next one, when that try may be queued.
ALTER TABLE run_steps
    ADD COLUMN retry_attempts int    NOT NULL DEFAULT 0,
    ADD COLUMN retry_wait_ns  bigint NOT NULL DEFAULT 0;
ALTER TABLE legs
    ADD COLUMN try      int NOT NULL DEFAULT 1,
    ADD COLUMN retry_at timestamptz;

-- +goose Down
ALTER TABLE legs DROP COLUMN retry_at, DROP COLUMN try;
ALTER TABLE run_steps DROP COLUMN retry_wait_ns, DROP COLUMN retry_attempts;
