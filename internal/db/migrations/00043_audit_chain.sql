-- +goose Up
-- The hash chain of the audit log. audit_log stays as it is (append-only, no
-- column is added, so no row of it is ever updated). Each audit event gets one
-- audit_chain row once it is sealed: its place in the chain (seq, gapless from
-- 1), the hash of the event before it, and its own hash (see
-- internal/audit/chain.go for what is hashed). audit_chain is append-only too.
--
-- Events are sealed after they commit, not in the writer's transaction: a
-- writer only adds its id to audit_unsealed (a trigger), and the orchestrator's
-- sealer chains the waiting ids in id order under an advisory lock. So writers
-- never wait for one another, and an event whose transaction rolls back never
-- reaches the chain. An event committed late, after higher ids were sealed,
-- simply gets a later seq: the chain order is the seal order.
CREATE TABLE audit_chain (
    seq       bigint      PRIMARY KEY CHECK (seq > 0),
    audit_id  bigint      NOT NULL UNIQUE REFERENCES audit_log (id),
    prev_hash text        NOT NULL CHECK (prev_hash ~ '^[0-9a-f]{64}$'),
    hash      text        NOT NULL CHECK (hash ~ '^[0-9a-f]{64}$'),
    sealed_at timestamptz NOT NULL
);

-- +goose StatementBegin
CREATE FUNCTION audit_chain_refuse_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_chain is append-only: % is not allowed', TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER audit_chain_no_row_change
    BEFORE UPDATE OR DELETE ON audit_chain
    FOR EACH ROW EXECUTE FUNCTION audit_chain_refuse_change();
CREATE TRIGGER audit_chain_no_truncate
    BEFORE TRUNCATE ON audit_chain
    FOR EACH STATEMENT EXECUTE FUNCTION audit_chain_refuse_change();

-- The audit events waiting to be sealed. The sealer deletes a row in the
-- transaction that inserts its audit_chain row.
CREATE TABLE audit_unsealed (
    audit_id bigint PRIMARY KEY REFERENCES audit_log (id)
);

-- +goose StatementBegin
CREATE FUNCTION audit_log_queue_seal() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO audit_unsealed (audit_id) VALUES (NEW.id);
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER audit_log_queue_seal
    AFTER INSERT ON audit_log
    FOR EACH ROW EXECUTE FUNCTION audit_log_queue_seal();

-- Every event written before this migration waits to be sealed too.
INSERT INTO audit_unsealed (audit_id) SELECT id FROM audit_log ORDER BY id;

GRANT SELECT, INSERT ON audit_chain TO yumdrake_orchestrator;
GRANT SELECT, INSERT, DELETE ON audit_unsealed TO yumdrake_orchestrator;

-- +goose Down
DROP TRIGGER audit_log_queue_seal ON audit_log;
DROP FUNCTION audit_log_queue_seal();
DROP TABLE audit_unsealed;
DROP TRIGGER audit_chain_no_truncate ON audit_chain;
DROP TRIGGER audit_chain_no_row_change ON audit_chain;
DROP FUNCTION audit_chain_refuse_change();
DROP TABLE audit_chain;
