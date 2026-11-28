-- +goose Up
-- Two least-privilege roles for the services. The role that runs migrations
-- keeps owning every object and is used only to migrate; the orchestrator and
-- the runner connect as the roles below (see "orchestrator migrate", which
-- gives them passwords). Roles are global to a PostgreSQL cluster, so one
-- Yumdrake instance per cluster.
--
-- A role has no privilege on an object this migration did not see, so a later
-- migration that adds a table or sequence must grant on it explicitly.

-- Test databases migrate concurrently in one cluster, so a lost race to create
-- a role is not an error.
-- +goose StatementBegin
DO $$
BEGIN
    BEGIN
        CREATE ROLE yumdrake_orchestrator NOLOGIN;
    EXCEPTION WHEN duplicate_object OR unique_violation THEN
        NULL;
    END;
    BEGIN
        CREATE ROLE yumdrake_runner NOLOGIN;
    EXCEPTION WHEN duplicate_object OR unique_violation THEN
        NULL;
    END;
END
$$;
-- +goose StatementEnd

-- What the orchestrator hands a runner for a leg (the freezes in force, for the
-- resolve leg), so the runner needs no access to the tables it comes from.
ALTER TABLE legs ADD COLUMN input jsonb;

REVOKE ALL ON ALL TABLES IN SCHEMA public FROM yumdrake_orchestrator, yumdrake_runner;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM yumdrake_orchestrator, yumdrake_runner;
GRANT USAGE ON SCHEMA public TO yumdrake_orchestrator, yumdrake_runner;

-- Orchestrator: read and write everything, but only append to the audit log.
-- +goose StatementBegin
DO $$
DECLARE
    tbl text;
BEGIN
    FOR tbl IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename NOT IN ('audit_log', 'goose_db_version') LOOP
        EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON public.%I TO yumdrake_orchestrator', tbl);
    END LOOP;
END
$$;
-- +goose StatementEnd
GRANT SELECT, INSERT ON audit_log TO yumdrake_orchestrator;
GRANT SELECT ON goose_db_version TO yumdrake_orchestrator;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO yumdrake_orchestrator;

-- Runner: read what it needs to execute, write only its own progress, log
-- lines, events and heartbeat. It never writes runs, and it has no privilege on
-- users, groups, group_members, idp_group_mappings, grants, api_tokens,
-- approvals, audit_log, instance_settings, freezes, notifications, job_sources
-- or folders.
GRANT SELECT ON runs, run_steps, legs, operations, inventory_snapshots, github_connections,
    log_lines, log_archives, runners TO yumdrake_runner;
-- The AWS account secrets for discovery stay out of the runner's reach.
GRANT SELECT (id, name, account_id, discovery_method, discovery_role_arn, discovery_external_id,
    discovery_access_key_id, deploy_method, deploy_role_arn, deploy_external_id,
    deploy_access_key_id, deploy_secret_ciphertext, created_at) ON aws_accounts TO yumdrake_runner;
GRANT UPDATE ON legs, operations, runners TO yumdrake_runner;
GRANT INSERT ON operations, log_lines, system_events, runners TO yumdrake_runner;
GRANT SELECT ON goose_db_version TO yumdrake_runner;
-- +goose StatementBegin
DO $$
DECLARE
    seq text;
BEGIN
    FOR seq IN
        SELECT s.relname
        FROM pg_class s
        JOIN pg_depend d ON d.objid = s.oid AND d.deptype IN ('a', 'i')
        JOIN pg_class t ON t.oid = d.refobjid
        WHERE s.relkind = 'S'
          AND s.relnamespace = 'public'::regnamespace
          AND t.relname IN ('operations', 'log_lines', 'system_events', 'runners')
    LOOP
        EXECUTE format('GRANT USAGE, SELECT ON SEQUENCE public.%I TO yumdrake_runner', seq);
    END LOOP;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- The roles stay: they are cluster-global and may belong to other databases.
ALTER TABLE legs DROP COLUMN input;
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM yumdrake_orchestrator, yumdrake_runner;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM yumdrake_orchestrator, yumdrake_runner;
REVOKE USAGE ON SCHEMA public FROM yumdrake_orchestrator, yumdrake_runner;
