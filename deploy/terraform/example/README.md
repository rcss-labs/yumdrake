# Yumdrake on ECS: an example Terraform configuration

**This is an example to adapt, not a module to apply as it is.** Read every file,
change what does not fit your organisation, and have it reviewed (see `REVIEW.md`
for the IAM review that came with it) before you use any part of it. It has been
checked with `terraform fmt` and `terraform validate` only. It has never been
planned or applied by its authors.

It names no account, region, host name, certificate, VPC or identity provider.
Every such value is a variable with a description and a type; the ones with no
default are required.

## What it creates

- A KMS key for stored secrets and a second KMS key for config-file copies.
- A PostgreSQL database on RDS: encrypted, private, automated backups with
  point-in-time recovery, deletion protection, TLS required. RDS generates the
  password and keeps it in Secrets Manager.
- A Valkey replication group on ElastiCache, encrypted at rest and in transit.
- Two private, encrypted, versioned S3 buckets: config copies (objects expire
  after 30 days) and the log archive (expiry set by `log_archive_retention_days`).
- With `workspace_enabled`, a private, encrypted, unversioned workspace bucket
  where a run keeps the files its steps pass to each other, with lifecycle rules
  that expire `runs/` after `workspace_retention_days` and `cache/` after
  `workspace_cache_retention_days`, and the access the runner and the orchestrator
  need to it. With `run_code_cluster_arn` also the settings and the permissions of
  `run-code`: start one-off tasks in that cluster, read their log, pass two named
  roles to ECS. The cluster, the subnets, the security group, the execution role
  and the log group are yours: it creates none of them. A publish keeps the
  previous state of the site in the config-copies bucket, so it is kept for 30 days.
- With `enable_webhook_secrets`, the orchestrator may read the secrets under
  `job_secrets_prefix` (with `job_secrets_tag`, only those with the tags), so it
  can sign the webhooks a job sends (`notify.webhook`) and check the requests a `webhook` trigger takes. Off by default.
- Security groups. The runner has no inbound rule. The database and the cache
  accept connections from the two services only.
- Task roles for the orchestrator and the runner, and one task execution role
  for each of the orchestrator, the runner and the migrate task.
- Secrets Manager secrets for the two services' database and cache passwords
  (generated here as ephemeral values), two ElastiCache users with a
  disabled default user and a user group, and a one-off `yumdrake-migrate` task
  definition. Only the migrate task reads the database owner's password; the
  orchestrator and the runner connect as their own database roles and cache
  users.
- An ECS cluster on Fargate with an orchestrator service behind an internal HTTPS
  load balancer, and a runner service that scales on the `RunnerUtilization` metric
  (the runners above `runner_on_demand_count` on Fargate Spot). The scale-out and
  scale-in cooldowns and the runner stop timeout are the variables
  `runner_scale_out_cooldown_seconds`, `runner_scale_in_cooldown_seconds` and
  `runner_stop_timeout_seconds`.
  The runner's root file system is read-only; its one writable path is `/tmp`, a
  task volume on ephemeral storage (`runner_ephemeral_storage_gib`, 21 to 200 GiB,
  by default `runner_concurrency` x 6 GiB + 1: per publish at once, the 2 GiB
  workspace unpack limit plus the 4 GiB archive cap). `s3-publish` unpacks the
  folder there (`YUMDRAKE_TEMP_DIR=/tmp`).
- With `assistant_enabled` (off by default), the optional assistant: a Fargate
  task and service with no load balancer, reachable only from the orchestrator on
  port 8090. Its database role is `yumdrake_assistant`; its secrets
  (`assistant-database` and `assistant-shared-key`) are generated here like the
  others. Its task role may invoke the Bedrock models in
  `assistant_bedrock_model_ids` in this region and read secrets under
  `assistant_secrets_prefix`, and nothing else. See "The optional assistant" below.
- CloudWatch log groups and five alarms to an SNS topic you provide.

## What it assumes already exists

- A VPC with at least two private subnets in different availability zones and a
  way out to the internet or to AWS endpoints (NAT or VPC endpoints), because the
  services call GitHub, Slack and AWS APIs.
- An ACM certificate in this region for the host name users will type.
- An SNS topic for alarms.
- The two container images, pulled from the registry in `image_repository`, and
  with `assistant_enabled` the assistant's image too (`assistant_image`). A
  private registry needs `registry_credentials_secret_arn`. The images are
  published for `linux/amd64` and `linux/arm64` by the release workflow.
- DNS: you create the record for `orchestrator_hostname` yourself and point it at
  the `load_balancer_dns_name` output.
- An identity provider, if you use SAML. It is configured in Yumdrake's Admin
  pages, not here.

## What to change first

1. Copy `terraform.tfvars.example` to `terraform.tfvars` (git-ignored) and replace
   every placeholder. Never put a secret in it.
2. Configure your own remote state in a backend block of your own (this example
   declares none on purpose).
