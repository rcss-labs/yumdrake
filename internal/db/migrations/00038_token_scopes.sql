-- +goose Up
-- An API token no longer has to act as its owner. A full-access token does, as
-- before; a limited one may do only what both its owner and its own grants
-- allow. read_only refuses every request that is not a read, whichever kind the
-- token is.
--
-- Every token that exists now keeps working as it did, so it becomes full
-- access. A token made from here on is limited unless it asks for full access.
ALTER TABLE api_tokens
    ADD COLUMN full_access boolean NOT NULL DEFAULT false,
    ADD COLUMN read_only   boolean NOT NULL DEFAULT false;
UPDATE api_tokens SET full_access = true;

-- label and environment are '' for "any"; folder_id is NULL for "any", as in
-- grants. There is deliberately no CHECK on action or on the scope rules: the
-- action names and the rules are checked in Go against the actions the program
-- knows, so a build with another action needs no migration. folder_id has no
-- ON DELETE rule, like grants: a folder with a grant on it is not deleted.
CREATE TABLE api_token_grants (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    token_id    bigint NOT NULL REFERENCES api_tokens (id) ON DELETE CASCADE,
    action      text   NOT NULL,
    label       text   NOT NULL DEFAULT '',
    environment text   NOT NULL DEFAULT '',
    folder_id   bigint REFERENCES folders (id)
);
CREATE UNIQUE INDEX api_token_grants_unique_key
    ON api_token_grants (token_id, action, label, environment, (coalesce(folder_id, 0)));

GRANT SELECT, INSERT, UPDATE, DELETE ON api_token_grants TO yumdrake_orchestrator;
GRANT USAGE, SELECT ON SEQUENCE api_token_grants_id_seq TO yumdrake_orchestrator;

-- +goose Down
DROP TABLE api_token_grants;
ALTER TABLE api_tokens DROP COLUMN read_only, DROP COLUMN full_access;
