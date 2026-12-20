# Operations

How to run, watch, upgrade, back up and repair a Yumdrake installation. Commands for Docker Compose are run in `deploy/compose`; see [Installation](installation.md) for the first setup. The ECS setup is described in [Installation](installation.md#terraform-example-on-ecs).

## Orchestrator and runner commands

Both binaries are the entrypoint of their images, so with Compose you run them through `docker compose exec`.

| Command | Does |
| --- | --- |
| `yumdrake-orchestrator` | With no subcommand, starts the service. |
| `yumdrake-orchestrator version` | Prints the build version. |
| `yumdrake-orchestrator healthcheck` | Runs a health check against the service's own address (`YUMDRAKE_HTTP_ADDR`). Used by the container health check. |
| `yumdrake-orchestrator migrate` | Applies the schema migrations with the database owner connection, then gives the two service roles their passwords. Prints `migrated`. See [Database roles](#database-roles). |
| `yumdrake-orchestrator create-admin --email E --name N` | Creates a local user in the admin group `Administrators`. The password is read from standard input and must be at least 12 characters. Prints `created`. |
| `yumdrake-orchestrator unlock --email E` | Clears every failed sign-in counter of one email (each client address's and the all-addresses one). Prints `unlocked` and writes an `auth.unlock` audit entry. The email is matched ignoring case and spaces. |
| `yumdrake-orchestrator reset-password --email E` | Makes a one-time reset link for a local, enabled user, valid for 24 hours. Prints `reset link:` and `expires:`. Needs `YUMDRAKE_PUBLIC_URL`. See [Change or reset a password](how-to/change-or-reset-a-password.md#break-glass-from-the-command-line). |
| `yumdrake-orchestrator verify-audit` | Walks the audit hash chain in the database, read-only, and reports the first break. Prints `audit chain intact:` or `audit chain BROKEN:`. See [Verify the audit chain](#verify-the-audit-chain). |
| `yumdrake-orchestrator backup-check --dump FILE` | Restores a `pg_dump -Fc` file into a scratch database, checks its schema, data and audit chain, and drops the scratch database; it reads only its own `YUMDRAKE_BACKUP_CHECK_*` variables. See [Check that a backup restores](how-to/check-that-a-backup-restores.md). |
| `yumdrake-runner` | With no subcommand, starts the service. |
| `yumdrake-runner version` | Prints the build version. |
| `yumdrake-runner healthcheck` | Health check against `YUMDRAKE_HEALTH_ADDR`. |
| `yumdrake-runner local-deploy-public-key` | Prints the public key for `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY` (a public value), to set as `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY` on the orchestrator. Local secrets mode only. |

`create-admin`, `unlock`, `reset-password` and `migrate` use the orchestrator's own environment (database and secrets). Exit codes: `0` success, `1` failure (for example the email already exists, or no user has it), `2` usage error.

```sh
printf '%s\n' "$PASSWORD" | docker compose exec -T orchestrator \
  /yumdrake-orchestrator create-admin --email admin@example.com --name Admin
docker compose exec -T orchestrator /yumdrake-orchestrator unlock --email admin@example.com
docker compose exec -T orchestrator /yumdrake-orchestrator reset-password --email admin@example.com
```

Sign-in is limited per client address, so one client cannot lock an account for others. Many addresses working together can still reach the limit of 100 attempts per email in 15 minutes and lock it, including the break-glass admin. `unlock` is the remedy; see [Security](security.md). Take the password from your secret store rather than typing it into the shell, so it stays out of shell history.

### Verify the audit chain

`verify-audit` checks the audit log in the database, in one read-only transaction. It needs no Valkey. It reads the orchestrator's own environment, so every other orchestrator variable must be valid. It checks that:

- the chain has no gaps, and each event's `prev_hash` is the hash of the event before it;
- each `hash` can be recomputed from its event;
- no event in the chain is missing from the audit log;
- no event is left out of the chain. An event still waiting to be chained is reported as waiting, not as a break.

Exit codes: `0` intact, `1` could not check (for example the database cannot be reached), `2` usage or configuration error, `3` broken. When the chain is broken, the output names the first break, by sequence number or, for events left out of the chain, by audit event id, and the checked count is the number of events before it.

Intact output looks like `audit chain intact: 1204 events, head seq 1204 <hash>`, with a line for events waiting to be chained when there are any. A passing check does not prove that the database was not rewritten. For that, compare the database with a copy kept outside it. See [Stream the audit log](how-to/stream-the-audit-log.md).

## Database roles

Yumdrake uses three PostgreSQL roles so that a compromised runner cannot rewrite access control or the audit log.

| Role | Used by | Can |
| --- | --- | --- |
| The owner (the role that created the database objects) | Only `yumdrake-orchestrator migrate` and migrations at start-up | Everything. Never give it to a service. |
| `yumdrake_orchestrator` | The orchestrator | Read and write all tables except the audit log and its hash chain, which it can only read and append to. |
| `yumdrake_runner` | The runners | Read what a run needs, update leg and operation rows, insert operations, log lines and system events, and keep its heartbeat. It can update any leg row, not only its own, and it never writes runs. No access to users, groups, grants, API tokens, approvals, instance settings, freezes or the audit log. The freeze check that decides whether a run may start is made by the orchestrator when the run moves to running; the runner only shows the freezes it was handed when planning. |

Set it up once, and after each upgrade, with the owner connection:

1. Set `YUMDRAKE_MIGRATE_DATABASE_URL` and `YUMDRAKE_MIGRATE_DATABASE_PASSWORD` to the owner, and `YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD` and `YUMDRAKE_RUNNER_DATABASE_PASSWORD` to two different generated passwords.
2. Run `yumdrake-orchestrator migrate` as a one-off task. It applies the migrations and gives each role its password (stored as a SCRAM-SHA-256 verifier; the plain password never reaches the server).
3. Start the services with `YUMDRAKE_DATABASE_URL` naming `yumdrake_orchestrator` for the orchestrator and `yumdrake_runner` for each runner, each with its own password. The services do not need the owner or the two password variables above.

Outside `YUMDRAKE_ENV=dev`, a service that finds itself connected as a superuser or as the owner refuses to start and names this section. In development it logs a warning, and `YUMDRAKE_MIGRATE_ON_START=true` with the single development connection keeps working.

PostgreSQL roles belong to the whole cluster, not to one database. Run one Yumdrake instance per PostgreSQL cluster, or give each instance its own cluster, because two instances would share the same two roles and their passwords.

## Health endpoints

The orchestrator and the runner serve:

- `GET /healthz`: liveness. Always `200` with `{"status":"ok"}`. Runs no checks.
- `GET /readyz`: readiness. Runs the `postgres` and `valkey` checks, each with a 2-second timeout, and answers `200` with status `ok`, or `503` with status `unavailable`. The body lists each check as `ok` or `failed`. The orchestrator's body also reports the notification queue.

The orchestrator serves them on `YUMDRAKE_HTTP_ADDR` (`:8080`), the runner on `YUMDRAKE_HEALTH_ADDR` (`127.0.0.1:8081`). Point your load balancer's health check at the orchestrator's `/readyz`.

With `prometheus` in `YUMDRAKE_METRICS`, the orchestrator also has a third listener, `YUMDRAKE_METRICS_ADDR` (`:9464`), that serves only `GET /metrics`; every other path there answers `404`. See [Prometheus](#prometheus).

A runner that is up but cannot reach the database or Valkey fails readiness. A Valkey outage does not stop deployments (the engine's sweep timer alone moves runs), but sign-in with a password does stop: it answers `503`, while CLI tokens keep working.

## Monitoring and metrics

`YUMDRAKE_METRICS` is a comma-separated list of `emf` and `prometheus`. Leave it empty to turn both off. Each item may appear once, with no spaces.

With `emf` in `YUMDRAKE_METRICS`, the orchestrator writes CloudWatch **embedded metric format** lines to standard output every `YUMDRAKE_METRICS_INTERVAL` (once a minute by default), in the namespace `Yumdrake`. On ECS with the `awslogs` driver, CloudWatch turns them into metrics. Anywhere else, ship standard output to something that understands the format, or leave metrics off. `YUMDRAKE_METRICS_DIMENSIONS` adds the same dimensions to every metric.

`YUMDRAKE_METRICS_INTERVAL` sets how often the lines are written. It can be `10s`, `30s` or a multiple of `60s`; the default is `60s`. Under `60s`, every metric is written as a CloudWatch **high-resolution** metric (`"StorageResolution": 1`), so CloudWatch keeps one-second data and an alarm may use a period of 10 or 30 seconds. At `60s` or more the output is exactly as it was.

The window is the interval. A counter such as `AWSThrottles` counts what happened since the last line, so at `10s` it is a count per 10 seconds, and each event is counted once. A CloudWatch `Sum` over 60 seconds is still the total for that minute, so alarms on a counter should use `Sum`. A `Maximum` or `Average` of a counter would mean "the busiest 10 seconds" or "the mean per 10 seconds", not per minute. The gauges (`QueueDepth`, `OldestQueuedLegAge`, `ActiveRunners`, `RunnerUtilization`, `SyncAge`, `NotificationsPending` and the audit ones) are read at the moment of the line and do not depend on the interval. Only the replica that holds the PostgreSQL advisory lock writes, as before; if it stops, another takes over within one interval.

A short interval has a price. The log volume of the orchestrator is 6 times larger at `10s`. High-resolution custom metrics cost more than standard ones, and CloudWatch alarms with a period under 60 seconds cost more than standard alarms. Keep `60s` unless you need the finer data.

The example Terraform alarms use a 60-second period with `Sum`, `Maximum` or `Minimum`, so they mean the same at any interval and need no change.

| Metric | Unit | Meaning |
| --- | --- | --- |
| `QueueDepth` | Count | Legs waiting for a runner. |
| `OldestQueuedLegAge` | Seconds | How long the oldest queued leg has waited. |
| `ActiveRunners` | Count | Runners seen within `YUMDRAKE_RUNNER_GONE_AFTER`. |
| `RunnerUtilization` | Percent | Legs queued or in flight as a percentage of the live runners' slots; above 100 while legs wait. Runner scaling follows it. |
| `ExpiredLeases` | Count | Leases that ran out in the last window. |
| `RunsFinished` | Count | Runs that finished in the window. |
| `RunsFailed` | Count | Of those, runs that ended `failed` or `partially_succeeded`. |
| `RunDuration` | Seconds | One sample per finished run that has a start time. |
| `SyncAge` | Seconds | Age of the oldest "last check" among the inventory and the job sources that have been checked. Absent when none has. |
| `LogPersistenceFailures` | Count | Log batches that could not be stored. |
| `AWSThrottles` | Count | Throttling answers AWS gave the orchestrator or a runner in the window. Each service records its count every 10 seconds. |
| `NotificationFailures` | Count | Notifications given up on. |
| `NotificationsPending` | Count | Notifications waiting to be sent. |
| `AuditChainLag` | Seconds | How long the oldest audit event not yet in the hash chain has waited; 0 when none waits. |
| `AuditStreamPending` | Count | Audit events waiting to be delivered, all targets together. |
| `AuditStreamLag` | Seconds | How long the oldest audit event waiting for a target has waited since it was sealed; the largest of the targets. 0 when none waits. |
| `Deployments` | Count | One per deploy marker: a service updated by a finished run. Dimensions `Service` and `Environment`, plus `YUMDRAKE_METRICS_DIMENSIONS`. |
| `Restores` | Count | One per restore marker, with the same dimensions as `Deployments`. |

`Deployments` and `Restores` are written per marker, when a run finishes, not every minute. A value of 1 marks the time of the deploy or restore. See [Mark deploys in CloudWatch and Coralogix](how-to/mark-deploys-in-cloudwatch-and-coralogix.md) for how to show them on your graphs.

The **System health** page shows the same facts without CloudWatch; see [Read logs and the System health page](how-to/read-logs-and-system-health.md). Deploy markers share the notification outbox: a marker given up counts in `NotificationFailures`, and a marker waiting for a retry counts in `NotificationsPending` and in System health's pending figures. An alarm on `NotificationFailures` therefore also fires on a dashboard permission mistake.

### Prometheus

With `prometheus` in `YUMDRAKE_METRICS`, the orchestrator serves Prometheus text format at `GET /metrics` on `YUMDRAKE_METRICS_ADDR` (`:9464`). Any Prometheus-compatible scraper can read it.

The endpoint has 20 metric families. Each one is listed below, with its type, its labels and what it means.

| Name | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `yumdrake_build_info` | gauge | `version` | Always 1; the version of this orchestrator. |
| `yumdrake_legs` | gauge | `state`: `queued`, `claimed`, `running` | Legs waiting for a runner or in a runner's hands, by state. |
| `yumdrake_oldest_queued_leg_age_seconds` | gauge | none | How long the oldest queued leg has waited; 0 when none is queued. |
| `yumdrake_runs` | gauge | `state`: the seven states that are not final | Runs that have not finished, by state. |
| `yumdrake_runners_active` | gauge | none | Runners seen within the runner-gone time. |
| `yumdrake_runner_slots` | gauge | none | Legs the active runners can execute at once. |
| `yumdrake_runner_slots_busy` | gauge | none | Slots the active runners report as busy. |
| `yumdrake_runner_utilization_ratio` | gauge | none | Legs queued or in flight divided by the active runners' slots. Above 1 while legs wait; 1 when legs wait and no runner is active. |
| `yumdrake_notifications_pending` | gauge | none | Notifications waiting to be sent. |
| `yumdrake_sync_age_seconds` | gauge | none | Age of the oldest last check among the inventory and the job sources that have been checked. Absent when none has. |
| `yumdrake_runs_finished_total` | counter | `kind`, `state`, `environment` | Runs that reached a final state. A series appears once a run has finished with those labels. |
| `yumdrake_run_duration_seconds` | histogram | `kind`: `deploy`, `restore` | Time from a run's start to its end, for runs that started. |
| `yumdrake_lease_expirations_total` | counter | none | Leases that ran out before the runner finished or renewed. |
| `yumdrake_log_persistence_failures_total` | counter | none | Log batches that could not be stored. |
| `yumdrake_aws_throttles_total` | counter | none | Throttling answers AWS gave the orchestrator or a runner. |
| `yumdrake_sync_failures_total` | counter | none | Checks of the inventory or a job source that failed. |
| `yumdrake_notification_failures_total` | counter | none | Notifications given up on. |
| `yumdrake_audit_chain_lag_seconds` | gauge | none | How long the oldest audit event not yet in the hash chain has waited; 0 when none waits. |
| `yumdrake_audit_stream_pending` | gauge | `target`: `s3`, `cloudwatch`, `webhook` | Audit events waiting to be delivered, by target. |
| `yumdrake_audit_stream_lag_seconds` | gauge | `target`: `s3`, `cloudwatch`, `webhook` | How long the oldest audit event waiting for a target has waited since it was sealed, by target; 0 when none waits. |

The histogram `yumdrake_run_duration_seconds` has these upper bounds, in seconds: 10, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 14400 and `+Inf`. Each `kind` has its own buckets, with the sum and the count.

**Several replicas.** Every orchestrator replica reads the same numbers from PostgreSQL when it is scraped. So every replica reports the same cluster-wide values. Scrape one address, such as the service's internal DNS name, or aggregate with `max without (instance)`. Never use `sum` across replicas: it multiplies each value by the number of replicas.

**Counters.** The counters and the histogram count from the upgrade that introduced them. Yumdrake does not backfill them from older runs or events. Their values are kept in PostgreSQL, so they survive restarts and failover. Pruning old events and deleting a job do not lower them. Use `rate()` or `increase()` on them.

**Failures.** A scrape answers `503` when the data cannot be read from PostgreSQL. Stale data is never served. Each replica keeps a rendered scrape for 10 seconds, so several scrapers cause one read of the database.

**Labels.** `YUMDRAKE_METRICS_DIMENSIONS` does not apply to Prometheus. It is an EMF setting only. Add labels such as a cluster name in the scrape configuration.

A scrape configuration that scrapes one address:

```yaml
scrape_configs:
  - job_name: yumdrake
    metrics_path: /metrics
    static_configs:
      - targets: ["yumdrake.internal:9464"]
```

When `YUMDRAKE_METRICS_TOKEN` is set, add an `authorization` block. Keep the token in a file that only Prometheus can read, not in the configuration:

```yaml
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/yumdrake-metrics-token
```

Without a token, restrict the port at the network level. Do not expose it to the internet.

The CloudWatch metrics map to these Prometheus series:

| CloudWatch metric | Prometheus series | Note |
| --- | --- | --- |
| `QueueDepth` | `yumdrake_legs{state="queued"}` | The same gauge also has `claimed` and `running`. |
| `OldestQueuedLegAge` | `yumdrake_oldest_queued_leg_age_seconds` | |
| `ActiveRunners` | `yumdrake_runners_active` | |
| `RunnerUtilization` | `yumdrake_runner_utilization_ratio` | A ratio, not a percent: 1 is 100 %. |
| `ExpiredLeases` | `yumdrake_lease_expirations_total` | |
| `RunsFinished` | `yumdrake_runs_finished_total` | One series per `kind`, `state` and `environment`. Add up the series you need. |
| `RunsFailed` | `yumdrake_runs_finished_total` | Select the series with `state` `failed` or `partially_succeeded`. |
| `RunDuration` | `yumdrake_run_duration_seconds` | A histogram: `_bucket`, `_sum` and `_count`. |
| `SyncAge` | `yumdrake_sync_age_seconds` | Absent until a source has been checked. |
| `LogPersistenceFailures` | `yumdrake_log_persistence_failures_total` | |
| `AWSThrottles` | `yumdrake_aws_throttles_total` | |
| `NotificationFailures` | `yumdrake_notification_failures_total` | |
| `NotificationsPending` | `yumdrake_notifications_pending` | |
| `AuditChainLag` | `yumdrake_audit_chain_lag_seconds` | |
| `AuditStreamPending` | `yumdrake_audit_stream_pending` | Add up the `target` series. |
| `AuditStreamLag` | `yumdrake_audit_stream_lag_seconds` | The largest of the `target` series. |

## Alarms

The Terraform example creates five CloudWatch alarms on the `Yumdrake` namespace, each evaluated over 5 one-minute periods, sent to your SNS topic. Missing data counts as breaching, because it means the orchestrator is not emitting.

| Alarm | Fires when | Why it matters |
| --- | --- | --- |
| `oldest-queued-leg-age` | `OldestQueuedLegAge` is above `oldest_queued_leg_age_alarm_seconds` (300 by default) | Runners are missing, stuck or too few. |
| `active-runners` | `ActiveRunners` is below 1 | Nothing can be deployed. |
| `log-persistence-failures` | `LogPersistenceFailures` is above 0 | Run logs are being lost. |
| `notification-failures` | `NotificationFailures` is above 0 | Slack messages are not arriving. |
| `aws-throttles` | `AWSThrottles` is above `aws_throttles_alarm_threshold` (10 by default) in 3 of 5 minutes | AWS is throttling Yumdrake's calls: too many parallel runs, or too small a quota. Lower `YUMDRAKE_LIMIT_PER_ACCOUNT` or ask for a higher quota. |

Yumdrake waits out AWS throttling itself before a call fails: every AWS call is tried up to 10 times, waiting a random time (growing exponentially, at most 20 seconds) between tries, and one call may take up to 3 minutes in all. There is no client-side retry quota, so a burst of parallel deployments is not failed early. Each throttled answer still counts towards `AWSThrottles`, even when a retry then succeeds, so the alarm shows pressure on your quota, not failed calls. A step fails with the AWS error code (for example `ThrottlingException`) only after all tries were throttled.

Consider adding alarms on `ExpiredLeases` (runners dying mid-step) and `SyncAge` (GitHub unreachable or credentials expired).

With Prometheus, the same five checks are these expressions. Each one is the PromQL form of the CloudWatch alarm in the row above it:

- `yumdrake_oldest_queued_leg_age_seconds > 300` for 5 minutes (`oldest-queued-leg-age`).
- `yumdrake_runners_active < 1` for 5 minutes (`active-runners`).
- `increase(yumdrake_log_persistence_failures_total[5m]) > 0` (`log-persistence-failures`).
- `increase(yumdrake_notification_failures_total[5m]) > 0` (`notification-failures`).
- `increase(yumdrake_aws_throttles_total[1m]) > 10` in 3 of 5 minutes (`aws-throttles`). PromQL has no "3 of 5" rule, so count the minutes that match.

Also alert on `absent(yumdrake_build_info)`: it means the orchestrator is not reporting.

For the audit stream, a suggested alarm is `AuditStreamLag` above 900 seconds for 15 minutes, which in PromQL is `yumdrake_audit_stream_lag_seconds > 900`. A second one is `AuditChainLag` above 300 seconds, `yumdrake_audit_chain_lag_seconds > 300`. The Terraform example does not create these. A target that is down shows up as a growing `AuditStreamLag`. See [Stream the audit log](how-to/stream-the-audit-log.md).

## Tracing

With `YUMDRAKE_TRACES=otlp`, the orchestrator and the runners send OpenTelemetry traces over OTLP/HTTP. Tracing is off by default. It sends one span per run, one per leg attempt and one per external change.

Turn it on for the orchestrator and for every runner:

1. Set `YUMDRAKE_TRACES=otlp`.
2. Set `OTEL_EXPORTER_OTLP_ENDPOINT` to the base address of an OTLP/HTTP receiver, such as `http://collector.internal:4318`. Yumdrake adds `/v1/traces` to it. Or set `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` to the full address. One of the two is required. The other `OTEL_*` variables are listed in [OpenTelemetry variables](configuration.md#opentelemetry-variables).
3. To send a share of the runs, set `OTEL_TRACES_SAMPLER=traceidratio` and `OTEL_TRACES_SAMPLER_ARG` to a ratio, such as `0.1`. Every run is sent by default. The decision is made per trace, so a run is kept or dropped whole. The orchestrator and every runner must use the same ratio.

Tracing does not start from an `OTEL_EXPORTER_OTLP_ENDPOINT` alone. Without `YUMDRAKE_TRACES=otlp`, no `OTEL_*` variable is read.

### Two traces per run

A run has two traces. They are linked. Their ids are computed from the run's own records, so Yumdrake stores no trace id.

| Trace | Root span | Contains |
| --- | --- | --- |
| Plan | The resolve leg's span, `yumdrake.leg resolve` | Planning. |
| Execution | `yumdrake.run` | The revalidate and step legs, and under each leg, its external changes. |

The execution root links to the resolve leg's span in the plan trace. It also links to the parent run and to the run that started it, when those runs still exist. The time a run waits for approval is not a span. It is the attributes `yumdrake.run.approval.wait_ms` and `yumdrake.run.approval.decision` on the execution root.

Nothing is open while a run is in flight. The orchestrator writes the root span once, when the run reaches a final state, from the timestamps in PostgreSQL. A run that never ran (rejected, expired, invalidated or cancelled before it started) gets a root span with no length and its state.

### Spans

| Span | Written by | Covers | Parent | Status |
| --- | --- | --- | --- | --- |
| `yumdrake.run` | Orchestrator | The run, from its first queued step to its end. | None (root of the execution trace). | `OK` for `succeeded`; `ERROR` for `failed` and `partially_succeeded`; unset otherwise. |
| `yumdrake.leg <action>` (`resolve`, `revalidate` or the step's `use`) | Runner | One attempt at a leg, from the moment it runs until it is settled, released or dropped. | None for `resolve` (root of the plan trace); the run's root span otherwise. | `OK` for `succeeded`; `ERROR` for `failed` and `unknown`, with the leg's short failure reason; unset for `cancelled`, `released`, `lease_lost` and `unsettled`. |
| `yumdrake.operation <name>` | Runner | One external change, from just before it is made to after its result is recorded. | The leg span. | `OK` for `done`; `ERROR` for `failed` and `maybe_applied`. A change answered from an earlier attempt gets no span. |

A runner that stops during an attempt loses that attempt's leg span. The next attempt has its own span, with `yumdrake.leg.attempt` 2 or higher.

### Attributes

Only the attributes below are sent. Each span has its own list.

| Span | Attributes |
| --- | --- |
| `yumdrake.run` | `yumdrake.run.id`, `yumdrake.run.kind`, `yumdrake.run.state`, `yumdrake.run.via`, `yumdrake.job.id`, `yumdrake.environment`, `yumdrake.job.commit`, `yumdrake.inventory.commit`, `yumdrake.run.parent_id` (when set), `yumdrake.run.approval.required`, `yumdrake.run.approval.decision` and `yumdrake.run.approval.wait_ms` (when an approval was decided), `yumdrake.run.legs`, `yumdrake.run.legs_failed` |
| `yumdrake.leg <action>` | `yumdrake.run.id`, `yumdrake.run.kind`, `yumdrake.job.id`, `yumdrake.environment`, `yumdrake.leg.id`, `yumdrake.leg.kind`, `yumdrake.leg.action`, `yumdrake.step.name` (step legs), `yumdrake.service`, `yumdrake.version` (when set), `yumdrake.leg.attempt`, `yumdrake.leg.try`, `yumdrake.leg.batch` (when not 0), `yumdrake.leg.generation`, `yumdrake.leg.outcome`, `yumdrake.leg.queue_wait_ms`, `yumdrake.runner.id` |
| `yumdrake.operation <name>` | `yumdrake.run.id`, `yumdrake.leg.id`, `yumdrake.operation.name`, `yumdrake.operation.state` |

The resource attributes are `service.name` (`yumdrake-orchestrator` or `yumdrake-runner`), `service.version`, and `service.instance.id` (the runner id, on runners). `OTEL_RESOURCE_ATTRIBUTES` adds more.

The status message of a failed leg is its short failure reason, cut to 200 characters. It is the text Slack messages already carry.

### What is never sent

Spans never hold:

- run inputs, selections, the plan or the job snapshot;
- env-file values, log lines, the long failure text or the end reason of a run;
- restore notes, user ids, names or e-mail addresses;
- secret names or ARNs, AWS account ids or ARNs, or operation keys, intents and results;
- HTTP headers, or any text of the assistant.

### Limits

- **OTLP/HTTP with JSON only.** Yumdrake does not send gRPC, `http/protobuf` or mutual TLS client certificates. A protocol other than `http/json` in the `OTEL_*` variables stops the service at start. A backend that accepts only gRPC needs an OpenTelemetry Collector in front of it.
- **The root span arrives at the end of the run.** A trace viewer shows "root span missing" while the run is in flight. A run that waits in `needs_reconciliation` for a person has a root span that is as long as that wait.
- **A missing root.** If the orchestrator stops after a run reaches its final state but before the root span is written, that run has no root span. Its leg spans exist.
- **Clock differences.** Leg spans use the runner's clock and the root uses the stored timestamps. A small clock difference shows as a leg that starts slightly before or after its run.
- **Queue and retries.** Spans are queued in memory (up to 2048) and sent in batches of up to 512 every 5 seconds. Export retries on `429`, `502`, `503` and `504`. When the queue is full, spans are dropped, and the log says so at most once a minute. Export never blocks a run.

## Logs and retention

- **Service logs** go to standard output. Compose keeps them in Docker's log driver; on ECS they go to CloudWatch Logs, kept `cloudwatch_log_retention_days` (90 by default).
- **Run logs** are stored in PostgreSQL, and moved to an encrypted archive once a leg has been settled for `YUMDRAKE_LOG_ARCHIVE_AFTER` (1 hour), checked every `YUMDRAKE_LOG_ARCHIVE_INTERVAL` (1 minute). The archive is a directory (`YUMDRAKE_LOG_ARCHIVE_DIR`, the `log-archive` volume with Compose) or an S3 bucket (`YUMDRAKE_LOG_BUCKET`, on ECS). You can set only one of them. Archived logs are still served by the API and the web application.
- **Retention.** An archived log is deleted, with its index row, `YUMDRAKE_LOG_ARCHIVE_RETENTION` after it was archived (`8760h`, 365 days, by default; `0` keeps it forever). The run's log then shows "older log lines for this step are no longer available" for that leg. On S3 also set the bucket's lifecycle rule to the same time: `log_archive_retention_days` in the Terraform example sets both (365 by default). Logs that are not archived stay in PostgreSQL until you remove them, so set an archive.
- **Config copies** are deleted after 30 days, in the runner's artifact directory and in the S3 bucket (a lifecycle rule in the Terraform example).
- **Notifications** that were sent or failed are deleted once they settled more than 30 days ago and their run finished more than 30 days ago. Runs waiting for reconciliation keep theirs. Notifications that belong to no run are deleted 30 days after they settled. Pending notifications are kept. The `failed` count in `/readyz` therefore covers only about the last 30 days.
- **The audit log** is append-only and is not pruned.

## The assistant

The assistant is the optional service described in [Turning on the assistant](installation.md#turning-on-the-assistant) and [The assistant on ECS](installation.md#the-assistant-on-ecs). Its settings are in [Configuration](configuration.md).

### Health

The assistant serves on `YUMDRAKE_ASSISTANT_HTTP_ADDR` (`:8090`), with no key needed for these two:

- `GET /healthz`: liveness. Always `200`.
- `GET /readyz`: readiness. `200` when the assistant can reach its database, `503` when it cannot.

`yumdrake-assistant healthcheck` calls `/healthz` on the service's own address with a 3-second timeout. The container health checks use it.

### Logs and retention

The assistant's logs hold ids, sizes and timings only. They never hold message text, tool results, tokens or keys.

- **Conversations** are kept in the assistant's own `assistant` schema. A conversation is deleted 30 days after its last update (`YUMDRAKE_ASSISTANT_RETENTION`, `720h` by default). The assistant checks hourly, and only one copy of it runs the check at a time.
- **Usage records**, which the budgets are counted from, are kept 400 days. The orchestrator deletes older ones hourly.
- **Cards** offered in an answer are kept 24 hours.
- **Access tokens** for one answer last up to 5 minutes and are revoked when the answer ends. Their rows are deleted a day after they expire.
- **Open requests** that have not finished after 10 minutes are closed as failed, by the same hourly sweep.
- **Deleting a user** asks the assistant to delete that user's conversations. If the assistant cannot be reached, the user is still deleted and retention removes the rest.

### Keys

- **Provider keys** named in Admin, Assistant are read from Secrets Manager on first use and cached for 5 minutes. A new value takes effect when the cached one expires. The name must start with the prefix in `YUMDRAKE_ASSISTANT_SECRETS_PREFIX` (`yumdrake/assistant/` by default).
- **A key in the environment**, `YUMDRAKE_ASSISTANT_<PROVIDER>_API_KEY`, takes precedence over a secret name, and no secret is read for that provider.
- **The shared key** (`YUMDRAKE_ASSISTANT_SHARED_KEY`) is held by the orchestrator and the assistant only, and both must have the same value. Rotate it like the other service passwords; see [Database and Valkey passwords](how-to/rotate-secrets-and-tokens.md#database-and-valkey-passwords). Change it on both services, then restart them.
- **The assistant's database password** is set by `migrate`. To change it, change the value where it is kept, then run `migrate` again so the role gets the new password.

### Budgets

Limits are set in Admin, Assistant. One unit is one token, input plus output, and cached input counts as input.

- Each person's daily allowance defaults to 200,000 units, and a single answer defaults to at most 60,000 units. With Claude Sonnet 5.5 that is about 15 to 20 short questions, or 4 to 5 explanations of a failed run, a person a day.
- The monthly cap defaults to 150 dollars. Nobody types a price: the assistant service looks up the price per million input tokens and per million output tokens of each model slot, `fast` and `deep`, from the AWS price list (Bedrock) or the public OpenRouter model list (the other providers), when an administrator saves the models, once a day, and on **Check now**. That needs outbound HTTPS from the assistant to `api.pricing.us-east-1.amazonaws.com` (the task role has `pricing:GetProducts`) or to `openrouter.ai`, and sends nothing about your installation. A price older than 48 hours reads stale and is still used; with no price at all, answers still run, their tokens are counted and their cost is filled in when a price arrives. The usage screen shows an alert in both cases. The monthly cap is counted from the cost booked, so it can be saved without any price.
- When a person reaches the daily or the monthly limit, the next question is refused with the error code `assistant_budget` (HTTP `429`). The panel says which limit was reached and when it resets. The daily count follows the installation's time zone.
- When an answer reaches its per-answer limit, the assistant stops and says so.
- Two answers running at the same time can go over a cap by one answer.

Answers that stream at once are limited too: 2 open answers per person and 50 per orchestrator process. These are counted in each process, so with N orchestrator replicas one person may hold up to 2 × N open answers.

**To raise a cap**, open Admin, Assistant, change the daily units, the units per answer or the monthly dollars, and save. The page shows the month's use.

### Usage and activity

Administrators see the assistant's use in Admin, Assistant, on four tabs. The period at the top sets the days shown: this month (the default), last month, the last 7 days or the last 30 days. Days follow the installation's time zone.

- **Overview** shows the spend against the monthly cap. For this month it also shows the projected spend for the whole month. It shows the answers and how many of them finished, the people who used the assistant against the people granted `use_assistant`, the cost and units per answer, and the answer time (median and 90th percentile). It charts the spend by day and lists what people asked, how the answers ended, how often a suggested action was used, and what the assistant read.
- **Usage** shows the same use per person and per group. Select a person to see their days and the tasks they asked about. Select a group to see its days and how its members share the spend. A person's row shows the units used today against the daily limit. A group's row shows how many of its members used the assistant.
- **Activity** lists the answers, newest first. Filter it by how an answer ended or by person. **Export CSV** saves the same list for the period.
- **Settings** is the form described under [Budgets](#budgets).

These tabs never show or export the text of a question or an answer. They show who asked, when, the task, the units, the cost, the time taken and how the answer ended.

A person in two groups counts in both groups. The group rows add up to more than the period's total.

The alerts appear above the Overview and Usage tabs:

- **Over pace**: this month's projected spend is more than the monthly cap. The projection is the spend so far, divided by the days elapsed so far and multiplied by the days in the month. It appears only for this month.
- **Error burst**: one day has 10 or more errors, and that day holds at least half of the period's errors.
- **Reached a limit**: a person's questions were refused by a limit, the daily or the monthly one, 3 or more times in the last 7 days, whatever period is selected. The page lists up to three such people, most refusals first. The "Change limits" link opens Settings.

The endpoints behind these screens are described in [Usage and activity](api-reference.md#usage-and-activity) in the API reference.

### When the assistant is down

- If `YUMDRAKE_ASSISTANT_URL` is not set, the assistant does not exist in the installation: its routes answer `404` and no part of it is shown.
- If it is set but the assistant cannot be reached, the Ask Yumdrake button still shows. A question then fails with the message "The assistant is not reachable. Try again shortly." (error code `assistant_unavailable`, HTTP `503`).
- **To stop the assistant without a deploy**, turn off Enabled in Admin, Assistant. The change takes effect at once.

## Backup and restore

What holds state:

- The `postgres-data` database: runs, plans, settings, users, connections (their secrets are encrypted), audit log, and run logs that are not yet archived.
- The `artifacts` volume: config copies, encrypted, deleted after 30 days.
- The `log-archive` volume: archived logs, encrypted.
- `YUMDRAKE_LOCAL_SECRET_KEY`, `YUMDRAKE_LOCAL_SHARED_SECRET_KEY` and `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY` (the public key can be printed again from the runner key). **Keep them in a separate safe place: without them the encrypted data cannot be read.**

The `valkey-data` volume holds only caches, sessions and wake-up signals. It needs no backup; after losing it, people sign in again.

On ECS, RDS takes automated backups with point-in-time recovery (`database_backup_retention_days`), and the S3 buckets are versioned.

### Back up (Compose)

The dump holds password hashes, encrypted connection secrets and personal data. Write backups to a private directory outside the checkout.

```sh
BACKUP_DIR=/var/backups/yumdrake
(umask 077 && mkdir -p "$BACKUP_DIR")
docker compose exec -T postgres pg_dump -U yumdrake -Fc yumdrake > "$BACKUP_DIR/yumdrake-db.dump"
for v in artifacts log-archive; do
  docker run --rm -v "yumdrake-compose_$v:/v:ro" -v "$BACKUP_DIR:/b" alpine:3.22.2 \
    tar -czf "/b/yumdrake-$v.tar.gz" -C /v .
done
```

### Restore (Compose)

Into a stopped application and an empty database. Use the same local secret keys that were in use when the backup was taken.

```sh
docker compose stop orchestrator runner
docker compose exec -T postgres psql -U yumdrake -d postgres \
  -c 'DROP DATABASE yumdrake' -c 'CREATE DATABASE yumdrake'
docker compose exec -T postgres pg_restore -U yumdrake -d yumdrake --no-owner < "$BACKUP_DIR/yumdrake-db.dump"
for v in artifacts log-archive; do
  docker run --rm -v "yumdrake-compose_$v:/v" -v "$BACKUP_DIR:/b" alpine:3.22.2 \
    sh -c "find /v -mindepth 1 -delete && tar -xzf /b/yumdrake-$v.tar.gz -C /v && chown -R 65532:65532 /v"
done
docker compose up -d
```

Test a restore on a spare host before you need it. To check every dump automatically, restore it into a scratch database with [Check that a backup restores](how-to/check-that-a-backup-restores.md).

## Upgrades

1. Read the release notes. Do not skip a release whose notes mention a breaking migration: upgrade through each one in order.
2. [Back up](#backup-and-restore) first.
3. Check out (or download) the new release tag, so the Compose files match the release. Change `YUMDRAKE_VERSION` in `.env` to the new tag, then:

   ```sh
   docker compose pull --ignore-buildable && docker compose up -d --build
   ```

   `--build` is needed: Caddy is built locally from `deploy/compose/caddy` and tagged `yumdrake-caddy:local`; it is not published, so a plain `docker compose pull` would try to fetch that name from a registry. `--ignore-buildable` leaves it out. If the images are in a private ghcr.io package, run `docker login ghcr.io` first.

On ECS, change `image_version` and apply your Terraform in your deployment system, then run the one-off `yumdrake-migrate` task (see below) before the new services take traffic.

### Upgrading to the assistant read indexes (a large audit log takes a while)

This release adds two indexes on the audit log, so the assistant's [Usage and activity](#usage-and-activity) screens count the assistant's reads without reading the whole log. `migrate` builds them with `CREATE INDEX CONCURRENTLY`: the audit log stays writable while they are built, and on a log with millions of entries the step can take several minutes. The build also waits for every transaction that is open when it starts, so a long-running or idle-in-transaction session makes it longer. For a very large audit log, raise `YUMDRAKE_MIGRATE_TIMEOUT` (default `10m`) for this upgrade. If the build is cut short, run `migrate` again: it drops the half-built index and builds it again. If an index still shows as `INVALID` in `\d audit_log`, rebuild it as the owner with `REINDEX INDEX CONCURRENTLY audit_log_assistant_read_request_idx;` (or `audit_log_assistant_read_at_idx`).

### Upgrading to webhooks (`notify.webhook`): upgrade every orchestrator first

A webhook call is a row in the notification queue, with a kind that starts with `webhook:`. An orchestrator from before this release does not know that kind: if it claims such a row it tries to post it to Slack and fails it. The old claim query cannot be kept away from these rows without a migration (the `state` column accepts only `pending`, `sent` and `failed`, and the old query takes every due `pending` row). **Upgrade every orchestrator before any job file uses `notify.webhook`**; with one orchestrator task, or a rolling deploy that finishes before the job file is merged, nothing else is needed. For the ECS permissions to sign a webhook, see `enable_webhook_secrets` in the Terraform example.

### Upgrading to nested folders (every job file needs `folder:`)

A job's folder now comes from its YAML file, and folders can be nested. **Every job file needs a `folder:` line**, for example `folder: Backend` or `folder: Backend/Payments` (see the [YAML reference](yaml-reference.md#job-files)). A job whose file has no `folder:` shows "folder is required, for example folder: Backend" from its next synced commit, and that commit is not used until the line is added; a job that had no `folder:` and has no earlier good version cannot run. A job that was already synced keeps its current folder and runs its last good version in the meantime. A run that is already waiting or running keeps the folder it started with for approve and cancel permission, even if a sync moves its job. Add the lines in Git before you upgrade, or right after. The folders you made by hand stay; folders that end up empty also stay, because permissions may point at them. There is no longer a way to create or move a folder, or to pick one when adding a job, in the web application or the API.

### Upgrading from a release with one database login and one Valkey password

Do these once, in this order, with the application stopped or quiet:

1. **Database roles.** Add `YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD` and `YUMDRAKE_RUNNER_DATABASE_PASSWORD` to `.env` (two different generated values). `YUMDRAKE_DATABASE_PASSWORD` stays the owner's, and only PostgreSQL and the `migrate` service read it. See [Database roles](#database-roles).
2. **Valkey users.** Replace `YUMDRAKE_VALKEY_PASSWORD` in `.env` with `YUMDRAKE_ORCHESTRATOR_VALKEY_PASSWORD` and `YUMDRAKE_RUNNER_VALKEY_PASSWORD`. See [Valkey users](#valkey-users).
3. **Local secret keys** (`YUMDRAKE_SECRETS_MODE=local`, the Compose setup). Set the new keys, and enter the connections again; see [Local secret keys](#local-secret-keys). The old encrypted values cannot be read by the new keys.
4. **Migrate.** With Compose, run `docker compose down` first (never `down -v`; the volumes are kept) because the HTTPS front now gives the Compose network a fixed subnet, which replaces the network. Then `docker compose up -d` runs the `migrate` service first: it applies the migrations as the owner and sets the two role passwords, and the services start after it succeeds. On ECS, apply the Terraform (it creates the migrate task definition, the password secrets and the cache users), then run the task once with the orchestrator's subnets and security group:

   ```sh
   aws ecs run-task --profile <profile> --region <region> --cluster <ecs_cluster_name> \
     --launch-type FARGATE --task-definition <migrate_task_definition> \
     --network-configuration "awsvpcConfiguration={subnets=[<private subnet>],securityGroups=[<orchestrator security group>],assignPublicIp=DISABLED}"
   ```

   Check the task's log group `/<name>/migrate` for `migrated` and a stopped task with exit code 0. Run it again before each later upgrade.
5. **Everyone signs in again.** Sessions are stored under a new key shape, so people sign in once after the upgrade (see below).
6. **Proxy setting.** Set `YUMDRAKE_TRUSTED_PROXIES` if you run your own proxy; see [Behind a proxy](#behind-a-proxy).

If you still have log archives written by a pre-release build (plain gzip, before archives were encrypted), move the old archive files aside rather than deleting them: `docker run --rm -v yumdrake-compose_log-archive:/v alpine:3.22.2 sh -c 'mkdir -p /v/pre-encryption && mv /v/runs /v/pre-encryption/'`. The runs concerned show "older log lines for this step are no longer available". Remove the `pre-encryption` directory yourself when you no longer need it.

The orchestrator applies the schema migrations once, when it starts (`YUMDRAKE_MIGRATE_ON_START`, bounded by `YUMDRAKE_MIGRATE_TIMEOUT`), with the owner connection `YUMDRAKE_MIGRATE_DATABASE_URL`; run `yumdrake-orchestrator migrate` as well so the service roles exist with their passwords (see [Database roles](#database-roles)). The runners start only after the orchestrator is healthy, and a runner also waits (up to `YUMDRAKE_STARTUP_TIMEOUT`) for the schema version it needs. Migrations are meant to be backward compatible across one release, so runners of the old version that are still draining during the switch keep working.

Sessions are now stored in Valkey under a hash of the session id, and the old keys are not read. **Everyone signs in again once after this upgrade.** Sessions last at most 24 hours anyway, and nothing else is lost.

A run in flight while the services are replaced is not lost. The leg is taken over by another runner (up to 5 times). If the new runner cannot tell whether the interrupted change happened, the leg becomes `unknown` and the run waits in `needs_reconciliation` for a person; see [Handle a failed or unknown run](how-to/handle-a-failed-or-unknown-run.md). To avoid that, upgrade when no run is active.

### Local secret keys

This applies to `YUMDRAKE_SECRETS_MODE=local` (the Compose setup). The services now use four settings instead of one `YUMDRAKE_LOCAL_SECRET_KEY` for both: `YUMDRAKE_LOCAL_SECRET_KEY` (orchestrator), `YUMDRAKE_LOCAL_SHARED_SECRET_KEY` (both), `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY` (runner) and `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY` (orchestrator). The orchestrator never holds the runner's key, so it can save AWS deployment credentials but cannot read them. The table is in [Secrets](configuration.md#secrets).

To set them up:

1. Generate three different secrets, one per key: `openssl rand -base64 32`.
2. Print the public key for the runner key with the new runner image, and put the output in `.env` as `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY`:

   ```sh
   docker run --rm -e YUMDRAKE_LOCAL_RUNNER_SECRET_KEY="<the runner key>" \
     ghcr.io/rcss-labs/yumdrake-runner:<tag> local-deploy-public-key
   ```

3. Fill the other three variables in `.env`, as in `deploy/compose/.env.example`. The Compose file gives each service only its own.

**After the upgrade, re-enter the connections.** Values encrypted with the old single key cannot be read by the new keys, so enter the GitHub connections, the AWS accounts' credentials and the Slack token again. Config copies written by the old runner are not read either; plan again. There is no re-encryption operation. Keep the new keys safe and do not change them afterwards.

### PostgreSQL major upgrades

A new PostgreSQL major version cannot start on the data directory of the old one. The Compose file pins `postgres:19.0-alpine3.24`; a change of major version needs a **dump and restore**:

1. Stop the application: `docker compose stop orchestrator runner`.
2. Dump with the old version, as in [Back up](#back-up-compose): `pg_dump -Fc`.
3. Stop PostgreSQL and delete its volume (`docker volume rm yumdrake-compose_postgres-data`). Only this one.
4. Change the image tag in `compose.yaml` and start PostgreSQL: `docker compose up -d postgres`.
5. Create the database and restore as in [Restore](#restore-compose), then `docker compose up -d`.

Keep the dump until you are sure the new database is right. On RDS, use RDS's own major version upgrade, and set `database_engine_version` and `database_parameter_group_family` together in the Terraform example. The same applies to Valkey, whose data can be thrown away: change the image and `docker compose up -d valkey`.

## Restarts and reboots

All services restart with the host (`restart: unless-stopped`). Data lives on named volumes, so `docker compose down` followed by `up -d` keeps runs, logs, config copies and settings. **Never use `down -v`**: it deletes the volumes.

## Scaling runners

A runner executes up to `YUMDRAKE_RUNNER_CONCURRENCY` legs at once (8 by default). More throughput comes from more runners or higher concurrency.

- **Compose:** set `YUMDRAKE_RUNNER_REPLICAS` in `.env` and run `docker compose up -d`. The default is 2.
- **ECS:** the runner service scales on `RunnerUtilization` between `runner_min_count` and `runner_max_count`, aiming at `runner_utilization_target` percent of the slots in use. The first `runner_on_demand_count` runners run on Fargate and the rest on Fargate Spot. While a runner has legs in flight it turns on ECS scale-in protection for its own task, so scaling in never stops a deploy part-way; a Spot reclaim still can. On SIGTERM a runner gets `runner_stop_timeout_seconds` minus 30 seconds to finish its legs, then releases the rest (their lease does it if the runner is killed first) and another runner resumes them. See [Scale runners on queue depth](how-to/scale-runners-on-queue-depth.md). Target tracking takes about three to five minutes to add runners. To scale out in about 30 seconds, set `metrics_interval_seconds = 10` and `runner_fast_scale_out = true`: that adds a high-resolution alarm on `RunnerUtilization` and a step policy (+1, +2 or +4 runners, 60-second cooldown), while target tracking still scales in. See [fast scale-out](how-to/scale-runners-on-queue-depth.md#fast-scale-out).

Keep **two or more** runners so that one can take over the work of another that stops. All runners must share one `YUMDRAKE_VALKEY_KEY_PREFIX` with the orchestrator, and the same `artifacts` volume (or the same S3 bucket), because the runner that executes a leg reads the config copies made by the one that planned it.

Cap the load on the targets rather than the runners: `YUMDRAKE_LIMIT_PER_ENVIRONMENT` (10) and `YUMDRAKE_LIMIT_PER_ACCOUNT` (20) limit how many legs are active in one environment or AWS account, and `max_parallel` on a job step limits one step. Running more than one orchestrator is supported; each advances runs under database locks. The tested layout, with what happens on each failure, is in [Run Yumdrake highly available](how-to/run-yumdrake-highly-available.md).

## Valkey users

Each service can connect to Valkey as its own ACL user (`YUMDRAKE_VALKEY_USERNAME` with `YUMDRAKE_VALKEY_PASSWORD`). With no username, the service uses the default user, which is today's behaviour.

- The orchestrator's user may run the commands the service uses (everything except the administrative and dangerous groups, such as `ACL`, `CONFIG`, `FLUSHALL`, `SHUTDOWN` and `KEYS`), but only on keys and channels that start with the key prefix.
- The runner's user can do nothing but wake-ups: no keys, the channels `<prefix>wake:*` only, and the commands `subscribe`, `unsubscribe`, `publish` and `ping`.

The rules are built by `cache.OrchestratorACLRules(prefix)` and `cache.RunnerACLRules(prefix)`. With an empty prefix they are, for the orchestrator, `resetkeys resetchannels ~* &* +@all -@admin -@dangerous` and, for the runner, `resetkeys resetchannels -@all &wake:* +subscribe +unsubscribe +publish +ping`. Create the two users with `ACL SETUSER <name> on ><password> <rules>`, and switch the default user off once both services use theirs. The health check connects as the orchestrator's user.

Both shipped setups do this for you:

- **Compose** starts Valkey with the two users and the default user off, and gives each service its user and password (`YUMDRAKE_ORCHESTRATOR_VALKEY_PASSWORD` and `YUMDRAKE_RUNNER_VALKEY_PASSWORD` in `.env`).
- **ECS** creates two ElastiCache users, a disabled default user and a user group in `cache.tf`, with the passwords in Secrets Manager. If you use a key prefix, change the rules in `cache.tf` and the Compose file to start with it.

## Editing connections

Every edit raises the version of the connection or account. After an edit to a GitHub connection, the orchestrator and the runners build a new GitHub client on their next lookup. After an edit to an AWS account, a leg that resolves its credentials after the edit uses the new ones; legs already running keep the credential they resolved, with the key id and the secret it was resolved with, until they finish.

## Behind a proxy

The sign-in limits count each client by the address of its connection. A proxy or load balancer in front of the orchestrator hides that address unless the orchestrator is told to believe the proxy's `X-Forwarded-For` header, and it believes it only for the addresses in `YUMDRAKE_TRUSTED_PROXIES` (comma-separated IP addresses or CIDR ranges). List only your own proxies: anything else could write that header and pick the address it is counted under.

- **Compose with the HTTPS front:** `compose.tls.yaml` gives the Compose network a fixed subnet (`172.29.77.0/24`) and Caddy a fixed address (`172.29.77.10`), and sets the variable to that address. If the subnet clashes with one on your host, change the subnet, the address and the variable together.
- **ECS:** the variable comes from `load_balancer_subnet_cidrs`, the CIDRs of the subnets the load balancer sits in.
- **Your own proxy:** set `YUMDRAKE_TRUSTED_PROXIES` to its address or range, and have it set `X-Forwarded-For`. Left empty, every client looks like the proxy and shares one set of limits.

When people see `429` "too many sign-ins from this address" for everyone at once, the variable is probably missing. To clear the failed-sign-in counters of one email, run `unlock` (see [Orchestrator and runner commands](#orchestrator-and-runner-commands)); the limits themselves are in [Security](security.md).

## Secrets in process arguments

Valkey is started with its two users' passwords on the command line, so they are visible in the Valkey container's process list. Anyone who can run `docker exec` or `docker top` on the host can read them. Treat access to the Docker socket as full access to Yumdrake.

## Troubleshooting

See [Troubleshooting](troubleshooting.md).
