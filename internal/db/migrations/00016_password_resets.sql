-- +goose Up
-- One-time links that let a local user choose a new password. At most one per
-- user: a newer link replaces the older one. Only the sha256 of the token is
-- stored, so a database read cannot be turned into a working link.
CREATE TABLE password_resets (
    user_id    bigint PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE,
    created_by bigint REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL
);

-- A role has no privilege on a table the service-roles migration did not see
-- (see 00015), so the orchestrator is granted this one explicitly. The runner
-- gets nothing.
GRANT SELECT, INSERT, UPDATE, DELETE ON password_resets TO yumdrake_orchestrator;

-- +goose Down
DROP TABLE password_resets;
