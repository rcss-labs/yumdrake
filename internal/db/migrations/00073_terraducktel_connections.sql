-- +goose Up
-- TerraDuckTel connections: one row per TerraDuckTel server (or per API key)
-- that terraducktel-* steps name in their connection field.
-- name: what job files refer to; lower case letters, digits and hyphens.
-- url: the server's base address, without /api/v1. https, or http for a
--   loopback host (checked by the API, not here).
-- key_ciphertext: the API key (tdt_...), encrypted with the purpose
--   "terraducktel-connection". Never returned by the API.
-- key_hint: the last four characters of the key, shown masked ("tdt_…abcd").
-- allowed_labels: the environment labels whose runs may use the connection;
--   empty means none may.
-- *_timeout_seconds: the default waits for the plan, the Yumdrake approval and
--   the apply.
-- version: grows with every edit; an edit names the version it read.
CREATE TABLE terraducktel_connections (
    id                       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name                     text        NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    url                      text        NOT NULL CHECK (url <> ''),
    key_ciphertext           bytea       NOT NULL,
    key_hint                 text        NOT NULL DEFAULT '',
    allowed_labels           text[]      NOT NULL DEFAULT '{}',
    plan_timeout_seconds     integer     NOT NULL DEFAULT 1800 CHECK (plan_timeout_seconds > 0),
    approval_timeout_seconds integer     NOT NULL DEFAULT 86400 CHECK (approval_timeout_seconds > 0),
    apply_timeout_seconds    integer     NOT NULL DEFAULT 3600 CHECK (apply_timeout_seconds > 0),
    version                  bigint      NOT NULL DEFAULT 1,
    created_at               timestamptz NOT NULL DEFAULT now(),
    updated_at               timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT, INSERT, UPDATE, DELETE ON terraducktel_connections TO yumdrake_orchestrator;
-- The runner reads the connection (and its encrypted key) to call TerraDuckTel,
-- as it does for github_connections.
GRANT SELECT ON terraducktel_connections TO yumdrake_runner;

-- +goose Down
DROP TABLE terraducktel_connections;
