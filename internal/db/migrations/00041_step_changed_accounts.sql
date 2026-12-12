-- +goose Up
-- The AWS accounts other than the run's own that a step changes (a to_account
-- or account on a put, delete, publish, invalidation or record change), filled
-- when the run is created from what the run pinned. The scheduler counts a leg
-- of the step against each of them, so the per-account limit holds for an
-- account a run only reaches into. Rows made before this column count as
-- before: against the run's own account only.
ALTER TABLE run_steps ADD COLUMN changed_accounts text[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE run_steps DROP COLUMN changed_accounts;
