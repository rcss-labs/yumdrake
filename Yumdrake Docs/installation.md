# Installation

Three supported setups:

- [Docker Compose](#docker-compose): everything on one host that has only Docker. It uses the same images as ECS and needs no AWS service of its own.
- [Terraform on ECS](#terraform-example-on-ecs): an example configuration for ECS Fargate with managed PostgreSQL and Valkey.
- [Kubernetes with Helm](how-to/install-on-eks-with-helm.md): the Helm chart in `deploy/helm/yumdrake`, for an EKS cluster with external PostgreSQL and Valkey.

The images are `ghcr.io/rcss-labs/yumdrake-orchestrator:<tag>` and `ghcr.io/rcss-labs/yumdrake-runner:<tag>`, published for `linux/amd64` and `linux/arm64` for every version tag. The optional assistant has a third image, `ghcr.io/rcss-labs/yumdrake-assistant:<tag>`, published with them. Pin a specific tag; never `latest`.

## Docker Compose

The files are in `deploy/compose`. Run every command in that directory.

### What you need

- Docker Engine with Docker Compose v2.24 or newer (`docker compose version`).
- A DNS name, for example `yumdrake.example.com`, that points at the host.
- Ports 80 and 443 open to the internet, or at least open to Let's Encrypt for the certificate check on port 80. For a host that is not reachable from the internet, see [Without the HTTPS front](#without-the-https-front).
- `openssl` to generate secrets.

### What runs

| Service | Image | Role |
| --- | --- | --- |
| `postgres` | `postgres:19.0-alpine3.24` | The database. Never published. |
| `valkey` | `valkey/valkey:9.2.1-alpine3.24` | Sessions, caches, wake-ups. One user for each service, the default user off, never published. |
| `migrate` | `yumdrake-orchestrator` | Runs once at each start: applies the migrations as the database owner and sets the two service roles' passwords. The services start after it succeeds. |
| `orchestrator` | `yumdrake-orchestrator` | API and web application. Read-only root file system, no capabilities. |
| `runner` | `yumdrake-runner` | Runs legs. Two replicas by default. |
| `assistant` | `yumdrake-assistant` | Optional. Answers questions in the web application and calls the model provider. Starts only under the `assistant` profile. No published port. |
| `caddy` | built from `deploy/compose/caddy` | HTTPS front. Gets and renews the certificate. |

The runners start only after the orchestrator is healthy, which means after it has applied the schema migrations.

### 1. Get the files

Clone the tag you want to run:

```sh
git clone --branch v1.0.0 https://github.com/rcss-labs/yumdrake.git
cd yumdrake/deploy/compose
```

Without a published release, build the images from a checkout and tag them:

```sh
make images
docker tag yumdrake-orchestrator:dev local/yumdrake-orchestrator:dev
docker tag yumdrake-runner:dev local/yumdrake-runner:dev
```

and set `YUMDRAKE_IMAGE_REPO=local` and `YUMDRAKE_VERSION=dev` in `.env`.

### 2. Fill in `.env`

```sh
cp .env.example .env
chmod 600 .env
```

Replace every `<placeholder>`. The services refuse to start with a placeholder still in a password.

- `YUMDRAKE_PUBLIC_HOST` is the DNS name and `YUMDRAKE_PUBLIC_URL` is `https://` plus the same name. They must match. If `YUMDRAKE_HTTPS_PORT` is not 443, the URL must include the port (`https://yumdrake.example.com:8443`), or sign-in fails with an origin error.
- `YUMDRAKE_VERSION` is the release tag to run.
- Generate the secrets:
  - `openssl rand -hex 24` for `YUMDRAKE_DATABASE_PASSWORD`, and again, each a different value, for `YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD`, `YUMDRAKE_RUNNER_DATABASE_PASSWORD`, `YUMDRAKE_ORCHESTRATOR_VALKEY_PASSWORD` and `YUMDRAKE_RUNNER_VALKEY_PASSWORD`.
  - `openssl rand -base64 32` for each of `YUMDRAKE_LOCAL_SECRET_KEY`, `YUMDRAKE_LOCAL_SHARED_SECRET_KEY` and `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY`, a different value each.
  - `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY` is the public key for the runner key: `docker run --rm -e YUMDRAKE_LOCAL_RUNNER_SECRET_KEY=<the runner key> ghcr.io/rcss-labs/yumdrake-runner:<tag> local-deploy-public-key`.

**Keep the three secret keys safe, and apart from the data.** They encrypt stored connections, config copies and log archives; each service gets only its own. If one is lost, what it encrypted is unreadable, and changing it has the same effect. `.env` is ignored by Git; never commit it.

All variables are described in [Configuration](configuration.md#variables-of-the-compose-files).

### 3. Start

```sh
docker compose up -d --wait
docker compose ps
```

`.env` sets `COMPOSE_FILE=compose.yaml:compose.tls.yaml`, so Caddy starts too. It fetches a certificate on first start, which can take a minute. Every service must show `healthy`; if one does not, see [Troubleshooting](troubleshooting.md).

### 4. Create the first admin

```sh
read -rp "Email: " ADMIN_EMAIL
read -rp "Name: " ADMIN_NAME
read -rs -p "Password: " ADMIN_PASSWORD; echo
printf '%s\n' "$ADMIN_PASSWORD" | docker compose exec -T orchestrator \
  /yumdrake-orchestrator create-admin --email "$ADMIN_EMAIL" --name "$ADMIN_NAME"
unset ADMIN_PASSWORD
```

The password is read from standard input, never from an argument or a variable of the command, and must be at least 12 characters. The command creates a local user in the admin group `Administrators`, prints `created`, and exits 0. It exits 1 on a failure such as an email that already exists, and 2 on a usage error. Keep this account as your break-glass admin; see [Security](security.md#the-break-glass-account).

### 5. Sign in and set up

Open your public URL and sign in. Then:

1. [Connect your AWS accounts](how-to/connect-an-aws-account.md).
2. [Connect GitHub](how-to/connect-github.md).
3. Set the inventory source under **Admin, Git sources**.
4. Register your jobs on the **Jobs** page.

### Turning on the assistant

The assistant is off unless you turn it on. Its service is in the `assistant` Compose profile, which does not start by default, and nothing of it appears in the web application until an administrator enables it.

To run it, edit `.env` and then start the stack again with `docker compose up -d --wait`:

1. Set `COMPOSE_PROFILES=assistant`.
2. Set `YUMDRAKE_ASSISTANT_DATABASE_PASSWORD` to a generated value, made as the database passwords in step 2 are. It is the password of the assistant's own database role, which `migrate` sets.
3. Set `YUMDRAKE_ASSISTANT_SHARED_KEY` to a generated value. Only the orchestrator and the assistant hold it; the assistant refuses any call that does not carry it.
4. Set `YUMDRAKE_ASSISTANT_URL=http://assistant:8090`, so the orchestrator knows where the assistant is.

The assistant uses the same `YUMDRAKE_VERSION` as the other services. It applies its own database migrations when it starts, in its own `assistant` schema.

For Bedrock, set `AWS_REGION` in `.env` to the one region the assistant calls. For another provider, set its key in `.env` as `YUMDRAKE_ASSISTANT_ANTHROPIC_API_KEY`, `YUMDRAKE_ASSISTANT_OPENAI_API_KEY` or `YUMDRAKE_ASSISTANT_GEMINI_API_KEY`; the admin page then shows the key as set in the environment. The IAM that Bedrock needs is listed under [The assistant on ECS](#the-assistant-on-ecs).

Then open **Admin, Assistant**, choose the provider and models, test them, and enable the assistant.

### Metrics and traces

Prometheus metrics and traces are off by default. `deploy/compose/compose.observability.yaml` is an optional overlay for local testing. It adds an OpenTelemetry Collector and Prometheus, with pinned tags. `compose.yaml` does not change and publishes no new port. What the settings mean is described in [Monitoring and metrics](operations.md#monitoring-and-metrics) and [Tracing](operations.md#tracing).

### Storage

Everything Yumdrake keeps is on named volumes. The Compose project is `yumdrake-compose`, so a volume is `yumdrake-compose_<name>`.

| Volume | Service | Path in the container | Holds | Encrypted by Yumdrake |
| --- | --- | --- | --- | --- |
| `postgres-data` | postgres | `/var/lib/postgresql` | The database: runs, settings, connections. | Stored connections and secrets only |
| `valkey-data` | valkey | `/data` | Cache and wake-up signals. | No; disposable |
| `artifacts` | runner | `/var/lib/yumdrake/artifacts` | Config copies of deployments, deleted after 30 days. | Yes |
| `log-archive` | orchestrator | `/var/lib/yumdrake/log-archive` | Archived run logs. | Yes |
| `caddy-data` | caddy | `/data` | Certificates and the ACME account. | No |
| `caddy-config` | caddy | `/config` | Caddy's saved configuration. | No |

`docker compose down -v` deletes all of these. Never use it on a real installation.

### AWS access

Both services use the AWS SDK default credential chain. Two ways to give them AWS access on one host:

- **An instance role** on the host, for example an EC2 instance profile. Leave all `YUMDRAKE_*_AWS_*` variables in `.env` empty. Both services then share the host's role, so that role must be allowed to assume the discovery roles and the deployment roles.
- **An access key per service**, each for a dedicated IAM user: `YUMDRAKE_ORCHESTRATOR_AWS_ACCESS_KEY_ID` and `YUMDRAKE_ORCHESTRATOR_AWS_SECRET_ACCESS_KEY` for the orchestrator, and `YUMDRAKE_RUNNER_AWS_ACCESS_KEY_ID` and `YUMDRAKE_RUNNER_AWS_SECRET_ACCESS_KEY` for the runners. The orchestrator's user may assume only discovery roles; the runner's user may assume only deployment roles.

Prefer the second way: it keeps the two identities apart. Never give both services the same user. See [Security](security.md#credential-separation).

### Without the HTTPS front

For a host behind your own proxy or load balancer, set `COMPOSE_FILE=compose.yaml` in `.env`. The orchestrator then publishes `YUMDRAKE_HTTP_BIND:YUMDRAKE_HTTP_PORT` (default `127.0.0.1:8080`). `YUMDRAKE_PUBLIC_URL` must be the address people use through your proxy, and must be `https://` except for `localhost`. The proxy must pass the live event stream (Server-Sent Events) through unbuffered and must not close an idle connection too early.

Password sign-in (`POST /api/v1/auth/login`) is limited by Yumdrake itself, but only counts clients correctly when `YUMDRAKE_TRUSTED_PROXIES` names your proxy; see [Behind a proxy](operations.md#behind-a-proxy). These routes have no limit of their own and should be rate limited at your proxy: `POST /api/v1/cli/login`, `POST /api/v1/cli/login/token`, `GET /api/v1/auth/saml/start` and `POST /saml/acs`.

### Upgrade, backup and restore

To upgrade, check out the new release tag, set `YUMDRAKE_VERSION` in `.env`, and run:

```sh
docker compose pull --ignore-buildable && docker compose up -d --build
```

`--build` is needed with the HTTPS front, because Caddy is built locally and never published. Back up before you upgrade. The procedures, including the backup commands, are in [Operations](operations.md#upgrades).

## Terraform example on ECS

`deploy/terraform/example` is an **example to adapt, not a module to apply as it is**. Read every file, change what does not fit your organisation, and have it reviewed before use. It has been checked with `terraform fmt` and `terraform validate` only (`make tf-check`).

> **`terraform plan` and `terraform apply` are yours to run.** Nothing in this repository, in CI or in these docs runs them for you, and the example has never been planned or applied by its authors. Run them in the system you use for Terraform, with your own state and credentials, and read the plan before you apply it.

It names no account, region, host name, certificate, VPC or identity provider. Every such value is a variable with a description and a type, and the ones without a default are required. Terraform 1.17.2 or a later 1.x, and the AWS provider 6.74.x, are what it was checked with.

### What it creates

- A KMS key for stored secrets and a second KMS key for config-file copies.
- A PostgreSQL database on RDS: encrypted, private, automated backups with point-in-time recovery, deletion protection, TLS required. RDS generates the password and keeps it in Secrets Manager.
- A Valkey replication group on ElastiCache, encrypted at rest and in transit.
- Two private, encrypted, versioned S3 buckets: config copies (objects expire after 30 days) and the log archive (objects expire after `log_archive_retention_days`, 365 by default, which also sets `YUMDRAKE_LOG_ARCHIVE_RETENTION`).
- Security groups. The runner has no inbound rule; the database and the cache accept connections from the two services only.
- Task roles for the orchestrator and the runner, and a task execution role.
- An ECS cluster on Fargate with an orchestrator service behind an internal HTTPS load balancer, and a runner service that scales on the `RunnerUtilization` metric, with the runners above `runner_on_demand_count` on Fargate Spot.
- CloudWatch log groups and five alarms to an SNS topic you provide.
- With `assistant_enabled = true`, the optional assistant service and what it needs. See [The assistant on ECS](#the-assistant-on-ecs).

### What it assumes already exists

- A VPC with at least two private subnets in different availability zones and a way out to the internet or to AWS endpoints (NAT or VPC endpoints), because the services call GitHub, Slack and AWS.
- An ACM certificate in the region for the host name users will type.
- An SNS topic for alarms.
- The two container images in the registry named by `image_repository`. A private registry needs `registry_credentials_secret_arn`.
- DNS: create the record for `orchestrator_hostname` yourself and point it at the `load_balancer_dns_name` output.
- An identity provider, if you use SAML. It is configured in Yumdrake's Admin pages, not in Terraform.

### What to change first

1. Copy `terraform.tfvars.example` to `terraform.tfvars` (ignored by Git) and replace every placeholder. Never put a secret in it.
2. Configure your own remote state in a backend block of your own; the example declares none on purpose.
3. Decide on the settings you want different: `client_cidr_blocks` (who may reach the load balancer, never `0.0.0.0/0`), the database and cache sizes, `cpu_architecture`, the retention values, and the egress rules in `network.tf`.
4. Review `iam.tf` and `kms.tf` against your own policies.
5. For jobs with `s3-action`, `run-code` or `s3-publish`, set `workspace_enabled` (the bucket where a run keeps the files its steps pass to each other, with lifecycle rules for `runs/` and `cache/`), and for `run-code` the `run_code_*` variables: the cluster, subnets, security group, execution role and log group are yours; the example gives the runner the permission to start tasks in that cluster, read their log and pass the two roles to ECS, and sets the `YUMDRAKE_RUN_CODE_*` variables. The previous files of a publish are kept in the config-copies bucket, so a restore is possible for 30 days.

### Variables that matter most

| Variable | Default | Meaning |
| --- | --- | --- |
| `region`, `environment`, `owner` | none | Where, the short name of this installation, and who owns it. |
| `vpc_id`, `private_subnet_ids` | none | Existing network. Two subnets or more. |
| `client_cidr_blocks` | none | Networks that may reach the load balancer on 443. |
| `load_balancer_subnet_cidrs` | none | The CIDRs of the subnets the load balancer sits in. Becomes `YUMDRAKE_TRUSTED_PROXIES`, so the sign-in limits count the real client. See [Behind a proxy](operations.md#behind-a-proxy). |
| `orchestrator_hostname`, `certificate_arn` | none | The host name people type, and the ACM certificate that covers it. It becomes `YUMDRAKE_PUBLIC_URL`. |
| `image_repository`, `image_version` | none | Where the images are, and the exact tag of both. |
| `orchestrator_desired_count` | `2` | Orchestrator tasks. |
| `runner_min_count`, `runner_max_count` | `2`, `10` | Runner tasks. Keep two or more so one runner can take over from another. |
| `runner_concurrency` | `8` | Becomes `YUMDRAKE_RUNNER_CONCURRENCY`. |
| `runner_on_demand_count` | `2` | Runners on Fargate; every runner above this many runs on Fargate Spot. |
| `runner_utilization_target` | `70` | Target of the `RunnerUtilization` metric (percent of the runners' slots in use) for runner scaling. |
| `runner_scale_out_cooldown_seconds` | `60` | Seconds after a scale-out before runner scaling may scale out again. Short, so a burst gets runners fast. |
| `runner_scale_in_cooldown_seconds` | `300` | Seconds after a scale-in before runner scaling may scale in again. Longer, so a pause between jobs keeps runners. |
| `runner_stop_timeout_seconds` | `120` | How long ECS waits after SIGTERM before it stops a runner (40 to 120). The runner gets 30 seconds less to finish its legs. See [Scale runners on queue depth](how-to/scale-runners-on-queue-depth.md). |
| `metrics_interval_seconds` | `60` | Becomes `YUMDRAKE_METRICS_INTERVAL`, in seconds: `10`, `30` or a multiple of `60`. Under 60 the metrics are high resolution and cost more. See [Monitoring and metrics](operations.md#monitoring-and-metrics). |
| `runner_fast_scale_out` | `false` | Scales runners out in about 30 seconds with a step policy and a high-resolution alarm. Needs `metrics_interval_seconds` of `10` or `30`. See [Fast scale-out](how-to/scale-runners-on-queue-depth.md#fast-scale-out). |
| `metrics_mode` | `emf` | Becomes `YUMDRAKE_METRICS`, a list of `emf` and `prometheus`. The alarms and scaling need `emf` in it. See [Monitoring and metrics](operations.md#monitoring-and-metrics). |
| `metrics_scrape_security_group_id` | empty | Optional. The security group that may reach `/metrics` on port 9464. Empty opens no port. |
| `otlp_endpoint` | empty | Optional. Sets `YUMDRAKE_TRACES=otlp` and the OTLP endpoint on both services. Empty leaves tracing off. This variable sets no headers; see [Tracing](operations.md#tracing). |
| `otlp_port` | `4318` | TCP port of the collector, 1 to 65535. Used only when `otlp_endpoint` is set and `otlp_egress_cidr_blocks` is not empty. |
| `otlp_egress_cidr_blocks` | `[]` | CIDR blocks the orchestrator and the runner may reach on `otlp_port`. Used only when `otlp_endpoint` is set. Empty adds no rule; an https endpoint on 443 needs nothing, since HTTPS egress is already open. |
| `discovery_role_arns`, `deployment_role_arns` | `[]` | The only roles the orchestrator and the runner may assume. |
| `log_archive_retention_days` | `365` | How long archived run logs are kept. |
| `cloudwatch_log_retention_days` | `90` | How long service logs are kept in CloudWatch Logs. |
| `database_engine_version`, `database_instance_class` | `18`, `db.t4g.medium` | The database. Backups are kept `database_backup_retention_days` (14). |
| `alarm_topic_arn` | none | The SNS topic for the alarms. |

Every variable, with its description, is in `variables.tf`.

### The assistant on ECS

The assistant is off by default: `assistant_enabled` is `false`, and with it `false` the example adds none of the assistant's resources.

| Variable | Default | Meaning |
| --- | --- | --- |
| `assistant_enabled` | `false` | Adds the assistant service and the resources it needs. |
| `assistant_bedrock_model_ids` | `[]` | The Bedrock models the assistant may call. Each id starts with `anthropic.` and contains no `:` or `/`. |
| `assistant_image` | `""` (empty) | The assistant's image, set like `image_repository` and `image_version`. Empty means `<image_repository>/yumdrake-assistant:<image_version>`. |
| `assistant_secrets_prefix` | `yumdrake/assistant/` | The prefix of the Secrets Manager names the assistant may read, and of the names of its provider keys. Ends with `/`. |
| `assistant_cpu`, `assistant_memory` | `256`, `512` | Size of the assistant's task. |

The assistant runs as one Fargate task in the private subnets, with a read-only root file system, its own log group `/<name>/assistant`, and no load balancer. It is not behind the public load balancer, so its traffic stays inside the VPC.

Its task role has exactly three permissions:

- `bedrock:InvokeModel` and `bedrock:InvokeModelWithResponseStream` on the foundation-model ARNs of the models in `assistant_bedrock_model_ids`, in the deployment's region. With `assistant_bedrock_global_profiles = true`, also on the global inference profile of each (`global.<id>`) and on the model in the regions that profile may use: current Claude models are offered on Bedrock only through inference profiles, and a global profile may serve a call from any commercial AWS region. No other profile and no other model.
- `secretsmanager:GetSecretValue` on the secrets whose names start with `assistant_secrets_prefix`.
- `pricing:GetProducts` on all resources. The assistant reads the public AWS price list to look up what each Bedrock model costs, so nobody types a price. The action has no resource-level permissions and reads public data only.

Its execution role reads only the two secrets the assistant needs: its database password and its shared key.

Its security group accepts connections on 8090 from the orchestrator's group only. It sends to port 443 anywhere, to the database on 5432, and to the orchestrator on 8080.

The orchestrator and the assistant find each other through ECS Service Connect, as `orchestrator:8080` and `assistant:8090`. The orchestrator's `YUMDRAKE_ASSISTANT_URL` is `http://assistant:8090`, and the orchestrator sees the assistant only when `assistant_enabled` is `true`.

### Order of use together with `target-account/`

The two modules depend on each other: the roles in `target-account/` must trust the Yumdrake task roles (which the root module creates), and the task roles may assume only the roles in `discovery_role_arns` and `deployment_role_arns` (which `target-account/` creates). Break the circle like this:

1. Apply the root module with `discovery_role_arns = []` and `deployment_role_arns = []`. The task roles then cannot assume any role, which is the safe state.
2. Take the outputs `orchestrator_task_role_arn` and `runner_task_role_arn`, and apply `target-account/` in each AWS account Yumdrake manages.
3. Put the new `discovery_role_arn` and `deployment_role_arn` values into the two lists in the root module and apply it again.
4. Enter the same role ARNs and external IDs when you [connect each account](how-to/connect-an-aws-account.md) in Yumdrake's Admin pages.

### The target-account module

Applied once in each AWS account that Yumdrake manages (it may also be the account Yumdrake runs in). It creates two roles:

- `<name_prefix>-discovery`: read-only. The orchestrator assumes it to list ECS clusters, services and tasks and ECR image tags. It trusts only the orchestrator task role, and only with the discovery external ID.
- `<name_prefix>-deployment`: the role the runner assumes to deploy. It can register task definitions, tag revisions of named families, update named services, tag and untag the named services (the `ecs-shutdown` and `ecs-resume` steps keep a task count in a tag on the service), read and lower Application Auto Scaling targets and read load balancer target health (for the shutdown, resume and `verify` steps; AWS lets these calls use only `*` as the resource), read named ECR repositories, read and write the named config buckets, and `iam:PassRole` for the named task and execution roles, only to ECS tasks. It trusts only the runner task role, and only with the deployment external ID. It may use KMS keys listed in `config_bucket_kms_key_arns` through S3 only, and only when that variable is set.
- For frontend jobs, and only for the lists you fill in: the deployment role reads the files of `build_bucket_names` (`s3-action get`); lists, writes, replaces, deletes and reads the files of `site_bucket_names` (`s3-publish`, `s3-action put` and `delete`; reading is for the copy a publish keeps of every file it replaces or removes); and creates and reads invalidations of the distributions in `cloudfront_distribution_arns`, and reads those distributions (`cf-invalidation`; CloudFront accepts a distribution as the resource for these three actions). The discovery role lists `build_bucket_names` and reads the head of their objects, which is how the folders of a build bucket become versions. Name only the site buckets a job may change: the role can delete every object of them.

Copy `target-account/terraform.tfvars.example` to `terraform.tfvars` and narrow the lists (clusters, repositories, buckets, task definition families, passable roles) to exactly what Yumdrake needs. Pass the two external IDs through the environment, not a file: `TF_VAR_discovery_external_id` and `TF_VAR_deployment_external_id`, each a long random value from your secret store and different from each other. Use the same values when you connect the account.

### KMS purposes in the example

The example runs Yumdrake with `YUMDRAKE_SECRETS_MODE=kms`. The key policy and the task roles decide who may decrypt which purpose. See [Security](security.md#encryption-and-kms-purposes).

### Things to check against the version you run

- **Valkey and TLS.** Encryption in transit is on, so the example sets `YUMDRAKE_VALKEY_TLS=true` for both services.
- **Database password.** The database URL carries no password. The task gets `PGPASSWORD` from the Secrets Manager secret, which the PostgreSQL driver reads when the URL has none. The URL uses `sslmode=require`; use `verify-full` if you add the RDS certificate bundle to the image.
- **Load balancer.** The idle timeout is 300 seconds so the live event stream is not cut between events. Keep it above the heartbeat interval of the stream.
- **Alarms.** Five CloudWatch alarms on the metrics the orchestrator emits: `OldestQueuedLegAge`, `ActiveRunners`, `LogPersistenceFailures`, `NotificationFailures` and `AWSThrottles`. See [Operations](operations.md#alarms).
