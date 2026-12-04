-- +goose Up
-- The values a succeeded run-code step wrote for later steps, as a JSON object
-- of name to text. NULL means none: every leg made before this column, and every
-- leg of a step that declares no outputs.
ALTER TABLE legs ADD COLUMN outputs jsonb;

-- +goose Down
ALTER TABLE legs DROP COLUMN outputs;
