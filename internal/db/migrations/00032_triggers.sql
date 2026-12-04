-- +goose Up
-- A trigger is declared in a job's YAML and does nothing until a person who may
-- run the job in its environment switches it on; that person owns it and its
-- runs are requested by them. A row exists once a trigger has been switched on:
-- a trigger that was never switched on is only in the job's definition.
CREATE TABLE triggers (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_source_id bigint      NOT NULL REFERENCES job_sources (id) ON DELETE CASCADE,
    name          text        NOT NULL,
    kind          text        NOT NULL,
    -- off: switched off (the YAML changed, or a person did it); active; paused.
    state         text        NOT NULL,
    pause_reason  text        NOT NULL DEFAULT '',
    -- Why a switched-off trigger is off, in words; '' for one never switched on.
    off_reason    text        NOT NULL DEFAULT '',
    -- A fingerprint of the definition the person switched on (spec.Trigger.Definition).
    definition    text        NOT NULL,
    environment   text        NOT NULL,
    -- The final values of the job's inputs, as a schedule keeps them.
    inputs        jsonb       NOT NULL DEFAULT '{}'::jsonb,
    owner_id      bigint      NOT NULL REFERENCES users (id),
    last_run_id   bigint      REFERENCES runs (id) ON DELETE SET NULL,
    -- new-version: the versions that existed for the whole group when last
    -- looked at. NULL until the first look after switching on, which starts nothing.
    baseline      jsonb,
    -- new-version: the newest version not yet started (one slot).
    pending       text        NOT NULL DEFAULT '',
    next_poll_at  timestamptz,
    poll_error    text        NOT NULL DEFAULT '',
    poll_failures integer     NOT NULL DEFAULT 0,
    switched_on_at timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT triggers_name_check CHECK (char_length(name) BETWEEN 1 AND 63),
    CONSTRAINT triggers_kind_check CHECK (kind IN ('new-version', 'webhook')),
    CONSTRAINT triggers_state_check CHECK (state IN ('off', 'active', 'paused')),
    UNIQUE (job_source_id, name)
);
CREATE INDEX triggers_due_idx ON triggers (next_poll_at) WHERE state = 'active' AND kind = 'new-version';
CREATE INDEX triggers_owner_idx ON triggers (owner_id);

CREATE TABLE trigger_firings (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    trigger_id bigint      NOT NULL REFERENCES triggers (id) ON DELETE CASCADE,
    fired_at   timestamptz NOT NULL,
    outcome    text        NOT NULL,
    reason     text        NOT NULL DEFAULT '',
    -- What started it: a new-version's version, a webhook's request id; display text.
    detail     text        NOT NULL DEFAULT '',
    run_id     bigint      REFERENCES runs (id) ON DELETE SET NULL,
    CONSTRAINT trigger_firings_outcome_check CHECK (outcome IN ('created', 'refused', 'skipped'))
);
CREATE INDEX trigger_firings_trigger_idx ON trigger_firings (trigger_id, fired_at DESC);

-- A signed webhook request is accepted once: its digest is kept for the time
-- its timestamp is acceptable, and a second arrival is refused as a replay.
CREATE TABLE trigger_webhook_seen (
    trigger_id bigint      NOT NULL REFERENCES triggers (id) ON DELETE CASCADE,
    digest     bytea       NOT NULL,
    seen_at    timestamptz NOT NULL,
    PRIMARY KEY (trigger_id, digest)
);
CREATE INDEX trigger_webhook_seen_at_idx ON trigger_webhook_seen (seen_at);

GRANT SELECT, INSERT, UPDATE, DELETE ON triggers, trigger_firings, trigger_webhook_seen TO yumdrake_orchestrator;
GRANT USAGE, SELECT ON SEQUENCE triggers_id_seq, trigger_firings_id_seq TO yumdrake_orchestrator;

ALTER TABLE runs ADD COLUMN trigger_id bigint REFERENCES triggers (id) ON DELETE SET NULL;
CREATE INDEX runs_trigger_idx ON runs (trigger_id) WHERE trigger_id IS NOT NULL;
ALTER TABLE runs DROP CONSTRAINT runs_via_check;
ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN ('web', 'cli', 'schedule', 'on_failure', 'trigger'));

-- +goose Down
-- The old check does not know the value; the run itself stays.
UPDATE runs SET via = 'web' WHERE via = 'trigger';
ALTER TABLE runs DROP CONSTRAINT runs_via_check;
ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN ('web', 'cli', 'schedule', 'on_failure'));
DROP INDEX runs_trigger_idx;
ALTER TABLE runs DROP COLUMN trigger_id;
DROP TABLE trigger_webhook_seen;
DROP TABLE trigger_firings;
DROP TABLE triggers;
