# Configuration

The orchestrator and the runner are configured only through environment variables. Every Yumdrake variable starts with `YUMDRAKE_`. A bad value stops the service at start, and the message lists every problem at once without echoing the value. Secrets are never logged, and a database URL is only printed with its password replaced by `REDACTED`.

Durations are Go durations such as `20s`, `5m` or `168h`, and must be greater than zero unless a row says otherwise. Booleans must be exactly `true` or `false`.

Both binaries also accept subcommands: `version` and `healthcheck` (which runs a health check against the service's own address). The orchestrator has more, `create-admin`, `unlock`, `migrate`, `verify-audit` and `backup-check`, and the runner has `local-deploy-public-key`; see [Operations](operations.md).

Exit codes of both services: `0` clean shutdown, `1` start-up or serve failure, `2` configuration or usage error, `130` a second SIGINT or SIGTERM during shutdown forced an immediate exit.

## Settings both services read

Set these identically on the orchestrator and on every runner, except where a row says otherwise.

| Variable | Default | Required | Meaning |
| --- | --- | --- | --- |
| `YUMDRAKE_DATABASE_URL` | none | Yes | PostgreSQL URL. Must use `postgres://` or `postgresql://` and include a host. The password may be in the URL or in `PGPASSWORD`. Outside development the orchestrator connects as the `yumdrake_orchestrator` role and the runner as `yumdrake_runner`, each with its own password; a connection as the database owner or a superuser is refused. See [Database roles](operations.md#database-roles). |
| `PGPASSWORD` | none | No | Read by the PostgreSQL driver when the URL has no password. A value that is still a `<placeholder>` from `.env.example` is refused. |
| `YUMDRAKE_VALKEY_ADDR` | none | Yes | Valkey as `host:port`, port 1 to 65535. |
| `YUMDRAKE_VALKEY_USERNAME` | empty | No | Valkey ACL user to sign in as. Empty uses the default user. It needs `YUMDRAKE_VALKEY_PASSWORD`. Give the orchestrator and the runner each their own user; see [Valkey users](operations.md#valkey-users). |
| `YUMDRAKE_VALKEY_PASSWORD` | empty | Yes, unless `YUMDRAKE_ENV=dev` | Valkey password. Outside dev both services refuse to start without it (the one-off `migrate`, `create-admin` and `reset-password` commands never connect to Valkey and do not need it or the address), because anyone who can reach an open Valkey could read sessions and sign-in state. Empty (dev only) sends no `AUTH`. A `<placeholder>` value is refused. After an upgrade to this release every browser session ends once and people sign in again; see [Sign-in methods](security.md#sign-in-methods). |
| `YUMDRAKE_VALKEY_TLS` | `false` | No | `true` connects to Valkey over TLS, verified against the system roots. ElastiCache with encryption in transit needs it. |
| `YUMDRAKE_VALKEY_KEY_PREFIX` | empty | No | Up to 64 letters, digits, `-`, `_` or `:`, put in front of Valkey keys and channels. It must be equal on the orchestrator and the runners, or wake-ups do not reach each other. Set it only to separate services that share one Valkey. |
| `YUMDRAKE_ENV` | `prod` | No | `dev` or `prod`. Fake steps and the public demo keys are allowed only with `dev`, and the orchestrator accepts `dev` only when `YUMDRAKE_PUBLIC_URL` is on `localhost` or `127.0.0.1`. |
| `YUMDRAKE_LOG_LEVEL` | `info` | No | `debug`, `info`, `warn` or `error`. |
| `YUMDRAKE_SHUTDOWN_TIMEOUT` | `20s` | No | How long a graceful shutdown may take. |
| `YUMDRAKE_STARTUP_TIMEOUT` | `60s` | No | Bounds the database wait (both) and the schema wait (runner). |
| `YUMDRAKE_SECRETS_MODE` | `local` | No | `local` or `kms`. See [Secrets](#secrets). |
| `YUMDRAKE_LOCAL_SECRET_KEY` | none | Orchestrator, when mode is `local` | Base64 of exactly 32 bytes, for example `openssl rand -base64 32`. Encrypts the orchestrator's own secrets. The runner refuses to start if it is set. |
| `YUMDRAKE_LOCAL_SHARED_SECRET_KEY` | none | Both, when mode is `local` | Base64 of exactly 32 bytes. Encrypts GitHub connections, which both services read. Must differ from the other keys. |
| `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY` | none | Orchestrator, when mode is `local` | The runner's public key, as printed by `yumdrake-runner local-deploy-public-key`. The orchestrator seals AWS deployment credentials to it. |
| `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY` | none | Runner, when mode is `local` | Base64 of exactly 32 bytes. Encrypts the runner's own secrets and opens AWS deployment credentials. The orchestrator refuses to start if it is set. |

| `YUMDRAKE_KMS_KEY_ID` | none | When mode is `kms` | Id, ARN or alias of the AWS KMS key that encrypts stored secrets. Up to 2048 characters, no spaces. |
| `YUMDRAKE_AWS_ENDPOINT_URL` | empty (real AWS) | No | An `http://` or `https://` URL that every AWS call goes to, for an emulator such as Floci. |
| `YUMDRAKE_GITHUB_API_URL` | `https://api.github.com` | No | An `http://` or `https://` URL with a host. Set it for GitHub Enterprise Server, or in tests. |
| `YUMDRAKE_TRACES` | empty | No | Empty (off) or `otlp`. Set it on the orchestrator and on every runner. With `otlp`, the standard `OTEL_*` variables are read; see [OpenTelemetry variables](#opentelemetry-variables). |
| `YUMDRAKE_WORKSPACE_BUCKET` | empty | No | S3 bucket in Yumdrake's own account where steps keep the files they pass to each other during a run (`s3-action get` and `put`, `git-checkout`, `run-code`, `s3-publish`). The runner uses it to move files; the orchestrator deletes a run's files when the run reaches a final state. Without it, a job with such a step fails its plan with "workspace configured". |
| `YUMDRAKE_WORKSPACE_PREFIX` | empty | No | Key prefix in that bucket, for example `yumdrake/`; a missing trailing `/` is added. Files live under `<prefix>runs/<run id>/<service>/`. Needs the bucket. |
| `YUMDRAKE_WORKSPACE_MAX_UNPACKED_BYTES` | `2147483648` | No | The most a folder kept in the workspace may unpack to. A larger archive fails the step. |
| `YUMDRAKE_WORKSPACE_MAX_ENTRIES` | `100000` | No | The most entries a folder kept in the workspace may hold. A larger archive fails the step. |

Add an S3 lifecycle rule to the workspace bucket that expires objects under `<prefix>runs/` after a few days (and, when you use `run-code` with `cache: true`, a separate rule for `<prefix>cache/`). Yumdrake deletes a run's files itself, best effort; the rule is the backstop when it could not.

The keys committed to the repository for the demo and the development stack are refused, for every one of the four local-key variables, unless `YUMDRAKE_ENV=dev`.

The AWS SDK reads its own variables too (`AWS_REGION`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_ENDPOINT_URL` and the rest of the default credential chain). The Compose files and the Terraform example set them for you.

### OpenTelemetry variables

The `OTEL_*` variables below are read only when `YUMDRAKE_TRACES=otlp`. They are read by the orchestrator and by each runner. Use the same sampler settings on all of them. The traces are described in [Operations](operations.md#tracing).

| Variable | Rule |
| --- | --- |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | The full address of the traces receiver, used as it is. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | The base address. `/v1/traces` is added to it when the traces endpoint above is unset. One of the two is required; there is no default address. |
| `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL`, `OTEL_EXPORTER_OTLP_PROTOCOL` | Unset or `http/json`. Anything else is a configuration error that asks for an OTLP/HTTP receiver, on port 4318. |
| `OTEL_EXPORTER_OTLP_TRACES_HEADERS`, `OTEL_EXPORTER_OTLP_HEADERS` | `name=value,name=value`, with the values percent-decoded. Held as secrets and never logged. With headers, the endpoint must be `https`, or loopback. |
| `OTEL_EXPORTER_OTLP_TRACES_TIMEOUT`, `OTEL_EXPORTER_OTLP_TIMEOUT` | Milliseconds, from 1 to 60000. Default 10000. |
| `OTEL_EXPORTER_OTLP_TRACES_COMPRESSION`, `OTEL_EXPORTER_OTLP_COMPRESSION` | Unset, `none` or `gzip`. |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | `always_on` (the default), `always_off`, or `traceidratio` with a ratio in `OTEL_TRACES_SAMPLER_ARG`. The `parentbased_` forms are accepted and mean the same. |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | Resource attributes. The service name defaults to `yumdrake-orchestrator` or `yumdrake-runner`. |
| `OTEL_SDK_DISABLED` | `true` turns tracing off, whatever `YUMDRAKE_TRACES` says. |

### Secrets

In `local` mode each service has its own key, so a compromised orchestrator cannot read AWS deployment credentials:

| Setting | Orchestrator | Runner | Encrypts |
| --- | --- | --- | --- |
| `YUMDRAKE_LOCAL_SECRET_KEY` | required | refused | AWS discovery credentials, the Slack token, the SAML keys, log archives stored in a directory |
| `YUMDRAKE_LOCAL_SHARED_SECRET_KEY` | required | required | GitHub connections |
| `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY` | refused | required | Config copies stored in a directory, and the key that opens AWS deployment credentials |
| `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY` | required | not read | The orchestrator seals AWS deployment credentials to it; only the runner can open them |

A service that gets a variable that is not its own fails to start, and the message names the four variables. Two keys with the same value are refused. A purpose that a service may not use fails with an error instead of encrypting.

Generate each secret key with `openssl rand -base64 32`, a different value for each. Print the public key for the runner's key with the runner image (or binary); it is a public value:

```sh
YUMDRAKE_LOCAL_RUNNER_SECRET_KEY=<the runner key> yumdrake-runner local-deploy-public-key
```

Losing a key makes what it encrypts unreadable, and changing it has the same effect. There is no re-encryption operation. After upgrading from a release that had one `YUMDRAKE_LOCAL_SECRET_KEY` for both services, **enter the stored connections again** (GitHub and AWS), and re-enter the Slack token; what the old key encrypted cannot be read with the new keys. See [Local secret keys](operations.md#local-secret-keys).

In `kms` mode the same data is encrypted by `YUMDRAKE_KMS_KEY_ID` using the default AWS credential chain. Each secret is bound to a purpose through the KMS encryption context `{"purpose": <name>}`, so IAM and the key policy can decide who may decrypt what. The purposes are in [Security](security.md#encryption-and-kms-purposes).

## Instance defaults (Admin > General)

An administrator with `manage_connections` sets these instance-wide defaults in the web application, under **Admin > General**. They are stored in the database, not in the environment.

| Setting | Default | Effect |
|---|---|---|
| First day of the week | Sunday | Weekday pickers, day squares and day lists on the Schedules screens start on this day. |
| Default time zone | `UTC` | The time zone a new schedule starts with. Existing schedules keep their own. |
| Repository for a new job | empty | The repository (`owner/name`) the **Add job** form on the Jobs screen starts with. A person can change it for one job. |
| Branch for a new job | empty (`main`) | The branch the **Add job** form starts with. The path to the job's YAML is never predefined. |

## Orchestrator

| Variable | Default | Required | Meaning |
| --- | --- | --- | --- |
| `YUMDRAKE_PUBLIC_URL` | none | Yes | The address people use, such as `https://yumdrake.example.com`: scheme, host and optional port only, no path. Must be `https://`, except `http://` for `localhost` and `127.0.0.1`. Requests that carry a session cookie and change state must come from this origin, and the SAML URLs are built from it. |
| `YUMDRAKE_HTTP_ADDR` | `:8080` | No | Where the orchestrator listens. `host:port`. Also read by `healthcheck`. |
| `YUMDRAKE_MIGRATE_ON_START` | `true` | No | Apply database migrations when starting. |
| `YUMDRAKE_MIGRATE_TIMEOUT` | `10m` | No | Bounds the migration, separately from `YUMDRAKE_STARTUP_TIMEOUT`. |
| `YUMDRAKE_MIGRATE_DATABASE_URL` | none | No | A PostgreSQL URL for the database owner, used only to apply migrations (at start-up and by `yumdrake-orchestrator migrate`). Empty means `YUMDRAKE_DATABASE_URL` is used, which works only in development. See [Database roles](operations.md#database-roles). |
| `YUMDRAKE_MIGRATE_DATABASE_PASSWORD` | none | No | The password for `YUMDRAKE_MIGRATE_DATABASE_URL`. |
| `YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD` | none | No | Read only by `yumdrake-orchestrator migrate`, never by the running service: the password to give the `yumdrake_orchestrator` database role. Empty leaves that role's password as it is. |
| `YUMDRAKE_RUNNER_DATABASE_PASSWORD` | none | No | Read only by `yumdrake-orchestrator migrate`: the password to give the `yumdrake_runner` database role. |
| `YUMDRAKE_SYNC_INTERVAL` | `60s` | No | How often GitHub is read for the inventory and each job. At least `10s`. |
| `YUMDRAKE_SWEEP_INTERVAL` | `2s` | No | How often the engine's fallback timer hands expired leases to another runner, expires waiting runs and advances every active run. Wake-ups through Valkey make runs move sooner; the timer alone is enough when Valkey is down. |
| `YUMDRAKE_RUNNER_GONE_AFTER` | `2m` | No | How long a runner may stay silent before the Queue and System health pages stop counting it. At least `20s`, twice the 10-second reporting interval. |
| `YUMDRAKE_LIMIT_PER_ENVIRONMENT` | `10` | No | Whole number of at least 1. The most legs of other runs active at once in one environment. A soft limit: two orchestrators advancing runs at the same moment can overshoot it briefly. |
| `YUMDRAKE_LIMIT_PER_ACCOUNT` | `20` | No | The same limit for one AWS account. A step that changes another AWS account (with `to_account`, `account` and similar fields) counts against that account's limit as well as its environment's account. The accounts are worked out per step, so every leg of a step that changes another account counts there, even for a service whose own values do not. |
| `YUMDRAKE_OPEN_RUNS_PER_USER` | `20` | No | Whole number of at least 1. The most runs one person (or one of their tokens) may have while they are resolving, planned, waiting for approval or queued. Another run is refused with `429`. Administrators are not exempt. |
| `YUMDRAKE_OPEN_RUNS_PER_ENVIRONMENT` | `100` | No | The same cap for one environment, over all people. |
| `YUMDRAKE_TOKEN_SSO_MAX_AGE` | `168h` | No | At least `1h`. How recent a SAML user's last SSO sign-in must be for their CLI tokens to work. |
| `YUMDRAKE_TRUSTED_PROXIES` | empty | No | Comma-separated IP addresses or CIDR ranges of the reverse proxies in front of the orchestrator. `X-Forwarded-For` is believed only on connections from these; otherwise the connection's address is the client's address, which the sign-in limits count. Set it when a proxy such as Caddy sits in front, or every sign-in looks like it comes from the proxy. |
| `YUMDRAKE_MAX_EVENT_STREAMS` | `200` | No | Whole number from 1 to 10000. The most live event streams (`GET /api/v1/runs/{id}/events`) one orchestrator process serves at once. Over it, the answer is `429`. |
| `YUMDRAKE_MAX_EVENT_STREAMS_PER_USER` | `8` | No | Whole number from 1 to 100. The most event streams one user may hold at once. |
| `YUMDRAKE_SECRETS_ACCOUNT` | empty | No | The 12-digit AWS account id the orchestrator runs in. Secret references ([Manage secrets](how-to/manage-secrets.md)) must point into it or into an account of `accounts.yaml` that is not `read_only`. While it is unset, no secret reference can be created. |
| `YUMDRAKE_SECRETS_PREFIX` | `yumdrake-jobs/` | No | The prefix a referenced secret's name must start with in AWS Secrets Manager. Must end with `/`, or be `*` to allow any secret name in the accounts a reference may point into; IAM is then the only limit (see [Manage secrets](how-to/manage-secrets.md#allow-any-secret-name)). |
| `YUMDRAKE_WEBHOOK_ALLOW` | empty | No | Orchestrator only. Comma separated list of CIDRs, addresses, host names and `*.suffix` patterns (the format of `YUMDRAKE_VERIFY_URL_ALLOW`). The webhooks of jobs (`notify.webhook`) are refused for private networks by default: `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `100.64.0.0/10` and `fc00::/7`, besides loopback, link-local (the metadata service), unspecified and multicast addresses. A host name that matches an entry, or an address in a listed range, may be called although it is private. **Prefer a network (CIDR) that holds only the receivers:** an allowed host name may resolve to any private address, including that of Yumdrake's own database, because the job author controls what the name resolves to. It never lets in loopback, link-local or metadata addresses. A private address written as an IP in a job file is always refused: use a host name. The `verify` lists do not apply to webhooks. It applies to `notify.webhook` (Yumdrake calling out), not to requests a `webhook` trigger receives. |
| `YUMDRAKE_LOG_ARCHIVE_DIR` | empty | No | Absolute path. When set, logs of settled legs are moved there from PostgreSQL, encrypted, and are still served by the API. Cannot be combined with `YUMDRAKE_LOG_BUCKET`. |
| `YUMDRAKE_LOG_BUCKET` | empty | No | S3 bucket (3 to 63 lowercase letters, digits, `-` or `.`) that settled legs' logs are archived to, as `runs/<run>/legs/<leg>.ndjson.gz`, with S3-managed encryption. Uses the orchestrator's own AWS identity. Cannot be combined with `YUMDRAKE_LOG_ARCHIVE_DIR`. |
| `YUMDRAKE_LOG_ARCHIVE_INTERVAL` | `1m` | No | How often settled legs are archived. Used only when an archive is set. |
| `YUMDRAKE_LOG_ARCHIVE_RETENTION` | `8760h` (365 days) | No | A Go duration, or `0` to keep forever. How long after archiving the orchestrator deletes an archived log object and its index row together. Afterwards the run's log shows "older log lines for this step are no longer available" for that leg. On AWS keep it equal to the log bucket's lifecycle expiry (`log_archive_retention_days` in the Terraform example sets both). Used only with `YUMDRAKE_LOG_ARCHIVE_DIR` or `YUMDRAKE_LOG_BUCKET`. |
| `YUMDRAKE_LOG_ARCHIVE_AFTER` | `1h` | No | How long a leg must have been settled before its log is archived. Used only when an archive is set. |
| `YUMDRAKE_SLACK_API_URL` | `https://slack.com/api` | No | The Slack Web API base. Change it only in tests. |
| `YUMDRAKE_NOTIFY_INTERVAL` | `5s` | No | How often the sender looks for notifications that are due. |
| `YUMDRAKE_METRICS` | empty | No | A comma-separated list of `emf` and `prometheus`; empty turns both off. Strict: no spaces, no empty item, no repeated item, and case sensitive. `emf` writes CloudWatch embedded-metric-format lines to standard output every `YUMDRAKE_METRICS_INTERVAL`. `prometheus` serves `GET /metrics` on `YUMDRAKE_METRICS_ADDR`. `emf` alone behaves as before. |
| `YUMDRAKE_METRICS_INTERVAL` | `60s` | No | A Go duration: how often `emf` writes its lines, and how long the counters look back. Allowed: `10s`, `30s`, or a multiple of `60s` (`1m`, `2m`, ...); anything else stops the start-up. Under `60s` every metric is written as a CloudWatch high-resolution metric (`"StorageResolution": 1`). At `60s` the output is as before. Prometheus ignores it. See [Monitoring and metrics](operations.md#monitoring-and-metrics). |
| `YUMDRAKE_METRICS_ADDR` | `:9464` | No | `host:port` where `/metrics` is served. Read only with `prometheus`. It must not use the port of `YUMDRAKE_HTTP_ADDR`, and it is not the API port: do not route it through the public load balancer. |
| `YUMDRAKE_METRICS_TOKEN` | empty | No | The bearer token that `/metrics` requires, as `Authorization: Bearer <token>`. Compared in constant time. At least 32 characters. Read only with `prometheus`; a token without `prometheus` is a configuration error. A wrong or missing token gets `401` with no detail. |
| `YUMDRAKE_METRICS_DIMENSIONS` | empty | No | `Name=value,Name=value`: dimensions added to every metric. At most 30 pairs; names are unique, match `[A-Za-z0-9_.-]{1,255}`, and may not be `_aws` or a metric name. Values are not empty and hold no comma. EMF only: Prometheus does not use it, so add labels in the scrape configuration. |

## Audit stream

Orchestrator only. These variables send each audit event to a copy outside Yumdrake. Each target is off unless its variables are set. The hash chain is kept either way. The AWS targets use the orchestrator's own AWS identity. See [Stream the audit log](how-to/stream-the-audit-log.md).

| Variable | Default | Rule |
| --- | --- | --- |
| `YUMDRAKE_AUDIT_S3_BUCKET` | empty | The S3 bucket, with Object Lock enabled. Same rule as `YUMDRAKE_LOG_BUCKET`. Turns the S3 target on. |
| `YUMDRAKE_AUDIT_S3_PREFIX` | `audit/` | Put in front of the object keys. Empty means the default. At most 512 bytes, not starting with `/`, and ending with `/`. Needs the bucket. |
| `YUMDRAKE_AUDIT_S3_RETENTION_DAYS` | `0` | Whole number from 0 to 36500. Each object is locked for this many days. `0` uses the bucket's default retention. Needs the bucket. |
| `YUMDRAKE_AUDIT_S3_LOCK_MODE` | `COMPLIANCE` | `COMPLIANCE` or `GOVERNANCE`. Needs `YUMDRAKE_AUDIT_S3_RETENTION_DAYS` above 0. Needs the bucket. |
| `YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP` | empty | The name of a log group that already exists, with letters, digits, `.`, `-`, `_`, `/` and `#`, at most 512 characters. Turns the CloudWatch target on. |
| `YUMDRAKE_AUDIT_CLOUDWATCH_LOG_STREAM` | `yumdrake-audit` | At most 512 characters, with no `:` or `*`. Created when missing. Needs the log group. |
| `YUMDRAKE_AUDIT_WEBHOOK_URL` | empty | An absolute `http` or `https` URL that receives signed batches. Turns the webhook target on. Needs `YUMDRAKE_AUDIT_WEBHOOK_SECRET`. |
| `YUMDRAKE_AUDIT_WEBHOOK_SECRET` | none | At least 32 characters. Keys the HMAC of each request. Required with the URL. A `<placeholder>` value is refused. Never printed. Needs the URL. |
| `YUMDRAKE_AUDIT_STREAM_INTERVAL` | `5s` | How often events are sealed and due deliveries are sent. From 1s to 5m. |

## Runner

| Variable | Default | Required | Meaning |
| --- | --- | --- | --- |
| `YUMDRAKE_HEALTH_ADDR` | `127.0.0.1:8081` | No | Where the runner serves `/healthz` and `/readyz`. Also read by `healthcheck`. |
| `YUMDRAKE_RUNNER_ID` | the host name | No | Names the runner in logs and on the Queue page. If unset and the host name cannot be read, startup fails. |
| `YUMDRAKE_ARTIFACT_BUCKET` | empty | One of two | S3 bucket for config copies, under `manifests/<run>/<service>/<kind>/`. Exactly one of this and `YUMDRAKE_ARTIFACT_DIR` must be set. |
| `YUMDRAKE_ARTIFACT_DIR` | empty | One of two | Absolute path of a directory for config copies, encrypted. Compose uses it. |
| `YUMDRAKE_ARTIFACT_KMS_KEY_ID` | empty | No | KMS key id, ARN or alias used to encrypt copies in the bucket instead of S3-managed keys. |
| `YUMDRAKE_RUNNER_CONCURRENCY` | `8` | No | How many legs one runner executes at once. |
| `YUMDRAKE_LEASE` | `30s` | No | How long a claimed leg belongs to a runner without a heartbeat. A leg is taken over at most 4 times; when its lease runs out a fifth time, the leg becomes `unknown`. |
| `YUMDRAKE_HEARTBEAT` | `10s` | No | How often the runner renews its leases. Must be shorter than `YUMDRAKE_LEASE`. |
| `YUMDRAKE_RUNNER_POLL` | `2s` | No | How often the runner looks for queued legs when no wake-up arrived. |
| `YUMDRAKE_ROLLOUT_POLL` | `5s` | No | How often the ECS steps check a service. |
| `YUMDRAKE_ROLLOUT_TIMEOUT` | `15m` | No | How long an ECS step (every action except `copy-config`), and an `ecr-promote` step, waits before it gives up, when the step has no `timeout`. |
| `YUMDRAKE_PROMOTE_MAX_BYTES` | `10737418240` (10 GiB) | No | The largest image an `ecr-promote` step plans to copy (layers, configs and manifests of every image of a multi-architecture list). A larger image fails the plan, and the leg again if the source changed meanwhile. |
| `YUMDRAKE_TEMP_DIR` | the system temp directory | No | Absolute path of the directory where `s3-publish` unpacks the folder it publishes (and builds the archive of the previous state). It needs room for `YUMDRAKE_WORKSPACE_MAX_UNPACKED_BYTES` plus the archive (up to 4 GiB with the S3 artifact store) for each publish running at once. Point it at a writable volume when the container's root file system is read-only. |
| `YUMDRAKE_VERIFY_URL_DENY` | empty | No | Comma separated list of CIDRs (`10.20.0.0/16`), addresses, host names (`db.internal`) and `*.suffix` patterns (`*.corp.example.com`, which matches any name below it, not the suffix itself). A `verify` URL whose host name matches, or whose connected address lies in a listed range, is refused at once with "the URL is not allowed by the runner's settings". Applies on top of the built-in refusals. **Deny the addresses of the runner's own PostgreSQL, Valkey and internal API** (and anything else in its network that must not be called by whoever writes a job). |
| `YUMDRAKE_VERIFY_URL_ALLOW` | empty | No | Same format. When set, `verify` calls only a host name that matches an entry, or an address inside a listed CIDR (the address actually connected is checked, not only the name). Deny wins over allow. |
| `YUMDRAKE_HTTP_REQUEST_ALLOW` | empty | No | Runner only. Comma separated list of CIDRs, addresses, host names and `*.suffix` patterns, in the format and with the meaning of `YUMDRAKE_WEBHOOK_ALLOW`: an `http-request` step is refused for private networks by default (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `100.64.0.0/10` and `fc00::/7`, besides loopback, link-local (the metadata service), unspecified and multicast addresses), and a host name that matches an entry, or an address in a listed range, may be called although it is private. **Prefer a network (CIDR) that holds only the receivers:** an allowed host name may resolve to any private address, including that of Yumdrake's own PostgreSQL, Valkey or API, because the job author controls what the name resolves to. It never lets in loopback, link-local or metadata addresses. A private address written as an IP in a job file is always refused: use a host name. The `verify` lists and `YUMDRAKE_WEBHOOK_ALLOW` do not apply to `http-request`. Without it a step whose address resolves to a private one fails the plan with `the URL resolves to a private address; the operator can allow it with YUMDRAKE_HTTP_REQUEST_ALLOW`. |
| `YUMDRAKE_FAKE_STEPS` | `false` | No | `true` makes the step actions pretend. Only with `YUMDRAKE_ENV=dev`; the runner refuses to start otherwise. For development. |
| `YUMDRAKE_FAKE_RESOLVE` | `false` | No | `true` also keeps the fake resolve and revalidate steps. Only with `YUMDRAKE_FAKE_STEPS=true`. For development. |
| `YUMDRAKE_FAKE_WORLD_DIR` | empty | No | Directory where the fake steps record each pretend change. Every runner that names the same directory shares the record, so the high-availability test can count the changes. Needs `YUMDRAKE_FAKE_STEPS=true` and an absolute path. For development and tests only. |
| `YUMDRAKE_FAKE_STEP_TIME` | `2s` | No | How long a fake step takes. Needs `YUMDRAKE_FAKE_STEPS=true`. For development and tests only. |
| `YUMDRAKE_FAKE_SLOW_FOR` | `30s` | No | How long a fake step whose version contains `slow` takes to make its change, and how long one whose version contains `wait` waits after it. Needs `YUMDRAKE_FAKE_STEPS=true`. For development and tests only. |

### Running code (`run-code`)

A `run-code` step runs the job's own shell code in a one-off Fargate task. The runner starts the task with **its own AWS identity**, in Yumdrake's own account and region (`AWS_REGION`); no deployment role is involved. A job with a `run-code` step fails its plan with the check `run-code is configured` when a required setting is missing, and names the missing variables. The settings are read by the runner only.

| Variable | Default | Required | Meaning |
| --- | --- | --- | --- |
| `YUMDRAKE_RUN_CODE_CLUSTER` | none | For `run-code` | Name or ARN of the ECS cluster the tasks run in. |
| `YUMDRAKE_RUN_CODE_SUBNETS` | none | For `run-code` | Comma separated subnet ids for the task's network interface. |
| `YUMDRAKE_RUN_CODE_SECURITY_GROUPS` | none | For `run-code` | Comma separated security group ids. |
| `YUMDRAKE_RUN_CODE_ASSIGN_PUBLIC_IP` | `false` | No | `true` gives the task a public address, which a subnet without a NAT gateway or VPC endpoints needs to reach S3, the image registry and the log service. |
| `YUMDRAKE_RUN_CODE_EXECUTION_ROLE_ARN` | none | For `run-code` | The ECS task execution role: it pulls the image and writes the log. |
| `YUMDRAKE_RUN_CODE_TASK_ROLE_ARN` | empty | No | The role the user's code runs as. Yumdrake needs it to have no permission at all; give it only what the build itself needs (for example an npm registry token in Secrets Manager). Empty means the code has no AWS identity. |
| `YUMDRAKE_RUN_CODE_LOG_GROUP` | none | For `run-code` | CloudWatch Logs group the tasks write to. It must exist; the runner does not create it. |
| `YUMDRAKE_RUN_CODE_CAPACITY_PROVIDER` | `FARGATE_SPOT` | No | Capacity provider of the task. `FARGATE` runs it on on-demand capacity. The cluster must have the provider attached. |
| `YUMDRAKE_RUN_CODE_CPU_ARCHITECTURE` | `X86_64` | No | `X86_64` or `ARM64`. The images the jobs name must be built for it. |
| `YUMDRAKE_SECRETS_ACCOUNT` | empty | For steps with `secrets` | The 12-digit id of Yumdrake's own account; the same value as on the orchestrator. A step may only use a secret that lives in the account its task runs in: this account, or, for a `run-code` step with `run_in`, the environment's account. At plan time the runner refuses any other (`secret "x" is in account B, but step "y" runs in account A`, or `... runs in Yumdrake's own account` when the task runs there), and a step that uses secrets fails its plan, and a leg fails before it starts, while this is unset. |
| `YUMDRAKE_SECRETS_PREFIX` | `yumdrake-jobs/` | No | The prefix a secret's name must start with; the same value as on the orchestrator. Must end with `/`, or be `*` for any secret name in the account. |
| `YUMDRAKE_RUN_CODE_S3_ENDPOINT` | empty | No | The S3 address put in the links the task uses, when it differs from the runner's own (an emulator reached by another host name from inside a container). Leave it empty on AWS. |

How a step runs:

- The runner writes a start-up script into the run's workspace and starts the task with a short command that fetches it through one presigned link (a few hundred characters; ECS allows 8192 for all overrides). The script downloads the workspace entries the step may read (the entries that cover its `path`: the path itself, a folder above it, or entries below it; every entry when `path` is the workspace root), runs the code with `sh -e` in `path`, and, only when the code exits 0, uploads each `keep` path through a link for exactly that workspace key. Folders travel as `tar.gz`; a kept folder that holds a symbolic link fails the step and names the link, because the workspace refuses links.
- A step's `secrets` reach the code as environment variables without the value passing through Yumdrake: the plan pins each secret's ARN in the manifest, the task definition lists it as a container secret, and ECS reads it with the execution role when the task starts. The runner reads each value once with its own identity, only to mask it in the log. See [Manage secrets](how-to/manage-secrets.md#use-a-secret-in-a-run-code-step).
- The code receives `YD_ENV`, `YD_LABEL`, `YD_SERVICE`, `YD_VERSION`, `YD_ACCOUNT`, `YD_RUN`, one `YD_VAR_<NAME>` for each var of the service's environment, and the step's `env` and `secrets`. Nothing else: not the runner's credentials, not its database address. The task definition holds no environment, and no value: only the ARNs of the step's secrets.
- **What the image must contain:** `sh`, `tar` and `curl` (BusyBox is enough), a writable `/tmp` (or `TMPDIR`), and a CPU architecture that matches `YUMDRAKE_RUN_CODE_CPU_ARCHITECTURE`. The image's own `ENTRYPOINT` is replaced by `sh -c`.
- **Links** are signed with the runner's own credentials. The upload links live as long as the step's timeout plus 10 minutes (30 minutes of timeout when the step has none); the one link in the task's start command, which anyone who may describe the task can read, lives 10 minutes. The runner deletes the start-up script, which holds the upload links, as soon as the task has been seen running for a poll, and again at the end of the step on every path, so the link cannot be used later to overwrite an output. A task that starts later than 10 minutes cannot fetch its script (status 96) and is started once more with a new script. The runner records the ETag, version and size of every kept output when the code has finished, and the cache copies an output only while it still has that ETag; an output that changed in between fails the step. A link stops working when the credentials that signed it expire, so the runner's role session must last longer than your longest `run-code` step; the runner starts nothing when its credentials expire in less than 5 minutes and says so when they expire before the timeout. Credentials that do not expire (static keys) are no problem. The credentials of an ECS or EC2 role last at most a few hours (the code cannot know how many: the role's session length decides), and the SDK keeps handing out the same ones until shortly before they expire. When the credentials it holds would not outlast the step, Yumdrake asks for fresh ones before it signs the links, and only if those are still too short does it shorten the links and warn. A step's `timeout` must stay below the maximum life of the role session; a `timeout` over 6 hours on a `run-code` step is refused when the job is read.
- **Spot:** when ECS reclaims the capacity (`SpotInterruption` or `TerminationNotice`) the runner starts the code again, up to `retries_on_interruption` times (default 2), each task tagged `startedBy` `yd-rc-<run>-<leg>-<attempt>` so an attempt that takes over finds the task instead of starting another.
- **Logs:** the task's output is copied into the leg's log, at most 2000 lines or 256 KiB; the rest stays in CloudWatch Logs. A log that cannot be read only warns.
- **Cache (`cache: true`):** a successful build stores its `keep` entries under `<YUMDRAKE_WORKSPACE_PREFIX>cache/<key>/`, and an identical later build copies them into its workspace without starting a task. The key covers the image reference (a mutable tag is trusted: pin by digest when the registry's tags move), the code, the path, the `keep` list, the step's `env`, `YD_*` values and vars (not the run number), and the identity of every workspace entry the step may read: the pinned objects for an entry an `s3-action get` wrote, otherwise the object's ETag. An entry whose ETag says nothing about its content (an object encrypted with a KMS key) leaves the step uncached, with a log line. Add an S3 lifecycle rule for `<prefix>cache/`. The cache is never shared between environments or services: the key includes both, through the `YD_*` values.

**Network:** the task's security groups must not be able to reach Yumdrake's PostgreSQL, Valkey or internal API. They need only S3, the image registry and CloudWatch Logs, because the code is not trusted with anything else.

What the runner's own role needs, in addition to the workspace bucket's read, write and delete: `ecs:RegisterTaskDefinition`, `ecs:DescribeTaskDefinition`, `ecs:RunTask`, `ecs:DescribeTasks`, `ecs:ListTasks`, `ecs:StopTask`, `logs:GetLogEvents` on the log group, and `iam:PassRole` on the execution role and the task role (with `iam:PassedToService` set to `ecs-tasks.amazonaws.com`). `s3:CopyObject` inside the bucket needs the same read and write permissions. The task role needs nothing for Yumdrake, and the execution role needs the AWS-managed `AmazonECSTaskExecutionRolePolicy` for the registry and the log group. The subnets need a route to S3, to the image registry (Docker Hub, ECR) and to CloudWatch Logs, either through a NAT gateway or VPC endpoints, or a public address (`YUMDRAKE_RUN_CODE_ASSIGN_PUBLIC_IP`).

### Publishing a site (`s3-publish`), invalidating (`cf-invalidation`), the URL check of `verify` and requests (`http-request`)

- **`s3-publish`** unpacks the folder to a temporary directory on the runner's disk (bounded by `YUMDRAKE_WORKSPACE_MAX_UNPACKED_BYTES`, `TMPDIR` or the system temp directory; removed when the step ends, whatever the outcome) and writes into the destination with the destination account's deployment role. The previous state of the prefix (every object that will be overwritten or deleted, and the list of keys the publish adds) is first stored in the artifact store as one `tar.gz`, `manifests/<run>/<service>/previous/publish/<step>.tgz`, with the plan next to it; the artifact store's retention (30 days in the example) is how long a restore is possible. An archive may be up to 4 GiB with the S3 artifact store and 256 MiB with the directory store. Patterns of `last` and `cache_control` without a `/` match the file name at any depth (`*.html`); a pattern with a `/` matches the whole path inside the folder, where `*` never crosses a `/` and a whole segment `**` crosses folders (`assets/**/*.js`). Files whose live ETag is not a plain MD5 (multipart or KMS-encrypted objects) are always uploaded again. A file whose bytes are already live is compared with the live `Content-Type` and `Cache-Control` (a `HEAD` request each, 16 at a time, in the destination account) and uploaded again, and archived as overwritten, when either differs from what the rules give now; the log says "N files only need new headers". Every overwrite is conditional on the ETag that was archived (`If-Match`), a new file on there being no object (`If-None-Match: *`), and a delete names the archived ETag, so an object that someone outside Yumdrake changed after the archive was made is not overwritten or deleted: before the first change the step fails, after it the step ends `unknown` with "the site changed while it was being published: <key>". Besides the object's bytes and its Content-Type, Cache-Control, Content-Encoding, Content-Disposition and Content-Language, the archive keeps its user metadata and website redirect location.
- **Things to know before publishing.** A publish needs temporary disk on the runner (the unpacked folder plus the archive of the previous state: see `YUMDRAKE_TEMP_DIR`). Files ending in `.gz` or `.br` are uploaded with the `Content-Type` of their extension (`application/gzip`) and **no `Content-Encoding`**: a site that serves pre-compressed files must be published some other way. A destination bucket encrypted with a **KMS key** makes every publish upload every file again (the ETag of such an object is not an MD5, so nothing can be recognised as unchanged), and the deployment role then needs `kms:GenerateDataKey` and `kms:Decrypt` on that key, which the example's roles do not grant. A key (the destination prefix plus the file's path) over 1,024 bytes is refused before any change.
- **`cf-origin`** and its restore use the same role and region as `cf-invalidation`; the wait for the distribution to deploy is the step's own `timeout` (default 20 minutes), not `YUMDRAKE_ROLLOUT_TIMEOUT`.
- **`route53-record`** and its restore use the deployment role of the zone's account. Route 53 is global, so its calls are signed for `us-east-1`, as CloudFront's are. The wait for the change to reach Route 53's servers is the step's own `timeout` (default 5 minutes, at most 30).
- **`cf-invalidation`** uses the deployment role of the account in the distribution's ARN (of each ARN, when the step lists `distributions`), in `us-east-1`. `YUMDRAKE_ROLLOUT_TIMEOUT` bounds the wait when the step has no `timeout`. An invalidation that does not complete in time fails the step but is not cancelled in CloudFront.
- **`http-request`** sends one request from the runner, with the runner's own identity for the secrets it names (`YUMDRAKE_SECRETS_ACCOUNT`, and `YUMDRAKE_SECRETS_PREFIX` if you changed it, must be set on the runner; a step with secrets fails the plan without the account). The runner needs a way out to the address: a route or a NAT gateway to the internet for a public service, or a route and security group rules to the private network when the operator has allowed it with `YUMDRAKE_HTTP_REQUEST_ALLOW`. The resolved address is checked, the connection goes to that address, and it is checked again at connect time; a name that resolves differently when the request is sent is judged again. Loopback, link-local (`169.254.0.0/16`, `fe80::/10`), unspecified, multicast, metadata and IPv4-mapped forms of them are never allowed. TLS 1.2 or later with the trust store of the runner's image: a private certificate authority is added when the image is built, and there is no setting that skips the check or presents a client certificate. No proxy from the environment, no cookies, no connection reuse and no redirects (a `3xx` is the answer); the connect timeout is 5 seconds and the step's `timeout` (default 30 seconds, at most 5 minutes) covers the rest; at most 1 MiB of the answer is read. The request carries `User-Agent: yumdrake-http-request`. Nothing is sent again after a restart or a takeover.
- **The URL check of `verify`** calls the URL from the runner on every poll, with a 10 second timeout, at most 5 redirects (only within the same host name), no cookies, credentials or proxy, and `User-Agent: yumdrake-verify`; it reads at most 1 MiB of the body and never logs it. The runner refuses, before connecting and at connect time, addresses that are loopback, link-local (`169.254.0.0/16`, `fe80::/10`), unspecified or multicast, the cloud metadata IPv6 range (`fd00:ec2::/32`), and those written as IPv4-mapped, IPv4-compatible (`::a.b.c.d`), IPv4-translated (`::ffff:0:a.b.c.d`) or NAT64 IPv6. A connection that fails for any reason (refused, timed out, reset, unreachable) reads "could not reach <url>", so the text does not show which ports of the runner's network are open; only "no such host" and "TLS error" are told apart. The operator can narrow the URLs further with `YUMDRAKE_VERIFY_URL_DENY` and `YUMDRAKE_VERIFY_URL_ALLOW` (see the runner table). **Private ranges (`10/8`, `172.16/12`, `192.168/16`, `fc00::/7`) are allowed**, because internal services are a legitimate target: whoever can write a job can make the runner call anything on the runner's network that is in these ranges.

### What to set up for each action, at a glance

| Action | What the operator sets up |
| --- | --- |
| `ecr-promote` | The deployment role of the environment's account may upload layers and put images in the service repository, and the deployment role of the source account may read the source repository: `enable_ecr_promote = true` and the two repository lists in the target-account Terraform. The source role's statement includes `ecr:DescribeImageScanFindings` for `scan`, and `ecr_promote_read_signing_status = true` adds `ecr:DescribeImageSigningStatus` for `signed_by`; with enhanced scanning, `ecr_promote_read_enhanced_findings = true` adds `inspector2:ListFindings` and `inspector2:ListCoverage`. `YUMDRAKE_PROMOTE_MAX_BYTES` limits the size. |
| `git-checkout` | The workspace (below), and a GitHub connection for the repository's owner (Admin, GitHub) that can read the repository. The runner reads the connection itself; it only reads from GitHub. |
| `s3-action` `get` and `put`, `git-checkout`, `run-code`, `s3-publish` | The workspace: `YUMDRAKE_WORKSPACE_BUCKET` (and optionally `YUMDRAKE_WORKSPACE_PREFIX`) on the orchestrator and every runner, a bucket in Yumdrake's own account, and the runner's and the orchestrator's own AWS identity allowed to read, write and delete in it. A lifecycle rule for `<prefix>runs/` (and `<prefix>cache/`). |
| `s3-action` (all three) | The deployment role of each account a step names may read (`get`), write (`put`) or delete (`delete`) in the buckets used. |
| `run-code` | `YUMDRAKE_RUN_CODE_CLUSTER`, `_SUBNETS`, `_SECURITY_GROUPS`, `_EXECUTION_ROLE_ARN` and `_LOG_GROUP` on every runner, a cluster with the capacity provider (`FARGATE_SPOT` by default), subnets that reach S3, the image registry and CloudWatch Logs, and the runner's role allowed to start tasks. Without them the plan fails with `run-code is configured`. |
| `terragrunt-plan`, `terragrunt-apply` | Admin, Terragrunt, set in Admin on the orchestrator: the image pinned by digest, the other images, the run locations the steps may use, the timeouts, the parallelism and the plan file retention. The runner needs the `run-code` settings above (a run location's cluster and roles, the workspace bucket and the temporary directory). The task role of the run location is Terraform's identity, so grant it only what the units may change. See [Run Terragrunt from a job](how-to/run-terragrunt-from-a-job.md) and [Terragrunt steps](security.md#terragrunt-steps). |
| `helm-diff`, `helm-upgrade`, `helm-rollback`, `helm-uninstall` | Admin, Helm, set in Admin on the orchestrator: the image pinned by digest, the exact Helm and helm-diff versions, the clusters each run location may use, the timeouts and the private chart repositories (their passwords are encrypted under `helm-repository`; their limits are in [Admin, Helm](how-to/run-helm-from-a-job.md#admin-helm)). The runner needs the `run-code` settings above. The task role of each run location needs an EKS access entry on the clusters it may use, and pull rights on the OCI charts it installs. The clusters and the approval timeout also apply to `eks-nodegroup` and `eks-addon`, which need no EKS access entry: they call EKS with the deployment role. See [Run Helm from a job](how-to/run-helm-from-a-job.md) and [Helm steps](security.md#helm-steps). |
| `k8s-job`, `k8s-restart`, `k8s-scale`, `k8s-shutdown`, `k8s-resume`, `k8s-wait`, `k8s-apply`, `k8s-cronjob` | Admin, Helm, as for the helm steps: the same image (pinned by digest, and holding `kubectl`), the **kubectl version** next to the Helm versions (an exact version such as `1.31.2`, which the task checks its `kubectl` is; optional in Admin, but a plan with a k8s step fails without it), the clusters each run location may use, and the timeouts (the helm timeout is the default wait of a k8s step). The runner needs the `run-code` settings above. The task role of each run location needs an EKS access entry on the clusters it may use, and Kubernetes permissions in the namespaces its steps work in. See [Run Kubernetes steps from a job](how-to/run-kubernetes-steps-from-a-job.md) and [Kubernetes steps](security.md#kubernetes-steps). |
| `s3-publish` | The deployment role of the destination account may list, read, write and delete in the site bucket. The runner needs a writable temporary directory with room for the unpacked folder and the archive (`YUMDRAKE_TEMP_DIR`) and an artifact store (`YUMDRAKE_ARTIFACT_BUCKET` or `YUMDRAKE_ARTIFACT_DIR`). |
| `ec2-action` | The deployment role of the environment's account may describe, start, stop and reboot instances: `enable_ec2_actions = true` in the target-account Terraform. |
| `rds-action` | The deployment role of the environment's account may describe, start, stop, reboot and snapshot the RDS instances and clusters its `rds` block selects, and tag the snapshots it creates: `enable_rds_actions = true` in the target-account Terraform (default false). |
| `ssm-command` | The deployment role of the environment's account may send a command through Systems Manager to the instances the `ec2` block selects, and read and cancel it: `enable_ssm_command = true` and `ssm_command_instance_tag` (default off) in the target-account Terraform. The instances need the SSM agent and an instance profile that allows Systems Manager, and must run Linux. |
| `ecs-run-task` | The deployment role may run, stop and tag tasks of the named clusters, and read the named log groups: `enable_ecs_run_task = true` and `log_group_names` in the target-account Terraform. |
| `log-check` | The deployment role may read the named log groups: `enable_log_check = true` and `log_group_names` in the target-account Terraform (`logs:FilterLogEvents`). Finding a service's log groups uses `ecs:DescribeServices` and `ecs:DescribeTaskDefinition`, which the role has. |
| `ecs-scale` | Nothing beyond what `ecs-shutdown` and `ecs-resume` need (Application Auto Scaling on the service's scalable target). |
| `lambda-deploy`, `lambda-invoke` | The deployment role may read, update, publish, point an alias of and call the Lambda functions named in `lambda_function_names`: `enable_lambda = true` and the names in the target account module (default false and empty). |
| `asg-action` | The deployment role may describe, update, tag and refresh Auto Scaling groups: `enable_asg_actions = true` in the target-account Terraform. |
| `eks-nodegroup`, `eks-addon` | The deployment role may read EKS clusters, node groups, add-ons and updates, and update node groups and add-ons: `enable_eks_actions = true` in the target-account Terraform. |
| `events-rule` | The deployment role may list, read, disable, enable, tag and untag EventBridge rules: `enable_events_rules = true` in the target-account Terraform. |
| `cf-invalidation` | The deployment role of the account in each distribution's ARN may create and read invalidations of it. |
| `route53-record` | The deployment role of the zone's account may read the hosted zone and its record sets, and change record sets of the zones named: `enable_route53_record = true`, the zone ids in `route53_hosted_zone_ids` and, optionally, the record names in `route53_record_names` (default false, in the target account module). With names, the role may change only those records, through the condition `route53:ChangeResourceRecordSetsNormalizedRecordNames`; without them it may change every record of a named zone. |
| `cf-origin` | The deployment role of the account in the distribution's ARN may read and update its configuration: `enable_cf_origin = true` and the ARN in `cloudfront_distribution_arns` in the target account module (default false). `UpdateDistribution` replaces the whole configuration, so name only distributions a job may switch. |
| `http-request` | The runner must reach the address (a way out to the internet, or a route to the private network). Private addresses are refused unless the operator lists the host or network in `YUMDRAKE_HTTP_REQUEST_ALLOW`. With `secrets`: `YUMDRAKE_SECRETS_ACCOUNT` on the runner, and the runner's role allowed `secretsmanager:GetSecretValue` on the secrets (nothing new: the role that reads job secrets to mask them). No new IAM permission and nothing in the target-account Terraform. |
| `verify` with a `url` | The runner must reach the address. Optionally narrow it with `YUMDRAKE_VERIFY_URL_DENY` and `YUMDRAKE_VERIFY_URL_ALLOW`. |
| `versions.from` | The discovery role of `versions.account` (or of the environment's account) may list the build bucket and read the heads of its objects. |

## The assistant

The assistant is optional. Its service and the orchestrator's link to it are set through the environment below. The provider, models, level, data policy and budget are stored in the database and set in the web, under **Admin > Assistant**.

### Orchestrator variables

| Variable | Default | Required | Meaning |
| --- | --- | --- | --- |
| `YUMDRAKE_ASSISTANT_URL` | none | Both or neither | Internal address of the assistant service, such as `http://assistant:8090`: `http` or `https`, with a host and no path, query or user information. Set it together with `YUMDRAKE_ASSISTANT_SHARED_KEY`; a configuration error names the one that is missing. |
| `YUMDRAKE_ASSISTANT_SHARED_KEY` | none | Both or neither | The key the orchestrator and the assistant share. At least 32 characters; a placeholder value is refused. Never printed. |
| `YUMDRAKE_ASSISTANT_DATABASE_PASSWORD` | none | No | Password of the assistant's database role, read by `migrate`. Empty leaves that role's password unchanged. A placeholder value is refused. |
| `YUMDRAKE_ASSISTANT_ALLOW_FAKE` | `false` | No | `true` or `false`. `true` lets an administrator choose the fake provider in Admin > Assistant, for the demo and tests. |

### Assistant service variables

| Variable | Default | Required | Meaning |
| --- | --- | --- | --- |
| `YUMDRAKE_ASSISTANT_HTTP_ADDR` | `:8090` | No | Where the assistant listens. `host:port`. |
| `YUMDRAKE_ASSISTANT_DATABASE_URL` | none | Yes | PostgreSQL URL of the assistant's database. The password comes from `PGPASSWORD`. |
| `YUMDRAKE_ASSISTANT_SHARED_KEY` | none | Yes | The key the assistant shares with the orchestrator. The same value as on the orchestrator. At least 32 characters. Never printed. |
| `YUMDRAKE_ORCHESTRATOR_URL` | none | Yes | The orchestrator's internal address. It is taken from the environment only, never from a request. Same rules as `YUMDRAKE_ASSISTANT_URL`. |
| `YUMDRAKE_ASSISTANT_SECRETS_PREFIX` | `yumdrake/assistant/` | No | Prefix that every secret name the assistant reads from AWS Secrets Manager must start with. Must end in `/`. |
| `YUMDRAKE_ASSISTANT_RETENTION` | `720h` (30 days) | No | How long a conversation is kept after it was last updated. At least `1h`. |
| `YUMDRAKE_ASSISTANT_MIGRATE_ON_START` | `false` | No | `true` applies the assistant's database migrations when it starts. |
| `YUMDRAKE_ASSISTANT_ALLOW_FAKE` | `false` | No | `true` enables the fake provider, and the two variables below are read only then. |
| `YUMDRAKE_ASSISTANT_FAKE_SCRIPTS` | empty | No | Path of the fake provider's scripts. Used only with `YUMDRAKE_ASSISTANT_ALLOW_FAKE=true`. |
| `YUMDRAKE_ASSISTANT_FAKE_RECORD` | empty | No | Path of the file the fake provider records to. Used only with `YUMDRAKE_ASSISTANT_ALLOW_FAKE=true`. |
| `YUMDRAKE_ASSISTANT_<PROVIDER>_API_KEY` | empty | No | Key for the provider `anthropic`, `openai` or `gemini`, read from the environment: `YUMDRAKE_ASSISTANT_ANTHROPIC_API_KEY` and so on. Never printed. |
| `YUMDRAKE_SHUTDOWN_TIMEOUT` | `20s` | No | How long a graceful shutdown may take. |
| `YUMDRAKE_LOG_LEVEL` | `info` | No | `debug`, `info`, `warn` or `error`. |
| `AWS_REGION` | none | No | The AWS region the assistant's AWS calls use. |
| `YUMDRAKE_AWS_ENDPOINT_URL` | empty (real AWS) | No | An `http://` or `https://` URL that every AWS call goes to instead of AWS. Set it only for a local AWS stand-in. |

### Settings in the web (Admin > Assistant)

An administrator sets these in the web application, under **Admin > Assistant**. They are stored in the database, not in the environment.

| Setting | Default | Effect |
|---|---|---|
| Provider | Bedrock | The one provider the installation uses: Bedrock, the Anthropic API, OpenAI or Gemini. Bedrock needs its region. The other three need a key, held in AWS Secrets Manager under a name that starts with `YUMDRAKE_ASSISTANT_SECRETS_PREFIX`. |
| Models | none; the administrator types them | One model id for each task slot: `fast` (summaries and chat) and `deep` (root causes and explanations of jobs and syncs). The form suggests Claude models; the Test button checks the stored ids. |
| Prices | looked up, never typed | Input and output price per million tokens, for `fast` and for `deep`, read by the assistant from the AWS price list (Bedrock) or the public OpenRouter list (the other providers) when the models are saved and once a day. They turn the units used into the monthly dollar cost. The settings page shows them with their source and when they were looked up. |
| Level | Read and explain | "Read and explain" lets the assistant read and explain. "Suggest actions" also lets it propose a run, a re-run of failed legs or a cancel, which the person must confirm. |
| Data policy | `bedrock_only` with redaction on, for any label without its own row | Per environment label: `send` is `bedrock_only`, `any` or `none`, and `redact` is on or off. Prod and preprod start with `bedrock_only` and redaction on. When a label's policy does not allow the active provider, the assistant refuses to use that label's data and answers from what it may read. |
| Daily units per person | 200 000 | Units one person may use in a day, counted in the installation time zone. One unit is one token, input plus output. From 1000 to 1 000 000. Over the cap the request is refused with `429` and code `assistant_budget`. |
| Units per answer | 60 000 | Most units one answer may use, from 1000 to 200 000; it is also cut to what is left of the day. The assistant stops there and says so. |
| Monthly cap | $150 | Most dollars the month may cost, counted from the cost booked at the prices above; from 0 (no cap) to 1000. Over the cap the request is refused with code `assistant_budget`. |

### Bedrock

Bedrock runs in one region, the one set under Provider. Every model id must start with `anthropic.` and must be a model that Bedrock serves on demand in that region. Inference profile ids, such as those starting with `us.`, `eu.` or `global.`, are not allowed: settings validation refuses them, and so does the adapter.

## Variables of the Compose files

These are read by `deploy/compose/compose.yaml` and turned into the variables above. They live in `.env`; see [Installation](installation.md#docker-compose).

| Variable | Default | Meaning |
| --- | --- | --- |
| `COMPOSE_FILE` | `compose.yaml:compose.tls.yaml` | Which Compose files to use. Use `compose.yaml` alone to run without the HTTPS front. |
| `YUMDRAKE_IMAGE_REPO` | `ghcr.io/rcss-labs` | Registry path of the images. Required. |
| `YUMDRAKE_VERSION` | `v1.0.0` in `.env.example` | The release tag of both images. Required. |
| `YUMDRAKE_PUBLIC_HOST` | none | DNS name of the host. Caddy gets its certificate. Required with the HTTPS front. |
| `YUMDRAKE_PUBLIC_URL` | none | Becomes the orchestrator's `YUMDRAKE_PUBLIC_URL`. Required. |
| `YUMDRAKE_HTTPS_PORT` | `443` | Host port for HTTPS. If not 443, the public URL must include it. |
| `YUMDRAKE_HTTP_REDIRECT_PORT` | `80` | Host port for the redirect and certificate validation. |
| `YUMDRAKE_HTTP_BIND` | `127.0.0.1` | Without the HTTPS front: the address the orchestrator publishes on. |
| `YUMDRAKE_HTTP_PORT` | `8080` | Without the HTTPS front: the port it publishes on. |
| `YUMDRAKE_DATABASE_PASSWORD` | none | The password of the PostgreSQL owner. Only PostgreSQL and the `migrate` service read it. Required. |
| `YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD`, `YUMDRAKE_RUNNER_DATABASE_PASSWORD` | none | The passwords of the `yumdrake_orchestrator` and `yumdrake_runner` database roles. The `migrate` service sets them; each service gets only its own. Required. |
| `YUMDRAKE_ORCHESTRATOR_VALKEY_PASSWORD`, `YUMDRAKE_RUNNER_VALKEY_PASSWORD` | none | The passwords of the two Valkey users. Each service gets only its own, as `YUMDRAKE_VALKEY_PASSWORD`. Required. |
| `YUMDRAKE_CADDY_IMAGE` | `yumdrake-caddy:local` | The image of the HTTPS front. By default it is built from `deploy/compose/caddy`. |
| `YUMDRAKE_LOCAL_SECRET_KEY` | none | The orchestrator's encryption key. Required. |
| `YUMDRAKE_LOCAL_SHARED_SECRET_KEY` | none | The key both services use for GitHub connections. Required. |
| `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY` | none | The runner's encryption key. Required; only the runners receive it. |
| `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY` | none | The public key for the runner key, printed by `yumdrake-runner local-deploy-public-key`. Required. |
| `YUMDRAKE_RUNNER_REPLICAS` | `2` | Number of runner containers. |
| `YUMDRAKE_LOG_LEVEL` | `info` | Log level of both services. |
| `YUMDRAKE_ORCHESTRATOR_AWS_ACCESS_KEY_ID`, `YUMDRAKE_ORCHESTRATOR_AWS_SECRET_ACCESS_KEY` | empty | AWS key of the orchestrator (discovery roles only). Empty uses an instance role. |
| `YUMDRAKE_RUNNER_AWS_ACCESS_KEY_ID`, `YUMDRAKE_RUNNER_AWS_SECRET_ACCESS_KEY` | empty | AWS key of the runners (deployment roles only). Empty uses an instance role. |
| `YUMDRAKE_AWS_REGION` | empty | Passed as `AWS_REGION`. |
| `YUMDRAKE_AWS_ENDPOINT_URL` | empty | Passed as `YUMDRAKE_AWS_ENDPOINT_URL` and `AWS_ENDPOINT_URL`. |

The Compose file also sets `YUMDRAKE_SECRETS_MODE=local`, `YUMDRAKE_LOG_ARCHIVE_DIR=/var/lib/yumdrake/log-archive` on the orchestrator and `YUMDRAKE_ARTIFACT_DIR=/var/lib/yumdrake/artifacts` on the runner.

## Variables for tests

| Variable | Used by | Meaning |
| --- | --- | --- |
| `YUMDRAKE_TEST_DATABASE_URL` | Integration tests | Same format as `YUMDRAKE_DATABASE_URL`. Set by `make test-integration`. |
| `YUMDRAKE_TEST_VALKEY_ADDR` | Integration tests | Same format as `YUMDRAKE_VALKEY_ADDR`. |
| `YUMDRAKE_TEST_AWS_ENDPOINT` | Floci tests | URL of Floci, `http://localhost:4577` by default. |
| `YUMDRAKE_E2E_SHOTS_DIR` | Browser test | A directory to keep the test's screenshots in. |
| `YUMDRAKE_SHOTS_DIR` | Browser test | A directory for the runs and visibility screenshots, at two widths. They are written only when it is set. |
| `YUMDRAKE_E2E_AWS_ENDPOINT` | Browser test | URL of the Floci stack that the AWS pages of the browser test use. Empty by default; CI sets `http://localhost:4577`, and the test refuses to start in CI without it. |

## Demo variables

The demo's sample frontend needs the settings above too. `compose.demo.yaml` sets them on the runner: `YUMDRAKE_WORKSPACE_BUCKET=yd-ws-demo` (also on the orchestrator), `YUMDRAKE_RUN_CODE_CLUSTER=yd-run-demo`, `YUMDRAKE_RUN_CODE_EXECUTION_ROLE_ARN=arn:aws:iam::333333333333:role/yd-run-exec`, `YUMDRAKE_RUN_CODE_LOG_GROUP=/yd/run-demo` and `YUMDRAKE_RUN_CODE_S3_ENDPOINT=http://floci:4566` (the subnet and the security group are the ones the local AWS generates for its default VPC: the demo helper looks them up after seeding and the runner's entrypoint reads them from a file on a shared volume; the task is a container the local AWS starts on the demo's network, where Floci answers at `floci`). `demo.env` gives the orchestrator and the runner the access key of the demo's platform account (`333333333333`), which is where the local AWS keeps that workspace bucket, cluster and log group.

These are read by the demo's helper (`cmd/yumdrake-demo`) and by `deploy/compose/compose.demo.yaml`. See `deploy/compose/README.md`, "Try the demo".

| Variable | Default | Meaning |
| --- | --- | --- |
| `YUMDRAKE_DEMO_LISTEN` | `:9000` | Address the demo's fake GitHub listens on. Not published by Compose. |
| `YUMDRAKE_DEMO_DATA` | `/demo/platform` | Directory with the sample inventory and jobs. |
| `YUMDRAKE_DEMO_ORCHESTRATOR_URL` | none (required) | Where the orchestrator answers, for example `http://orchestrator:8080`. Compose sets it. |
| `YUMDRAKE_DEMO_AWS_ENDPOINT` | none (required) | Where the local AWS (Floci) answers, for example `http://floci:4566`. Compose sets it. |
| `YUMDRAKE_DEMO_FLOCI_PORT` | `18566` | Loopback host port that Floci is published on. Compose only. |
| `YUMDRAKE_DEMO_REGISTRY_NAME` | `floci-aws-demo-ecr-registry` | Container name of the registry that Floci starts for images. Compose only. |
| `YUMDRAKE_DEMO_REGISTRY_PORT_FROM` | `5300` | First port of the registry's range. Compose only. |
| `YUMDRAKE_DEMO_REGISTRY_PORT_TO` | `5399` | Last port of the registry's range. Compose only. |

## CLI variables

The `yumdrake` CLI reads `YUMDRAKE_SERVER`, `YUMDRAKE_TOKEN`, `YUMDRAKE_INSECURE_HTTP`, `NO_COLOR` and `XDG_CONFIG_HOME`. See the [CLI reference](cli-reference.md#configuration).
