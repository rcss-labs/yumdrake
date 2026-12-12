# Check that a backup restores

A backup you have never restored is a guess. `yumdrake-orchestrator backup-check` restores a dump made as in [Back up](../operations.md#back-up-compose) into a new scratch database, checks it, and drops the scratch database again. Run it weekly, and before you rely on a new kind of backup.

## What it does

`yumdrake-orchestrator backup-check --dump FILE` does these steps in order:

1. Creates a scratch database on the server you name. Its name is `yumdrake_backup_check_` and 12 random hex characters, unless you set one with `--scratch-database`.
2. Restores `FILE` into it with `pg_restore --no-owner --no-privileges --exit-on-error`.
3. Checks the migration version. It must equal the newest migration this release knows.
4. Checks that the tables `users`, `runs`, `legs`, `run_steps` and `audit_log` exist and have rows. Use `--allow-empty` for a new installation that has no runs yet.
5. Checks the [audit chain](../operations.md#verify-the-audit-chain) of the restored database. This is read-only.
6. Drops the scratch database. This also happens when a check fails.

All the checks run after a successful restore, even when one of them fails. The exit code is the code of the first failure.

The check never writes to a live database:

- It refuses, with exit code 2, a scratch name that is a system database such as `template1`, the database named in its own server URL, or the database name of `YUMDRAKE_DATABASE_URL` or `YUMDRAKE_MIGRATE_DATABASE_URL`. The names are compared on any host.
- It creates the scratch database only if the name is free. If the name is taken, the check fails and drops nothing.
- It drops only a database that this run created.

Run the check with the release of Yumdrake that took the backup. A dump from an older release has an older migration version and fails with exit code 4.

## Settings

The command reads only these variables. It does not read the orchestrator's settings, so it can run on a spare host with no Valkey and no secret keys.

| Variable | Required | Meaning |
| --- | --- | --- |
| `YUMDRAKE_BACKUP_CHECK_DATABASE_URL` | yes | The server to restore into, as a `postgres://` URL. Its database (for example `postgres`) is used only to create and drop the scratch database. The role needs `CREATEDB`. For `pg_restore`, only libpq's own URL parameters are kept (such as `sslmode`, `sslrootcert`, `connect_timeout`, `application_name`); other parameters are used only for the check's own connection. |
| `YUMDRAKE_BACKUP_CHECK_DATABASE_PASSWORD` | no | The password of that role. Keep it out of the URL and out of shell history. |
| `YUMDRAKE_DATABASE_URL` | no | The live database. Its database name is refused as a scratch name. |
| `YUMDRAKE_MIGRATE_DATABASE_URL` | no | The live owner database. Its database name is refused as a scratch name. |
| `YUMDRAKE_BACKUP_CHECK_SLACK_WEBHOOK_URL` | no | A Slack incoming webhook. It must be `https`. When the check fails (any non-zero exit once the flags and variables are valid, a refused scratch name included), it posts `Yumdrake backup check failed (exit N): ...`. A bad flag or variable is only printed. When it is not set, the check logs that it does not post. The Slack message has only the first line of the failure, so restore output with row data stays in the log. |

| Flag | Default | Meaning |
| --- | --- | --- |
| `--dump FILE` | required | The `pg_dump -Fc` file to restore. |
| `--pg-restore PATH` | `pg_restore` from `PATH` | The restore program. Its major version must be at least the one that wrote the dump. |
| `--scratch-database NAME` | generated | The scratch database name. Refused if it is a live or system database. |
| `--allow-empty` | off | Accept key tables that exist but have no rows. |
| `--timeout DURATION` | `1h` | A Go duration, the time limit for the whole run. |

`-h` prints the usage.

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Passed: the dump restored and every check held. |
| `1` | Could not check: the server is unreachable, `pg_restore` was not found, the scratch database could not be dropped, or the time limit (`--timeout`) ran out. |
| `2` | Usage error, a bad variable, or a refused scratch name. |
| `3` | The dump is missing, or `pg_restore` could not load it. |
| `4` | The migration version differs from the one this release knows. |
| `5` | A key table is missing, or it is empty and `--allow-empty` is not set. |
| `6` | The audit chain does not verify. |

## Run it on Compose

The orchestrator image has no PostgreSQL client. The check runs in the `postgres` image instead, which has `pg_restore`. The steps below copy the orchestrator binary out of its image and run it on the Compose network.

Run them in `deploy/compose`. `YUMDRAKE_IMAGE_REPO` and `YUMDRAKE_VERSION` are the values in `.env`. Set `YUMDRAKE_BACKUP_CHECK_DATABASE_PASSWORD` to the value of `YUMDRAKE_DATABASE_PASSWORD` in `.env`, without printing it. The Compose `yumdrake` role owns the server, so it can create and drop databases.

```sh
BACKUP_DIR=/var/backups/yumdrake
docker create --name yd-bin "$YUMDRAKE_IMAGE_REPO/yumdrake-orchestrator:$YUMDRAKE_VERSION"
docker cp yd-bin:/yumdrake-orchestrator "$BACKUP_DIR/yumdrake-orchestrator" && docker rm yd-bin
docker run --rm --network yumdrake-compose_default \
  -v "$BACKUP_DIR:/b:ro" \
  -e YUMDRAKE_BACKUP_CHECK_DATABASE_URL='postgres://yumdrake@postgres:5432/postgres?sslmode=disable' \
  -e YUMDRAKE_BACKUP_CHECK_DATABASE_PASSWORD \
  -e YUMDRAKE_BACKUP_CHECK_SLACK_WEBHOOK_URL \
  postgres:19.0-alpine3.24 /b/yumdrake-orchestrator backup-check --dump /b/yumdrake-db.dump
```

- Compose names the network after the project, `yumdrake-compose`, so the network is `yumdrake-compose_default`.
- The scratch database is created on the same `postgres` server as the live database, under another name. The server needs room for one more copy of the data while the check runs.
- Pass `YUMDRAKE_BACKUP_CHECK_SLACK_WEBHOOK_URL` only if it is set in your shell. If it is not set, the check logs that it does not post.
- The command exits with the check's exit code, so a cron job or a script can read it.

The recipe does not pass `YUMDRAKE_DATABASE_URL`, so the live name `yumdrake` is protected by the rule that an existing name is never created over or dropped; add `-e YUMDRAKE_DATABASE_URL` with the live URL if you also want the name refused up front.

## Run it weekly

On the Docker host, put a small wrapper script in `/usr/local/bin/yumdrake-weekly-backup-check.sh`. It dumps the database first, as in [Back up](../operations.md#back-up-compose), and then runs the check from above:

```bash
#!/usr/bin/env bash
# Weekly: dump the Compose database, then check that the dump restores.
set -euo pipefail

BACKUP_DIR=/var/backups/yumdrake
cd /opt/yumdrake/deploy/compose
set -a
. /etc/yumdrake/backup-check.env
set +a

(umask 077 && mkdir -p "$BACKUP_DIR")
docker compose exec -T postgres pg_dump -U yumdrake -Fc yumdrake > "$BACKUP_DIR/yumdrake-db.dump.tmp"
mv "$BACKUP_DIR/yumdrake-db.dump.tmp" "$BACKUP_DIR/yumdrake-db.dump"

docker rm -f yd-bin >/dev/null 2>&1 || true
docker create --name yd-bin "$YUMDRAKE_IMAGE_REPO/yumdrake-orchestrator:$YUMDRAKE_VERSION" >/dev/null
docker cp yd-bin:/yumdrake-orchestrator "$BACKUP_DIR/yumdrake-orchestrator"
docker rm yd-bin >/dev/null

docker run --rm --network yumdrake-compose_default \
  -v "$BACKUP_DIR:/b:ro" \
  -e YUMDRAKE_BACKUP_CHECK_DATABASE_URL='postgres://yumdrake@postgres:5432/postgres?sslmode=disable' \
  -e YUMDRAKE_BACKUP_CHECK_DATABASE_PASSWORD \
  -e YUMDRAKE_BACKUP_CHECK_SLACK_WEBHOOK_URL \
  postgres:19.0-alpine3.24 /b/yumdrake-orchestrator backup-check --dump /b/yumdrake-db.dump
```

The script writes the dump to a `.tmp` file and renames it only when `pg_dump` succeeds, so a failed dump leaves the last good dump in place.

The env file `/etc/yumdrake/backup-check.env` sets `YUMDRAKE_IMAGE_REPO`, `YUMDRAKE_VERSION`, `YUMDRAKE_BACKUP_CHECK_DATABASE_PASSWORD` and `YUMDRAKE_BACKUP_CHECK_SLACK_WEBHOOK_URL`. Make it readable only by the user that runs cron (`chmod 600`). Change `YUMDRAKE_VERSION` in it with each upgrade, so the check uses the release that took the backup.

Then add this line to the crontab of that user, to run it on Monday at 04:17:

```cron
17 4 * * 1 /usr/local/bin/yumdrake-weekly-backup-check.sh >> /var/log/yumdrake-backup-check.log 2>&1
```

If the dump fails, the script stops before the check, so no Slack message is posted. Watch the log for that.

An ECS scheduled task, or a Yumdrake schedule (see [Schedule a run](schedule-a-run.md)), can run the same command. It needs `pg_restore` on its `PATH`, or `--pg-restore` set to its path.

## On ECS with RDS

RDS keeps automated backups, with point-in-time recovery, for `database_backup_retention_days`. The check needs a dump file, so restore the latest automated backup to a temporary instance, dump it, check the dump, and delete the instance:

1. Restore the latest restorable time to a temporary instance. The restored instance keeps the master user and password of the source. Give it the same subnet group and a security group that lets your host reach it.

   ```sh
   aws rds restore-db-instance-to-point-in-time \
     --source-db-instance-identifier <yumdrake-db-instance> \
     --target-db-instance-identifier <yumdrake-backup-check-temp> \
     --use-latest-restorable-time \
     --profile <profile> --region <region>
   ```

2. Wait until it is available, then read its endpoint:

   ```sh
   aws rds wait db-instance-available --db-instance-identifier <yumdrake-backup-check-temp> --profile <profile> --region <region>
   aws rds describe-db-instances --db-instance-identifier <yumdrake-backup-check-temp> \
     --query 'DBInstances[0].Endpoint.Address' --output text --profile <profile> --region <region>
   ```

3. Dump it from a host or task that has the PostgreSQL 19 client. Give the password through `PGPASSWORD` from your secret store, not on the command line:

   ```sh
   PGPASSWORD="$DB_PASSWORD" pg_dump -Fc -h <endpoint> -U <master user> -d yumdrake -f yumdrake-db.dump
   ```

4. Run `backup-check` against a server you choose, with `pg_restore` 19 on its `PATH` (or `--pg-restore`). The check creates its own scratch database, so the temporary instance can be that server too.

5. Delete the temporary instance. If deletion protection is on, turn it off first.

   ```sh
   aws rds delete-db-instance --db-instance-identifier <yumdrake-backup-check-temp> \
     --skip-final-snapshot --delete-automated-backups --profile <profile> --region <region>
   ```

## Leftover scratch databases

The check drops its scratch database on every path. A killed process, such as one stopped with `kill -9` or a host that reboots, can still leave one behind. A failed drop exits with code 1. To list the leftovers:

```sh
docker compose exec -T postgres psql -U yumdrake -d postgres \
  -c "SELECT datname FROM pg_database WHERE datname LIKE 'yumdrake_backup_check_%'"
```

Drop each name you have checked, for example with `DROP DATABASE "yumdrake_backup_check_<12 hex>" WITH (FORCE)`. Never drop a database whose name does not start with `yumdrake_backup_check_`.

## How Yumdrake tests it

The weekly workflow `.github/workflows/backup-check.yml` runs the same check in CI. It migrates a fresh database, loads the fixtures in `scripts/testdata/backup-check-seed.sql`, dumps the database, and restores the dump with this command, through `scripts/backup-check-ci.sh`. The script expects three things: the good dump passes (exit 0), a copy cut to half its size is refused (exit 3), and no `yumdrake_backup_check_` database is left behind. It also runs on manual starts and on pull requests that change the feature or the migrations.

When a scheduled run fails, the workflow posts to Slack with the repository secret `BACKUP_CHECK_SLACK_WEBHOOK_URL`. When that secret is not set, the workflow logs a line that it did not post.
