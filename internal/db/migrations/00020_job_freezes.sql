-- +goose Up
-- A freeze names one environment and either every job in it (jobs = '{}') or
-- the listed job ids. Label freezes are gone: a freeze on a whole label has no
-- account to filter by, so those rows are deleted, which lifts them.
DELETE FROM freezes WHERE environment = '';
ALTER TABLE freezes DROP CONSTRAINT freezes_exactly_one_scope;
ALTER TABLE freezes DROP COLUMN label;
ALTER TABLE freezes ADD CONSTRAINT freezes_environment_required CHECK (environment <> '');
ALTER TABLE freezes ADD COLUMN jobs text[] NOT NULL DEFAULT '{}';

-- +goose Down
-- Deletes nothing, but a freeze that named jobs becomes one on every job of its
-- environment, which blocks more; check the active freezes after rolling back.
ALTER TABLE freezes DROP COLUMN jobs;
ALTER TABLE freezes DROP CONSTRAINT freezes_environment_required;
ALTER TABLE freezes ADD COLUMN label text NOT NULL DEFAULT '';
ALTER TABLE freezes ADD CONSTRAINT freezes_exactly_one_scope CHECK ((label <> '') <> (environment <> ''));
