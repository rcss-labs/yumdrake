-- +goose Up
-- Folders can sit inside folders. Every existing folder becomes a top-level one
-- (parent_id NULL). RESTRICT keeps a parent from being deleted under its children.
ALTER TABLE folders ADD COLUMN parent_id bigint REFERENCES folders (id) ON DELETE RESTRICT;
CREATE INDEX folders_parent_id_idx ON folders (parent_id);

-- A name is unique among siblings, ignoring case, not across the whole tree.
DROP INDEX folders_name_lower_key;
CREATE UNIQUE INDEX folders_parent_name_lower_key ON folders ((coalesce(parent_id, 0)), lower(name));

-- manage_jobs may now be limited to a folder (it then covers creating folders
-- inside it); the other unscoped actions stay unscoped. The inline CHECK of
-- 00004 has a generated name, so it is found by what it says.
-- +goose StatementBegin
DO $$
DECLARE
    c record;
BEGIN
    FOR c IN SELECT conname FROM pg_constraint
             WHERE conrelid = 'grants'::regclass AND contype = 'c'
               AND pg_get_constraintdef(oid) LIKE '%manage_connections%' AND pg_get_constraintdef(oid) LIKE '%folder_id IS NULL%'
    LOOP
        EXECUTE format('ALTER TABLE grants DROP CONSTRAINT %I', c.conname);
    END LOOP;
END $$;
-- +goose StatementEnd
ALTER TABLE grants ADD CONSTRAINT grants_unscoped_actions
    CHECK (action NOT IN ('manage_connections', 'manage_access', 'view_audit')
           OR (label = '' AND environment = '' AND folder_id IS NULL)),
    ADD CONSTRAINT grants_manage_jobs_folder_only
    CHECK (action <> 'manage_jobs' OR (label = '' AND environment = ''));

-- +goose Down
-- Deletes nothing: it refuses while any folder is nested or a manage_jobs grant
-- is limited to a folder, so move the folders to the top level and remove those
-- grants first.
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM folders WHERE parent_id IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot roll back nested folders: move every folder to the top level first';
    END IF;
    IF EXISTS (SELECT 1 FROM grants WHERE action = 'manage_jobs' AND folder_id IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot roll back nested folders: remove the manage_jobs grants limited to a folder first';
    END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE grants DROP CONSTRAINT grants_manage_jobs_folder_only;
ALTER TABLE grants DROP CONSTRAINT grants_unscoped_actions;
ALTER TABLE grants ADD CONSTRAINT grants_unscoped_actions
    CHECK (action NOT IN ('manage_jobs', 'manage_connections', 'manage_access', 'view_audit')
           OR (label = '' AND environment = '' AND folder_id IS NULL));
DROP INDEX folders_parent_name_lower_key;
CREATE UNIQUE INDEX folders_name_lower_key ON folders (lower(name));
DROP INDEX folders_parent_id_idx;
ALTER TABLE folders DROP COLUMN parent_id;
