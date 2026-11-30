-- +goose Up
-- freeze and lift_freeze are scoped actions: like run, a grant may be limited to
-- a label or an environment. They cannot be limited to a folder, because a
-- freeze belongs to an environment and not to any folder.
ALTER TABLE grants DROP CONSTRAINT grants_action_check;
ALTER TABLE grants ADD CONSTRAINT grants_action_check CHECK (action IN
    ('view_logs', 'run', 'cancel', 'approve', 'restore',
     'manage_jobs', 'manage_connections', 'manage_access', 'view_audit',
     'freeze', 'lift_freeze'));
ALTER TABLE grants ADD CONSTRAINT grants_freeze_not_in_folder
    CHECK (action NOT IN ('freeze', 'lift_freeze') OR folder_id IS NULL);

-- +goose Down
-- Grants of the two actions are deleted: the old constraint cannot hold them.
DELETE FROM grants WHERE action IN ('freeze', 'lift_freeze');
ALTER TABLE grants DROP CONSTRAINT grants_freeze_not_in_folder;
ALTER TABLE grants DROP CONSTRAINT grants_action_check;
ALTER TABLE grants ADD CONSTRAINT grants_action_check CHECK (action IN
    ('view_logs', 'run', 'cancel', 'approve', 'restore',
     'manage_jobs', 'manage_connections', 'manage_access', 'view_audit'));
