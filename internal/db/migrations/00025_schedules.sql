-- +goose Up
-- A schedule says "start this job in this environment with this selection, once
-- or every week". The engine's sweep fires due schedules as their owner; every
-- firing, including a refused, missed or skipped one, leaves a row.
CREATE TABLE schedules (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name          text        NOT NULL,
    job_source_id bigint      NOT NULL REFERENCES job_sources (id),
    environment   text        NOT NULL,
    -- The API's shape: {group: {version, services}}.
    selection     jsonb       NOT NULL,
    kind          text        NOT NULL,
    -- 0 = Sunday .. 6 = Saturday; weekly only.
    weekdays      smallint[]  NOT NULL DEFAULT '{}',
    -- HH:MM in the schedule's time zone; weekly only.
    local_time    text        NOT NULL DEFAULT '',
    once_at       timestamptz,
    timezone      text        NOT NULL,
    state         text        NOT NULL,
    pause_reason  text        NOT NULL DEFAULT '',
    owner_id      bigint      NOT NULL REFERENCES users (id),
    -- NULL once nothing is left to fire (a finished one-off).
    next_fire_at  timestamptz,
    last_run_id   bigint      REFERENCES runs (id) ON DELETE SET NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT schedules_name_check CHECK (char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT schedules_kind_check CHECK (kind IN ('once', 'weekly')),
    CONSTRAINT schedules_state_check CHECK (state IN ('active', 'paused', 'done')),
    CONSTRAINT schedules_once_columns_check CHECK (
        kind <> 'once' OR (once_at IS NOT NULL AND cardinality(weekdays) = 0 AND local_time = '')),
    CONSTRAINT schedules_weekly_columns_check CHECK (
        kind <> 'weekly' OR (once_at IS NULL AND cardinality(weekdays) BETWEEN 1 AND 7
            AND weekdays <@ ARRAY[0, 1, 2, 3, 4, 5, 6]::smallint[]
            AND local_time ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'))
);
CREATE INDEX schedules_due_idx ON schedules (next_fire_at) WHERE state = 'active';
CREATE INDEX schedules_owner_idx ON schedules (owner_id);
CREATE INDEX schedules_job_source_idx ON schedules (job_source_id);

CREATE TABLE schedule_firings (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    schedule_id bigint      NOT NULL REFERENCES schedules (id) ON DELETE CASCADE,
    due_at      timestamptz NOT NULL,
    fired_at    timestamptz NOT NULL,
    outcome     text        NOT NULL,
    reason      text        NOT NULL DEFAULT '',
    run_id      bigint      REFERENCES runs (id) ON DELETE SET NULL,
    CONSTRAINT schedule_firings_outcome_check CHECK (outcome IN ('created', 'refused', 'missed', 'skipped'))
);
CREATE INDEX schedule_firings_schedule_idx ON schedule_firings (schedule_id, fired_at DESC);

-- A role has no privilege on a table the service-roles migration did not see
-- (see 00015), so the orchestrator is granted these explicitly. The runner
-- gets nothing.
GRANT SELECT, INSERT, UPDATE, DELETE ON schedules, schedule_firings TO yumdrake_orchestrator;
GRANT USAGE, SELECT ON SEQUENCE schedules_id_seq, schedule_firings_id_seq TO yumdrake_orchestrator;

ALTER TABLE runs ADD COLUMN schedule_id bigint REFERENCES schedules (id) ON DELETE SET NULL;
CREATE INDEX runs_schedule_idx ON runs (schedule_id) WHERE schedule_id IS NOT NULL;

ALTER TABLE runs DROP CONSTRAINT runs_via_check;
ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN ('web', 'cli', 'schedule'));

-- manage_schedules is scoped like run: by label, environment or folder.
ALTER TABLE grants DROP CONSTRAINT grants_action_check;
ALTER TABLE grants ADD CONSTRAINT grants_action_check CHECK (action IN
    ('view_logs', 'run', 'cancel', 'approve', 'restore',
     'manage_jobs', 'manage_connections', 'manage_access', 'view_audit',
     'freeze', 'lift_freeze', 'manage_secrets', 'manage_schedules'));

-- +goose Down
DELETE FROM grants WHERE action = 'manage_schedules';
ALTER TABLE grants DROP CONSTRAINT grants_action_check;
ALTER TABLE grants ADD CONSTRAINT grants_action_check CHECK (action IN
    ('view_logs', 'run', 'cancel', 'approve', 'restore',
     'manage_jobs', 'manage_connections', 'manage_access', 'view_audit',
     'freeze', 'lift_freeze', 'manage_secrets'));
-- The old check does not know the value; the run itself stays.
UPDATE runs SET via = 'web' WHERE via = 'schedule';
ALTER TABLE runs DROP CONSTRAINT runs_via_check;
ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN ('web', 'cli'));
DROP INDEX runs_schedule_idx;
ALTER TABLE runs DROP COLUMN schedule_id;
DROP TABLE schedule_firings;
DROP TABLE schedules;
