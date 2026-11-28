# Read logs and the System health page

## Run logs

Every run keeps a log, written by the runners as the legs run. Open a run and use the console:

- Filter by **step**, **service** and **level** (`info`, `ok`, `warn`, `error`), or search for text.
- Download the full log.
- The log is live while the run is active. If your connection drops, the page reconnects and carries on without repeating or skipping lines.

You need `view_logs` for the run's label, environment and folder. Without it you still see the state and the plan.

From the CLI:

```sh
yumdrake runs log 12 --service billing --level error
yumdrake runs watch 12 --logs
```

Logs never contain env file values or raw AWS error messages. AWS failures are named by their error code and request ID.

### Where logs are stored

Log lines are first stored in PostgreSQL. If you set an archive (`YUMDRAKE_LOG_ARCHIVE_DIR`, or `YUMDRAKE_LOG_BUCKET` on S3), the logs of legs that have been settled for an hour are moved there, encrypted, and are still served by the API. The Compose setup archives to the `log-archive` volume. Without an archive, logs stay in PostgreSQL. There is no setting that deletes archived logs from a directory; on S3, the bucket's lifecycle rule does (`log_archive_retention_days` in the Terraform example). See [Operations](../operations.md#logs-and-retention).

## Service logs

The orchestrator and the runner write to standard output. With Compose:

```sh
docker compose logs -f orchestrator
docker compose logs --tail 100 runner caddy
```

On ECS they go to the CloudWatch log groups `/<name>/orchestrator` and `/<name>/runner`. Set `YUMDRAKE_LOG_LEVEL=debug` for more.

## System health

**Admin, System health** needs `manage_connections`. It shows, at the top, a list of **problems** in words, and then the details:

| Section | What it shows |
| --- | --- |
| Runners | Every runner that reported recently, its version, its concurrency and how many legs it is running. A runner silent for `YUMDRAKE_RUNNER_GONE_AFTER` (2 minutes) is not counted. |
| Queue | Queued legs, how long the oldest has waited, and active runs. |
| Sync | When the inventory and each job were last checked and any sync error. |
| Connections | The last result for each AWS account, GitHub connection and the Slack token: when it last worked, when it last failed and the error code. |
| Notifications | Pending and failed notifications. |
| Recent failures | Counts of lease expiries, log batches that could not be stored and failed syncs, in the last hour and day. |

Problems it reports include: no runner has reported for a while, the oldest queued leg has waited too long, the inventory was never checked or is stale, log batches could not be stored, leases expired, notifications failed, and an AWS account, GitHub connection or Slack failed its last attempt.

## What to check first

| Symptom | Look at |
| --- | --- |
| Runs sit in `resolving` or `queued` | Runners, then Queue. |
| A job or the inventory is out of date | Sync, then the GitHub connection. |
| A plan fails at "service exists" or "image exists" | Connections: the AWS account. |
| Nobody gets Slack messages | Connections (Slack) and Notifications. |

The same data is in `GET /api/v1/system/health`, and the process-level endpoints `/healthz` and `/readyz` are described in [Operations](../operations.md#health-endpoints).
