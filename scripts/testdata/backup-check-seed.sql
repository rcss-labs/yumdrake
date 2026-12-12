-- Seed for scripts/backup-check-ci.sh: the smallest data that makes every key
-- table of `backup-check` (users, runs, legs, run_steps, audit_log) non-empty
-- in a freshly migrated database. All values are obvious fakes. The audit event
-- is left for the sealer to chain: backup-check reports it as waiting, not broken.
-- Run it with psql -v ON_ERROR_STOP=1 so a failure stops the script.
BEGIN;

INSERT INTO users (email, name, source, password_hash)
VALUES ('backup-check@example.invalid', 'Backup check', 'local', 'not-a-real-password-hash');

INSERT INTO folders (name) VALUES ('backup-check');

INSERT INTO job_sources (folder_id, repo, branch, path, job_id, title)
VALUES ((SELECT id FROM folders WHERE name = 'backup-check'),
        'example/backup-check', 'main', 'jobs/backup-check.yaml', 'backup-check', 'Backup check');

INSERT INTO inventory_snapshots (commit_sha, inventory, active, activated_at)
VALUES ('0000000000000000000000000000000000000000', '{}'::jsonb, true, now());

INSERT INTO runs (kind, job_source_id, job_id, job_snapshot, inventory_snapshot_id, folder_id, selection,
                  state, requested_by, via)
VALUES ('deploy',
        (SELECT id FROM job_sources WHERE job_id = 'backup-check'),
        'backup-check',
        '{}'::jsonb,
        (SELECT id FROM inventory_snapshots WHERE commit_sha = '0000000000000000000000000000000000000000'),
        (SELECT id FROM folders WHERE name = 'backup-check'),
        '{}'::jsonb,
        'succeeded',
        (SELECT id FROM users WHERE email = 'backup-check@example.invalid'),
        'cli');

INSERT INTO run_steps (run_id, name, use, position)
VALUES ((SELECT id FROM runs WHERE job_id = 'backup-check'), 'backup-check-step', 'example/noop', 0);

INSERT INTO legs (run_id, step_id, kind, state)
VALUES ((SELECT id FROM runs WHERE job_id = 'backup-check'),
        (SELECT id FROM run_steps WHERE name = 'backup-check-step'),
        'step', 'succeeded');

INSERT INTO audit_log (at, actor_id, actor, action, target_type, target_id)
VALUES (now(),
        (SELECT id FROM users WHERE email = 'backup-check@example.invalid'),
        'backup-check@example.invalid', 'backup_check.seed', 'run',
        (SELECT id::text FROM runs WHERE job_id = 'backup-check'));

COMMIT;
