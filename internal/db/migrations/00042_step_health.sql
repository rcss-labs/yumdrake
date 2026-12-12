-- +goose Up
-- A new try of a retried step wipes the earlier try's times, so the leg keeps
-- the sum of how long its given-up tries ran. The step health report counts
-- it as time lost. Legs retried before this migration count 0.
ALTER TABLE legs ADD COLUMN failed_tries_ns bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE legs DROP COLUMN failed_tries_ns;