3. Decide on the settings you may want different: `client_cidr_blocks` (who may
   reach the load balancer), the database and cache sizes, `cpu_architecture`,
   the retention values, and the egress rules in `network.tf`.
4. Review `iam.tf` and `kms.tf` against your own policies.

## Order of use together with `target-account/`

The two modules depend on each other in a circle: the roles in `target-account/`
must trust the Yumdrake task roles (which this module creates), and the task
roles may assume only the roles listed in `discovery_role_arns` and
`deployment_role_arns` (which `target-account/` creates). Break it like this:

1. Apply this module with `discovery_role_arns = []` and `deployment_role_arns = []`.
   The task roles then cannot assume any role, which is the safe state.
2. Take the outputs `orchestrator_task_role_arn` and `runner_task_role_arn`, and
   apply `target-account/` in each AWS account Yumdrake manages.
3. Put the new `discovery_role_arn` and `deployment_role_arn` values into the two
   lists here and apply this module again.
4. Enter the same role ARNs and external ids when you connect each account in
   Yumdrake's Admin pages.

## Settings the application reads from later plans

`ecs.tf` sets some variables that only later versions of the application read.
Each is marked in a comment as "read from plan N onward". Older versions ignore
them. They are: `YUMDRAKE_ENV` and `YUMDRAKE_RUNNER_CONCURRENCY` (plan 4);
`YUMDRAKE_SECRETS_MODE=kms`, `YUMDRAKE_KMS_KEY_ID`, `YUMDRAKE_AWS_ENDPOINT_URL`
(optional), `YUMDRAKE_ARTIFACT_BUCKET`, `YUMDRAKE_ARTIFACT_KMS_KEY_ID` and
`YUMDRAKE_LOG_BUCKET` (plan 5); `YUMDRAKE_METRICS` (plan 11, task 4); `YUMDRAKE_VALKEY_TLS` (plan 11, task 7).
Until the version you run reads them, the services refuse to start in `kms` mode
or do not emit metrics, so match `image_version` to the plan you have.

## The optional assistant

Off by default. Set `assistant_enabled = true` in `terraform.tfvars` to add it.

| Variable | Default | Meaning |
|---|---|---|
| `assistant_enabled` | `false` | Adds the assistant and its links. With `false`, nothing for the assistant is created and the orchestrator's Service Connect block is absent. |
| `assistant_image` | `""` (empty) | The assistant's image, set as the other image variables are. Empty means `<image_repository>/yumdrake-assistant:<image_version>`. |
| `assistant_bedrock_model_ids` | `[]` | Bedrock model ids the assistant may invoke. Each must start with `anthropic.` and contain no `:` or `/`, so no inference profile. The task role gets foundation-model ARNs of this region only. |
| `assistant_secrets_prefix` | `yumdrake/assistant/` | The Secrets Manager names the assistant may read. Must end in `/`. |
| `assistant_cpu` | `256` | CPU units of the assistant task. |
| `assistant_memory` | `512` | Memory, in MiB, of the assistant task. |

The orchestrator reaches the assistant through ECS Service Connect: the cluster
has a namespace, the orchestrator is published as `orchestrator:8080` and the
assistant as `assistant:8090`. The hop is plain HTTP inside the VPC. The assistant
has no load balancer: the token it carries should not leave the VPC, and the
public load balancer is limited to `client_cidr_blocks`.

Enabling the assistant also makes the migrate task set the assistant's database
password, so run the `yumdrake-migrate` task again after the first apply with it
on. Plan and apply run in TerraDuckTel, not locally; locally only `make tf-check`
(`fmt` and `validate`) runs.

## Things to check against the version you run

- **Valkey and TLS.** Encryption in transit is on, so the client must use TLS.
  `ecs.tf` sets `YUMDRAKE_VALKEY_TLS=true` for both services; the application
  reads it from plan 11 onward (an older version ignores it and cannot reach the
  cache).
- **Database passwords.** The database URLs carry no password. Each task gets
  `PGPASSWORD` from its own Secrets Manager secret, which the PostgreSQL driver
  reads when the URL has none (the application tests this): the orchestrator and
  the runner each their own role's password, and the migrate task the owner's
  (the secret RDS manages). The URLs use `sslmode=require`; use `verify-full` if
  you add the RDS certificate bundle to the image.
- **Run the migrate task before the services use a new version.** After the
  first apply, and after every change of `image_version`, run the
  `yumdrake-migrate` task once (output `migrate_task_definition`) in the
  orchestrator's subnets and security group. It applies the migrations as the
  owner and sets the two service roles' passwords; the services start with
  `YUMDRAKE_MIGRATE_ON_START=false` and cannot do it themselves.

  ```sh
  aws ecs run-task --profile <profile> --region <region> \
    --cluster "$(terraform output -raw ecs_cluster_name)" --launch-type FARGATE \
    --task-definition "$(terraform output -raw migrate_task_definition)" \
    --network-configuration 'awsvpcConfiguration={subnets=[<private subnet>],securityGroups=[<orchestrator security group>],assignPublicIp=DISABLED}'
  ```
