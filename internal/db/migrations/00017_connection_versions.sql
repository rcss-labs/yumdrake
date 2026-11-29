-- +goose Up
-- version guards edits against lost updates (an edit names the version it read)
-- and is part of the credential cache fingerprint, so the runner, which re-reads
-- the account row on every lookup, drops credentials built before a secret was
-- replaced.
ALTER TABLE aws_accounts ADD COLUMN version bigint NOT NULL DEFAULT 1;
ALTER TABLE github_connections ADD COLUMN version bigint NOT NULL DEFAULT 1;
-- The runner has column-level SELECT on aws_accounts (00015); github_connections
-- is granted whole.
GRANT SELECT (version) ON aws_accounts TO yumdrake_runner;

-- +goose Down
REVOKE SELECT (version) ON aws_accounts FROM yumdrake_runner;
ALTER TABLE github_connections DROP COLUMN version;
ALTER TABLE aws_accounts DROP COLUMN version;
