-- +goose Up
-- References to secrets that live in AWS Secrets Manager. Yumdrake never stores
-- a secret value: a row has the name job files use, a label for people and the
-- ARN. A job file refers to the name, so it cannot change.
CREATE TABLE secrets (
    id         bigserial PRIMARY KEY,
    name       text NOT NULL UNIQUE CHECK (name ~ '^[a-z][a-z0-9_]{0,62}$'),
    label      text NOT NULL CHECK (char_length(label) BETWEEN 1 AND 200),
    arn        text NOT NULL CHECK (char_length(arn) BETWEEN 1 AND 2048),
    created_by bigint REFERENCES users(id) ON DELETE SET NULL,
    updated_by bigint REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);

-- A role has no privilege on a table the service-roles migration did not see
-- (see 00015), so the orchestrator is granted this one explicitly. The runner
-- gets nothing here; reading a reference is for a later change.
GRANT SELECT, INSERT, UPDATE, DELETE ON secrets TO yumdrake_orchestrator;
GRANT USAGE, SELECT ON SEQUENCE secrets_id_seq TO yumdrake_orchestrator;

-- manage_secrets is a global action, like manage_connections: it cannot be
-- limited to a label, an environment or a folder.
ALTER TABLE grants DROP CONSTRAINT grants_action_check;
ALTER TABLE grants ADD CONSTRAINT grants_action_check CHECK (action IN
    ('view_logs', 'run', 'cancel', 'approve', 'restore',
     'manage_jobs', 'manage_connections', 'manage_access', 'view_audit',
     'freeze', 'lift_freeze', 'manage_secrets'));
ALTER TABLE grants ADD CONSTRAINT grants_secrets_unscoped
    CHECK (action <> 'manage_secrets' OR (label = '' AND environment = '' AND folder_id IS NULL));

-- +goose Down
DELETE FROM grants WHERE action = 'manage_secrets';
ALTER TABLE grants DROP CONSTRAINT grants_secrets_unscoped;
ALTER TABLE grants DROP CONSTRAINT grants_action_check;
ALTER TABLE grants ADD CONSTRAINT grants_action_check CHECK (action IN
    ('view_logs', 'run', 'cancel', 'approve', 'restore',
     'manage_jobs', 'manage_connections', 'manage_access', 'view_audit',
     'freeze', 'lift_freeze'));
DROP TABLE secrets;
