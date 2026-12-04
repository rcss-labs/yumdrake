-- +goose Up
-- The steps a run leaves out because their when is false, per step and reason:
-- [{"step": "...", "services": ["..."], "reason": "..."}]. Runs made before
-- this column have none.
ALTER TABLE runs ADD COLUMN skipped_steps jsonb NOT NULL DEFAULT '[]'::jsonb;

-- +goose Down
ALTER TABLE runs DROP COLUMN skipped_steps;
