-- +goose Up
-- Snyk connection: one row for the whole installation. The scan gate names
-- "snyk" in its sources and reads findings through this connection.
-- id: always true; the CHECK and the primary key keep the table to one row.
-- region: the Snyk data center that holds the organisation (us, eu or au).
-- org_id: the Snyk organisation ID (a UUID, lower or upper case).
-- token_ciphertext: the API token, encrypted with the purpose
--   "snyk-connection". Never returned by the API.
-- token_hint: the last four characters of the token, shown masked.
-- version: grows with every edit; an edit names the version it read.
CREATE TABLE snyk_connection (
    id                boolean     PRIMARY KEY DEFAULT true CHECK (id),
    region            text        NOT NULL CHECK (region IN ('us', 'eu', 'au')),
    org_id            text        NOT NULL CHECK (org_id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    token_ciphertext  bytea       NOT NULL,
    token_hint        text        NOT NULL DEFAULT '',
    version           bigint      NOT NULL DEFAULT 1,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT, INSERT, UPDATE, DELETE ON snyk_connection TO yumdrake_orchestrator;
-- The runner reads the connection (and its encrypted token) to call Snyk,
-- as it does for terraducktel_connections.
GRANT SELECT ON snyk_connection TO yumdrake_runner;

-- +goose Down
DROP TABLE snyk_connection;
