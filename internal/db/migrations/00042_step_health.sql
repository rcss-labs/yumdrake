-- +goose Up
-- A new try of a retried step wipes the earlier try's times, so the leg keeps
-- the sum of how long its given-up tries ran. The step health report counts
-- it as time lost. Legs retried before this migration count 0.
ALTER TABLE legs ADD COLUMN failed_tries_ns bigint NOT NULL DEFAULT 0;

-- The step health report and the overview pick runs by this expression. The
-- index finds the period's runs and, more importantly, gives the planner
-- statistics for it: without them it guessed 176 runs for 10,620 and sorted
-- on disk. On 60,000 seeded runs (420,000 legs) the 30-day report went from
-- 2.2 s to 1.0 s.
CREATE INDEX runs_period_idx ON runs ((coalesce(started_at, created_at)));

-- +goose Down
DROP INDEX runs_period_idx;
ALTER TABLE legs DROP COLUMN failed_tries_ns;
