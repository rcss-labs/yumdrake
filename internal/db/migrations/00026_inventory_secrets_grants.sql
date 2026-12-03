-- +goose Up
-- view_inventory, manage_inventory and view_secrets are global actions, like
-- manage_secrets: they cannot be limited to a label, an environment or a folder.
ALTER TABLE grants DROP CONSTRAINT grants_action_check;
ALTER TABLE grants ADD CONSTRAINT grants_action_check CHECK (action IN
    ('view_logs', 'run', 'cancel', 'approve', 'restore',
     'manage_jobs', 'manage_connections', 'manage_access', 'view_audit',
     'freeze', 'lift_freeze', 'manage_secrets', 'manage_schedules',
     'view_inventory', 'manage_inventory', 'view_secrets'));
ALTER TABLE grants ADD CONSTRAINT grants_new_global_unscoped
    CHECK (action NOT IN ('view_inventory', 'manage_inventory', 'view_secrets')
           OR (label = '' AND environment = '' AND folder_id IS NULL));

-- +goose Down
DELETE FROM grants WHERE action IN ('view_inventory', 'manage_inventory', 'view_secrets');
ALTER TABLE grants DROP CONSTRAINT grants_new_global_unscoped;
ALTER TABLE grants DROP CONSTRAINT grants_action_check;
ALTER TABLE grants ADD CONSTRAINT grants_action_check CHECK (action IN
    ('view_logs', 'run', 'cancel', 'approve', 'restore',
     'manage_jobs', 'manage_connections', 'manage_access', 'view_audit',
     'freeze', 'lift_freeze', 'manage_secrets', 'manage_schedules'));
