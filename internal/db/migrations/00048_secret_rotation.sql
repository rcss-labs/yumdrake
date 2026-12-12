-- +goose Up
-- Secret age and rotation reminders. Yumdrake still never holds a value.
-- value_changed_at: when the value last changed, as far as Yumdrake knows: set
--   when the reference is created, when its ARN changes and when a person
--   marks it rotated. NULL for references made before this column existed
--   ("unknown").
-- rotate_by: the day (UTC) the value should be rotated by; NULL for none.
-- owner: the Slack channel ("#name") or Slack member ID that is reminded; ""
--   for none.
-- reminded_for, reminded_days: the rotate_by date of the last reminder sent and
--   which one it was (14 or 3 days before). A new rotate_by date re-arms both.
ALTER TABLE secrets
    ADD COLUMN value_changed_at timestamptz,
    ADD COLUMN rotate_by        date,
    ADD COLUMN owner            text NOT NULL DEFAULT ''
        CHECK (owner = '' OR owner ~ '^(#[a-z0-9][a-z0-9._-]{0,79}|[UW][A-Z0-9]{8,20})$'),
    ADD COLUMN reminded_for     date,
    ADD COLUMN reminded_days    int CHECK (reminded_days IN (14, 3));

-- +goose Down
ALTER TABLE secrets
    DROP COLUMN reminded_days,
    DROP COLUMN reminded_for,
    DROP COLUMN owner,
    DROP COLUMN rotate_by,
    DROP COLUMN value_changed_at;