- **Valkey users.** `cache.tf` creates the `orchestrator` and `runner` users with
  the access strings from `internal/cache/acl.go` (kept equal by
  `deploy/deploy_files_test.go`) and turns the default user off. If you set a
  key prefix (`YUMDRAKE_VALKEY_KEY_PREFIX`), start the key and channel patterns
  with it.
- **Generated passwords stay out of the state.** The four service passwords come
  from the ephemeral `aws_secretsmanager_random_password` and go only into
  write-only arguments (`secret_string_wo` of the secrets, `passwords_wo` of the
  cache users), so the state and the plan never hold them. To rotate them, raise
  `service_password_version` in `secrets.tf` and apply, then run the migrate
  task. The access strings in `cache.tf` leave out `resetkeys` and
  `resetchannels`, which ElastiCache does not list; a new user starts with
  nothing, so the rules are the same.
- **Trusted proxies.** `load_balancer_subnet_cidrs` becomes
  `YUMDRAKE_TRUSTED_PROXIES` on the orchestrator.
- **Encryption purposes.** The purposes in `locals.tf` (`aws-discovery`,
  `aws-deploy`, `github-connection`, `slack`, `saml-sp-key`, `saml-relay-key`) are the ones the
  plans name. If a later version adds a purpose, add it to the right list there.
- **Load balancer.** The idle timeout is 300 seconds so the live event stream
  (Server-Sent Events) is not cut between events. Keep it above the heartbeat
  interval of the version you run.
- **Engine versions.** The example's defaults are PostgreSQL 18
  (`database_engine_version`) and Valkey 9.1 (`cache_engine_version`). An existing
  deployment that relied on the old defaults asks RDS for a major version upgrade
  on its next apply, and RDS refuses it. Either pin `database_engine_version` (and
  `database_parameter_group_family` with it) to the version the database runs now,
  or plan the major upgrade: see [PostgreSQL major upgrades](../../../Yumdrake%20Docs/operations.md#postgresql-major-upgrades).

## Metrics and traces (optional)

- `metrics_mode` is a list of `emf` and `prometheus`. The default `emf` is unchanged.
  The alarms and runner scaling need `emf`, so keep it in the list.
- `metrics_interval_seconds` (default 60) becomes `YUMDRAKE_METRICS_INTERVAL`: 10, 30 or a multiple of 60.
  Under 60 the metrics are high resolution and cost more. On its own it does not speed up
  runner scaling: Application Auto Scaling target tracking reads one-minute data.
- `runner_fast_scale_out` (default false) adds a step-scaling policy and a high-resolution alarm
  (`<name>-runner-fast-scale-out`) that add 1, 2 or 4 runners after about 30 seconds of legs
  waiting. It needs `metrics_interval_seconds` of 10 or 30; target tracking keeps scaling in.
- With `prometheus`, the orchestrator serves `/metrics` on port 9464. Set
  `metrics_scrape_security_group_id` to the scraper's security group and port 9464
  opens to that group only. Without it nothing is opened.
- `otlp_endpoint` (an `http` or `https` URL) turns tracing on: the orchestrator and the
  runner get `YUMDRAKE_TRACES=otlp` and `OTEL_EXPORTER_OTLP_ENDPOINT`. Empty turns it off.
  The example does not add the credentials a vendor endpoint may need: put them on the
  task definition as a secret reference. The usual shape is a collector in the VPC.
- The orchestrator and the runner may connect out on 443 only. An https endpoint on 443
  needs nothing more. For a collector on another port (4318), set `otlp_egress_cidr_blocks`
  to its CIDR blocks and `otlp_port` to its port (default 4318): the example then adds an
  egress rule on both services. With the default empty list, no rule is added.

## Files

| File | Contents |
|---|---|
| `versions.tf`, `providers.tf`, `locals.tf` | Version pins, provider, shared names and settings |
| `variables.tf`, `terraform.tfvars.example`, `outputs.tf` | Inputs, placeholders, outputs |
| `network.tf` | Security groups |
| `database.tf`, `cache.tf`, `storage.tf` | RDS, ElastiCache, S3 |
| `kms.tf`, `iam.tf` | Keys and roles |
| `ecs.tf`, `load-balancer.tf`, `alarms.tf` | Services, load balancer, alarms |
| `assistant.tf` | The assistant's task, service, IAM role and security group, all behind `assistant_enabled` |
| `REVIEW.md` | The hand review: every IAM statement and the checklist of rules |

## Checks

`make tf-check` from the repository root runs `terraform fmt -check -recursive`
and, in this directory and in `target-account/`, `terraform init -backend=false`
and `terraform validate`. No credentials are needed. Nothing is planned or applied.
Terraform 1.17.2 or later 1.x, and the AWS provider 6.74.x, are what it was
checked with.
