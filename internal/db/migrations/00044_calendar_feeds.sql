-- +goose Up
-- A person's private calendar feed link (iCal, RFC 5545). At most one per
-- person: making a new link replaces the old one, which stops working. Only the
-- sha256 of the link's random token is stored, so a database read cannot be
-- turned into a working link. Every fetch resolves the person again, so a
-- disabled or deleted person's link stops at once.
CREATE TABLE calendar_feeds (
    user_id      bigint      PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    token_hash   bytea       NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    created_at   timestamptz NOT NULL,
    last_used_at timestamptz
);

-- A role has no privilege on a table the service-roles migration did not see
-- (see 00015), so the orchestrator is granted this one explicitly. The runner
-- gets nothing.
GRANT SELECT, INSERT, UPDATE, DELETE ON calendar_feeds TO yumdrake_orchestrator;

-- +goose Down
DROP TABLE calendar_feeds;
