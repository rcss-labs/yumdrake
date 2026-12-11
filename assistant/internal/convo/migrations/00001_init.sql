-- +goose Up
CREATE TABLE assistant.conversations (
    id         uuid PRIMARY KEY,
    user_id    bigint NOT NULL,
    task       text NOT NULL,
    title      text NOT NULL DEFAULT '',
    context    jsonb NOT NULL DEFAULT '{}',
    provider   text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);

CREATE INDEX conversations_user_updated_idx ON assistant.conversations (user_id, updated_at DESC);

CREATE INDEX conversations_plan_summary_idx
    ON assistant.conversations ((context->>'run_id'), (context->>'manifest_id'))
    WHERE task = 'plan_summary';

CREATE TABLE assistant.messages (
    id              bigserial PRIMARY KEY,
    conversation_id uuid NOT NULL REFERENCES assistant.conversations (id) ON DELETE CASCADE,
    seq             integer NOT NULL,
    role            text NOT NULL CHECK (role IN ('user', 'assistant', 'tool')),
    content         jsonb NOT NULL,
    created_at      timestamptz NOT NULL,
    UNIQUE (conversation_id, seq)
);

CREATE TABLE assistant.redaction_map (
    conversation_id uuid NOT NULL REFERENCES assistant.conversations (id) ON DELETE CASCADE,
    placeholder     text NOT NULL,
    kind            text NOT NULL,
    value           text NOT NULL,
    PRIMARY KEY (conversation_id, placeholder)
);

-- +goose Down
DROP TABLE assistant.redaction_map;
DROP TABLE assistant.messages;
DROP TABLE assistant.conversations;
