-- +goose NO TRANSACTION
-- +goose Up
-- Partial indexes on the assistant.read rows of audit_log. The assistant
-- activity page and its CSV count reads per request (request index); the usage
-- page counts reads by route over a period (at index). Built CONCURRENTLY so a
-- large audit log is not locked while they are made. Each index is dropped
-- first: a build cut short (for example by YUMDRAKE_MIGRATE_TIMEOUT) leaves an
-- INVALID index behind and goose does not record the version, so the next run
-- drops it and builds it again instead of skipping it.
DROP INDEX CONCURRENTLY IF EXISTS audit_log_assistant_read_request_idx;
CREATE INDEX CONCURRENTLY audit_log_assistant_read_request_idx
    ON audit_log ((detail->>'request'), at) WHERE action = 'assistant.read';
DROP INDEX CONCURRENTLY IF EXISTS audit_log_assistant_read_at_idx;
CREATE INDEX CONCURRENTLY audit_log_assistant_read_at_idx
    ON audit_log (at) WHERE action = 'assistant.read';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS audit_log_assistant_read_at_idx;
DROP INDEX CONCURRENTLY IF EXISTS audit_log_assistant_read_request_idx;
