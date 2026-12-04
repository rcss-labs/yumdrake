-- +goose Up
-- The answers to a job's inputs, as a JSON object of name to text. A run keeps the
-- final values it was planned with (defaults filled in); a schedule keeps what
-- the person gave and checks it again at each firing. Rows made before this
-- column have none.
ALTER TABLE runs ADD COLUMN inputs jsonb NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE schedules ADD COLUMN inputs jsonb NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE schedules DROP COLUMN inputs;
ALTER TABLE runs DROP COLUMN inputs;
