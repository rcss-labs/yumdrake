-- +goose Up
-- The weekly digest of each team. A team is a Slack channel that jobs name in
-- notify.slack: the runs of those jobs are the team's, and the digest goes to
-- that channel. team_digests holds when a team gets its digest; one row of
-- team_digest_sends is one digest that was due, so two orchestrators never
-- build the same one.
CREATE TABLE team_digests (
    channel        text        PRIMARY KEY CHECK (channel ~ '^#[^\s]+$'),
    enabled        boolean     NOT NULL DEFAULT true,
    -- 0 is Sunday, as in Go's time.Weekday.
    weekday        smallint    NOT NULL CHECK (weekday BETWEEN 0 AND 6),
    -- HH:MM in timezone.
    local_time     text        NOT NULL CHECK (local_time ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'),
    timezone       text        NOT NULL,
    use_assistant  boolean     NOT NULL DEFAULT true,
    -- Optional: the digest is also sent there as JSON, signed with the named secret.
    webhook_url    text        NOT NULL DEFAULT '',
    webhook_secret text        NOT NULL DEFAULT '',
    updated_by     bigint      REFERENCES users (id) ON DELETE SET NULL,
    updated_at     timestamptz NOT NULL
);

CREATE TABLE team_digest_sends (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    channel              text        NOT NULL,
    -- The scheduled moment the digest is for; the period is the week before it.
    due_at               timestamptz NOT NULL,
    period_from          timestamptz NOT NULL,
    period_to            timestamptz NOT NULL,
    state                text        NOT NULL CHECK (state IN ('building', 'queued', 'failed')),
    -- The orchestrator building the digest owns the row until then.
    claimed_until        timestamptz,
    summary_by           text        NOT NULL DEFAULT '' CHECK (summary_by IN ('', 'assistant', 'template')),
    assistant_request_id uuid,
    -- Why the template was used although the team asked for the assistant.
    fallback_reason      text        NOT NULL DEFAULT '',
    created_at           timestamptz NOT NULL,
    finished_at          timestamptz,
    UNIQUE (channel, due_at)
);
CREATE INDEX team_digest_sends_channel_idx ON team_digest_sends (channel, due_at DESC);

GRANT SELECT, INSERT, UPDATE, DELETE ON team_digests, team_digest_sends TO yumdrake_orchestrator;

-- +goose Down
DROP TABLE team_digest_sends;
DROP TABLE team_digests;
