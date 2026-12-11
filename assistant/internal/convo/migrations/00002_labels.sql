-- +goose Up
ALTER TABLE assistant.conversations ADD COLUMN labels text[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE assistant.conversations DROP COLUMN labels;
