-- +goose NO TRANSACTION
-- +goose Up
-- Partial indexes on the assistant.read rows of audit_log. The assistant
-- activity page and its CSV count reads per request (request index); the usage
-- page counts reads by route over a period (at index). Built CONCURRENTLY so a
-- large audit log is not locked while they are made.
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_log_assistant_read_request_idx
    ON audit_log ((detail->>'request'), at) WHERE action = 'assistant.read';
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_log_assistant_read_at_idx
    ON audit_log (at) WHERE action = 'assistant.read';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS audit_log_assistant_read_at_idx;
DROP INDEX CONCURRENTLY IF EXISTS audit_log_assistant_read_request_idx;
