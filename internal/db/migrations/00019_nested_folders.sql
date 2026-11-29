-- +goose Up
-- Folders can sit inside folders. Every existing folder becomes a top-level one
-- (parent_id NULL). RESTRICT keeps a parent from being deleted under its children.
ALTER TABLE folders ADD COLUMN parent_id bigint REFERENCES folders (id) ON DELETE RESTRICT;
CREATE INDEX folders_parent_id_idx ON folders (parent_id);

-- A name is unique among siblings, ignoring case, not across the whole tree.
DROP INDEX folders_name_lower_key;
CREATE UNIQUE INDEX folders_parent_name_lower_key ON folders ((coalesce(parent_id, 0)), lower(name));

-- A job's folder now comes from the job file, so a job source that was just
-- registered has none until its first good sync.
ALTER TABLE job_sources ALTER COLUMN folder_id DROP NOT NULL;

-- +goose Down
-- Deletes nothing: it refuses while any folder is nested or a job has no folder,
-- so move the folders to the top level and sync or remove those jobs first.
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM folders WHERE parent_id IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot roll back nested folders: move every folder to the top level first';
    END IF;
    IF EXISTS (SELECT 1 FROM job_sources WHERE folder_id IS NULL) THEN
        RAISE EXCEPTION 'cannot roll back nested folders: a job source has no folder yet';
    END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE job_sources ALTER COLUMN folder_id SET NOT NULL;
DROP INDEX folders_parent_name_lower_key;
CREATE UNIQUE INDEX folders_name_lower_key ON folders (lower(name));
DROP INDEX folders_parent_id_idx;
ALTER TABLE folders DROP COLUMN parent_id;
