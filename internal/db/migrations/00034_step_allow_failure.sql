-- +goose Up
-- A step may say a leg of it that fails (after its tries) does not fail the run
-- (allow_failure: true). The run keeps the rule it was planned with; runs made
-- before it read as having none.
ALTER TABLE run_steps
    ADD COLUMN allow_failure boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE run_steps DROP COLUMN allow_failure;
