-- +goose Up
-- A step may roll out in waves (batch: size, wait). The run keeps the rule it
-- was planned with, and each leg the wave it belongs to (1-based). Runs made
-- before it read as having no batch (size 0, wave 0).
ALTER TABLE run_steps
    ADD COLUMN batch_size    integer NOT NULL DEFAULT 0,
    ADD COLUMN batch_wait_ns bigint  NOT NULL DEFAULT 0;
ALTER TABLE legs
    ADD COLUMN batch integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE legs DROP COLUMN batch;
ALTER TABLE run_steps DROP COLUMN batch_wait_ns, DROP COLUMN batch_size;
