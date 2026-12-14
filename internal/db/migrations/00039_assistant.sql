-- +goose Up
-- The AI assistant: the delegated token it reads with, the usage ledger, the
-- cards it proposes, and the role and schema of its own database access.

ALTER TABLE api_tokens
    ADD COLUMN kind text NOT NULL DEFAULT 'personal' CHECK (kind IN ('personal', 'assistant')),
    ADD COLUMN assistant_request_id uuid;
CREATE INDEX api_tokens_assistant_request_idx ON api_tokens (assistant_request_id) WHERE kind = 'assistant';

-- The ledger has no foreign key to users: the month's cost has to survive the
-- deletion of a user.
CREATE TABLE assistant_requests (
    id          uuid PRIMARY KEY,
    user_id     bigint NOT NULL,
    started_at  timestamptz NOT NULL,
    ended_at    timestamptz,
    task        text NOT NULL,
    provider    text NOT NULL,
    model       text NOT NULL,
    context     jsonb NOT NULL DEFAULT '{}',
    units_in    bigint NOT NULL DEFAULT 0,
    units_out   bigint NOT NULL DEFAULT 0,
    cost_micros bigint NOT NULL DEFAULT 0,
    outcome     text NOT NULL DEFAULT 'open'
);
CREATE INDEX assistant_requests_user_started_idx ON assistant_requests (user_id, started_at);
CREATE INDEX assistant_requests_started_idx ON assistant_requests (started_at);

-- job_id is job_sources.id.
CREATE TABLE assistant_cards (
    id         uuid PRIMARY KEY,
    request_id uuid NOT NULL REFERENCES assistant_requests (id) ON DELETE CASCADE,
    user_id    bigint NOT NULL,
    kind       text NOT NULL CHECK (kind IN ('run', 'rerun_failed', 'cancel')),
    run_id     bigint,
    job_id     bigint,
    params     jsonb NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL,
    used_at    timestamptz
);
CREATE INDEX assistant_cards_created_at_idx ON assistant_cards (created_at);

GRANT SELECT, INSERT, UPDATE, DELETE ON assistant_requests, assistant_cards TO yumdrake_orchestrator;

-- A run confirmed from an assistant card is recorded as made through the
-- assistant. The list is the newest one (00035) plus the new value.
ALTER TABLE runs DROP CONSTRAINT runs_via_check;
ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN ('web', 'cli', 'schedule', 'on_failure', 'trigger', 'run-job', 'assistant'));

-- The grant that lets a person use the assistant. The list is the newest one
-- (00026) plus the new action.
ALTER TABLE grants DROP CONSTRAINT grants_action_check;
ALTER TABLE grants ADD CONSTRAINT grants_action_check CHECK (action IN
    ('view_logs', 'run', 'cancel', 'approve', 'restore',
     'manage_jobs', 'manage_connections', 'manage_access', 'view_audit',
     'freeze', 'lift_freeze', 'manage_secrets', 'manage_schedules',
     'view_inventory', 'manage_inventory', 'view_secrets', 'use_assistant'));

-- The assistant service connects as its own role and sees only its own schema:
-- nothing of Yumdrake's tables, and nothing of its schema goes to the other roles.
-- Test databases migrate concurrently in one cluster, so a lost race to create
-- a role is not an error.
-- +goose StatementBegin
DO $$
BEGIN
    BEGIN
        CREATE ROLE yumdrake_assistant NOLOGIN;
    EXCEPTION WHEN duplicate_object OR unique_violation THEN
        NULL;
    END;
END
$$;
-- +goose StatementEnd
-- The schema belongs to the migrating role, not to yumdrake_assistant: on a
-- managed database (RDS) that role is not a superuser and, since PostgreSQL 16,
-- cannot hand an object to a role it created. USAGE and CREATE are all the
-- assistant needs to create and use its own tables there.
CREATE SCHEMA IF NOT EXISTS assistant;
GRANT USAGE, CREATE ON SCHEMA assistant TO yumdrake_assistant;
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM yumdrake_assistant;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM yumdrake_assistant;

-- +goose Down
-- Grants of the new action go with it.
DELETE FROM grants WHERE action = 'use_assistant';
ALTER TABLE grants DROP CONSTRAINT grants_action_check;
ALTER TABLE grants ADD CONSTRAINT grants_action_check CHECK (action IN
    ('view_logs', 'run', 'cancel', 'approve', 'restore',
     'manage_jobs', 'manage_connections', 'manage_access', 'view_audit',
     'freeze', 'lift_freeze', 'manage_secrets', 'manage_schedules',
     'view_inventory', 'manage_inventory', 'view_secrets'));
-- The old check does not know the value; the run itself stays.
UPDATE runs SET via = 'web' WHERE via = 'assistant';
ALTER TABLE runs DROP CONSTRAINT runs_via_check;
ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN ('web', 'cli', 'schedule', 'on_failure', 'trigger', 'run-job'));
DROP TABLE assistant_cards;
DROP TABLE assistant_requests;
DROP INDEX api_tokens_assistant_request_idx;
ALTER TABLE api_tokens DROP COLUMN assistant_request_id, DROP COLUMN kind;
DROP SCHEMA IF EXISTS assistant CASCADE;
