# YAML reference

New to YAML or to Yumdrake? Start with the beginner's guide, [Write the YAML files](how-to/write-the-yaml-files.md); this page is the full reference.

Yumdrake reads three kinds of YAML file from GitHub:

- `accounts.yaml`: the AWS accounts you deploy to and the environments in each.
- `services/<name>.yaml`: one file per service, directly in `services/` or in folders under it at any depth (`services/shop/payments/<name>.yaml`).
- A job file anywhere in a repository: one file per job.

The inventory is `accounts.yaml` plus the service files. You tell Yumdrake where it lives (repository, branch, and the path of the folder that holds `accounts.yaml` and `services/`) under **Admin, Git sources**. Each job file is registered separately on the **Jobs** page.

The examples on this page are the test fixtures in `internal/spec/testdata/valid`.

## Rules for every file

- `apiVersion: yumdrake/v1` and `kind` must both be present, in any position in the file. `kind` is `Accounts`, `Service` or `Job`.
- A file is at most 1 MiB, holds exactly one YAML document, is nested at most 32 levels deep, and does not use YAML aliases.
- Keys that are not listed here are errors, and so are duplicate keys. Misspelled fields are never ignored.
- Service files must end in `.yaml`. A file under `services/` that is not a valid Service is a problem, not ignored: `yumdrake-validate` exits 1 and sync rejects the commit. A `.yml` file anywhere under `services/` is reported as a problem for the same reason.
- Names (environments, services, jobs, steps, groups) use lower-case letters, digits and hyphens, start with a letter or digit, and have at most 63 characters.
- Durations are written like `15m` or `24h` and must be greater than zero.

Problems are reported with the file and line, for example `services/orders.yaml:7: unknown field "ecs_servic" in service environment (allowed: ...)`.

## Check your files

```sh
yumdrake-validate <inventory-dir> [--job <file>]...
```

`<inventory-dir>` holds `accounts.yaml` and `services/`. Each `--job` file is parsed and checked against the inventory. Job files are cross-checked only when the inventory itself is valid. Exit code `0` means valid, `1` means problems were found, `2` is a usage error. See the [CLI reference](cli-reference.md#yumdrake-validate).

The JSON Schemas in `schemas/` (`accounts.schema.json`, `service.schema.json`, `job.schema.json`, `steps.schema.json`) exist for editor completion only. The Go validator is the authority: a file the schema accepts can still fail `validate`. To get completion in an editor with the YAML language server, put a modeline at the top of a file:

```yaml
# yaml-language-server: $schema=<path or URL of service.schema.json>
apiVersion: yumdrake/v1
kind: Service
```

## accounts.yaml

AWS accounts own their environments. `environments.yaml` no longer exists: Yumdrake reports a problem if it is still in the folder.

```yaml
apiVersion: yumdrake/v1
kind: Accounts
accounts:
  - aws_account: "111111111111"
    environments:
      - name: hetzner-01
        label: dev
  - aws_account: "222222222222"
    environments:
      - name: dev-02
        label: dev
      - name: dev-03
        label: dev
  - aws_account: "333333333333"
    environments:
      - name: preprod-01
        label: preprod
      - name: prod-01
        label: prod
```

| Field | Type | Required | Rules |
| --- | --- | --- | --- |
| `accounts` | list | Yes | At least one item. |
| `accounts[].aws_account` | string | Yes | Exactly 12 digits, **written in quotes**. An unquoted number is an error, because YAML would drop leading zeros. Each account is listed once. |
| `accounts[].environments` | list | Yes, unless `read_only` | At least one item. Environment names must be unique across the whole file. |
| `accounts[].read_only` | boolean | No | `true` for an account with no environments that Yumdrake only reads from, such as a build bucket's account. Leave `environments` out. It can be `versions.account`, `source_account` and `from_account`; a step that would change it is refused, because no environment of the job is in it. The file still needs at least one environment in another account. |
| `accounts[].run_locations` | mapping | No | Named places in this account where a `run-code` or Terragrunt step may start its task (the step picks one with `run_in`). At most 10 per account, and not on a `read_only` account (`account "x" is read_only, so it cannot have run location "y": nothing may change a read-only account`). A name is lowercase letters, digits and hyphens, starting with a letter or digit, at most 63 characters. See [Run locations](#run-locations). |
| `accounts[].environments[].name` | string | Yes | A name. |
| `accounts[].environments[].label` | string | Yes | A label you choose, such as `dev`, `preprod` or `prod`: lowercase letters, digits and hyphens, starting with a letter, at most 32 characters. |
| `accounts[].environments[].config_fallback` | boolean | No | When `true` and a version has no env-file branch of its own (the branch named exactly like the version), the environment reads the `dev` branch. A branch chosen when the run is started never falls back. When `false`, the run fails instead. Omitted: `true` for label `dev`, `false` otherwise. |

The account's name is not in the YAML: it comes from **Admin, AWS accounts**.

### Run locations

A run location says where a `run-code` task starts inside the account of the environment: which cluster, which network, which roles and which log group. Job files only name a location (`run_in`); they never choose subnets, security groups or roles.

```yaml
accounts:
  - aws_account: "222222222222"
    environments:
      - name: dev-02
        label: dev
    run_locations:
      dev-tasks:
        region: us-east-1
        cluster: yumdrake-tasks
        subnets: [subnet-0a1b2c3d, subnet-4e5f6a7b]
        security_groups: [sg-0a1b2c3d]
        execution_role: arn:aws:iam::222222222222:role/yumdrake-task-execution
        log_group: /yumdrake/tasks
```

| Field | Type | Required | Rules |
| --- | --- | --- | --- |
| `region` | string | Yes | An AWS region such as `eu-west-1`. |
| `cluster` | string | Yes | The ECS cluster's name (letters, digits, hyphens and underscores, at most 255 characters), not an ARN. |
| `subnets` | list | Yes | 1 to 16 subnet ids (`subnet-...`). |
| `security_groups` | list | Yes | 1 to 5 security group ids (`sg-...`). |
| `execution_role` | string | Yes | An IAM role ARN in the same account. ECS uses it to pull the image, write the log and read the job's secrets. |
| `log_group` | string | Yes | The CloudWatch Logs group's name (letters, digits and `_-/.#`, at most 512 characters), not an ARN. |
| `task_role` | string | No | An IAM role ARN in the same account that the task runs as. |
| `capacity_provider` | string | No | `FARGATE` (the default) or `FARGATE_SPOT`. |
| `assign_public_ip` | boolean | No | Default `false`. |

Every value is written out. A role of another account is refused (`account "222222222222", run location "dev-tasks": execution_role is in account "111111111111", but the location is in account "222222222222"`).

The task runs with the CPU architecture of the runner's `YUMDRAKE_RUN_CODE_CPU_ARCHITECTURE` setting, `X86_64` by default (there is no architecture field on a location), so the image must support it. The workspace stays in Yumdrake's bucket and the task reaches it only through presigned links, so the subnets need a way out to S3, to the image registry and to CloudWatch Logs. Nothing connects from the DevOps account into the account: the runner only calls the AWS API with the account's deployment role, and the task only makes outbound connections. See [Write the YAML files](how-to/write-the-yaml-files.md#run-code-in-an-environments-account) and [Connect an AWS account](how-to/connect-an-aws-account.md#run-locations-for-run-code).

## Service files

A service file lives at `services/<name>.yaml`, or in folders under `services/` at any depth, and its `name` must equal the file name without `.yaml`. Folders only organise the files: service names are unique across the whole inventory, whatever folder they are in.

```yaml
apiVersion: yumdrake/v1
kind: Service
name: backend-api
versions:
  pattern: '^v?\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$'
  sort: semver
  limit: 100
environments:
  hetzner-01:
    ecs_service: arn:aws:ecs:eu-central-1:111111111111:service/hetzner-01/backend-api
    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/backend-api
    env_files:
      - name: backend-api.env
        source_env_path: example-org/env-config-repo/hetzner-01/backend-api/backend-api.env
        destination_env_path: s3://hetzner-01-config/env/backend-api/backend-api.env
    tomls:
      - name: backend-api.toml
        source_toml_path: s3://main-config-bucket/hetzner-01/backend-api.toml
        destination_toml_path: s3://hetzner-01-config/toml/backend-api.toml
  prod-01:
    ecs_service: arn:aws:ecs:eu-west-1:333333333333:service/prod-01/backend-api
    ecr_repository: 333333333333.dkr.ecr.eu-west-1.amazonaws.com/backend-api
```

A service with nothing but the ECS service and the ECR repository (no config files) is valid:

```yaml
apiVersion: yumdrake/v1
kind: Service
name: orders
environments:
  dev-02:
    ecs_service: arn:aws:ecs:eu-central-1:222222222222:service/dev-02/orders
    ecr_repository: 222222222222.dkr.ecr.eu-central-1.amazonaws.com/orders
  prod-01:
    ecs_service: arn:aws:ecs:eu-west-1:333333333333:service/prod-01/orders
    ecr_repository: 333333333333.dkr.ecr.eu-west-1.amazonaws.com/orders
```

| Field | Type | Required | Rules |
| --- | --- | --- | --- |
| `name` | string | Yes | A name; must equal the file name. Unique across the inventory. |
| `versions` | mapping | No | How image tags are listed. Defaults below. |
| `versions.pattern` | string | No | A regular expression (Go syntax) a tag must match to be offered. Default `^v?\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`. |
| `versions.sort` | string | No | `semver` (newest version first; a tag that is not a version sorts last) or `pushed` (newest push first). Default `semver`. |
| `versions.limit` | integer | No | 1 to 1000. Default 100. |
| `versions.from` | string | No | List the versions from an S3 location or from a GitHub repository instead of an ECR repository. `s3://<bucket>/<key>`: the bucket is written out. The key holds `{version}` exactly once, as a whole path segment, and may hold `{service}`. The versions are the folders at the place of `{version}` that match `versions.pattern` and hold the rest of the key; if the key ends at `{version}`, the folder alone is the version. `github://<owner>/<repo>`: the versions are the repository's branch names that match `versions.pattern`, read through the GitHub connection of the owner (Admin, GitHub); see [Versions from GitHub branches](#versions-from-github-branches). Not with `sort: pushed`. |
| `versions.account` | string | No | The account, 12 digits in quotes and listed in `accounts.yaml`, whose connection lists `versions.from` and checks that the chosen version exists. Needs an `s3://` `versions.from`; refused with `github://`. Default: the account of the environment. |
| `environments` | mapping | Yes | At least one entry. Each key is the name of an environment from `accounts.yaml`. |
| `environments.<env>.ecs_service` | string | With `ecr_repository` | A full ECS service ARN: `arn:aws:ecs:<region>:<account>:service/<cluster>/<service>`. The account must be the one the environment is listed under in `accounts.yaml`. Write both `ecs_service` and `ecr_repository`, or neither. |
| `environments.<env>.ecr_repository` | string | With `ecs_service` | A full repository URI: `<account>.dkr.ecr.<region>.amazonaws.com/<repository>`. |
| `environments.<env>.lambda` | mapping | For the Lambda steps | The Lambda function or functions of the service in this environment, and `region`. Exactly one of `function` (one function: the name, letters, digits, `-` and `_`, at most 64 characters, no ARN and no qualifier) and `functions` (a list of 1 to 20 such names, each once). `lambda-deploy` puts the same package on every function of the list; `lambda-alias`, `lambda-shift` and `lambda-check` act on all of them unless the step names some with `functions`. Steps that act on a function run only for services that have the block. A function may belong to one service only in an environment: two services of one environment may not name the same function, in `function` or in `functions`. `ecr_repository` may stand alone beside `lambda` (the image form of `lambda-deploy`). |
| `environments.<env>.health` | mapping | For `verify` with `health: true` | The health address of the service in this environment, kept once instead of in every job: `url` (required; `http://` or `https://`, the runner's address rules apply when it is asked; only `{env}`, `{label}`, `{service}`, `{account}` and the service's vars work in it: `{input.x}`, `{version}`, `{run}`, `{steps.x}` and `{param.x}` are refused when the service file is read, because the block belongs to the inventory and not to one run), `expect_status` (optional, 100 to 599, default 200) and `expect_text` (optional, at most 1024 bytes). A `verify` step with `health: true` asks it; it runs only for services that have the block in the run's environment. The plan still checks that the ECS service exists when the service has one, also for a job whose only steps are `health` steps; the step itself reads nothing of ECS. See [Checking an address](how-to/write-the-yaml-files.md#checking-an-address). |
| `environments.<env>.logs` | mapping | No | The CloudWatch log group the `log-check` step reads for this service in this environment, in the environment's own account: `group` (a log group name: letters, digits and `. - _ / #`, at most 512 characters) and `region`. Without it a service with an ECS service uses the `awslogs` log groups of its current task definition; a service with neither gets no `log-check` leg. |
| `environments.<env>.cloudwatch_dashboards` | list | No | One to 10 dashboard names in the environment's own account, each once: letters, digits, `-` and `_`, at most 255 characters. Each gets a vertical annotation at each deploy and restore of the service. See [Mark deploys in CloudWatch and Coralogix](how-to/mark-deploys-in-cloudwatch-and-coralogix.md#dashboard-annotations). |
| `environments.<env>.vars` | mapping | No | Named values for the placeholders of the steps. See [Vars](#vars). |
| `environments.<env>.ec2`, `.asg`, `.events` | mapping | No | Machines or rules found by tag, for `ec2-action`, `ssm-command`, `asg-action` and `events-rule`: `region` (an AWS region) and `tags` (1 to 10 entries, keys not starting with `aws:`). `events` also takes `bus`, the name of an event bus (default: the default bus). See [Blocks: ec2, asg and events](how-to/write-the-yaml-files.md#blocks-ec2-asg-and-events). |
| `environments.<env>.rds` | mapping | No | Databases found by tag, for `rds-action`: `region` (an AWS region) and `tags` (1 to 10 entries, keys not starting with `aws:`), the same rules as `ec2`. The block selects standalone DB instances and DB clusters whose tags hold every tag given. A member instance of a cluster is never acted on by itself: it is handled through its cluster. Two services that select the same databases in one environment are refused. The account is the environment's own. See [rds-action](how-to/write-the-yaml-files.md#action-rds-action). |
| `environments.<env>.env_files` | list | No | Env files to copy from GitHub. |
| `environments.<env>.tomls` | list | No | TOML files to copy from S3. |

### A service without ECS fields

#### Versions from GitHub branches

```yaml
versions:
  from: github://example-org/example-app
  pattern: '^(dev|release/.+)$'
```

The versions are the branch names of the repository that match `versions.pattern` (the default pattern, `^v?\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`, offers branches that are named like versions). The list comes from the GitHub connection of the owner (Admin, GitHub), which needs read access to the repository's metadata and contents. `semver` puts names that read as versions first, newest first, and the others after them in alphabetical order; `versions.limit` cuts the list after sorting. The list is cached for a minute, because GitHub limits how often it may be asked. When the run is planned, the chosen version must be a branch of the repository: `branch x does not exist in example-org/example-app`. Use it with a [`git-checkout`](#git-checkout) step that has `ref: "{version}"`. A branch name may hold `/` (`danny/node-26-nit`), which no other kind of version may (`version "a/b" holds "/", which only a service whose versions come from a GitHub repository ... can run`). It must still be a valid branch name (no `//`, no leading or trailing `/`, no `..`, no `.lock` ending) and no part between slashes may start with `.`. Such a version is refused at plan time in every place that would turn it into a path: an image tag (`ecs-deploy`, `ecs-run-task`, an image `lambda-deploy`, `ecr-promote`: `image tags cannot hold "/"`), an S3 location, a `cf-invalidation` path or the url of `http-request` and `verify` that writes `{version}`. A job that checks out the branch and deploys a zip from a folder plans fine. `sort: pushed` is refused (`versions.sort: pushed cannot be used with versions.from: a list of branches has no push time; use semver`), and so is `versions.account` (`versions.account cannot be used with a github:// versions.from`).

A service whose environments have neither `ecs_service` nor `ecr_repository` is not an ECS service: it has config files, vars and, with `versions.from`, versions listed from S3. A step that acts on an ECS service (`ecs-deploy`, `ecs-restart`, `ecs-shutdown`, `ecs-resume`, and `verify` without a `url`) is refused for it: `step "x" uses ecs-deploy, but service "y" has no ecs_service in environment "z"` (for `verify`: `step "x" (verify) needs an ECS service or a url, but service "y" has no ecs_service in environment "z"`). The running-versions matrix shows such a service as `not_applicable`.

```yaml
apiVersion: yumdrake/v1
kind: Service
name: site
versions:
  pattern: '^\d+\.\d+\.\d+$'
  from: s3://example-builds/site/{version}/site.zip
  account: "111111111111"
environments:
  dev-01:
    vars:
      site_bucket: example-site-dev
      distribution_id: E1DEV0EXAMPLE
```

### Vars

`vars` maps a name to a value for one service in one environment. A step reads it as `{name}` (see [Placeholders](#placeholders)); a `run-code` step also gets it as the environment variable `YD_VAR_<NAME>`.

- The name uses lower-case letters, digits and underscores, starts with a letter and has at most 32 characters. A built-in placeholder name is refused: `var name "env" is a built-in placeholder; pick another name`.
- The value is a string of at most 256 bytes without control characters. Quote numbers.
- At most 64 vars per environment.
- Vars are shown in the plan and on the run page. They are not secrets.

### Env files

| Field | Type | Required | Rules |
| --- | --- | --- | --- |
| `name` | string | Yes | One path segment: no `/`. Unique within the service and environment. |
| `source_env_path` | string | Yes | `<owner>/<repo>/<path>`: at least three non-empty parts. Read from the branch named after the version (see [Config files and branches](concepts.md#config-files-and-branches)). |
| `destination_env_path` | string | Yes | `s3://<bucket>/<key>`. |

### TOML files

| Field | Type | Required | Rules |
| --- | --- | --- | --- |
| `name` | string | Yes | One path segment: no `/`. Unique within the service and environment. |
| `source_toml_path` | string | Yes | `s3://<bucket>/<key>`. |
| `destination_toml_path` | string | Yes | `s3://<bucket>/<key>`. |
| `source_account` | string | No | The account, 12 digits in quotes and listed in `accounts.yaml`, whose connection reads the source. Default: the account of the environment. |

### Rules across files

- A service may use only environments that exist in `accounts.yaml`.
- Within one environment, a destination may be written by several services only when they copy the same file to it (the same `source_toml_path` and `source_account`, or the same env file `source`); two different files to one destination are refused.
- Each target belongs to one environment across the whole inventory. The same `ecs_service` ARN or the same destination under two environments, or a `source_toml_path` equal to another environment's destination, is refused. The message names both places.
- The service's own ECS ARN account must equal the account of the environment it is listed under.
- `versions.account` and every `source_account` must be accounts of `accounts.yaml`.

## Job files

```yaml
apiVersion: yumdrake/v1
kind: Job
job: deploy-backend
title: "Backend and microservices"
folder: Backend/Payments

environment:
  labels: [dev, preprod, prod]

groups:
  backends:
    label: Backend services
    services: [backend-api]
  microservices:
    label: Microservices
    services: [orders]

approval:
  when:
    labels: [prod]
  expires: 24h
  slack: "#prod-approvals"

notify:
  slack: "#deployments"

steps:
  - name: config-backends
    use: copy-config
    group: backends
  - name: roll-backends
    use: ecs-deploy
    group: backends
    max_parallel: 2
    timeout: 15m
    needs: [config-backends]
  - name: config-microservices
    use: copy-config
    group: microservices
  - name: roll-microservices
    use: ecs-deploy
    group: microservices
    needs:
      - step: config-microservices
        scope: service
      - step: config-backends
```

| Field | Type | Required | Rules |
| --- | --- | --- | --- |
| `job` | string | Yes | The job id: a name of lower-case letters, digits and hyphens, starting with a letter or digit, at most 63 characters, with at least one letter (`7` is refused, `release-7` is fine) so it cannot be confused with a job's number. This is what `yumdrake run <job>` takes. |
| `title` | string | Yes | Shown in the web application. Not empty. |
| `folder` | string | Yes | The folder the job sits in. A single name (`Backend`) or a nested path (`Backend/Payments`): 1 to 8 names separated by `/`, each 1 to 64 characters, trimmed, without control characters. Names are matched ignoring case, and the spelling in the job files is the one Yumdrake shows: when every job file in a folder spells a name with other capitals than the folder has (`PreProd` for `Preprod`), the folder is renamed to that spelling, at every level; it is the same folder, so permissions and jobs stay. If two job files spell the same folder differently, the folder keeps its name and each of those jobs shows a warning until the files agree. Folders that do not exist are created when the job is registered. The job is pinned to that folder: changing `folder` later does not move it until someone who may manage jobs in both folders presses Re-read from GitHub on the job page. Folders left empty stay, because permissions may point at them. A missing `folder` is a problem: `folder is required, for example folder: Backend`. |
| `environment.labels` | list | Yes | At least one label, each once. Any valid label (see `environments[].label`). Only environments with one of these labels are offered. A label no environment uses yet matches nothing. |
| `groups` | mapping | Yes | At least one group. The key is the group id (a name). |
| `groups.<id>.label` | string | No | A display name. |
| `groups.<id>.services` | list | Yes | At least one service name. Each service must exist in the inventory, appear in only one group of the job and only once, and the group needs at least one service in an environment the job's labels allow. |
| `inputs` | mapping | No | Questions the person starting a run answers. See [Inputs](#inputs). |
| `inputs_title` | string | No | The heading of the questions on the Run form, in place of "Inputs". At most 80 characters; only with `inputs`. |
| `approval` | mapping | No | When present, `when` is required. |
| `approval.when.labels` | list | Yes, with `approval` | Labels, each also listed in `environment.labels`. A run in an environment with one of these labels needs approval. |
| `approval.expires` | duration | No | How long an approver has. Default `24h`. |
| `approval.slack` | string | No | A channel starting with `#`: the approval messages (asked, approved, rejected, expired) go there. `none`: they are sent nowhere. Left out: they go to `notify.slack` when that is set. Started and finished messages always go to `notify.slack`. |
| `approval.from` | mapping or list | No | Who may approve a run in these labels. A mapping `{groups, users}` applies to every label of `when`. A list of `{labels, groups, users}` gives each label at most once, and every label must be in `approval.when.labels`. Groups are Yumdrake groups, named as they are in Admin (matched ignoring case), users by email. It only narrows who may approve: an approver also needs `approve` for the environment. The person who started the run never counts, administrators included. A label of `approval.when` that no entry names keeps the plain rules, so a global admin may approve their own run there. Rejecting a job approval needs only `approve`, as before. Mid-run approvals differ: there, rejecting also needs to be named in `from`. Left out: the job's approvals work as before. See [Ask for approval in the middle of a run](how-to/ask-for-approval-in-the-middle-of-a-run.md#3-limit-who-may-approve-per-label). |
| `notify.slack` | string | No | A channel name starting with `#`. See [Set up Slack notifications](how-to/set-up-slack-notifications.md). `notify` needs `slack`, `webhook`, `coralogix`, `grafana` or `datadog`. |
| `notify.on` | list | No | The events that are sent, to `notify.slack` and to `notify.webhook`: `approval_requested`, `approved`, `rejected`, `approval_expired`, `started`, `succeeded`, `partially_succeeded`, `failed`, `cancelled`, `needs_reconciliation` and `schedule_refused` (a schedule that was refused; Slack only). At least one, no repeats. Left out: every event. Approval messages that `approval.slack` sends to a channel of its own are not filtered. |
| `notify.webhook.url` | string | Yes, with `notify.webhook` | An `https` address, at most 500 characters, with no user name or password, no placeholders and no loopback, link-local, metadata or private address written as an IP. Private networks are reached by a host name the operator allows in `YUMDRAKE_WEBHOOK_ALLOW`. See [Send run events to your own system](how-to/send-run-events-to-your-own-system.md). |
| `notify.webhook.secret` | string | No | The name of a secret (Admin, Secrets) whose value signs each call. The run is refused when the secret is not defined. |
| `notify.coralogix.region` | string | Yes, with `notify.coralogix` | One of `us1`, `us2`, `us3`, `eu1`, `eu2`, `ap1`, `ap2` or `ap3`. The version tags go to `api.<region>.coralogix.com`. See [Mark deploys in CloudWatch and Coralogix](how-to/mark-deploys-in-cloudwatch-and-coralogix.md#coralogix-version-tags). |
| `notify.coralogix.secret` | string | Yes, with `notify.coralogix` | The name of a secret (Admin, Secrets) whose value is a Coralogix API key with the `CICDIntegration` preset. The run is refused when the secret is not defined. |
| `notify.coralogix.application` | string | No | At most 100 characters, on one line. The application of each version tag. Left out: the run's environment. |
| `notify.grafana.url` | string | Yes, with `notify.grafana` | An `https` address of the Grafana, at most 500 characters, with no user name or password, no placeholders, no query or fragment, and the same address rules as `notify.webhook.url` (a private network is reached by a host name the operator allows in `YUMDRAKE_WEBHOOK_ALLOW`). The annotations go to `<url>/api/annotations`. See [Mark deploys in Grafana and Datadog](how-to/mark-deploys-in-grafana-and-datadog.md#grafana). |
| `notify.grafana.secret` | string | Yes, with `notify.grafana` | The name of a secret (Admin, Secrets) whose value is a Grafana service account token with `annotations:create`. The run is refused when the secret is not defined. |
| `notify.grafana.dashboard_uid` | string | No | 1 to 40 letters, digits, `-` and `_`. The UID of the dashboard the annotations belong to. Left out: an organization annotation, shown on any dashboard by a tag query. |
| `notify.datadog.site` | string | Yes, with `notify.datadog` | One of `datadoghq.com`, `us3.datadoghq.com`, `us5.datadoghq.com`, `datadoghq.eu`, `ap1.datadoghq.com`, `ap2.datadoghq.com`, `uk1.datadoghq.com`, `ddog-gov.com` or `us2.ddog-gov.com`. The change events go to `event-management-intake.<site>`. See [Mark deploys in Grafana and Datadog](how-to/mark-deploys-in-grafana-and-datadog.md#datadog). |
| `notify.datadog.secret` | string | Yes, with `notify.datadog` | The name of a secret (Admin, Secrets) whose value is a Datadog API key. The run is refused when the secret is not defined. |
| `requires` | list | No | At most 5 entries. Each says that a run of another job (or of this one) must have succeeded first, in another environment, for the runs this job's `when.labels` select. See [requires](#requires). |
| `requires[].job` | string | Yes, with `requires` | The id of a job of this repository, written out: no placeholders. It may be this job itself. |
| `requires[].label` or `requires[].environment` | string | Exactly one | `label`: a label the required job offers; any environment with it can satisfy the entry. `environment`: one environment the required job can run in. |
| `requires[].when.labels` | list | Yes, with `requires` | The labels this job offers, not empty. The entry applies only to runs in environments with one of them. On an entry for this job itself it may not contain the entry's own target. |
| `requires[].same_version` | boolean | No | `true` (default): every selected service must have succeeded at the version the run gets. `false`: a run of the required job must have succeeded, with no version compared. Needs a group with a version when `true`. |
| `requires[].within` | duration | With `same_version: false` | A whole number followed by `h` or `d`, from `1h` to `365d` (`12h`, `7d`). Optional with `same_version: true`, where the version itself is the proof. |
| `steps` | list | Yes | At least one step. |
| `steps[].name` | string | Yes | A name, unique in the job. |
| `steps[].use` | string | Yes | One of `copy-config`, `ecr-promote`, `ecs-deploy`, `ecs-restart`, `verify`, `ecs-shutdown`, `ecs-resume`, `ecs-scale`, `ecs-run-task`, `log-check`, `ec2-action`, `ssm-command`, `asg-action`, `events-rule`, `rds-action`, `lambda-deploy`, `lambda-invoke`, `lambda-alias`, `lambda-shift`, `lambda-check`, `github-workflow`, `http-request`, `s3-action`, `git-checkout`, `run-code`, `terragrunt-plan`, `terragrunt-apply`, `helm-diff`, `helm-upgrade`, `helm-rollback`, `helm-uninstall`, `k8s-job`, `k8s-restart`, `k8s-scale`, `k8s-shutdown`, `k8s-resume`, `k8s-wait`, `k8s-apply`, `k8s-cronjob`, `eks-nodegroup`, `eks-addon`, `s3-publish`, `cf-invalidation`, `cf-origin`, `route53-record`, `slack-message`, `run-job`, `approval`, `terraducktel-apply`, `terraducktel-plan`, `terraducktel-drift` and `snyk-check`. |
| `steps[].group` | string | Yes | A group id defined in `groups`. `run-job` and `approval` take no group and are refused with one. |
| `steps[].max_parallel` | integer | No | At least 1. How many legs of this step run at once. Not set means no limit. |
| `steps[].batch` | mapping | No | Rolls the step out in waves: `size` legs at a time, the next wave only when the one before has passed. Not with `max_parallel`, not on `run-job`, and not in `on_failure`, `on_success` or `always`. See [batch](#batch). |
| `steps[].batch.size` | integer | With `batch` | Whole number, 1 to 100: the legs of each wave. |
| `steps[].batch.wait` | duration | No | The pause after a wave that passed, before the next one starts: `0s` to `1h`. Default `0s`. |
| `steps[].when` | string | No | A one-line condition, in quotes. The step runs for a service only when it holds in the run's environment. See [When](#when). |
| `steps[].timeout` | duration | No | On every action except `copy-config`, `log-check` and the three TerraDuckTel steps (`timeout` is refused on those, because their waits come from the TerraDuckTel connection in Admin; on `log-check` its `watch` is its length: `timeout is not allowed on log-check steps, because watch is its length`). Overrides the default wait of the action (the runner's rollout timeout for the ECS actions; 30 minutes for `s3-action`, `git-checkout`, `run-code`, `s3-publish` and `github-workflow`; 15 minutes for `cf-invalidation`; 20 minutes for `cf-origin`; 30 seconds for `http-request`; 5 minutes for `route53-record`; the plan and apply timeouts of Admin, Terragrunt for `terragrunt-plan` and `terragrunt-apply`; 1 hour for `eks-nodegroup` and 20 minutes for `eks-addon`; the diff timeout of Admin, Helm for the inspect task of the four helm steps; on `helm-upgrade`, `helm-rollback` and `helm-uninstall` the helm timeout of Admin, Helm, which `timeout` replaces as Helm's own `--timeout`; on the k8s steps the helm timeout of Admin, Helm too, as the wait for the Job, the rollout or the readiness, and the diff timeout for the inspect task of `k8s-scale`, `k8s-shutdown`, `k8s-resume` and `k8s-apply`). On the helm steps `timeout` is the step's usual time limit and does not change Admin, Helm's diff timeout, which bounds the inspect task. On `run-code`, `github-workflow`, `terragrunt-plan`, `terragrunt-apply` the helm and k8s steps, `eks-nodegroup` and `eks-addon` at most `6h`, and on `eks-nodegroup` and `eks-addon` the timeout bounds the wait for the update, counted from when the update is started; the approval wait does not count (Admin, Helm's approval timeout bounds it), on `cf-origin` at most `1h`, on `http-request` at most `5m` (`timeout 10m is more than 5m on an http-request step`), on `route53-record` at most `30m`. On `ssm-command` the time is per instance: `30s` to `1h`, default `10m` (see [ssm-command](#ssm-command)). On `rds-action` the default is 30 minutes for `stop`, `start` and `reboot` and 1 hour for `snapshot`, at most `6h`: `timeout 8h is more than 6h on an rds-action step`. |
| `steps[].retry` | mapping | No | Only on `verify`, `git-checkout`, `run-code`, `cf-invalidation`, `ecs-scale`, `ecr-promote`, `k8s-wait` and `s3-action` with `do: get`. Tries a failed leg again. See [retry](#retry). |
| `steps[].retry.attempts` | integer | With `retry` | The total number of tries, 2 to 5. |
| `steps[].retry.wait` | duration | No | The pause before each new try, `0s` to `10m`. Default `10s`. |
| `steps[].allow_failure` | boolean | No | `true` or `false` (default `false`), written out: never from a `{param.x}` or an input. A leg of the step that fails (after its `retry` tries) does not fail the run. Not on `copy-config`, `ecs-deploy`, `lambda-deploy`, `lambda-alias`, `lambda-shift`, `s3-publish`, `ecr-promote`, `cf-origin`, `route53-record`, `helm-upgrade`, `helm-rollback`, `helm-uninstall` or `k8s-apply` (refused: `allow_failure is not allowed on k8s-apply steps: a failed deploy must fail the run`). See [allow_failure](#allow_failure). |
| `steps[].channel` | string | `slack-message` | Required. A channel starting with `#`, in quotes. |
| `steps[].text` | string | `slack-message` | Required. The message, 1 to 2000 characters, line breaks allowed. Placeholders work, `{run}` included. |
| `steps[].stable_for` | duration | No | Only on `verify` steps. How long the service must stay healthy without a break. From `1s` to `1h`. Default `30s`. |
| `steps[].count` | integer | No | Only on `ecs-resume` and `asg-action` steps. The number of tasks (`ecs-resume`) or instances (`asg-action` `start`) to start when nothing was recorded. From 1 to 10000. |
| `steps[].do` on `ec2-action` | string | Yes | `start`, `stop` or `reboot`. |
| `steps[].do` on `rds-action` | string | Yes | `stop`, `start`, `reboot` or `snapshot`. Only `snapshot` gives an output. No placeholders. |
| `steps[].do` on `asg-action` | string | Yes | `start`, `stop`, `refresh` or `set`. |
| `steps[].do` on `eks-nodegroup` | string | Yes | `update-version` or `scale`. |
| `steps[].do` on `events-rule` | string | Yes | `disable` or `enable`. |
| `steps[].min`, `steps[].max`, `steps[].desired` | integer or placeholder | With `do: set` or on `ecs-scale`, at least one | Whole numbers from 0 to 10000, or text with placeholders that fills in to one. Only on `asg-action` steps with `do: set` and on `ecs-scale` steps (and `max`, with another meaning, on `log-check`: see the next rows). On `ecs-scale`, `min` and `max` are the bounds of the service's auto scaling and `desired` its task count. `min` and `max` are also on `k8s-scale` with an `hpa/` workload: see the rows below. On `eks-nodegroup` with `do: scale` they are the node group's scaling sizes, at least one of the three, and `max` is at least 1. |
| `steps[].pattern` | text | Yes, on `log-check` | A CloudWatch Logs [filter pattern](how-to/write-the-yaml-files.md#action-log-check), the syntax of the console's filter box, 1 to 500 characters (also once the placeholders are filled in), no control characters. Placeholders are allowed (vars, built-in ones and `{param.x}`), so a JSON pattern writes its braces doubled: `'{{ $.level = "ERROR" }}'`. An input is refused: `pattern cannot use an input: whoever starts the run could switch the check off`. Only on `log-check` steps. |
| `steps[].max` on `log-check` | integer | No | How many matching log lines are allowed: a whole number from 0 to 10000, default 0. No placeholder. The step fails as soon as the count is above it. |
| `steps[].watch` | duration | Yes, on `log-check` | How long the log is watched: from `1m` to `1h`. Only on `log-check` steps. |
| `steps[].command` | list of text | Yes, on `ecs-run-task` | The command the task runs: 1 to 50 items, each at most 1024 characters, placeholders allowed in each item. Every item is one argument: the list is passed as it is and never joined or split at spaces. Only on `ecs-run-task` steps. |
| `steps[].command` on `ssm-command` | text | Yes, on `ssm-command` | The shell command, as one text (a block scalar, `command: |`, for several lines), 1 to 8000 characters, no NUL byte. It is plain text and never a template: braces are the shell's, and nothing is filled in. A steps-file param inside it is replaced as plain text. A list is refused: `command of an ssm-command step is one text, not a list: write the lines in a block (command: |)`. |
| `steps[].container` | text | No | The container of the service's task definition that runs `command`. Without it, the task definition's only essential container. Only on `ecs-run-task` steps. |
| `steps[].strategy` | text | No | Only on `ecs-deploy` steps. `rolling` or `blue-green`, written out: no placeholders. Left out, the step follows whatever the service deploys with (rolling, blue/green, linear or canary). With it, the plan fails when the service is configured otherwise (`the step asks for strategy blue-green, but the service deploys with ROLLING; ...`), and the leg checks again before it updates the service. Yumdrake never sets the strategy: Terraform owns the service's deployment configuration, and a deploy that changed it would be undone by the next `terraform apply`. See [Deploy an ECS service blue/green](how-to/deploy-an-ecs-service-blue-green.md). |
| `steps[].entrypoint` | list of text | No | Replaces the entrypoint of the container that runs `command`: 1 to 10 items, each at most 1024 characters, one item per argument. Written out: no placeholders, and no braces at all (`step "x": entrypoint is written out: it takes no placeholders`). The step registers a one-off revision of the task definition with that entrypoint and deregisters it after the task ends, except when the leg ends unknown before any task is known (a takeover may still have to start or find the task, so the revision is kept). Only on `ecs-run-task` steps. |
| `steps[].from` on `approval` | mapping | Yes | `{groups: [...], users: [...]}`: the groups and the people who may approve the run at this step. Names Yumdrake groups (matched ignoring case) and users by email. It only narrows who may approve: an approver also needs `approve` for the environment, administrators included, and the person who started the run never counts. See [approval](#approval). |
| `steps[].required` on `approval` | integer | No | 1 to 10, default 1: how many distinct people must approve. One rejection ends the request. |
| `steps[].expires` on `approval` | duration | No | From `1m` to `7d`, default `24h`: how long the request waits for its answer. When it passes, the step fails. |
| `steps[].approve` | mapping | Yes on `terraducktel-apply`, `terragrunt-apply` and `helm-uninstall`; optional on `helm-upgrade`, `helm-rollback` every k8s step but `k8s-wait` (which refuses it), `eks-nodegroup`, `eks-addon`, `lambda-alias` and `lambda-shift` | The same shape as `from` on `approval`: the groups and people who may approve the change before it is applied. A job with a step that needs it and no `approve` is refused when the file is read. The field is for the steps that change something after a review: `terraducktel-apply`, `terragrunt-apply`, `helm-upgrade`, `helm-rollback`, `helm-uninstall` the k8s steps that change the cluster, `eks-nodegroup` and `eks-addon`. `snyk-check` also takes `approve`, as the approvers of its gate; it is asked only when the findings reach `approve_on`. No other step takes it. On `helm-upgrade`, `approve` asks only when its inspect task found a change. `helm-rollback` with `approve` always asks, because it has no no-change shortcut. `helm-uninstall` asks unless the release is not installed. On `k8s-scale`, `k8s-shutdown`, `k8s-resume` and `k8s-apply`, `approve` asks only when the inspect task found something to change; on `k8s-job`, `k8s-restart` and `k8s-cronjob`, which have no inspect task, it asks before the task runs. On `eks-nodegroup` and `eks-addon` it is optional and asks only when something has to change: a step whose targets are already in place ends succeeded with nothing asked. |
| `steps[].from` on `lambda-deploy` | string | No | The package: an `s3://bucket/key.zip` object, a workspace path (a folder, which is zipped, or a `.zip` file) or, left out, the container image of the service's `ecr_repository` at the group's version. Must match how the function is deployed (zip or image). |
| `steps[].alias` | string | Yes on `lambda-alias` and `lambda-shift`; no on `lambda-deploy` | Letters, digits, `-` and `_`, at most 128 characters, not only digits. On `lambda-deploy`: an alias of the function that must exist. The step publishes a version and points the alias at it. Without it the code is updated and a version is published, but no alias is moved, and the step cannot be restored. On `lambda-alias` and `lambda-shift`: the alias that is moved; it must exist on every function the step acts on. |
| `steps[].function` | string | No | On `lambda-invoke`, `lambda-alias`, `lambda-shift` and `lambda-check`: the one function of the service that the step acts on. On a service whose `lambda` block has `functions`, `lambda-invoke` must name one: without it the file is refused when it is read, with `step "s" uses lambda-invoke on service "orders", which has several functions in environment "dev-1": name one with function:`. Not with `functions`. The name must be a function of the block. |
| `steps[].functions` | list of text | No | On `lambda-alias`, `lambda-shift` and `lambda-check`: a subset of the functions of the service, 1 to 20 names, each once, each a function of the block. Left out: every function. Not with `function`. |
| `steps[].to` | mapping | Yes on `lambda-alias` and `lambda-shift` | Where the alias goes. Exactly one of `version` (a published version number, a whole number of 1 or more, written as a number or as text), `alias` (another alias of the same function; the version it points at is read when the plan is made, and it must point at one version only) and `step` (`lambda-shift` only: a `lambda-deploy` step of the same group that the shift needs, and whose `alias` is not the shift's; the shift uses the version that step published for each function in this run). No placeholders. |
| `steps[].steps` | list of integers | Yes on `lambda-shift` | 1 to 10 percentages of traffic on the new version, strictly ascending, each from 1 to 100, the last one 100. No placeholders. |
| `steps[].interval` | duration | No, on `lambda-shift` | Whole minutes, from `1m` to `1h`, default `5m`: how long the shift stays at each percentage before the next one. |
| `steps[].check` | mapping | No, on `lambda-shift` | The conditions checked on the new version during each interval: the condition fields below, except `window` and `wait`, with at least one condition (`min_invocations` alone is none). On `lambda-check` the same fields are written on the step itself, not under `check`. |
| `steps[].max_error_rate`, `max_throttles`, `max_p99_ms`, `max_iterator_age_ms` | number or integer | At least one condition, on `lambda-check` | Bounds, written on the step (`lambda-check`) or inside `check` (`lambda-shift`). `max_error_rate`: from 0 to 100, the most errors as a percentage of invocations. `max_throttles`: an integer of 0 or more, the most throttled requests in the window. `max_p99_ms` and `max_iterator_age_ms`: integers of 1 or more, in milliseconds: the most the 99th percentile of `Duration`, and the most the maximum `IteratorAge`, may be. A bound of 0 is a real bound, not "none". |
| `steps[].alarms` | list of text | At least one condition, on `lambda-check` | One to 10 CloudWatch alarm names, in the function's region. Each must be `OK` when the check runs. `INSUFFICIENT_DATA` is not `OK` unless `allow_insufficient_data` is `true`. A missing alarm fails the check. |
| `steps[].allow_insufficient_data` | boolean | No | Default `false`. `true` lets an alarm in `INSUFFICIENT_DATA` count as `OK`. |
| `steps[].min_invocations` | integer | No | Default 1, from 0 up: the fewest invocations the window must have for the error rate to be judged. `0` lets a function with no traffic pass. With the default a function that had no traffic fails the check, so a silent function never passes by accident. |
| `steps[].window` | duration | No, on `lambda-check` | Whole minutes, from `1m` to `1h`, default `5m`: the time the metrics are read over, ending when the check is evaluated. Not on `lambda-shift`, whose window is each interval. |
| `steps[].wait` | boolean | No, on `lambda-check` | Default `false`: evaluate once. `true`: evaluate again every minute until the check passes or `timeout` ends. |
| `steps[].timeout` on `lambda-shift` | duration | No | The whole shift, counted from its first change (after any approval). Default: (number of steps minus 1) times (`interval` plus 2 minutes), plus 15 minutes; the two minutes after each interval wait for CloudWatch to publish its metrics. With `[10, 50, 100]` and the default interval the default is 29 minutes. A value below (number of steps minus 1) times (`interval` plus 2 minutes), plus 1 minute, is refused. |
| `steps[].timeout` on `lambda-check` | duration | No, with `wait: true` | How long `wait` keeps checking. Default 15 minutes. Refused without `wait: true`. |
| `steps[].payload` | string (JSON) | No | Only on `lambda-invoke`. The JSON sent to the function, at most 6000 characters once filled in; default `{}`. In it `{name}` is a placeholder only when `name` is a var or one of the usual names; other braces are JSON. It must be valid JSON once filled in: a var that holds a quote or a brace can break it, and the plan refuses that. `{input.name}` works too (see [Inputs](#inputs)): inside a JSON string the answer is inserted escaped, so whatever is typed stays one string value; outside a string only an `integer` or `boolean` input is allowed (it becomes a JSON number or `true`/`false`), and a `text` or `choice` input there is refused when the files are read (`input "x" is a text input and must be inside quotes in the payload`). The built-in placeholders and vars are not escaped. |
| `steps[].qualifier` | string | No | Only on `lambda-invoke` and `lambda-check`. An alias or a version number to call (`lambda-invoke`) or to read the metrics of (`lambda-check`). Left out: `lambda-invoke` calls the unpublished code; `lambda-check` reads the whole function. Written as an alias name or a version number. |
| `steps[].expect_text` on `lambda-invoke` | string | No | The answer must contain this text. |
| `steps[].method` | string | Yes, on `http-request` | `POST`, `PUT`, `PATCH` or `DELETE`, in capitals. Anything else is refused: `method "GET" is not allowed on an http-request step: use POST, PUT, PATCH or DELETE (verify is the step that only reads)`. |
| `steps[].url` on `http-request` | string | Yes | One line, at most 500 characters once filled in. Placeholders from the files work (`{env}`, `{service}`, `{version}`, `{param.x}` and vars); `{input.x}` and `{steps.…}` are refused: `url cannot use {input.x}: the address is fixed by the files; put the value in the body`. It must be an `https` address, or `http` only when the step has no `secrets` (`url must be an https address when the step sends secrets`), with a host, no user name or password, no fragment, and not `localhost` or a loopback, link-local, metadata or private address written as an IP (`url points at a private address (reach a private network by a host name the operator allows)`). Checked as written and again once filled in. |
| `steps[].headers` | mapping | No | Only on `http-request`. At most 10 headers. A name is 1 to 64 letters, digits or `-`; a value is one line of at most 1000 characters once filled in, with no control characters. Placeholders work as in `url`, and `{input.x}` too. Refused, in any case: `Host`, `Content-Length`, `Content-Type`, `Transfer-Encoding`, `Connection`, `Upgrade`, `Expect`, `TE`, `Trailer`, `User-Agent` and `Proxy-*` (`header "Host" is set by Yumdrake`), and `Authorization`, `Proxy-Authorization`, `Cookie`, `X-Api-Key` and `X-Auth-Token` (`header "Authorization" carries a credential: put it under secrets`). |
| `steps[].secrets` on `http-request` | mapping | No | Header name to secret name, for example `Authorization: status_page_token`; at most 5. The header name follows the rules of `headers` (without the "set by Yumdrake" names), the secret name is one defined under **Admin, Secrets** (`[a-z][a-z0-9_]{0,62}`), and neither side takes placeholders. A name in both `headers` and `secrets` is refused: `"X-Token" is set by both headers and secrets`. The secret's whole value is the header's value, as it is: store `Bearer abc…` when the other side wants a prefix. See [Manage secrets](how-to/manage-secrets.md#use-a-secret-in-an-http-request-step). |
| `steps[].body` | string (JSON) | No | Only on `http-request`. The JSON that is sent, with `Content-Type: application/json`, at most 6000 characters once filled in. The rules of the `payload` of `lambda-invoke` apply: `{name}` is a placeholder only when `name` is a var or one of the usual names, other braces are JSON, it must be valid JSON once filled in (`body is not valid JSON once the placeholders are filled in: ...`), an `{input.x}` or `{steps.x.y}` is escaped inside a JSON string and a `text` or `choice` input outside a string is refused when the files are read. Left out: nothing is sent and there is no `Content-Type`, on every method. |
| `steps[].expect_status` and `steps[].expect_text` on `http-request` | integer, string | No | As on `verify`: one status code from 100 to 599 (default exactly `200`, not any 2xx) and at most 1024 bytes of text that the first 1 MiB of the answer must hold. |
| `steps[].needs` | list | No | Each item is a step name, or a mapping with `step` and `scope`. |
| `steps[].needs[].step` | string | Yes | A step of this job, not the step itself. No cycles are allowed. |
| `steps[].needs[].scope` | string | No | `step` (default): wait for the whole other step. `service`: wait only for the same service's leg of that step; both steps must use the same group. |

The fields of the actions for files, builds and websites. Each is allowed only on the action named; elsewhere the parser says `<field> is only allowed on <actions> steps, but step "x" uses "y"`.

| Field | Type | Action | Rules |
| --- | --- | --- | --- |
| `steps[].do` | string | `s3-action` | Required. `get`, `put` or `delete`. |
| `steps[].from` | string | `s3-action` (`get`, `put`), `s3-publish` | `get`: an S3 location `s3://<bucket>/<key>`; a key that ends with `/`, or none, is a folder. `put` and `s3-publish`: a workspace path. |
| `steps[].repo` | string | `git-checkout`, `github-workflow` | Required. The GitHub repository as `owner/name`, written out: no placeholders, because the owner decides which GitHub connection reads it. |
| `steps[].ref` | string | `git-checkout`, `github-workflow` | `git-checkout`: required, the branch or tag to check out, usually `"{version}"`. `github-workflow`: optional, the branch or tag the workflow runs at; left out, the repository's default branch. Placeholders work. Once filled in it must be a valid branch or tag name. |
| `steps[].fallback_ref` | string | `git-checkout` | Optional. A branch or tag, written out without placeholders, that is checked out when the repository has no `ref` of that name. See [git-checkout](#git-checkout). |
| `steps[].workflow` | string | `github-workflow` | Required. The file name of the workflow in `.github/workflows` of the repository, such as `smoke.yml`: no path, ending in `.yml` or `.yaml`, no placeholders. The workflow must have the `workflow_dispatch` trigger. |
| `steps[].job` | string | `run-job` | Required. The id of another job of the repository, written out: no placeholders. A job cannot start itself, directly or through other jobs, and jobs may start jobs at most 3 deep; both are refused when the files are read: the job whose change would close a cycle (or go too deep) is rejected, and every job keeps its last good definition. |
| `steps[].versions` | `same` or mapping | `run-job` | `same` gives each group of the started job the version of the group with the same id in this job; a mapping gives `<group of the started job>: <version text>`, placeholders allowed. Left out only when no group of the started job needs a version. The started job runs all the services of each of its groups. |
| `steps[].inputs` | mapping | `github-workflow`, `run-job` | Optional. The inputs of the workflow: at most 10 names (letters, digits, `_` and `-`), each value text of at most 1000 characters, once filled in. Placeholders work in the values. A value is data: it can never change the repository, the workflow or the ref. |
| `steps[].to` | string | `s3-action` (`get`, `put`), `s3-publish`, `git-checkout` | `get`: a workspace path. `git-checkout`: the workspace folder the repository's files land in. `put`: an S3 location (a folder needs a key ending in `/`). `s3-publish`: an S3 folder whose key ends with `/`; the whole bucket is refused. |
| `steps[].from` | string | `ecr-promote` | Required. The source repository name, such as `apps/{service}`. Placeholders work. Once filled in it must be a valid ECR repository name. |
| `steps[].from_region` | string | `ecr-promote` | The source repository's region. Default: the region of the service's `ecr_repository`. |
| `steps[].tag` | string | `ecr-promote` | An extra tag to put on the copied image, for a name that moves such as `stable`; it must not be a version (`{version}` is refused, and so is a tag equal to the run's version). It may move from another image (the log says from which digest); a repository with immutable tags refuses that. The version tag is never moved. |
| `steps[].from_account` | string | `s3-action` (`get`), `ecr-promote` | The account that reads. 12 digits in quotes, or a placeholder. Default: the environment's account. |
| `steps[].to_regions` | list | `ecr-promote` | Optional. 1 to 10 literal regions, such as `[us-west-2]`: no placeholders and no duplicates. The image is also copied into a repository of the same name in each of those regions of the environment's account. The region of the service's `ecr_repository` is always copied first; listing it again changes nothing. Each region must already have the repository (the plan fails otherwise), and the plan lists what will happen there. The version tag and the extra `tag` are locked in every region. Regions are copied one after another; a failure stops the leg, and the regions already copied keep their image. See [ecr-promote](#ecr-promote). |
| `steps[].scan` | mapping | `ecr-promote` | Optional. Gates the copy on the ECR scan findings (basic or enhanced scanning) of the exact source digest; for a multi-architecture list, the findings of every image in it. At least one of `fail_on` or `approve_on` is required. See [ecr-promote](#ecr-promote). |
| `steps[].scan.fail_on` | string | `ecr-promote` | `low`, `medium`, `high` or `critical`. Any finding of that severity or worse fails the leg before anything is copied. |
| `steps[].scan.approve_on` | string | `ecr-promote` | `low`, `medium`, `high` or `critical`, and below `fail_on`. Any finding of that severity or worse, but below `fail_on`, asks for an approval before the copy. Needs `approve`. |
| `steps[].scan.approve` | mapping | `ecr-promote` | Required with `approve_on`. Who may approve: `groups` (Yumdrake group names) and `users` (email addresses), the same shape as the `approve` field of other steps. It only narrows who may approve: an approver also needs the approve grant for the environment. The person who started the run never counts. |
| `steps[].scan.required` | integer | `ecr-promote` | Only with `approve`. How many distinct people must approve, 1 to 10. Default 1. When only `users` are named, it can't be more than the users named. |
| `steps[].scan.wait` | duration | `ecr-promote` | How long the leg waits for a scan that has not finished, from `1s` to `2h`, such as `30m`. Default `10m`. An image with no scan at all (scan on push off, no enhanced scanning) is waited for the same way. After that the image counts as unscanned. |
| `steps[].scan.allow_unscanned` | boolean | `ecr-promote` | `true` or `false` (default `false`), written out. An unscanned image fails unless this is `true`. Unscanned also covers a failed scan, an unsupported image, expired scan eligibility, unavailable findings and any other status ECR reports; those fail at once, without waiting. See [ecr-promote](#ecr-promote). |
| `steps[].scan.sources` | list | `ecr-promote` | Optional. `ecr`, `snyk` or both, the sources whose findings are judged: non-empty, known values, no duplicates, no placeholders. Default `[ecr]`, so an existing job is unchanged. Naming `snyk` without a Snyk connection (Admin, Snyk) is a plan error. Findings of every source go through the same gate, and the worst finding of any source decides. See [ecr-promote](#ecr-promote) and [Check images with Snyk](how-to/check-images-with-snyk.md). |
| `steps[].image` | string | `snyk-check` | Required. An ECR image URI, `<12 digits>.dkr.ecr.<region>.amazonaws.com/<repository>` (or `.amazonaws.com.cn`), followed by exactly one of `:<tag>` or `@sha256:<digest>`. Placeholders work, such as `{version}`. `repo` and `branch` are refused on this step, because Snyk's API does not say which commit a project was tested at. |
| `steps[].fail_on` | text | `snyk-check` | `low`, `medium`, `high` or `critical`. Any finding of that severity or worse fails the step. At least one of `fail_on` or `approve_on` is required. The same rules as `scan.fail_on` on `ecr-promote`. |
| `steps[].approve_on` | text | `snyk-check` | `low`, `medium`, `high` or `critical`, and below `fail_on`. Any finding of that severity or worse, but below `fail_on`, asks for an approval before the step passes. Needs `approve`. |
| `steps[].approve` | mapping | `snyk-check` | Required with `approve_on`. Who may approve: `groups` (Yumdrake group names) and/or `users` (email addresses), the same shape as `scan.approve` on `ecr-promote`. It only narrows who may approve: an approver also needs the approve grant for the run's environment. The person who started the run never counts. |
| `steps[].required` | integer | `snyk-check` | Only with `approve`. How many distinct people must approve, 1 to 10. Default 1. |
| `steps[].wait` | duration | `snyk-check` | How long the step waits for Snyk to test the image, from `1s` to `2h`, such as `30m`. Default `10m`. After that the image counts as unscanned. |
| `steps[].allow_unscanned` | boolean | `snyk-check` | `true` or `false` (default `false`), written out. An unscanned image fails unless this is `true`. See [snyk-check](#snyk-check). |
| `steps[].signed_by` | mapping | `ecr-promote` | Optional, off by default. Requires ECR's signing record of the exact source digest to be `COMPLETE` for `profile` before anything is copied. It is not a cryptographic check of the signature. See [ecr-promote](#ecr-promote). |
| `steps[].signed_by.profile` | string | `ecr-promote` | Required with `signed_by`. An AWS Signer signing profile ARN: `arn:aws:signer:<region>:<account>:/signing-profiles/<name>`, optionally followed by `/<version>`. The value is literal. |
| `steps[].signed_by.wait` | duration | `ecr-promote` | How long the leg waits while the signing is `IN_PROGRESS`, from `1s` to `2h`, such as `30m`. Default `10m`. After that the leg fails. |
| `steps[].to_account` | string | `s3-action` (`put`), `s3-publish` | The account that writes. As above. Changing another account has [a rule](#changing-another-account). |
| `steps[].target` | string | `s3-action` (`delete`) | Required. An S3 location whose key is not empty and has a written-out part. A key ending in `/` is a folder; any other key is exactly that object. |
| `steps[].account` | string | `s3-action` (`delete`) | The account that deletes. As above. |
| `steps[].max_objects` | integer | `s3-action` (`delete`) | 1 to 100000. Default 10000. More matches than this fail the plan. |
| `steps[].image` | string | `run-code` | Required. A tag or a `sha256:` digest; no tag means refused (`image "x" needs an explicit tag or digest`), and so does `latest` without a digest. The image needs `sh`, `tar` and `curl`, and `awk` and `mkfifo` when the step uses `secrets`. |
| `steps[].code` | string | `run-code` | Required. At most 16 KiB. Run with `sh -e`. Placeholders are never filled in. |
| `steps[].path` | string | `run-code` | A workspace path. The code runs in it, and is given the entries at or below it. Default: the root. |
| `steps[].keep` | list | `run-code` | Workspace paths, from the root, that the step leaves for later steps. Each must exist after the code. A kept path that is a link is refused; inside a kept folder, a link to a regular file in the same folder is kept as a copy, and a link that leaves the folder, dangles or points at a folder is refused (status 98). |
| `steps[].env` | mapping | `run-code` | Up to 64 names (`[A-Z_][A-Z0-9_]*`, not starting `YD_` or `AWS_`) to values of at most 4096 bytes. Placeholders work in the values. |
| `steps[].env` | mapping | `ssm-command` | Up to 20 names, with the same rules as `run-code` (`[A-Z_][A-Z0-9_]*`, not starting `YD_` or `AWS_`), to values of at most 4096 bytes. The command reads each as `$NAME`; the values are always data to the shell. Placeholders work in the values, and `env` is the only field of the step that may read `{steps.<step>.<name>}`. `{version}` in a value makes the group need a version. Never put a secret here. |
| `steps[].max_concurrency` | integer | `ssm-command` | 1 to 50, default 1: how many instances run the command at once. SSM starts no further instance after the first failure. |
| `steps[].secrets` | mapping | `run-code` | Up to 32 entries of environment variable name to secret name, for example `NPM_TOKEN: npm_token`. Names follow the rules of `env` names and may not also be in `env`; a value is a secret defined under **Admin, Secrets** (`[a-z][a-z0-9_]{0,62}`). Placeholders are not filled in on either side. The plan pins each secret's ARN; the code gets the value as the variable, and the value is masked as `***` in the run log. A value shorter than 4 characters is refused. A step may only use a secret that lives in the account its task runs in: Yumdrake's own account, or, with `run_in`, the environment's account (`secret "x" is in account 111111111111, but step "dump" runs in account 222222222222`). See [Manage secrets](how-to/manage-secrets.md). |
| `steps[].run_in` | text | `run-code`, `terragrunt-plan`, `terragrunt-apply`, `helm-diff`, `helm-upgrade`, `helm-rollback`, `helm-uninstall`, the eight k8s steps, `eks-nodegroup` and `eks-addon` | A [run location](#run-locations) name, written out (no placeholders). The task starts in that location of the environment's account instead of Yumdrake's own account. On `eks-nodegroup` and `eks-addon` nothing starts there: the location gives the region and the clusters Admin, Helm allows. Every account of an environment the job may run in must have the location: `step "dump" runs in "ai-use1", but account 222222222222 (environment "dev-02") has no run location "ai-use1"`. Not together with `cache: true`. |
| `steps[].cpu`, `steps[].memory` | integer | `run-code`, `terragrunt-plan`, `terragrunt-apply` | A Fargate size, memory in MiB. Default 2048 and 4096. |
| `steps[].from` | string | `helm-diff`, `helm-upgrade` | Required when the chart is a folder or `values` is set, refused when neither is. A workspace path, the folder a `git-checkout` step writes: the chart folder and the values files are read from it, at the same commit. |
| `steps[].from` | string | `k8s-job` with `manifest`, `k8s-apply` | Required on those, refused on the other k8s steps and on `k8s-job` with `from_cronjob`. A workspace path, the folder a `git-checkout` step writes: the Job manifest, or the manifests and the kustomization, are read from it. |
| `steps[].from` | string | `terragrunt-plan`, `terragrunt-apply` | Required. A workspace path: the folder a `git-checkout` step (or another step it needs) writes, exactly. The plan and the apply read the same files. |
| `steps[].path` | string | `terragrunt-plan`, `terragrunt-apply` | A folder inside `from`: relative, `/`-separated, with no empty, `.` or `..` part (the whole value `.` is `from` itself). Default `.`. Placeholders work and are filled in when the run is planned, so `live/{label}/vpc` serves each environment. |
| `steps[].all` | boolean | `terragrunt-plan`, `terragrunt-apply` | `true` plans or applies every unit below `path` in one run. Default `false`: `path` is one unit, a folder with a `terragrunt.hcl`. |
| `steps[].image` | string | `terragrunt-plan`, `terragrunt-apply` | Optional. One of the images in Admin, Terragrunt, written exactly as there (pinned by digest); default the Admin image. Any other value fails the plan check `image is allowed <step>`. See [Run Terragrunt from a job](how-to/run-terragrunt-from-a-job.md). |
| `steps[].expect` | text | `terragrunt-plan`, `helm-diff`, `k8s-apply` | Only `no-changes`: the step fails when the plan (on `helm-diff` and `k8s-apply`, the diff) adds, changes or destroys anything. Left out, a plan with changes succeeds. Another value is refused: `expect "x" is invalid: the only value is no-changes`. |
| `steps[].allow_destroy` | boolean | `terragrunt-apply` | Default `false`. A plan that destroys anything fails the leg before any approval is asked, unless this is `true`. |
| `steps[].outputs` | list | `terragrunt-apply` | The Terraform output names (`[a-z][a-z0-9_]*`) to give later steps as `{steps.<step>.<name>}`. Refused with `all: true`. An output the plan marks sensitive fails the leg before the approval. See [Outputs](#outputs). |
| `steps[].approve` | mapping | `terragrunt-apply` | Required. `groups` and/or `users`, the same shape as `approval.from`: who may approve the apply. Without it: `step "apply" uses terragrunt-apply, which needs approve: name the groups or users who approve its change`. |
| `steps[].cluster` | text | `helm-diff`, `helm-upgrade`, `helm-rollback`, `helm-uninstall`, the k8s steps, `eks-nodegroup` and `eks-addon` | Required. The EKS cluster name, written out (letters, digits, `_` and `-`, at most 100 characters). It must be a cluster that Admin, Helm allows for the run location of `run_in`. See [helm-diff](#helm-diff), [The k8s steps](#the-k8s-steps) and [eks-nodegroup](#eks-nodegroup). |
| `steps[].namespace` | text | `helm-diff`, `helm-upgrade`, `helm-rollback`, `helm-uninstall` and the k8s steps | Required. The namespace the release, or on a k8s step the objects, belong to. Placeholders work; once filled in it must be a DNS-1123 label (lowercase letters, digits and `-`, at most 63 characters) and not `default`: `namespace default is refused: name the namespace the release belongs to` (on a k8s step: `namespace default is refused: name the namespace the step works in`). A k8s step works in that namespace only. |
| `steps[].nodegroup` | text | `eks-nodegroup` | Required. The node group's name. Placeholders work; once filled in it matches `^[0-9A-Za-z][A-Za-z0-9_-]{0,62}$`. |
| `steps[].kubernetes_version` | text | `eks-nodegroup` with `do: update-version` | The Kubernetes version to move the node group to, in quotes, as `"1.30"`: `1.` and a number. An unquoted `1.30` is a number in YAML and is refused with a hint to quote it. With `do: update-version` at least one of `kubernetes_version` and `release_version` is needed. It may not be above the cluster's version, nor below the node group's. An `update-version` with only `kubernetes_version` equal to the node group's version is already in place and changes nothing; to move to a newer AMI on the same Kubernetes version, give `release_version`. |
| `steps[].release_version` | text | `eks-nodegroup` with `do: update-version` | The AMI release version, such as `1.30.4-20241109` (or `1.26.2-360b7a38` for Bottlerocket). |
| `steps[].addon` | text | `eks-addon` | Required. The add-on's name, such as `vpc-cni`. Placeholders work; once filled in it is lowercase letters, digits, `_`, `.` and `-`, at most 100 characters. |
| `steps[].version` on `eks-addon` | text | `eks-addon` | Required. The exact add-on version, such as `v1.18.3-eksbuild.1`, at most 128 characters once filled in. `latest` is refused. |
| `steps[].resolve_conflicts` | text | `eks-addon` | `none` (default), `preserve` or `overwrite`: what EKS does with settings of the add-on that were changed outside the add-on's own configuration. `overwrite` needs `allow_overwrite: true`. |
| `steps[].allow_overwrite` | boolean | `eks-addon` | Only `true`, written out. Required with `resolve_conflicts: overwrite` and refused without it. |
| `steps[].release` | text | `helm-diff`, `helm-upgrade`, `helm-rollback`, `helm-uninstall` | Required. The Helm release name. Placeholders work; once filled in it is lowercase letters, digits and `-`, starting and ending with a letter or digit, at most 53 characters. |
| `steps[].chart` | text | `helm-diff`, `helm-upgrade` | Required on those two, refused on `helm-rollback` and `helm-uninstall`. Written out, in one of three forms: an `oci://` reference with no tag and no digest (`oci://registry.example.com/charts/web`, with `version`); a chart name, with `repo` and `version`; or a folder inside `from`, with no `repo` and no `version`. See [helm-diff](#helm-diff). |
| `steps[].repo` | text | `helm-diff`, `helm-upgrade` | An `https://` URL without user information, query or fragment, at most 512 characters. Only with a chart name: refused with an `oci://` chart or with no `chart`. Yumdrake uses the private repository of Admin, Helm whose URL is this one (a trailing `/` is ignored), or none: a public repository needs no login. |
| `steps[].version` | text | `helm-diff`, `helm-upgrade` | Required for an `oci://` or repository chart, refused for a folder. An exact chart version such as `1.4.2` (SemVer, an optional `v`, written out). Ranges, wildcards and `latest` are refused: `version "x" is not an exact chart version: pin one (for example 1.4.2); ranges and latest are refused`. |
| `steps[].values` | list | `helm-diff`, `helm-upgrade` | Up to 20 values files, each a path inside `from` (the rules of `path`), written out. Needs `from`. The files are read by the task and never shown. |
| `steps[].set` | mapping | `helm-diff`, `helm-upgrade` | Up to 50 Helm `--set` entries: a key of letters, digits, `_`, `.`, `-`, `[` and `]` (at most 253 characters), and a text value that may hold placeholders. The keys are written out; the run page shows the keys, never the values. |
| `steps[].revision` | integer | `helm-rollback` | A whole number from 1 to 2147483647: the revision to roll back to. Left out, the previous revision. |
| `steps[].manifest` | text | `k8s-job` | One of `manifest` and `from_cronjob` is required. A `.yaml` or `.yml` file inside `from`, written out (no placeholders), holding exactly one `batch/v1` Job. Every container and init container needs requests and limits for `cpu` and `memory`, and the Job must not name another namespace. See [The k8s steps](#the-k8s-steps). |
| `steps[].from_cronjob` | text | `k8s-job` | The other way to name the Job: the name of a CronJob of `namespace`, whose Job template runs once. Placeholders work; once filled in it is a DNS subdomain (lowercase letters, digits, `-` and `.`). Not together with `manifest` or `from`. |
| `steps[].workload` | text | `k8s-restart`, `k8s-scale` | Required. `<kind>/<name>` with the kind in lower case: `deployment`, `statefulset` or `daemonset` on `k8s-restart`; `deployment`, `statefulset` or `hpa` on `k8s-scale`. The name takes placeholders and is a DNS subdomain once filled in. |
| `steps[].workloads` | list | `k8s-wait` | Required. 1 to 20 items of `<kind>/<name>`. Kinds `deployment`, `statefulset` and `daemonset`; with `condition` also `job` and `pod`. |
| `steps[].condition` | text | `k8s-wait` | A condition name such as `Available`, `Ready` or `Complete` (`^[A-Z][A-Za-z0-9]{0,62}$`), as `kubectl wait --for=condition=<name>`. Left out, a workload is waited for until its rollout is complete and its replicas are ready. |
| `steps[].replicas` | integer | `k8s-scale` | Required with a `deployment/` or `statefulset/` workload, refused with `hpa/`. A whole number from 0 to 1000. |
| `steps[].min`, `steps[].max` | integer | `k8s-scale` | Only with an `hpa/` workload, where at least one is required (and `replicas` is refused): whole numbers from 1 to 1000, `min` at most `max` when both are given. The one left out keeps the HPA's value. Refused with `deployment/` and `statefulset/`. |
| `steps[].selector` | text | `k8s-shutdown`, `k8s-resume` | Optional. Written out, and equality-based only: 1 to 10 comma-separated `key=value`, `key==value` or `key!=value` items. A key is an optional DNS-subdomain prefix, a `/` and a name (letters, digits, `-`, `_` and `.`, at most 63 characters, starting and ending with a letter or digit); a value is empty or follows the name rule. Left out, the step covers the whole namespace. Set-based selectors (`in`, `notin`, a bare key) are refused. |
| `steps[].manifests` | text | `k8s-apply` | A file or a folder inside `from`, written out, or `.` for `from` itself (the default). A folder is read for the `.yaml` and `.yml` files directly in it, in the order of their names, or as a kustomization when it holds `kustomization.yaml`, `kustomization.yml` or `Kustomization`. |
| `steps[].kustomize` | boolean | `k8s-apply` | Default `false`. `true` renders `manifests` with Kustomize; a folder with a kustomization file is rendered the same way without it. `true` on a file, or on a folder without a kustomization file, ends the task with exit status 19. |
| `steps[].allow_prune` | boolean | `k8s-apply` | Default `false`. `true` lets the apply delete the objects it applied earlier that the manifests no longer hold, and only those: objects with the label `yumdrake.io/apply-set` of this step. Without it nothing is deleted. |
| `steps[].cronjob` | text | `k8s-cronjob` | Required. The CronJob's name, placeholders allowed, a DNS subdomain once filled in. |
| `steps[].do` on `k8s-cronjob` | string | `k8s-cronjob` | Required. `suspend`, `resume` or `trigger`. `trigger` creates a Job from the CronJob. |
| `steps[].wait` on `k8s-cronjob` | boolean | `k8s-cronjob` | Only with `do: trigger`; default `false`. `true` waits for the created Job to end (within `timeout`) and fails the step when it fails. Refused with `suspend` and `resume`. |
| `steps[].retries_on_interruption` | integer | `run-code` | 0 to 5. How many times to start the task again when Spot takes it. Default 2. Only a task on the `FARGATE_SPOT` capacity provider can be taken by Spot, so this counts only there (a run location uses `FARGATE` unless it says otherwise). |
| `steps[].cache` | boolean | `run-code` | `true` reuses the kept paths when everything the code can see is the same. Not allowed together with `outputs`: a reused build runs no code, so it has no outputs (`outputs cannot be used together with cache: true`). Not allowed together with `run_in`: a reused result would skip work that exists for its side effect (`run_in cannot be used together with cache: true: a reused build starts no task, so there is nowhere to run it`). |
| `steps[].outputs` | list | `run-code` | 1 to 20 output names (`[a-z][a-z0-9_]*`, at most 32 characters). The code appends `name=value` lines to the file named by `$YUMDRAKE_OUTPUTS`; later steps of the same group read them as `{steps.<step>.<name>}`. See [Outputs](#outputs). |
| `steps[].delete` | boolean | `s3-publish` | Default `true`: remove live files the folder lacks. |
| `steps[].last` | list | `s3-publish` | Glob patterns of files uploaded after the others. Default `["*.html"]`; `[]` means no file goes last. At most 100. |
| `steps[].cache_control` | list | `s3-publish` | Items with `match` (a glob) and `value` (a header value of at most 256 characters). The first rule that matches a file sets its `Cache-Control`. |
| `steps[].allow_shrink` | boolean | `s3-publish` | `true` allows publishing fewer than half the files that are live. Default `false`. |
| `steps[].replace_all` | boolean | `s3-publish` | `true` uploads every file of the folder, even one whose live copy has the same content and headers; the plan says `replace_all: all N files will be uploaded`. Files the folder lacks are still removed when `delete` is true, and every overwritten object is saved first, so a restore works as usual. Default `false`: only new and changed files are uploaded. |
| `steps[].distribution` | string | `cf-invalidation`, `cf-origin` | `cf-origin`: required. `cf-invalidation`: exactly one of `distribution` and `distributions`. `arn:aws:cloudfront::<account>:distribution/<id>`. Placeholders work. The account in it decides which connection is used. |
| `steps[].distributions` | list | `cf-invalidation` | Instead of `distribution`, to invalidate several distributions in one step: 1 to 100 ARNs, no duplicates (checked again once placeholders are filled in). Placeholders work in each. The account in each ARN decides which connection is used for it, and cannot depend on an input or on the run. `cf-origin` takes only `distribution`. |
| `steps[].behaviour` | string | `cf-origin` | Required. `default` for the default cache behaviour, otherwise the exact path pattern of an existing behaviour (for example `/app/*`). Placeholders work. |
| `steps[].origin` | string | `cf-origin` | Required. The id of an origin, or of an origin group, the distribution already has (CloudFront accepts either as the target of a behaviour). Placeholders work. |
| `steps[].zone` | string | `route53-record` | Required. A hosted zone id, such as `Z0123456789ABCDEFGHIJ`; not the zone name, because one name can be a public and a private zone. Placeholders work. |
| `steps[].zone_account` | string | `route53-record` | Optional. The account of the zone: 12 digits in quotes, or a placeholder, never `{run}` and never from an input. Default: the environment's account. A zone in another account is a change to that account, with [the same rule](#changing-another-account) as `cf-origin`. |
| `steps[].record` | string | `route53-record` | Required. A full DNS name, 1 to 253 characters, with or without the trailing dot. Placeholders work. A wildcard (`*.example.com`) is refused. |
| `steps[].type` | string | `route53-record` | `A` (default), `AAAA` or `CNAME`. |
| `steps[].weights` | mapping | `route53-record` | Exactly one of `weights` and `alias_target`. The set identifiers of a weighted record (1 to 10, written out, 1 to 128 characters each) mapped to a weight from 0 to 255 (or a placeholder that fills to one). Set identifiers the step does not name keep their weight. |
| `steps[].alias_target` | mapping | `route53-record` | Exactly one of `weights` and `alias_target`; only with `type` `A` or `AAAA`. Has `name` (required, a DNS name, placeholders allowed), `zone` (required, the hosted zone id of the target, as AWS publishes it for the load balancer or distribution) and `evaluate_target_health` (optional `true` or `false`; left out keeps what the record has). Named `alias_target`, not `alias`, which is a field of `lambda-deploy`. |
| `steps[].paths` | list | `cf-invalidation` | Paths starting with `/` (or a placeholder). At most 100. Default `["/*"]`. With `distributions`, the same paths are invalidated on each distribution. |
| `steps[].url` | string | `verify` | An `http://` or `https://` address (placeholders work). The step asks it on every look. Not together with `health`: `a verify step takes health or url, not both`. |
| `steps[].health` | boolean | `verify` | `true` checks the service's `health` block (address, status and text) instead of the ECS service, and nothing else. The step runs only for services that have the block in the run's environment; a group none of whose services has it in any environment the job may run in is refused (`step "x" uses verify with health, but no service of group "g" has a health block in an environment the job may run in`). `false` is the same as leaving it out. Cannot come from a `{param.x}` of a steps file. |
| `steps[].expect_status` | integer | `verify` | 100 to 599. Default 200. Needs `url` or `health`. With `health` a value here wins over the block's. |
| `steps[].expect_text` | string | `verify` | At most 1024 bytes that the first 1 MiB of the answer must hold. Needs `url` or `health`. With `health` a value here wins over the block's. |
| `steps[].connection` | string | `terraducktel-apply`, `terraducktel-plan`, `terraducktel-drift` | Required. The name of a TerraDuckTel connection (Admin, TerraDuckTel), written out: no placeholders. A lower-case letter or digit, then lower-case letters, digits or hyphens, at most 63 characters in all. |
| `steps[].workspace` | text or mapping | The three TerraDuckTel steps | Required. The workspace's name, or a mapping with only `tags` (1 to 32 tags), such as `{tags: {team: payments, env: "{env}"}}`. Exactly one workspace the connection's key can see must match. Placeholders work in the name and in the tag values. A tag key is lower-cased (`Team` and `team` are one tag), matches `^[a-z0-9][a-z0-9._-]*[a-z0-9]$` (it starts and ends with a letter or digit, so a single character is refused) and is at most 64 characters; a tag value is at most 255 characters, and `""` matches any value. |
| `steps[].branch` | string | `terraducktel-apply`, `terraducktel-plan` | Optional. The branch the TerraDuckTel run uses. Placeholders work. |
| `steps[].variables` | mapping | `terraducktel-apply`, `terraducktel-plan` | Optional. Up to 50 Terraform variables that are not secret. A name is a letter or `_`, then letters, digits or `_`, at most 128 characters. A value is text of at most 4096 characters; placeholders work in it. A name may not also be in `secret_variables`. |
| `steps[].secret_variables` | mapping | `terraducktel-apply`, `terraducktel-plan` | Optional. Up to 50 entries: a Terraform variable name (the rules of `variables`) to the name of a secret defined under **Admin, Secrets**, written out: no placeholders. A secret name is lower-case letters, digits and underscores, starting with a letter, at most 63 characters (`^[a-z][a-z0-9_]{0,62}$`). A name may not also be in `variables`. Read from Secrets Manager when the run is created, sent to TerraDuckTel as a secret and never logged. See [Security](../security.md#terraducktel-connections). |
| `steps[].allow_destroy` | boolean | `terraducktel-apply` | Default `false`. `false`: a plan that would destroy anything is rejected in TerraDuckTel and the step fails. `true`: destroys are allowed. |
| `steps[].approve` | mapping | `terraducktel-apply` | Required on `terraducktel-apply`, and refused on the other two. Who may approve between the plan and the apply: `groups` (Yumdrake group names) and/or `users` (email addresses), at least one entry, no placeholders. It only narrows who may approve: an approver also needs the approve grant for the run's environment. The person who started the run never counts, administrators included. |
| `steps[].expect` | text | `terraducktel-plan` | Optional. `no-changes`: the step fails on any change in the plan, which makes it a drift gate. Left out, any plan passes. |
| `steps[].fail_on` | text | `terraducktel-drift` | Optional. `drifted`: the step fails when the latest drift report shows drift. Left out, the step succeeds whatever the report shows; a workspace with no drift report yet always fails the step. |
| `steps[].max_age` | duration | `terraducktel-drift` | Optional. A duration greater than zero, such as `24h`. The latest drift report must be no older than this, and must have a detection time, or the step fails. Left out, the age is not checked. |

A bare name in `needs`, as in `needs: [config-backends]`, means `scope: step`.

`timeout` is how long the step waits for one service: for the rollout of `ecs-deploy` and `ecs-restart`, for the tasks to stop in `ecs-shutdown`, for the service to be steady in `ecs-resume`, and for the service to be healthy in `verify`. Without it the runner's `YUMDRAKE_ROLLOUT_TIMEOUT` (15 minutes) applies; see [Configuration](configuration.md#runner).

What each action does:

| Action | Does | Needs a version |
| --- | --- | --- |
| `copy-config` | Writes the service's config files to their S3 destinations. | Yes |
| `ecs-deploy` | Registers a task definition revision with the new image and updates the service. Every container whose image comes from the service's `ecr_repository` gets the new image, pinned by digest; containers from other repositories are untouched. It fails with `no container uses the service's repository` when none matches. The service's deployment configuration (strategy, bake time, lifecycle hooks, circuit breaker, alarms) is never changed. The leg follows ECS's verdict: with the circuit breaker and rollback it fails when ECS rolls back, and with blue/green, linear or canary it waits for ECS's service deployment. The optional `strategy` field asserts the service's strategy; see [Deploy an ECS service blue/green](how-to/deploy-an-ecs-service-blue-green.md). | Yes |
| `ecs-restart` | Forces a new deployment of the service's current task definition and waits for it. A service with desired count 0 succeeds with nothing to do. | No |
| `verify` | Changes nothing. Waits until the service has been healthy for `stable_for`: ACTIVE, desired count above 0, running count equal to desired count, one COMPLETED deployment, no task stopped since the step began, and healthy load balancer targets when the service has a load balancer. Fails at `timeout`, and at once on a service whose desired count is 0 or when a task crashes while it looks and that is at least the third crash of the service's current deployment. With `health: true` it asks only the address of the service's `health` block, with the same checks as a `url`. With a `url` it also (or, for a service without ECS fields, only) asks that address from the runner on every look: the answer must have the expected status and text. Loopback, link-local, unspecified and multicast addresses and the metadata ranges are refused (`the URL resolves to an address verify may not call`), and so is anything the operator's `YUMDRAKE_VERIFY_URL_DENY` or `YUMDRAKE_VERIFY_URL_ALLOW` excludes (`the URL is not allowed by the runner's settings`). | No |
| `ecs-shutdown` | Records the task count (and the auto scaling minimum, maximum and suspensions) in the ECS service tag `yumdrake:resume` before changing anything, lowers and suspends auto scaling when the service has it, sets the desired count to 0 and waits for the tasks to stop. A service already at 0 with nothing recorded succeeds and nothing is changed. | No |
| `ecs-resume` | Starts the recorded number of tasks. Without a record, a service that already runs is left as it is, a stopped one gets the step's `count`, and with no `count` the step fails with `nothing recorded how many tasks this service had, and the step has no count`. Puts auto scaling back first, then the count, waits until the service is steady, then removes the tag. | No |
| `ecs-scale` | Sets the service's desired count and, when given, the min and max of its auto scaling (the Application Auto Scaling target `ecs:service:DesiredCount`). It widens the bounds first (a lower `min`, a higher `max`, where the new value is wider), then sets the count, then tightens the bounds to the wanted ones, so the count is never outside the bounds auto scaling holds. Waits until the service is steady at the count (the wait `ecs-resume` uses). A service already at the wanted numbers succeeds and nothing is changed. The plan fails with `service "x" has no auto scaling, so min and max cannot be set`, with `desired 12 is outside the auto scaling range 2 to 10` (min <= desired <= max must hold after the step; with some fields left out, against the service's present values) and with `service "x" was stopped by ecs-shutdown; use ecs-resume to start it`. | No |
| `log-check` | Changes nothing. Watches the service's CloudWatch log from the moment the leg starts until `watch` has passed, reading about every 15 seconds, and counts the events that match `pattern`. It fails as soon as the count is above `max` (`<n> log lines matched "<pattern>" in <group>, more than the <max> allowed`) and succeeds when `watch` passes with the count within `max`. The log groups are the `logs` block of the service's environment or, without it, the `awslogs` groups of the containers of the service's current task definition, read when the leg starts; with several groups the count is the total. A service with neither gets no leg; a group where no service has either is a job problem, and a leg that finds no group fails (`no log group to watch`). Events are counted once however the reads overlap, and the last read begins after `watch` has ended. A read that gets no answer or is throttled is repeated; reads that fail for more than 2 minutes in a row fail the leg, so the step never reports success without having read. The run log shows the first 5 matching lines, each cut to 300 characters, and the count; these lines are shown to everyone who can see the run. The last read begins a minute after `watch` ends, so the step ends about a minute after `watch`; an event that CloudWatch shows later than that is not seen. A read error that waiting cannot cure (an invalid pattern, access denied, a log group that does not exist) fails the leg at once with the error code; only throttling, server trouble and connection errors are repeated. The `logs:FilterLogEvents` permission covers log groups of the account in its configured region only: a container whose `awslogs-region` names another region cannot be read. A cancel stops the watch; `when` works, `retry` and `timeout` are refused (`watch` is its length, and a second window would hide a failure). No lock, not restorable. | No |
| `ecs-run-task` | Runs the service's code once with another command (usually a database migration before a deploy) and waits for it to exit. The task definition is the service's current revision, pinned by the plan; in a group with a version, a new revision with that version's image is registered first, by the rule `ecs-deploy` uses, so the migration runs the new code before the deploy. The task gets the service's cluster, network configuration, placement constraints and strategy, launch type or capacity provider strategy and platform version, `command` as the container's command, and tags naming the run and the leg. With `entrypoint`, the step always registers a one-off revision of the task definition first (the current revision, with the version's image when the group has a version, and the entrypoint of the chosen container replaced), because ECS cannot override an entrypoint when it starts a task; the service is never pointed at that revision, and the step deregisters it after the task has ended, whatever the result. The one exception is a leg that ends unknown before any task is known: a takeover may still have to start or find the task, so the revision is kept. A failed deregistration is logged and does not change the leg's result. The plan says `a one-off task definition revision is registered for this task`. Succeeds when the container exits with 0, the task was stopped only by its own containers exiting or by this step, and no other essential container of the task ended in a way a stop signal does not explain (exit codes 143 and 137 are what a stop leaves and are ignored, except 137 with an out-of-memory reason; any other non-zero code fails the step); otherwise fails with `container "app" exited with code 3` (or `essential container "proxy" exited with code 1` when a sidecar crashed and ECS stopped the task, or the stop reason when the container never ran, or when something else stopped the task, such as a Spot interruption, whatever the exit code was) and shows the last 50 lines of the container's log when it uses the `awslogs` driver with an `awslogs-stream-prefix` (from `awslogs-region` when it is set). A named `container` that is not essential does not stop the task when it exits: the step judges it as soon as it has an exit code and then stops the task. A task is never started twice: a start that got no answer, or a runner that died while waiting, looks for the leg's task and follows it. A cancel or the `timeout` (default: the runner's rollout timeout) stops the task; a task that something is already stopping is not stopped again, and its own stop decides the result (a stop this step made, also by an earlier attempt before a takeover, is recognised by its reason). One limit remains: a host shutdown that sets no stop code sends the command SIGTERM and can look like a clean exit when the command exits 0 on SIGTERM, so a migration command should not exit 0 on SIGTERM. Likewise, a sidecar that crashes with 143 or 137 on its own and takes down a task whose main container then exits 0 on the stop signal is counted as success; and a sidecar that exits with another non-zero code when it is told to stop fails the step, so make such sidecars exit 0 or mark them not essential. The plan fails with `task definition "x" has more than one essential container; name one with container` for a service whose deployment controller it cannot copy, and for a service that configures volumes at launch (`service "x" configures volumes at launch, which ecs-run-task cannot copy`). A service that uses Service Connect is not refused; the plan and the log say `the task does not join Service Connect; it cannot reach other services by their Service Connect names`. The timeout counts from the start of the task (when ECS answered the request to start it, or when ECS created a task a takeover found), also after a takeover. | No (uses the version when the group has one) |
| `ec2-action` | `do: stop`, `start` or `reboot` on the EC2 instances that the service's `ec2` block selects by tag (all tags must match; at most 50 instances; an instance in an Auto Scaling group fails the plan; `reboot` needs running instances). Acts only on the instances the plan listed and fails with `the instances changed since planning: <n> found, <m> planned` otherwise. A reboot whose call got no answer ends unknown and is never repeated. | No |
| `ssm-command` | Runs `command` as root in the shell on the EC2 instances that the service's `ec2` block selects by tag, through AWS Systems Manager, with `env` set as variables. The instances are pinned by the plan (all must be Linux and managed by Systems Manager); the run sends one command to exactly those ids, at most `max_concurrency` at a time, and waits until every instance has run it successfully. A command whose send got no answer ends unknown and is never sent again. Its output goes to the run log. See [ssm-command](#ssm-command). | Only if `env` writes `{version}` |
| `asg-action` | `do: stop` records min, max and desired in the tag `yumdrake:resume` of the group and sets min and desired to 0; `start` puts them back and removes the tag (nothing recorded: a group with instances is left alone, an empty one takes `count`, otherwise the step fails); `set` applies the given `min`, `max` and `desired`; `refresh` starts an instance refresh and waits for `Successful`. At most 20 groups; acts only on the groups the plan listed. | No |
| `events-rule` | `do: disable` tags each enabled rule that the service's `events` block selects (on its bus, all tags matching, not managed by an AWS service) with `yumdrake:resume` and switches it off; a rule that is already off is left alone and gets no tag. `enable` switches on only the rules that carry the tag and then removes it; a disabled rule without it stays off. At most 50 rules; acts only on the rules the plan listed and fails with `the rules changed since planning: <n> found, <m> planned` otherwise. Nothing to wait for. | No |
| `rds-action` | `do: stop`, `start`, `reboot` or `snapshot` on the RDS databases that the service's `rds` block selects by tag: standalone DB instances and DB clusters whose tags hold every tag (all of them; at most 10 databases per leg; instances and clusters in `deleting` are ignored). Members of a cluster are handled through the cluster. `stop` and `start` leave alone databases already in the state they want, and `snapshot` creates one snapshot per database, named `yumdrake-<run id>-<database identifier>`. The plan lists each database and fails before anything changes when a database cannot be acted on; the step acts only on the databases the plan listed and fails with `the databases changed since planning: <n> found, <m> planned` otherwise. A `stop` or `start` waits for a database that is busy and calls nothing meanwhile; a reboot whose call got no answer is never repeated. Fields: `do`, `group`, `needs`, `max_parallel`, `when`, `timeout` and `allow_failure`. `retry` is refused. At most one `do: snapshot` step per group in a job. | No |
| `lambda-deploy` | Puts a package on the function of the service's `lambda` block (on each function of a `functions` list: every function is updated and publishes a version before any alias moves; when one alias move fails, the moves already made are put back): an S3 zip, a workspace folder or `.zip` file, or an ECR image by digest. Then it publishes a version whose description is `yumdrake run <run> leg <leg>, <version or "no version">`, and with `alias` it points the alias at that version, only if the alias still points at the version the plan saw and has not changed since it was read (AWS refuses the move otherwise and the step says the alias was changed). An alias that splits traffic between two versions is refused in the plan, when the step runs and in restore: `alias "x" of function "y" splits traffic between versions; lambda-deploy cannot move it`. Without `alias` a version is published, no alias is moved and the step cannot be restored. The plan fails for the wrong kind of package: `function "x" is deployed from a container image, but the step gives a zip` and `function "x" is deployed from a zip, but the step gives a container image`. A workspace entry that is a file must end in `.zip`: `from "src/handler.js" is a file, not a folder or a .zip`. A package sent directly may be at most 50 MB: `the package is <n> MB; a package sent directly may be at most 50 MB. Put it in S3 and use an s3:// from`. A folder is zipped with sorted names, a fixed time and fixed modes; the workspace does not keep file modes, so only a top-level `bootstrap` is made executable (when other files must be executable, build a `.zip` in `run-code` and deploy that). A function that already holds the package is not updated again. After the update the function must hold the planned package (the same image digest); an S3 object in a bucket without versioning is checked by its ETag again right before the update. A function whose earlier update ended Failed can be deployed to: a good package recovers it. Every change is one call to AWS that the SDK never repeats; after an unanswered call the leg reads the function and goes on, it never sends a different package and never publishes two versions. A package AWS rejects (for example `InvalidZipFileException`) fails the step. A cancel stops the step before the next change and says what was done (`the function's code was updated; no version was published and the alias was not moved`). | Only if a field writes `{version}`, or for the image form |
| `github-workflow` | Starts a GitHub Actions workflow with `inputs` and waits for its run to finish, at most `timeout` (default 30 minutes, at most 6 hours). Passes only when the run's conclusion is `success`: `failure`, `cancelled`, `skipped`, `timed_out`, `neutral` and every other conclusion fail the step. See [github-workflow](#github-workflow). | Only if a field writes `{version}` |
| `run-job` | Starts another job of the repository in the same environment and waits for it. Planned, approved and locked together with this run. See [run-job](#run-job). | No (its jobs decide) |
| `approval` | Pauses the run until the people named in `from` approve it, or rejects it, or the request expires. Holds the run's locks while it waits. Gives no outputs. See [approval](#approval). | No |
| `lambda-alias` | Points an existing alias at the version `to` names, on every function of the service or on the ones `functions` names. A function whose alias already points at that version alone is left as it is, and no approval is asked for when every function is. Otherwise each alias moves only while it still points where the plan saw it (AWS refuses the move otherwise and the step says the alias was changed). It may reset a split alias to one version; that is how a stuck canary is rolled back. With several functions, a failed move puts the moves already made back. Takes a lock per function. | No |
| `lambda-shift` | Moves an alias's traffic from its version to the `to` version in the `steps` percentages, waiting `interval` at each one but the last, and checks the new version's metrics during each interval with `check`. Needs the alias on one version at the start. On a failed check, a CloudWatch alarm, a cancel or a `timeout`, every function's alias goes back to 100% on the old version, and the step fails (a cancel ends `cancelled`). When every percentage passes, the alias is on the new version alone. Takes a lock per function. Counted as a change. See [Shift Lambda traffic gradually](how-to/shift-lambda-traffic-gradually.md). | No |
| `lambda-check` | Changes nothing. Reads the CloudWatch metrics of each function, for `qualifier` (or the whole function) over `window`, and the alarms, and fails when a condition does not hold. With `wait: true` it keeps checking until the conditions hold or `timeout` ends. Takes no lock and is not restorable. | No |
| `lambda-invoke` | Calls the function (`qualifier` if given; on a service with several functions, the one `function` names) with `payload` and waits for the answer, at most `timeout` (default 1 minute, at most 15). Fails on a function error (status 200 with a `FunctionError`), on a status other than 200 and when `expect_text` is missing from the first 1 MiB of the answer. The SDK never sends the call again, so a function runs at most once per step. A call that got no answer ends unknown and is never repeated. The log shows the first 2000 characters of the answer and the tail of the function's log. | No |
| `terraducktel-apply` | Creates an apply run in TerraDuckTel for one workspace, waits for its plan, applies it after an approval in Yumdrake, and waits until it is applied. See [terraducktel-apply](#terraducktel-apply). | Only if a field writes `{version}` |
| `terraducktel-plan` | Creates a plan-only run in TerraDuckTel and waits for its plan. Passes unless `expect: no-changes` finds a change. See [terraducktel-plan](#terraducktel-plan). | Only if a field writes `{version}` |
| `terraducktel-drift` | Reads the latest drift report of a workspace. Starts no run. Fails on drift with `fail_on: drifted`, or on a report older than `max_age`. See [terraducktel-drift](#terraducktel-drift). | No |
| `snyk-check` | Checks an ECR image against the vulnerabilities Snyk found in it, waits for Snyk to test it, and fails or asks for an approval on its findings. Copies and changes nothing. See [snyk-check](#snyk-check). | Only if a field writes `{version}` |
| `http-request` | Sends one HTTP request (`method`, `url`, `headers`, `secrets`, `body`) to another system and judges the answer: it fails when the status is not `expect_status` (default 200) or `expect_text` is missing from the first 1 MiB of the answer. Counted as a change, never restored, never sent twice. A request that got no answer ends unknown. See [http-request](#http-request). | Only if a field writes `{version}` |
| `s3-action` | `get` copies S3 objects (or a folder) into the run's workspace; `put` copies a workspace file or folder to S3 and never deletes; `delete` removes the objects of `target`. `get` fails with `the object changed since planning` when an object is not the one the plan saw; `delete` fails with `the objects under <target> changed since planning: <n> found, <m> planned` and deletes nothing. | Only if a field writes `{version}` |
| `ecr-promote` | Copies the version's image, by digest, from the source repository `from` into the service's `ecr_repository` in the run's environment, so a later `ecs-deploy` deploys exactly that image. See [ecr-promote](#ecr-promote). | Yes |
| `git-checkout` | Puts the files of a GitHub repository, at the commit its `ref` names, in the run's workspace folder `to`. See [git-checkout](#git-checkout). | Only if a field writes `{version}` |
| `run-code` | Runs `code` in a one-off Fargate task in Yumdrake's own account, or with `run_in` in a [run location](#run-locations) of the environment's account, with the workspace entries it may read, and keeps the `keep` paths in the workspace. Exit statuses 96 to 99 are Yumdrake's (see [Troubleshooting](troubleshooting.md)). With `run_in` the plan shows the account, the location and its region, and the check `run location is usable <step>` describes the cluster with the account's deployment role and fails with the AWS error when the role cannot see it. | Only if a field writes `{version}` |
| `s3-publish` | Makes the S3 folder `to` hold exactly the files of the workspace folder `from`. Saves what it will overwrite or delete first, uploads new and changed files, or every file with `replace_all: true` (those matching `last` after the others), removes the live files the folder lacks when `delete` is true. Refuses an empty folder, a folder with fewer than half the live files unless `allow_shrink` is true, more than 100000 live objects, and a whole bucket. | Only if a field writes `{version}` |
| `terragrunt-plan` | Runs Terragrunt's plan for one unit (every unit below `path` with `all: true`) in a one-off Fargate task of a run location (`run_in`) of the environment's account, and shows per unit what would be added, changed and destroyed, by address. Its plan checks are `terragrunt is configured <step>`, `image is allowed <step>`, `run location is allowed <step>` (in Admin, Terragrunt and in the run's inventory) and the `run location is usable <step>` check of `run-code`. With `expect: no-changes` any change fails the leg. See [terragrunt-plan](#terragrunt-plan). | No |
| `terragrunt-apply` | Runs the same plan, then waits for the approval of `approve`, then applies exactly the saved plan in a second task, and gives the `outputs` it lists. It refuses a plan that destroys anything unless `allow_destroy: true`, and ends succeeded without asking for an approval when nothing changes. A plan that is stale when applied fails; nothing is planned again. See [terragrunt-apply](#terragrunt-apply). | No |
| `helm-diff` | Renders the release's change with `helm diff upgrade` (or `helm diff rollback` for a rollback) in a one-off Fargate task of a run location (`run_in`) of the environment's account, and shows per resource what would be added, changed and removed: kind, namespace and name, never a value or a manifest. With `expect: no-changes` any change fails the leg. Changes nothing. See [helm-diff](#helm-diff). | No |
| `helm-upgrade` | Runs the same diff, then waits for the approval of `approve` when one is set and the diff changes something, then runs `helm upgrade --install --atomic --wait` in a second task. It ends succeeded at once, with nothing asked, when nothing changes. It refuses to upgrade a release, chart or render that moved after the diff. See [helm-upgrade](#helm-upgrade). | No |
| `helm-rollback` | Diffs the rollback to `revision` (the previous revision when it is left out), waits for `approve` when one is set, then rolls back, unless the release moved in between. See [helm-rollback](#helm-rollback). | No |
| `helm-uninstall` | Lists the resources of the release, waits for the approval of `approve` (required), then uninstalls the release. A release that is not installed ends succeeded at once, with nothing asked. See [helm-uninstall](#helm-uninstall). | No |
| `k8s-job` | Runs one Job from `manifest` (a file of `from`) or from the CronJob `from_cronjob`, in a one-off task of a run location (`run_in`), and waits for it to end. The Job gets a name of its own for the run, a one-hour `ttlSecondsAfterFinished` and Yumdrake's labels. A failed or timed-out Job's last 50 log lines are printed to the log. Cancelling, or a timeout, deletes the Job. See [k8s-job](how-to/run-kubernetes-steps-from-a-job.md#k8s-job). | No |
| `k8s-restart` | Runs `kubectl rollout restart` on a deployment, statefulset or daemonset and waits for the rollout. See [k8s-restart](how-to/run-kubernetes-steps-from-a-job.md#k8s-restart). | No |
| `k8s-scale` | Sets the replicas of a deployment or statefulset, or the min and max of an HPA. For a deployment or statefulset it waits for the rollout to be ready; an `hpa/` change ends once patched. Gives the previous values as outputs. See [k8s-scale](how-to/run-kubernetes-steps-from-a-job.md#k8s-scale). | No |
| `k8s-shutdown` | Scales every deployment and statefulset of the namespace (or of `selector`) to 0 and suspends its CronJobs, after writing what each one was to the annotation `yumdrake.io/resume`. Deletes nothing and never changes an HPA. See [k8s-shutdown and k8s-resume](how-to/run-kubernetes-steps-from-a-job.md#k8s-shutdown-and-k8s-resume). | No |
| `k8s-resume` | Puts back, from the annotation `yumdrake.io/resume`, what `k8s-shutdown` changed, waits until the workloads are ready, then removes the annotation. See [k8s-shutdown and k8s-resume](how-to/run-kubernetes-steps-from-a-job.md#k8s-shutdown-and-k8s-resume). | No |
| `k8s-wait` | Waits until the named workloads are ready, or until `condition` holds. Changes nothing and takes no `approve`. See [k8s-wait](how-to/run-kubernetes-steps-from-a-job.md#k8s-wait). | No |
| `k8s-apply` | Renders plain manifests or a kustomization from `from`, diffs them on the server, waits for `approve` when one is set and the diff changes something, then applies exactly what was diffed (server-side). Prunes only with `allow_prune`. With `expect: no-changes` any change fails the leg. See [k8s-apply](how-to/run-kubernetes-steps-from-a-job.md#k8s-apply). | No |
| `k8s-cronjob` | Suspends or resumes a CronJob, or creates a Job from it (`trigger`), optionally waiting for the Job. See [k8s-cronjob](how-to/run-kubernetes-steps-from-a-job.md#k8s-cronjob). | No |
| `eks-nodegroup` | `do: update-version` moves a managed node group to `kubernetes_version` and/or `release_version`; `do: scale` sets the given `min`, `max` and `desired` of its scaling configuration. Calls EKS from the runner with the deployment role of the run's account, in the region of the run location; starts no task. The plan reads the cluster and the node group. A node group already at the targets ends succeeded with nothing asked and `changed: false`. See [eks-nodegroup](#eks-nodegroup). | No |
| `eks-addon` | Updates the EKS add-on `addon` of the cluster to `version`, with `resolve_conflicts`. Calls EKS from the runner with the deployment role of the run's account; starts no task. An add-on already at the version ends succeeded with nothing asked and `changed: false`. See [eks-addon](#eks-addon). | No |
| `cf-origin` | Points one behaviour of a distribution at another origin and waits until the distribution is deployed. Needs `needs` between two steps on one distribution. | No |
| `route53-record` | Shifts the weights of a weighted record, or points an alias record at another target, and waits until Route 53 reports the change `INSYNC`. Two steps that change one record: one must need the other (directly or through other steps), or the file has a problem. Does not change TTLs, values or health checks. See [route53-record](how-to/write-the-yaml-files.md#action-route53-record). | No |
| `cf-invalidation` | Asks CloudFront for one invalidation of `paths` per service and distribution (`distribution`, or each of `distributions`) and waits until all are complete. | Only if a field writes `{version}` |
| `slack-message` | Posts `text` to the Slack channel `channel` through the orchestrator, with a link to the run. Legs whose channel and filled-in text are the same post one message between them. Changes nothing in AWS. See [slack-message](#slack-message). | Only if `text` writes `{version}` |

`rds-action` warnings:

- RDS starts a stopped database again by itself after seven days. A stop step does not hold it down: schedule the stopping job at least once a week (a nightly schedule does), or the database comes back up and is billed until the next run.
- A stopped database still costs its storage and backups.
- Yumdrake never deletes snapshots. An AWS account holds 100 manual snapshots per region by default; delete old yumdrake-… snapshots yourself or with a lifecycle of your own.
- `start` starts every stopped database the tags select, including one somebody stopped by hand.

A group needs a version when any of its steps uses `copy-config` or `ecs-deploy`, or writes `{version}` in a field that takes placeholders. A group whose steps use only the other actions takes no version: the web application shows no version picker for it, the command line needs no `--set`, and giving a version is the error `group "x" takes no version: none of its steps deploys a version`. A group with a `copy-config` step followed by `ecs-restart` needs a version, because `copy-config` reads the config branch of that version. In the API the job definition marks each group with `needs_version`.

Runs of `ecr-promote`, `terragrunt-plan`, `terragrunt-apply`, `helm-diff`, `helm-upgrade`, `helm-rollback`, `helm-uninstall`, the k8s steps, `eks-nodegroup`, `eks-addon`, `ecs-restart`, `verify`, `ecs-shutdown`, `ecs-resume`, `ecs-scale`, `ecs-run-task`, `log-check`, `ec2-action`, `ssm-command`, `asg-action`, `events-rule`, `rds-action`, `s3-action`, `git-checkout`, `run-code`, `cf-invalidation`, `slack-message`, `github-workflow`, `lambda-invoke`, `lambda-check` and `http-request` cannot be restored, and neither can `terraducktel-apply`: Yumdrake does not undo a Terraform apply, and a restore lists the leg as not undone, with a link to its TerraDuckTel run. The inverse of a shutdown is a job with `ecs-resume`, and the inverse of `events-rule` `disable` is a job with `enable`. The inverse of an `rds-action` `stop` is a job with `do: start`. A snapshot is never restored by Yumdrake: restoring one creates a new database with a new endpoint and drops every write made since. A run of `s3-publish` can be restored: Restore puts back the files a publish replaced or removed and removes the files it added, leaving alone anything changed since. A run of `lambda-deploy` with an `alias` can be restored: Restore points the alias back at the version it held before, but only while it still points at the version that run set; if somebody moved it since, it is left as it is and the restore says so. A `lambda-deploy` without `alias` cannot be restored. A run of `lambda-alias` or `lambda-shift` can be restored: each alias goes back to the version and weights it had before the run's first move, but only while it still holds what the run set. A run that moved several functions is restored function by function: if an alias was moved before the restore is planned, the restore's plan fails and nothing is restored, as for one function; only an alias moved between the plan and the run is left as it is while the others are restored, and the restore then fails at the end naming it. Restoring does not undo the update of the function's unpublished code. A restore of a restore points the alias forward again. An `ssm-command` run cannot be restored either: Yumdrake cannot know what a command changed, so the step has no restore, and `on_failure` restore puts back the other steps and says nothing ran backwards for this one.

### Steps files and include

A job's `steps` list may hold include items next to ordinary steps. An include item adds the steps of a file of kind `Steps`. After the file is read, the job holds plain steps and everything else treats it as an ordinary job. See [Sharing steps between jobs](how-to/write-the-yaml-files.md#sharing-steps-between-jobs-include) for the walk-through.

```yaml
# jobs/shared/deploy-and-verify.yaml
apiVersion: yumdrake/v1
kind: Steps
params: [group, health_path]
steps:
  - name: deploy
    use: ecs-deploy
    group: "{param.group}"
```

| Field | Type | Required | Rules |
| --- | --- | --- | --- |
| `kind` | string | Yes | `Steps`. |
| `params` | list | No | At most 20 names, each lower-case letters, digits and underscores, starting with a letter, each once. |
| `steps` | list | Yes | Ordinary steps, as in a job (at most 200). A step may not be an include: steps files do not nest. `{param.<name>}` in any text value of a step is replaced by the value the job gives; a name not in `params` is a problem. |

An include item in a job's `steps`:

| Field | Type | Required | Rules |
| --- | --- | --- | --- |
| `steps[].include` | string | Yes | A path relative to the folder of the job file, ending in `.yaml`, in the same repository, read at the same commit as the job. No leading `/`, no `..` part, no `\`, no `:`, no `%`, no control or format characters; not the job file itself. At most 20 includes in a job. |
| `steps[].as` | string | Yes | A step name. Each step of the file is added as `<as>-<name>`; the result must be a valid step name (at most 63 characters) that no other step has, and `as` may not be the name of a step or the `as` of another include. |
| `steps[].with` | mapping | When the file has `params` | A text value for every param, no more. The value must be well-formed text (`{{` and `}}` for literal braces): it is put in once and never read for `{param.x}` again. It may use ordinary placeholders such as `{env}`. |
| `steps[].needs` | list | No | As on a step. Given to every step of the file that needs nothing inside the file. |
| `steps[].when` | string | No | As on a step, quoted. Put on every step of the file that has no `when`; a step that has its own gets both joined with `and`. Refused, naming the step, when the step's own `when` or the include's is a list joined by `or`, because the result would mix `and` with `or`. |

`{param.x}` cannot be used in `use`, `do` or `health` of a step of a steps file: the action of a step cannot come from a param, because which fields are checked depends on it (a problem of the file: `{param.x} cannot be used in use`), and neither can whether the step reads the service's health block (`{param.x} cannot be used in health`). The same holds for the start of `from` of a `lambda-deploy` step, because whether it starts with `s3://` decides which checks run on it (`{param.x} cannot start from`); a param later in the text, as in `s3://{param.x}/code.zip`, is fine. The problem names the include and the step: `include "<path>", step "<name>": ...`. A param may give a whole `when`, a whole operand or a value, but never finish the name of a placeholder (`{lab{param.x}}`), in `when`, the `payload` of `lambda-invoke` or any other field that takes placeholders; and a param written between the quotes of a `when` operand may not have a value that holds a double quote. In the `code` of a `run-code` step, which is plain text and never has placeholders filled in, `{param.x}` is simply replaced by the value, so shell text such as `${HOME}` or `awk '{print $1}'` next to it is fine; the value itself must still be well-formed text as above. In fields that take placeholders, the text must stay well-formed once each param is filled in.

A step that needs the include's `as` needs the steps of the file that no other step of the file needs; naming one step, as in `backend-verify`, works too. A problem inside an included step is reported at the include's line as `include "<path>", step "<name>": <problem>`. The steps file's own problems are reported at the include's line as `include "<path>": <problem> (line N of the steps file)`. A steps file that does not exist is `the file does not exist`. When a steps file changes, every job that includes it is read again, and a job whose include became invalid keeps its last good version.

### Placeholders

A name in braces in a field that takes placeholders is filled in once for every service of the group, for the environment of the run.

| Placeholder | Value |
| --- | --- |
| `{env}`, `{label}` | The name and the label of the run's environment. |
| `{service}` | The service the step is working on. |
| `{version}` | The version chosen for the group. A step that writes it needs a version. |
| `{account}` | The environment's AWS account. |
| `{run}` | The run's number. Refused in an account field (`an account cannot depend on {run}`). |
| any var | The var of the service in that environment. |
| `{input.name}` | The answer to the job's input `name`. See [Inputs](#inputs). Refused in an account field (`an account cannot depend on an input`). |
| `{steps.step.name}` | The output `name` that the step `step` (a `run-code` step that declares it, or an action with [fixed outputs](#outputs-of-other-actions)) gave for the same service. Only in a few fields, and filled in during the run, not when it is planned. See [Outputs](#outputs). |

Placeholders work in: `ref` (`git-checkout`, `github-workflow`), the values of `inputs` (`github-workflow`), `branch`, `workspace` (its name and tag values) and the values of `variables` (the TerraDuckTel steps), `from` and `from_account` (`s3-action` `get`), `to` and `to_account` (`put`), `target` and `account` (`delete`), the values of `env`, `to` and `to_account` of `s3-publish`, `distribution`, each item of `distributions` and `paths` of `cf-invalidation`, `url` of `verify`, `pattern` of `log-check`, and `url`, the values of `headers` and `body` of `http-request` (`url` takes no `{input.x}` or `{steps.x.y}`, and a header value takes no `{steps.x.y}`). The `url` of a service's `health` block takes only `{env}`, `{label}`, `{service}`, `{account}` and the service's vars; the block belongs to the inventory, so `{input.x}`, `{version}`, `{run}`, `{steps.x.y}` and `{param.x}` are refused when the service file is read. They never work in a workspace path, in `image` or in `code`. `{{` and `}}` write a literal brace. An unknown name is an error (`unknown placeholder {x}`), found in every environment the job may run in when the file is read. Once filled in, an account must be 12 digits, an S3 location well formed, a distribution an ARN and a URL an `http` or `https` address.

### Outputs

A `run-code` step can hand a value to a later step: a bundle hash, a migration number, a URL. Some other actions give outputs too, see [Outputs of other actions](#outputs-of-other-actions).

```yaml
- name: build
  use: run-code
  group: frontends
  image: node:22.11-slim
  code: |
    npm ci && npm run build
    echo "bundle=$(cat dist/hash.txt)" >> "$YUMDRAKE_OUTPUTS"
  outputs: [bundle]
- name: tell
  use: slack-message
  group: frontends
  channel: "#deploys"
  text: "{service} built bundle {steps.build.bundle}"
  needs: [build]
```

Writing. The task gets `YUMDRAKE_OUTPUTS`, the path of an empty file that is not in the workspace; the code appends one `name=value` line per output. The file is read after the code exits 0, and only then. A value is the text after the first `=`, without the line break at the end (a Windows line ending is accepted). The leg fails, with the line named and nothing stored, for: a name that is not declared (`line 2: "x" is not a declared output`), a declared name that is missing, a repeated name, a line without `=` or an empty line, a value longer than 1024 characters, a value with a control character (or an invisible formatting or line-separator character), a file larger than 16 KiB, a file that is not a plain file any more (the code removed it or made it a link), and a file that never arrived. An error never repeats a value. A step with `outputs` is never served from the cache.

Not secret. Values are stored with the leg, shown on the run page and in the log (`Outputs: bundle=3fa9c1`). Do not put a secret in one. A value that contains the value of one of the step's own secrets, a line of it or its base64 form is refused, not only a value that equals it (other encodings of a secret, such as hex or URL encoding, are not recognised, so do not derive an output from a secret): the leg fails with `output "x" holds the value of a secret`, and the value is neither stored nor logged.

Reading. `{steps.<step>.<name>}` in a field of a later step. The reader must need the producing step, directly or through other steps, in the same group, and the name must be declared there: `step "tell" uses {steps.build.bundle}, but does not need step "build"`, `step "build" declares no output "bundle"`, `step "tell" uses {steps.build.bundle}, but step "build" is in group "site", not in group "both"`. A producer that `when` skips for a service where the reader runs is a problem of the file. The value is the one the producing step's leg for the same service wrote; with `retry`, that of the try that succeeded. A run never uses the outputs of another run, and "Run the failed services again" starts a new run in which every step runs again.

Where it may be read. Only where the value does not shape the plan: the values of `env` of `run-code` and `ssm-command`, `text` of `slack-message`, the items of `command` of `ecs-run-task`, `payload` of `lambda-invoke` and `body` of `http-request`. Anywhere else it is refused: `{steps.build.bundle} cannot be used in <field>: the value is not known when the run is planned`. This includes `when`, accounts, the `url` and the `headers` of `http-request`, S3 locations, `group`, `needs`, `retry`, `timeout`, the `with` of an include, the default of a job input and `code` (put the value in `env` and read the variable instead). Locks, accounts and what an approver approves are the same whatever the code writes.

In the plan. The placeholder stays written as it is and the plan marks the field `filled in during the run`. When the leg starts, the value is filled in and the log shows the filled-in field. The value is data: braces in it are not read as placeholders, in a `payload` or a `body` it is escaped inside the JSON string (an output must be inside a string; the filled payload or body must still be valid JSON of at most 6000 characters, else the leg fails without sending), in a `command` it stays one list item whatever spaces or quotes it holds, and in a `slack-message` it is escaped like the other values. A value that is missing when the leg starts fails the leg, naming the step and the output. An output is escaped once only: put inside a JSON string that itself holds JSON (a string such as `"{\"a\": \"{steps.build.bundle}\"}"`), a value with a `"` changes the inner JSON. This is the same warning as for inputs, and an output has no `pattern` to restrict it: have the code write a value of a known shape (a hash, a number) when it is used like this. A value that holds one of the signed links made for the task or an `X-Amz-` parameter is refused (`output "x" holds a signed link`); an ordinary address is fine.

In a steps file, a step can read the outputs of the file's own steps (`{steps.build.bundle}`); the `as` prefix of the include is applied to both sides. A `with` value cannot hold a reference.

#### Outputs of other actions

These actions give outputs without declaring any: they are always there, `outputs` stays a `run-code` field (writing it on another action is refused), and they are read in the same way, `{steps.<step>.<name>}`, under the same rules as above (same group, the reader needs the producer, only in the fields listed, the value of the same service, the try that succeeded).

| Action | Outputs |
|---|---|
| `lambda-deploy` | `version`, `code_sha256`, `versions` |
| `lambda-alias` | `version`, `previous`, `versions` |
| `lambda-shift` | `version`, `previous`, `versions` |
| `lambda-check` | `invocations`, `errors`, `error_rate`, `throttles`, `p99_ms`, `iterator_age_ms` |
| `lambda-invoke` | `status`, `result` |
| `http-request` | `status`, `result` |
| `ecs-run-task` | `task_id`, `exit_code` |
| `ssm-command` | `command_id`, `instances` |
| `ecs-deploy` | `task_definition`, `image_digest` |
| `s3-publish` | `location` |
| `ecr-promote` | `image_digest`, `image_uri`, `image_uris` |
| `git-checkout` | `commit` |
| `github-workflow` | `run_url`, `conclusion` |
| `terraducktel-apply` | `run_id`, `run_url`, `workspace_id`, `add`, `change`, `destroy` |
| `terraducktel-plan` | `run_id`, `run_url`, `workspace_id`, `add`, `change`, `destroy` |
| `terraducktel-drift` | `workspace_id`, `drifted`, `detected_at` |
| `snyk-check` | `digest`, `verdict` |
| `run-job` | `run`, `result` |
| `approval` | No outputs. |
| `route53-record` | `record`, `previous`, `current` |
| `rds-action` | `snapshot` |
| `terragrunt-apply` | The names listed in `outputs`, declared like `run-code` outputs |
| `helm-diff` | `add`, `change`, `remove` |
| `helm-upgrade` | `revision`, `changed` |
| `helm-rollback` | `revision` |
| `k8s-job` | `job`, `status`, `exit_code` |
| `k8s-scale` | `previous_replicas`, `previous_min`, `previous_max` |
| `k8s-shutdown` | `workloads`, `cronjobs` |
| `k8s-resume` | `workloads`, `cronjobs` |
| `k8s-apply` | `add`, `change`, `remove`, `changed` |
| `k8s-cronjob` | `job`, `status` |
| `eks-nodegroup` | `update_id`, `status`, `changed` |
| `eks-addon` | `update_id`, `version`, `changed` |

- `helm-diff`: `add`, `change` and `remove` are the numbers of resources the diff adds, changes and removes, given also when there is no change (all `0`). `helm-upgrade`: `revision` is the release's revision after the leg, and `changed` is `true` when the leg upgraded, `false` when nothing changed. `helm-rollback`: `revision` is the revision the release is at after the rollback.
- `k8s-job`: `job` is the name of the Job Yumdrake created, `status` is `Complete` (a Job that failed fails the step), and `exit_code` is the exit code of the first container of the Job's newest pod, empty when Kubernetes did not report one. `k8s-cronjob`: `job` is the Job a `trigger` created and `status` is `Complete` with `wait: true` and `Created` without it; `suspend` and `resume` give no outputs, and a reader that names one fails the file, as for `rds-action` below.
- `k8s-scale`: `previous_replicas` is the replica count before the change; `previous_min` and `previous_max` are the HPA's bounds before it. All three are always given; the ones that do not apply to the workload are empty: `previous_replicas` is set for a deployment or statefulset, `previous_min` and `previous_max` for an HPA.
- `k8s-shutdown`, `k8s-resume`: `workloads` is the number of deployments and statefulsets, and `cronjobs` the number of CronJobs, that `k8s-shutdown` matched (those already off included) or that `k8s-resume` found a record on. Both are `0` when there was nothing to change.
- `k8s-apply`: `add`, `change` and `remove` are the numbers of objects the apply adds, changes and (with `allow_prune`) prunes, given also when there is no change (all `0`); `changed` is `true` when the leg applied, `false` when nothing changed.
- `k8s-restart` and `k8s-wait` have no outputs.
- `eks-nodegroup`: `update_id` is the id of the EKS update, `status` its status (`Successful`) and `changed` is `true` when the leg changed the node group. When nothing was needed, `update_id` is empty, `status` is `Successful` and `changed` is `false`. `eks-addon`: `update_id` and `changed` the same way, and `version` is the add-on's version after the leg (the add-on's version also when nothing was needed).
- `route53-record`: `record` is the name as filled in, `previous` and `current` the record's weights as `blue=100,green=0` (every set identifier of the record), or the alias target's name. Given also when the step changed nothing.
- `lambda-deploy`: `version` is the version number the leg published, `code_sha256` the hash of the code it put (or found on the function, when the function already held the package: the step still publishes a version). On a service with a `functions` list there is no `version`, and on a service with one function there is no `versions`: `versions` is a JSON object from each function's name to the version it published, in the order of the list, for example `{"orders-api":"41","orders-worker":"17"}`, and `code_sha256` is the same for all of them. A step that reads an output its leg does not give fails when that leg starts.
- `lambda-alias` and `lambda-shift`: on a service with one function, `version` is the version the alias points at after the step and `previous` the version it pointed at before, and there is no `versions`; on a service with a `functions` list only `versions` is given, as for `lambda-deploy`, and there is no `version` and no `previous`. A step that reads an output its leg does not give fails when that leg starts. `lambda-shift` gives the values after its last percentage, that is the new version.
- `lambda-check`: the worst value over the functions it measured. `invocations` is the fewest, the others are the most: `errors`, `error_rate` (a percentage with one decimal), `throttles`, `p99_ms` and `iterator_age_ms`. A value that CloudWatch had no data point for is not given, and a step that reads it fails when its leg starts; `error_rate` is not given without invocations.
- `lambda-invoke`: `status` is the status code of the call, `result` the answer of the function, with control characters removed and cut to its first 1024 characters.
- `http-request`: `status` is the status code of the answer, `result` the first 1024 characters of the answer, already masked with every secret of the run (a secret the other side echoed arrives as `***`), with control characters removed. See [http-request](#http-request).
- `ecs-run-task`: `task_id` is the last part of the task's ARN, `exit_code` the exit code of the chosen `container` (0, since the step fails otherwise). After a takeover it is the task the leg followed.
- `ssm-command`: `command_id` is the id of the Systems Manager command, `instances` the number of instances that ran it, as text. The command's own output is never an output; it is in the run log.
- `ecs-deploy`: `task_definition` is `family:revision` of the revision put on the service, `image_digest` the digest it runs.
- `s3-publish`: `location` is the `s3://bucket/prefix/` published to, also when nothing needed uploading.
- `ecr-promote`: `image_digest` is the digest of the image in the destination, also when it was there already. `image_uri` is the service's repository URI with the digest (`<account>.dkr.ecr.<region>.amazonaws.com/<name>@sha256:...`), and `image_uris` a JSON object of the same for every region copied to (`to_regions` included), by region name.
- `git-checkout`: `commit` is the full commit id checked out.
- `github-workflow`: `run_url` is the address of the workflow run, `conclusion` its conclusion (`success`, as no other passes).
- `terraducktel-apply` and `terraducktel-plan`: `run_id` is the id of the TerraDuckTel run, `run_url` its address, `workspace_id` the workspace, and `add`, `change` and `destroy` the counts of the plan.
- `terraducktel-drift`: `workspace_id` is the workspace, `drifted` is `true` or `false`, and `detected_at` the time of the latest drift report in RFC 3339 form, or empty when the report has no detection time.
- `rds-action`: `snapshot` is given only by a `do: snapshot` step, and only by a leg that succeeded: the snapshot identifier, `yumdrake-<run id>-<database identifier>`. With several databases the identifiers are joined by commas, in database-identifier order. A `stop`, `start` or `reboot` step gives no outputs, and a reader that names one fails the file: `step "stop-databases" (rds-action, do: stop) has no outputs; do: snapshot has: snapshot`.
- `run-job`: `run` is the number of the run the step started, `result` how it ended (`succeeded`). The step has no group and makes one leg for the run, so its outputs are one value per run: any step of the same block that needs it, directly or through other steps, may read them whatever its group, and the value is the same for each of the reader's services. The started run's own steps' outputs cannot be read.

A name the action does not have is a problem of the file that lists the names it has: `step "deploy-fn" (lambda-deploy) has no output "versoin"; it has: version, code_sha256`, and for an action with none `step "check" (verify) has no outputs`. Outputs of `verify`, `slack-message`, `ec2-action`, `asg-action` and `events-rule` are not offered; `ssm-command` gives the two listed above. A leg that did nothing because there was nothing to do (the same code is on the function, the image is there) gives its outputs, read from what is there. A leg that did not succeed gives none; a step tried again starts with none.

Not secret, and not trusted. Like the outputs of `run-code` they are stored with the leg and shown on the run page and in the log. A value an action reports never fails the leg: a value past 1024 characters is cut, control and invisible formatting characters are removed.

Empty and missing are different. An output the action genuinely had nothing for is stored empty, and a step that reads it gets an empty string: `exit_code` when the container reported no code, `result` for an empty answer, and any output the action did not find. A value from outside Yumdrake (`result` of `lambda-invoke` and of `http-request` only; the others are values Yumdrake found or built, and are never compared with secrets) that was refused or could not be checked is missing: it is not stored at all, and a step that reads it fails when its leg starts with `step "x" wrote no value for output "result" for this service`, without running. The producing leg still succeeds, and its other outputs are kept. A `result` is refused when it holds the value of a secret that any step of the run reads (the whole value, a line of it or its base64 form, anywhere in the answer, also beyond the first 1024 characters), or a signed link or an `X-Amz-` parameter. It is also missing when the secrets of the run cannot be read to make the check; the secrets are only read when a leg has a non-empty `result`. The log says `Output "result" holds the value of a secret; it was not stored.` or `Output "result" could not be checked against the secrets of the run (...); it was not stored.`, naming the output and never the value. Not recognised: a single field of a JSON secret, and other encodings of a secret such as hex or URL encoding.

`result` is whatever the function returns, so it is data in every field that reads it: one item of a `command`, escaped in Slack text, and in a `payload` it goes in as an escaped string, never as an object, and is escaped once (a JSON answer put inside a JSON string is the text of the answer). The answer of an `http-request` step is data in the same way, and it is masked before anything is recorded, so a `result` that echoes a secret holds `***` in its place. The function's answer in the log of a `lambda-invoke` leg is masked with the secrets of the run when it has any; when they cannot be read the log says `answer not shown: the run's secrets could not be read to mask it`.

Not in this version: outputs in `when`, in S3 locations or accounts, outputs across groups or runs, structured (not text) outputs, and secret outputs.

### Inputs

A job can ask questions when a run starts, so "resize to 4" and "resize to 8" are not two jobs. The answers fill `{input.name}` in the fields that take placeholders, and in `when`.

```yaml
inputs:
  workers:
    title: Number of workers
    type: integer
    min: 0
    max: 20
    default: 4
  clear_cdn:
    title: Also clear the CDN
    type: boolean
    default: false
  reason:
    title: Why
    type: text
    required: true
    max_length: 200
  tier:
    type: choice
    options: [small, large]
    default: small

steps:
  - name: resize
    use: asg-action
    group: workers
    do: set
    desired: "{input.workers}"
  - name: invalidate
    use: cf-invalidation
    group: frontends
    when: '{input.clear_cdn} == "true"'
```

| Field | Type | Meaning |
| --- | --- | --- |
| `type` | string | Required: `text`, `integer`, `boolean` or `choice`. |
| `title` | string | The label of the question. Default: the input's name. |
| `help` | string | A line of explanation under the question. |
| `default` | | The answer when none is given. For `choice` it must be one of `options`. |
| `required` | boolean | Default false. A person must give an answer. An `integer` or `choice` input needs a `default` or `required`. A `text` input without either is the empty text, a `boolean` without a default is `false`. |
| `min`, `max` | integer | `integer` only. Inclusive limits, within plus or minus 1000000000. |
| `max_length` | integer | `text` only. Default and ceiling 500. |
| `pattern` | string | `text` only. A regular expression the whole value must match. |
| `options` | list | `choice` only. 2 to 50 texts. |

On the Run form and the schedule form the questions are drawn right after the environment, before the groups, under the heading **Inputs**. A job can give the block its own heading with `inputs_title`, a top-level line beside `inputs`: one line of at most 80 characters, and only for a job that has inputs (`inputs_title needs inputs`).

```yaml
inputs_title: Frontend custom branch
inputs:
  custom_branch:
    type: text
```

Rules:

- At most 20 inputs. A name follows the placeholder name rule (lowercase letters, digits and underscores, starting with a letter).
- Values are plain text when used: an integer as digits, a boolean as `true` or `false`. In `when`, compare with a quoted text: `{input.clear_cdn} == "true"`.
- A text value may not contain braces or control characters. Fields that have a shape (an S3 location, a URL, a number) are checked after filling in, when the run is created, and a bad result refuses the run and names the step and field.
- `{input.x}` is refused in every account field (`an account cannot depend on an input`), so the accounts a run changes are fixed by the files. A `when` on an input is decided with the real answer when the run is planned, before the approval rules and the other-account check are worked out. So an answer can switch off a step, and with it the approval that step's account would have needed.
- A text input put into a shell line, `ecs-run-task` `command`, or `run-code` `env` may contain shell characters such as `;`, `$`, `|` or quotes, because only braces and control characters are refused. Give such an input a `pattern` that allows only what the step needs, for example `pattern: '[a-z0-9-]+'`.
- In a `lambda-invoke` `payload`, an input inside a JSON string is escaped once, for that JSON. When the string itself holds JSON (a `body` that the function parses again), a value with quotes or backslashes can change that inner JSON: give such an input a `pattern` without quotes and backslashes.
- A size field (`min`, `max` or `desired` of `ecs-scale`, of `asg-action` `do: set` and of `eks-nodegroup` `do: scale`) that comes out empty once an input is filled in is refused, naming the step, the field and the input (`desired is empty because input "n" is empty`), because an empty size reads as not given. Everywhere else an empty value is a value: an optional text input left blank is the empty text, for example in a `run-code` `env` value or an `ecs-run-task` `command` item, and the shape checks of the field decide (a `slack-message` `text` or a location may not be empty).
- `retry` and `timeout` take no input.
- When the files are read, each step is checked with every input at a sample value (its default, else its minimum, its first option, `false` or one letter). An unknown input name is a problem: `step "x": {input.nope} is not an input of this job`. A `when` that uses an input counts as possibly true, so the "never runs" problem is not raised for it.
- The answers are fixed when the run is created, kept with the run and shown on the run page and in the approval request. They are not secret and there is no secret type.
- A schedule keeps the final answers, with the defaults filled in when it is saved, as a run does. It checks them again against the job as it is then each time it fires; a job that has since gained a required input, or lost one, makes the firing refused. "Run the failed services again" reuses the run's answers. A restore takes none.
- Not supported: secret inputs, inputs per service or group, lists, inputs that depend on other inputs, and defaults that are placeholders.

### ecr-promote

```yaml
- name: promote
  use: ecr-promote
  group: backends
  from: "apps/{service}"
  from_account: "{build_account}"
  from_region: eu-central-1
  tag: stable
  to_regions: [us-west-2]
  scan: {fail_on: critical, approve_on: high, approve: {groups: [security]}}
  signed_by: {profile: "arn:aws:signer:eu-central-1:111122223333:/signing-profiles/yumdrake_images"}
- name: deploy
  use: ecs-deploy
  group: backends
  needs: [promote]
```

Runs the image that was tested, not a rebuild: the step copies the image tagged with the group's version in the source repository into the service's `ecr_repository` in the run's environment.

- **Validation.** The service needs an `ecr_repository` in the environment, and it must be in the environment's own account (the step writes with that account's credentials). A source that is the destination (same account, region and repository) is refused with `nothing to promote: the source is the destination`, unless `tag` is given, which makes the step only a tag operation. `from_account` must be an account in `accounts.yaml`; a read-only one is fine, because the source is only read.
- **Plan.** Resolves the version tag in the source to a digest and pins it, then shows the source, the destination, the digest, the size and `copy` or `already there`. The plan fails when the source tag does not exist, when the destination already has the version tag on a different image (`a version is never overwritten`), when the image is larger than `YUMDRAKE_PROMOTE_MAX_BYTES` (default 10 GiB), or when a permission is missing. A multi-architecture image is copied whole.
- **More regions.** `to_regions` copies the image also into a repository of the same name in each listed region of the environment's account. The list has 1 to 10 literal regions, with no placeholders and no duplicates. The region of the service's `ecr_repository` is always copied first, so listing it again changes nothing. Each listed region must already have the repository, or the plan fails. The plan lists what will happen in each region. The version tag and the extra `tag` are locked in every region. The regions are copied one after another; if one fails, the leg stops and the regions already copied keep their image. One `timeout` covers the copies into every region, so raise it when the step copies a large image into many regions.
- **Scan gate.** `scan` reads the ECR scan findings of the exact source digest, from basic scanning or from enhanced scanning (Inspector); for a multi-architecture list, the findings of every image in it. A finding of `fail_on` severity or worse fails the leg before anything is copied. A finding of `approve_on` severity or worse, below `fail_on`, asks for an approval before the copy; `approve` names who may approve, and the person who started the run never counts. At least one of `fail_on` or `approve_on` is required. Informational, undefined and untriaged findings are listed but never decide. The plan lists the findings (CVE, severity, package and fixed version; at most 100, with the counts of all of them). A plan whose scan is complete and already reaches `fail_on`, or whose image will not be scanned while `allow_unscanned` is `false`, fails its check, so the run does not start. The leg reads the findings again before copying, and the gate runs even when the image is already in the destination. A scan that has not finished is waited for up to `wait` (default `10m`), and so is an image with no scan at all (scan on push off, no enhanced scanning); after that the image counts as unscanned, and an unscanned image fails unless `allow_unscanned: true`. A failed scan, an unsupported image, expired scan eligibility, findings that are unavailable and any other status ECR reports count as unscanned too, and fail at once without waiting, unless `allow_unscanned` is `true`. The time spent waiting for a scan or an approval does not count against the step's `timeout`. The approval is asked once for the pinned image: a `retry` of the leg, or a later attempt after a restart, finds the same request, so a rejected or expired approval fails the retry too; start a new run to ask again.
- **Signing record.** `signed_by` reads ECR's own managed-signing record for the exact source digest (`DescribeImageSigningStatus`) in the source account and region, and requires it to be `COMPLETE` for `profile` before anything is copied. `profile` is an AWS Signer signing profile ARN, `arn:aws:signer:<region>:<account>:/signing-profiles/<name>`, optionally followed by `/<version>`; the value is literal. An `IN_PROGRESS` signing is waited for up to `wait` (default `10m`, from `1s` to `2h`), and then the leg fails. `FAILED`, no record for the profile, or a record without a status fails the leg before anything is copied, and the error carries the status, for example `FAILED (code): reason`. This checks ECR's own signing record (ECR managed signing, where registry signing rules sign images on push), not a cryptographic verification of the signature: an image signed by hand with the notation CLI has no record, so it fails. The record is read with the source account's deployment role, which needs `ecr:DescribeImageSigningStatus` on the source repository; see [Access for ecr-promote](how-to/connect-an-aws-account.md#access-for-ecr-promote). The leg checks `signed_by`, then `scan`, then copies. The time spent waiting for a signing does not count against the step's `timeout`. Without `signed_by` there is no signing check, and the plan does not mention signing. The plan shows the profile and the status, and fails its check at once on `FAILED` or a missing record.
- **Deploying what is promoted.** When an `ecs-deploy`, an `ecs-run-task` or a `lambda-deploy` without `from` (the image form) of the same service needs the promote (directly or through other steps) and the promote runs for that service in this run, the plan checks the image in the promote's source instead of the destination, and the step uses the pinned digest. A promote that `when` skips for the service leaves the check as it is (the image must already be in the destination), also for an `ecs-run-task` that waits for it; so does a step that `when` skips. The plan keeps one image per service, so a group in which some of these steps wait for a promote and others do not is refused when the files are read, with `step "x" deploys the group's image but does not wait for ecr-promote step "p", which step "y" waits for`: make all of them wait for it, or none.
- **when and retry.** `when` works as on any step. `retry` is allowed: a new try reads the destination first, skips the layers it holds, accepts an image already there, never moves the version tag from another image (the try fails the same way) and puts the extra tag again to the same digest.
- **Run.** The runner copies each layer the destination lacks in parts (nothing larger than one part is held in memory, nothing is written to disk), puts the images of a list and then the list under the version tag, reads the tag back and compares it with the pinned digest. The version tag is read again right before it is put; if it names another image by then the step fails and puts nothing. ECR has no conditional put, so only a destination with immutable tags makes it impossible for another writer to take the tag in between; the plan says when the tags are mutable. Doing it again is harmless: layers already there are skipped, and an unanswered put is settled by reading the destination.
- **Not covered.** Restore does not cover the step, nothing is removed from either repository, and signatures, attestations and other referrers are not copied. Layers that live outside the registry (foreign layers) are refused.
- **Access.** The deployment role of the environment's account writes to the service's repository, and the deployment role of the source account reads the source repository (and its scan findings, with `scan`): see [Connect an AWS account](how-to/connect-an-aws-account.md#access-for-ecr-promote).

### snyk-check

```yaml
- name: snyk
  use: snyk-check
  group: backends
  image: "111122223333.dkr.ecr.eu-central-1.amazonaws.com/apps/api:{version}"
  fail_on: critical
  approve_on: high
  approve: {groups: [security]}
```

Checks one ECR image against the vulnerabilities that Snyk found in it. It copies and changes nothing, so a restore has nothing to undo. The step runs once per service of its `group`, so the image usually names `{service}`, or the group has one service.

- **Connection.** It needs a Snyk connection (Admin, Snyk). Without one the plan fails.
- **Image.** `image` is an ECR image URI with `:<tag>` or `@sha256:<digest>`, placeholders allowed. The host ends in `.amazonaws.com`, or `.amazonaws.com.cn` in the China regions. `repo` and `branch` are refused, with the reason: Snyk's API does not say which commit an Open Source or Code project was tested at, so a repository cannot be checked against the commit being deployed.
- **Matching.** The step reads the manifest of the exact digest and looks for a Snyk project snapshot whose image ID equals the manifest's config digest. A tag alone never matches, so an old test of the same tag cannot approve a new image. For a multi-architecture list, every image in the list must have been tested by Snyk.
- **Not tested.** When Snyk has not seen the image, or has only tested an older image under the same tag, the image counts as pending until `wait`, then as unscanned. Unscanned fails unless `allow_unscanned` is `true`.
- **Findings.** Only vulnerabilities count. Issues ignored or patched in Snyk are not counted, and licence issues are not counted.
- **Gate.** `fail_on`, `approve_on`, `approve`, `required`, `wait` and `allow_unscanned` work as the `scan` fields of [ecr-promote](#ecr-promote).
- **Outputs.** `digest` (the image checked) and `verdict`: `pass`, or `approved` when it passed after an approval. A failed check has no outputs. Pass `digest` to later steps: the verdict applies to that digest, and a tag can move. See [outputs of other actions](#outputs-of-other-actions).

### When

A step with `when` runs for a service only when the condition holds in the environment of the run. It is decided when the run is planned, from what is known for an environment and a service: `{env}`, `{label}`, `{service}`, `{account}` and the service's vars. `{version}` and `{run}` are refused, and a condition never looks at what another step did.

```yaml
- name: invalidate-cdn
  use: cf-invalidation
  group: frontends
  when: '{label} == "prod"'
  needs: [publish]
```

A condition compares two operands with `==` or `!=`. An operand is a `{name}` or a quoted text, and the text may hold placeholders (`"{env}-blue"`). The comparison is exact and case-sensitive, made on the filled-in operands. Comparisons are joined with `and` or with `or`; the two cannot be mixed, and there are no parentheses and no `not`. A condition is one line of at most 500 characters. In YAML it must be quoted, because it starts with `{`.

```yaml
when: '{label} == "prod"'
when: '{cdn} == "yes" and {label} != "dev"'
when: '{label} == "prod" or {env} == "dev-02"'
```

A step that is skipped for a service does nothing for it: no leg, no lock of what it writes, no check of its accounts and no foreign-account change, so it does not make the run need approval or `run` in another account. A step skipped for every selected service is left out of the run.

Ordering that went through a skipped step is kept. A step that needed a skipped step now waits for what the skipped step needed, and so on down the chain: with `deploy`, `smoke` (skipped) and `promote` (needs `smoke`), `promote` waits for `deploy`. An inherited need is per service only when every need on the way is `scope: service`; otherwise it is for the whole step. This holds for a step left out of the run and, with `scope: service`, for a service where a step that runs for other services is skipped: the leg waits for what the skipped step needed for that same service.

Work for the service as a whole follows the steps that use it. The ECS service lock (used by the ECS actions, `verify` without a `url`, and `copy-config`), the config files' destinations and source accounts and the plan's reads of the config (`copy-config`), and the plan's look-up of the image and the version (any step that needs a version or deploys the group's image) are done for a service when a step that uses them runs for it, and are left out only when steps use them and every one of them is skipped there. The plan still checks that the ECS service exists. Whether a group asks for a version does not depend on `when`: a group with a step that needs a version asks for one in every environment, also where `when` skips that step, because the Run form, the command line and schedules ask without an environment. The run records what it skipped (`skipped_steps` of the run in the API, each with the step, the services and the reason); the plan on the run page lists only what will be done. The job's Definition tab shows each step's `when`. A run that every `when` skips is refused when it is created: `nothing would run: every step is skipped by its when for the selected services in environment "dev-02"`.

These are refused when the files are read:

| Message | Cause |
| --- | --- |
| `step "x": when: expected == or != after {label}` | The condition is not well formed; the message says what was expected and where. |
| `step "x": when must be a quoted text, for example when: '{label} == "prod"'` | The value is not a single quoted text (a mapping, a list, a number). |
| `invalid YAML: ...` followed by `step "x": when must be a quoted text, for example when: '{label} == "prod"'` | An unquoted `when: {label} == "prod"` is not YAML. The second line is added when the line is a step's `when`; it leaves out `step "x": ` when the step's name cannot be read. |
| `step "x": when cannot use {version}: it is decided for an environment and a service, before a version is chosen` | The same for `{run}`. |
| `step "x", service "s" in environment "e": when: unknown placeholder {x}` | The name is neither built in nor a var of every service of the group in every environment the job may run in. |
| `step "x" never runs: its when is false for every service of group "g" in every environment the job may run in` | For example `"Prod"` for `"prod"`. |
| `step "build" reads "app" from the workspace, but step "checkout", which writes it, is skipped by its when for service "web" in environment "dev-02"` | A step cannot read what the only step that writes it skips. Give both the same `when`. |

The checks of a step (ECS fields, placeholders, accounts, foreign changes) are not made for a service and environment where its `when` is false. Two steps that write the same workspace path need no order between them when they never run for the same service, for example `checkout-prod` with `when: '{label} == "prod"'` and `checkout-dev` with `when: '{label} != "prod"'`; a reader that needs both is valid. Where both run for one service the usual refusal applies.

A restore of an earlier run does not read `when`: it puts back what that run changed.

### git-checkout

```yaml
- name: checkout-app
  use: git-checkout
  group: my-frontend
  repo: example-org/example-app
  ref: "{version}"
  to: app
```

Takes a repository from GitHub instead of a build from S3: the whole repository, with no subfolder option (`run-code` can use `path: app/subfolder`).

- **Plan.** The ref is filled in and resolved to a commit through the GitHub connection of the repository's owner (Admin, GitHub). A branch or a tag name works. The plan pins the repository, the ref and the commit and shows `example-org/example-app@1.2.3 → 0123456789ab`; the run checks out exactly that commit, even if the branch moves before it starts, and an approval covers that commit. The plan fails with `no GitHub connection for owner "example-org": add one in Admin, GitHub`, `repository example-org/example-app not found, or the GitHub connection of example-org cannot read it` or `branch or tag "x" not found in example-org/example-app`.
- **A ref that is missing.** With `fallback_ref: dev` a repository that has no branch or tag called `ref` is checked out at `dev` instead of failing the plan. The plan says so on the step (`example-org/example-app@dev → 0123456789ab (branch or tag "feature-x" not found, so fallback_ref "dev" is used)`), pins the fallback's commit, and an approval covers that commit. It is for a step whose `ref` comes from an input that names a branch only some repositories have. Only a missing ref falls back: a repository that cannot be read, or a missing `fallback_ref`, still fails the plan (`branch or tag "feature-x" not found in example-org/example-app, and neither was fallback_ref "dev"`).
- **Run.** The runner downloads the archive of the pinned commit with the connection (read-only), removes the top folder GitHub puts around it and stores the tree as the workspace folder `to`. The log says `Checked out example-org/example-app at 1.2.3 (<commit>) into app: N files, M bytes.` The workspace rules apply: a repository with a symbolic link fails the step and names the link (`unsafe archive entry: "..." is a link; links are never unpacked`), and one that unpacks to more than `YUMDRAKE_WORKSPACE_MAX_UNPACKED_BYTES` or holds more than `YUMDRAKE_WORKSPACE_MAX_ENTRIES` entries fails the step. File modes are not kept, and neither are empty folders. Git history, submodules and LFS files are not part of the archive.
- A later step reads the folder like any other workspace path: `run-code` with `path: app` and `needs: [checkout-app]`.

### triggers

```yaml
triggers:
  - name: new-backend
    on: new-version
    group: backends
    match: '^1\.\d+\.\d+$'
    environment: dev-02
  - name: from-pipeline
    on: webhook
    environment: dev-02
    secret: pipeline_hook_key
```

A trigger starts a run without a person pressing Run. At most 5 per job; each has a `name` that is unique in the job.

| Field | Meaning |
| --- | --- |
| `name` | Required. Lowercase letters, digits and hyphens. |
| `on` | Required. `new-version` or `webhook`. |
| `environment` | Required, written out: one environment the job offers. |
| `group` | `new-version` only, required: a group of the job that needs a version. |
| `match` | `new-version` only, optional: a regular expression the whole version must match. Default: the service's own `versions.pattern`. |
| `secret` | `webhook` only, required: the name of a secret entry (Admin, Secrets) whose Secrets Manager value is the signing key. |
| `allow_approval` | Optional. A trigger in an environment whose label needs approval is refused unless this is `true`; the run then waits for approval like any other. |
| `inputs` | Optional values for the job's inputs, as a schedule keeps them; checked again at each firing. |

Rules:

- A trigger does nothing until a person who may run the job in that environment switches it on (Triggers tab of the job, or `yumdrake triggers enable`). That person is its **owner**; switching on is audited. Its runs are ordinary runs requested by the owner and pass every check theirs would: permission at that moment, freezes, quotas, approval. A refused firing is recorded with its reason.
- Changing a trigger in the file (anything but `name`), including through an `include` or a renamed group or a changed list of the group's services, switches it off again until someone switches it on.
- **new-version** lists the versions of the group's services every 2 minutes. Switching on records what exists and starts nothing. A version that appears afterwards, matches, exists for every service of the group and is the newest the source lists, by its own order starts one run with it. A version that appears later but sorts older than the newest version the source lists now (a `1.2.1` hotfix while `1.3.0` is listed) starts nothing: it is recorded as known and the firing history says `not started: 1.2.1 is older than 1.3.0`. Re-publishing an older version never starts a run; other groups that need a version get their newest matching version. Several new versions at once make one run for the newest; the others are recorded as skipped. No second run starts while the previous one is unfinished, or while the automatic restore it asked for with `on_failure.restore` is still running; the newest version waits in one slot. A failing run does not fire again for the same version. A source that cannot be listed backs off and its error shows on the trigger.
- **webhook** takes `POST /api/v1/triggers/<id>/fire`; see [the how-to](how-to/start-a-run-from-a-trigger.md). Values in the body cannot set the environment, the services or the job. A body's `inputs` replace, name by name, the ones given when the trigger was switched on (`inputs:` in the file), and are checked like a person's.
- The last 20 firings are shown on the trigger. A run it started says `Started by trigger <name>`.

### github-workflow

```yaml
- name: e2e-tests
  use: github-workflow
  group: backends
  repo: example-org/e2e
  workflow: smoke.yml
  ref: main
  inputs: { env: "{env}", version: "{version}" }
  timeout: 30m
```

Runs a test suite or a build that already lives in GitHub Actions as one step of a run.

- **Plan.** Through the GitHub connection of the repository's owner (Admin, GitHub) the plan checks that the workflow exists in the repository at `ref` (the default branch when you leave `ref` out; the plan then pins the branch it saw; a commit id is refused, because GitHub starts a workflow on a branch or tag), that the workflow has the `workflow_dispatch` trigger, and that the connection may start workflows there. The plan shows the repository, the workflow, the ref and the filled-in inputs, and an approval covers exactly those. A connection without the permission fails the plan with `the GitHub connection cannot start workflows in example-org/e2e: give it Actions read and write`; a workflow without the trigger fails it with `workflow smoke.yml in example-org/e2e cannot be started by hand: add the workflow_dispatch trigger`.
- **Run.** The step starts the workflow, finds the run it made and waits for it to finish. The log shows the run's link and the log of every step of the run (see **Log** below); a failed run names its failed jobs. Only a conclusion of `success` passes.
- **Log.** The leg's log in Yumdrake shows what the Action printed. It is always on and has no setting.
  - Each time a job starts, a step starts or a step ends, one line says so, with the job and step name. An ended step shows its conclusion and its time, for example `restore / Post restore: success (7m 31s)`. A failed step is an error line. A skipped step is one line.
  - As soon as a step is completed, its log is copied, line by line, while the rest of the run goes on. Lines of one step are written together and each starts with `[job / step]`, so jobs that run in parallel never mix. A line also shows the time GitHub gave it, as `HH:MM:SS` in UTC, because the line reaches Yumdrake after it was printed. Colour codes are removed. `::error::` and `::warning::` messages show as error and warning lines, and a group of lines starts with `>`.
  - At most 10,000 lines of one step are copied. Then one line says how many more there are and gives the job's link. At most 32 MiB of one step's log is read, and a line longer than 16 KiB is cut.
  - A log that GitHub does not have yet is asked for again at the next poll. When the run ends, the leg reads the logs it still misses for up to 1 minute, so the result is not held up. A log that still cannot be read gives one warning with the job's link. Cancelling the leg or the timeout copies the logs of the steps that had finished.
  - A problem with the logs never changes the result of the step and never counts as a failed read of the run. It needs **Actions: read** on the repository, which the connection already has.
  - The log shows only the run attempt the leg started. When someone re-runs the workflow in GitHub after the leg has ended, the leg does not follow that run.
  - **Who sees it.** Anyone who may see the run's log in Yumdrake sees these lines, also a person who has no access to the repository in GitHub. GitHub hides only the secrets that are registered in GitHub, as `***`. A value a workflow prints in another form, or one it never registered, is shown as it is, and Yumdrake does not hide it. Do not print secrets in a workflow that a Yumdrake step runs.
- **Never twice.** Each leg sends the start request once. The leg follows only the run whose id GitHub gave in its answer to that start, and never a run it found by searching, because a search cannot tell its run from another leg's, another job's or a person's. When the start got no answer, the answer named no run, or the record of the start was lost, the leg looks for 60 seconds only to tell you which runs exist, then ends **unknown**, naming at most five of them by link (or saying none appeared), and a person decides. The same holds after a restart or a takeover. `retry` is not allowed on the step. The timeout is counted from the first attempt's wait, so a restart does not begin it again.
- **Cancel.** Cancelling the leg asks GitHub to cancel the workflow run; the leg then ends cancelled. When the `timeout` passes first, the run is cancelled the same way and the step fails.
- **One start for each service.** A group's step has one leg for each service, so a group of three services starts the workflow three times. Use a group with one service for a workflow that should start once.
- **Counted as a change.** Like `lambda-invoke`, the step counts as a change for approval and the cross-account rules, because a workflow can do anything. It takes no lock and cannot be restored. It needs a version only when a field writes `{version}`.

### terraducktel-apply

```yaml
- name: apply-network
  use: terraducktel-apply
  connection: main
  workspace: { tags: { team: payments, env: "{env}" } }
  variables: { image_tag: "{version}" }
  secret_variables: { db_password: payments_db_password }
  allow_destroy: false
  approve: { groups: [platform], users: [alice@example.com] }
```

Applies a Terraform workspace that TerraDuckTel holds, after a person has approved its plan in Yumdrake.

- **Plan.** At plan time the step resolves the workspace through the connection (Admin, TerraDuckTel), checks that the key can see it and that only one matches. The plan shows the workspace, the connection, the drift status and who may approve; a locked workspace state is a warning in it. `secret_variables` are pinned to Secrets Manager ARNs, as in `run-code`.
- **Run.** The step creates an apply run and waits for the plan. It shows the add, change and destroy counts, the changed addresses, the policy and Checkov results, the cost estimate and a link to the TerraDuckTel run, on the run page.
- **Destroy guard.** A plan that destroys anything with `allow_destroy: false` is rejected in TerraDuckTel and the step fails.
- **No changes.** A plan that changes nothing ends the step as succeeded, with no approval. The TerraDuckTel run is rejected or cancelled.
- **Approval.** Otherwise the people named in `approve` approve the plan in Yumdrake, between the plan and the apply. The person who started the run never counts.
- **Apply.** After the approval the step has TerraDuckTel apply the plan, and waits until the run is `applied`. A failed apply fails the step, with the error output of TerraDuckTel in its log.
- **Approved in TerraDuckTel.** If the TerraDuckTel run moves to `applying` without an approval in Yumdrake, the step records who approved it in TerraDuckTel, sends an alert and carries on. It does not fail.
- **Cancel.** A cancel before the apply cancels the TerraDuckTel run. During the apply, the step waits for the outcome, because TerraDuckTel does not cancel an apply.
- **Locks.** The step locks the connection and the workspace together when the run starts, and holds the lock through the approval wait, so two Yumdrake runs never queue applies on one workspace.
- **Not restored.** Yumdrake does not undo the apply. A restore lists the step as not undone, with a link to the TerraDuckTel run.
`timeout` is not allowed on the step: the waits (plan, approval, apply) come from the connection, set in **Admin, TerraDuckTel**. `allow_failure` is refused on this step.

### terraducktel-plan

```yaml
- name: plan-network
  use: terraducktel-plan
  connection: main
  workspace: net-{env}
  expect: no-changes
```

Plans a TerraDuckTel workspace without applying it. The run ends `planned` in TerraDuckTel. It takes the same `connection`, `workspace`, `branch`, `variables` and `secret_variables` as `terraducktel-apply`, and shows the same summary.

- **Expect.** With `expect: no-changes` the step fails on any change, so it works as a drift gate. Left out, any plan passes.
- **Approval.** The step asks for no approval, and has no `approve` field.
- **Counts.** The step's outputs are the plan's counts, as in the table above.

### terraducktel-drift

```yaml
- name: drift-network
  use: terraducktel-drift
  connection: main
  workspace: net-{env}
  fail_on: drifted
  max_age: 24h
```

Reads the latest drift report of a workspace. It starts no run and changes nothing.

- **Drift.** With `fail_on: drifted` the step fails when the report shows drift, and its failure names the counts and up to 20 drifted addresses. Left out, the step succeeds whatever the report shows, as long as there is a report.
- **Age.** With `max_age` the step fails when the report is older than it, or has no detection time. A missing report (404) fails the step whether or not `max_age` is set.
- **Outputs.** `workspace_id`, `drifted` and `detected_at`.
- **Timeouts.** Not allowed, as on `terraducktel-apply`.

### http-request

```yaml
- name: status-page
  use: http-request
  group: backends
  method: POST
  url: "https://status.example.com/api/maintenance"
  headers: { X-Source: "yumdrake-{env}" }
  secrets: { Authorization: status_page_token }
  body: '{"state": "started", "service": "{service}", "version": "{version}"}'
  expect_status: 201
  expect_text: '"ok":true'
  timeout: 30s
```

Tells another system what the job is doing: opens a maintenance window on a status page, flips a feature flag, calls a webhook. `verify` only reads; this step sends.

- **Fields.** `method` and `url` are required. `headers`, `secrets`, `body`, `expect_status`, `expect_text` and `timeout` are optional; the rules of each are in the table of steps fields above. The credential of the other side goes under `secrets` (header name: secret name), never under `headers`. `when`, `needs`, `max_parallel` and `allow_failure` work as on `lambda-invoke`. `retry` is refused: `retry is not allowed on http-request steps: repeating them is not known to be safe`.
- **Plan.** The plan pins the method, the filled-in address, the plain headers filled in, the body filled in (an `{steps.x.y}` is left as written and filled when the leg starts), what is expected and the timeout, and for each secret the header name, the secret name and its ARN. It shows `POST https://status.example.com/api/maintenance`, the headers, `Authorization ← secret status_page_token`, the body, what is expected and `sent once; an unanswered request is never repeated`. The approver sees exactly what will be sent, except the values of the secrets, which the plan never reads. The plan checks the secrets as `run-code` does (`secret "x" is not defined in Admin, Secrets`; `secret "x" is in account 111111111111, but step "status-page" runs in Yumdrake's own account`; `the step uses secrets, but YUMDRAKE_SECRETS_ACCOUNT is not set on the runner`), because the runner sends the request, in Yumdrake's own account. It also resolves the host once (nothing is connected or sent) and judges every address it has: `the URL resolves to an address http-request may not call` (loopback, link-local, metadata and similar, never allowed), `the URL resolves to a private address; the operator can allow it with YUMDRAKE_HTTP_REQUEST_ALLOW`, or `could not resolve status.example.com`.
- **Run.** Before sending, the runner reads each secret once, with its own identity. The leg fails, and nothing is sent, when a value is shorter than 4 characters (it cannot be masked), holds a line break or a control character (`secret "x" cannot be sent as a header: its value has a line break or a control character`) or cannot be read (the log names the secret and the AWS error code only). Outputs are filled into the body, which must still be valid JSON. Then the request is sent once. The connection goes to an address that was checked, over TLS 1.2 or later with the trust store of the runner's image (a private certificate authority is added when the image is built; there is no way to skip the check and no client certificate), with no proxy, no cookies and no connection reuse; the connect timeout is 5 seconds and the request's own is `timeout`. The request carries `User-Agent: yumdrake-http-request`. A redirect is never followed: a 3xx is the answer, so the body and the secret headers never travel to a second address. At most 1 MiB of the answer is read, and its headers are neither kept nor logged.
- **Never twice.** The send is one recorded operation of the leg, and nothing sends it again: not a restart, not a takeover by another runner, not **Check again**, and not Go's own transport. A 429 or a 503 is an answer, not a reason to send again; only a new run sends again. This is also why there is no `retry` and no idempotency key.
- **The outcome.**

  | What happened | The leg | Message |
  | --- | --- | --- |
  | Nothing was written to a connection: a refused address, no such host, a connect or TLS failure | `failed` | a refused address reads as the plan does: `the URL resolves to an address http-request may not call`, `the URL resolves to a private address; the operator can allow it with YUMDRAKE_HTTP_REQUEST_ALLOW`, or `the URL is not allowed by the runner's settings`; no such host, a connect or TLS failure reads `could not reach <url>`, `could not reach <url>: no such host` or `could not reach <url>: TLS error` |
  | The request was written, but no complete answer came: a timeout, a reset, the runner stopped, the result could not be recorded | `unknown` | `no answer from <url>: the request may have been received, so it was not sent again` |
  | An answer, with the wrong status | `failed` | `<url> answered 503, expected 201` |
  | An answer, without `expect_text` | `failed` | `<url> answered 200 but the answer does not contain the expected text` (`… but its first 1 MiB does not contain the expected text` for a longer answer); the detail shows `the answer begins: …`, masked |
  | An answer, with the status and the text expected | `succeeded` | |
  | A restart, a takeover or Check again, and the answer was recorded | judged again | `Using the answer an earlier attempt recorded; the request is not sent again.` |
  | A restart, a takeover or Check again, and the send was recorded but no answer | `unknown` again | `an earlier attempt sent the request and its answer was not recorded: it may have been received, so it was not sent again` |
  | A restart, a takeover or Check again, and the send is recorded as failed | `failed` | |

  "Not sent" is claimed only when nothing was written, so every doubtful case is `unknown`, never `failed`: a failed leg releases the run and invites a new one. An unknown send is settled by a person: look at the other system, then Mark succeeded or Mark failed (see [Handle a failed or unknown run](how-to/handle-a-failed-or-unknown-run.md)). **Check again** can only settle a leg whose answer was recorded.
- **Cancel.** Before the send the leg ends cancelled. During it, the leg waits for the answer or the timeout and reports what happened.
- **Log.** `POST <url without query>`, one line `Authorization ← secret status_page_token (masked in this log)` for each secret, the status, and `Answer: ` with the first 2000 characters of the answer. A query in a URL (often a token) is never shown, in the log or in an outcome, and Go's own error text, which quotes the whole URL, is never copied. The answer is masked with every secret of the run before it is recorded, so a server that echoes a header back shows `***`. If the run's secrets cannot be read to mask the answer, the request is still sent, but the answer is not recorded or shown and the `result` output is empty; the log says so.
- **Outputs.** `status` (the code) and `result` (the first 1024 characters of the masked answer). `result` is a value from outside Yumdrake, so it is settled like that of `lambda-invoke`: control characters are removed, and it is refused when it holds a signed link or the value of a secret. See [Outputs of other actions](#outputs-of-other-actions).
- **One request for each service.** A group's step has one leg for each service, so a group of three services sends three requests. Use a group with one service for a request that should be sent once.
- **Counted as a change.** Like `lambda-invoke` and `github-workflow`, the step counts as a change for approval and the cross-account rules, because the other side can do anything. It takes no lock and touches no other AWS account. It needs a version only when a field writes `{version}`.
- **Not restorable.** Yumdrake cannot know what the other side did, so the plan says `cannot be restored`. To undo, write the opposite request in `on_failure.steps`.
- **Where.** In `steps`, `on_failure`, `on_success` and `always`, in a steps file and an `include`, and inside a job that `run-job` starts. Closing a maintenance window in `always` is the main use. `allow_failure` is allowed (a status page that is down should not fail a deploy); an `unknown` send is not covered by it, as for every action.
- **Not in this version.** `GET` and `HEAD`, other bodies than JSON, `retry` and an idempotency key, following redirects, a proxy, client certificates, skipping the TLS check, secrets in the address or the body, a prefix beside a secret, inputs and outputs in the address, response headers or fields as outputs, and polling until a status.

### run-job

```yaml
- name: deploy-frontends
  use: run-job
  job: deploy-frontends
  versions: same
  inputs: { clear_cdn: "true" }
  needs: [deploy-backends]
  timeout: 2h
```

Starts another job of the repository in the same environment and waits for it, so one release can be several jobs that stay runnable alone.

- **Planned and approved together.** Creating the run plans the started job too, recursively, with the checks of a run of it. The plan shows its plan under the step, its problems are the run's, and its accounts, change classes and locks count for the run's approval and locks. One approval covers the tree. You must be allowed to run every job in it, and an approver must be allowed to approve every job in it; a refusal names the job. The started job is pinned: when the step starts, the run is made from the plan that was approved, never planned again, whatever the job files or the inventory say by then. If something pinned can no longer be carried out, the step fails and says what.
- **Visibility.** Someone who may see the run but not the started job sees that a run was started by the step, but not its number, state, job id, steps, services, plan or log; the number is left out of the step's detail and outputs too, and the log of the run that starts it holds only `Planned job <id> for step <name>` and problems, never what the plan of the started job found.
- **Exactly one run.** The orchestrator creates the run in the transaction that records its number on the step, so a restart or two orchestrators at once start one. The step ends when that run does; a restart finds the run again.
- **Result.** The run succeeded: the step succeeded. It failed (also "Failed afterwards"), partially succeeded or was cancelled: the step fails, naming the run and how it ended. It needs reconciliation: the step keeps waiting and the run shows why. The step's `timeout` (default 2 hours, at most 12) cancels the started run and fails the step. The started run's own automatic restore is its own business: the step ends as soon as it is final.
- **Locks.** The run holds the locks of the whole tree from the start; the started run takes none, so no other run can use those services between the steps.
- **Order.** Because the started run takes no locks of its own, nothing but `needs` keeps two runs of one tree off the same service. Every ordinary step of this job that has a leg on a service (a lock) that the started job, or a job below it, changes must be ordered against the `run-job` step through `needs`, directly or through other steps, in either direction; two `run-job` steps whose jobs share a service likewise; the same holds inside each started job. The steps of `on_failure`, `on_success` and `always` run after these and need nothing. A `needs` on a step that failed or was skipped (without `allow_failure`) skips the later step, and a step left out by `when` passes its own `needs` on, so a `needs` always means the later step starts only after the earlier one has ended, or does not run at all. A `needs` at `service` scope orders only the legs of the same service. Not ordered is a problem of the run, naming both steps and the service: `steps "deploy" and "frontends" both change service "s1" and neither needs the other`. Where the files already show it (the same job started by two steps with no order, or a group of this job whose services the started job also lists) the files are refused when they are read.
- **`{run}`.** In the plan of a started job `{run}` is the number of the run the step starts, not of the run that starts it: the plan shows it as written and the number is filled in when that run is created, so two runs of one job get different workspace paths, keys and tags. Each level of a tree gets its own number when its run is created. The text `YUMDRAKE-STARTED-RUN-NUMBER` stands for that number inside the plan, so it is reserved: it is refused in any file when it is read, and in the versions and input values of a run.
- **Capacity.** The started run counts against the environment and account limits like any run. Freeze and quota are checked once, when the run is created.
- **Cancel.** Cancelling the run cancels the started one; cancelling the started run fails the step.
- **After the run.** It is a run-job step of its own: refused in `on_failure`, `on_success`, `always` and in steps files, it takes no `group`, no `max_parallel`, no `batch`, no `retry`; `when` may use `{env}`, `{label}`, `{account}` and `{input.x}`; `needs` must be at step scope. `via` of the started run is `run-job`; a `new-version` trigger of the started job does not count it as its own run. `notify` of that job works as for any run, and the started-by run's finished message names the runs it started.
- **Not built yet.** Restoring a run that started others is refused with a message that lists them: restore each one from its own page, the last started first. For the same reason `on_failure.restore: true` is refused, when the files are read, in a job that has `run-job` steps (restoring a run that started others is refused). Running the failed services again starts the job again only when the earlier run of it did not succeed.

### approval

```yaml
- name: go-ahead
  use: approval
  needs: [smoke]
  from: {groups: [release-managers]}
  required: 2
  expires: 4h
```

Pauses the run at this point until people approve it. The step has no group, so it has one leg per run, and it changes nothing. The run keeps its locks while it waits.

- **Who is asked.** The people in `from`, from the run page, the Approvals page, `yumdrake approvals list` (which also lists open mid-run approvals) and `yumdrake approvals approve-step <id>` or `reject-step <id>`. The Slack message goes where job approval messages go: `approval.slack`, or `notify.slack` when that is left out.
- **Outcome.** `required` distinct people approving lets the step succeed and the run go on. One rejection, or no decision by `expires`, fails the step and so the run, and `on_failure` runs as usual. Cancelling the run cancels the request.
- **Who may approve.** `from` only narrows the people who may approve. Each approver also needs `approve` for the environment, administrators are bound by `from` too, the person who started the run never counts, and each person decides once. See [Mid-run approvals](security.md#mid-run-approvals).
- **Not allowed** with `group`, `max_parallel`, `batch`, `timeout`, `retry` or `allow_failure` (`expires` is its length), and not in `on_failure`, `on_success` or `always`.
- **Audit.** Each decision is recorded as `step_approval.approve`, `step_approval.reject` or `step_approval.expire`.

See [Ask for approval in the middle of a run](how-to/ask-for-approval-in-the-middle-of-a-run.md).

### requires

```yaml
requires:
  - job: deploy-backends      # may be this job itself
    label: staging            # or  environment: stg-01
    when: { labels: [prod] }  # which runs of this job the rule is for
    same_version: true        # default
    within: 7d
```

A rule of the job, so promotion does not depend on people remembering it. A run of this job in a `prod` environment starts only when every selected service has, in a `staging` environment, finished a run of `deploy-backends` with the same version, not longer than 7 days ago. A run that does not meet the rule is refused.

- **Limits.** At most 5 entries. `job` is required and names a job of the same repository. Give exactly one of `label` and `environment`. `when.labels` is required and lists labels this job offers; an entry on the job itself may not name its own target in `when.labels` (see [Common mistakes](#common-mistakes)).
- **`same_version`** is `true` by default. It needs a group of the job that takes a version. Use `same_version: false` with `within` for a job without versions, or for "the backup ran here in the last hour".
- **`within`** is a whole number followed by `h` or `d`, from `1h` to `365d`. It is required with `same_version: false`. Days are written `d`: `7 days` is refused.
- **Duplicates.** Two entries with the same `job`, the same target and overlapping `when.labels` are refused (`requires[1] repeats requires[0]`). No placeholder may appear anywhere in the block.
- **No cycle check.** Two jobs that wait on each other are both refused, and each refusal names the other job. Entries are conditions, not starts.
- **`environment`** must be an environment the required job can run in, checked against the inventory when the job files are read. A change to the inventory that breaks the entry makes the job a problem at the next sync, as other cross-file rules do.
- **Environment labels** are read from today's inventory. Relabel an environment and the runs made under its old label count under the new one.

What satisfies an entry:

- **Which runs count.** Deploy runs of the required job, in an environment that has the entry's label or is the entry's `environment`. It does not matter who or what started them: a person, a schedule, a trigger, a `run-job` step, or a re-run of failed services. Restore runs never count.
- **Per service and version (`same_version: true`).** Each selected service that takes a version must have a qualifying run at exactly the version the new run gets, honouring a per-service version override. Different earlier runs may satisfy different services. Services of a group that takes no version are not looked at by this entry.
- **A run qualifies for a service** when it ended `succeeded` or `partially_succeeded`, the service has an ordinary step in it at that version, every ordinary step of the service in it succeeded (a failed step with `allow_failure` is ignored), no `run-job` step of the run failed (for any service), it was not restored (a restore that was started or is still open withdraws it; one that was cancelled before it started, rejected, expired or invalidated does not), and it finished no longer ago than `within`, measured at the moment of the check. A run that ended `failed` never qualifies, including one that says `Failed afterwards`. A run started by a `run-job` step counts as a run of its job.
- **The newest attempt decides, per environment.** In each matching environment, only the newest finished run that has the service at that version is looked at (`cancelled`, `rejected`, `expired` and `invalidated` runs are ignored). So a later failed deploy of the same version in `stg-01` withdraws an earlier success there, while a success in `stg-02` still satisfies the entry. The service is met when that newest run qualifies in at least one matching environment. A restore that brings the environment back to that version does not make it qualify again: only a deploy run does.
- **Per run (`same_version: false`).** Some run of the required job, in a matching environment, ended `succeeded` within `within`, was not restored, and is the newest finished run of that job there. Services and versions are not compared.
- Every entry that applies to the run must be met.

When it is checked:

- **When the run is created,** however it is started. A refused run is not created. The answer names the entry and then each service, with its own reason, that is not met, for example `api 1.4.2: no run of deploy-backends in staging has deployed it`.
- **Again when the run leaves `queued`**, for example after an approval or a wait for a freeze or a lock. If the rule is no longer met then, the run ends `failed` with `No longer allowed by requires: ...` and nothing is changed. A run that is already running is not checked again.
- **Never for a restore.** A restore is never refused, so getting out of a bad state does not depend on this rule.
- **Schedules and triggers** are checked each time they fire. A firing that is refused is recorded with the reason. When the file is read, a `new-version` trigger whose job has a rule for the trigger's environment gets a warning, because the required run cannot exist yet for a new version: `trigger new-backend will be refused until deploy-backends has run in staging (requires)`.
- **No override.** Nobody skips the rule, administrators included. The ways out are to run the required job first, or to change the rule in the job file, which is reviewed in Git.

### on_failure

```yaml
steps:
  - name: stop-cron
    use: events-rule
    group: schedulers
    do: disable
  - name: deploy
    use: ecs-deploy
    group: backends
    needs: [stop-cron]

on_failure:
  steps:
    - name: start-cron-again
      use: events-rule
      group: schedulers
      do: enable
    - name: tell-oncall
      use: slack-message
      group: backends
      channel: "#oncall"
      text: "Deploy of {service} to {env} failed (run {run})"
      needs: [start-cron-again]
  restore: true
```

Steps that run only after a run has failed, and whether Yumdrake then restores what the run changed. Both keys are optional, but the block must set at least one.

- **Steps.** At most 10, written like the steps above (`needs`, `when`, `retry`, `timeout` and the fields of their action work). A failure step may need only another failure step, and an ordinary step may not need a failure step. Step names are unique across the whole job. `include` is not allowed here. Not allowed: `copy-config`, `ecs-deploy`, `lambda-deploy`, `s3-publish` and `ecr-promote`, which change what runs rather than clean up: `step "x" uses ecs-deploy, which on_failure.steps does not allow`.
- **Planned and approved with the run.** The failure steps are in the plan under "If the run fails", their locks are taken with the run's, and a failure step that changes another account triggers the same approval rule as an ordinary step. A failure step whose `when` is false for a service has no leg for it.
- **When they run.** Once every ordinary leg is final and the run would end `failed` or `partially_succeeded` (some service did not get through), the steps are released: the run page says `Running the steps for a run that failed or partly failed` and the run keeps its locks until they are done. They run once, even across restarts of the orchestrator. They never run for a run that succeeded or was cancelled, or while a leg is `unknown`; once a person settles the unknown leg as failed they run. A person can cancel them, and the run still ends in the state its ordinary steps give it (`failed` or `partially_succeeded`). If a person releases the locks of a run by hand, its failure steps and automatic restore are skipped and the run says so.
- **The end reason is kept.** If a failure step fails, the run's reason is the usual one for its end state (`no step succeeded` or `some steps did not succeed`) plus ` Also failed afterwards: <step>`, and the finished Slack message lists the failed step and service. The failure steps do not count towards "services updated" or "top failing services". A run that had to be reconciled by hand gets a second finished message with its final outcome.
- **restore: true.** After the failure steps and then the `always` steps, Yumdrake creates the restore run that the Restore button would for that run, as the person who asked for it: every service the run changed, for a `failed` and a `partially_succeeded` run alike. The automatic restore also runs after a person cancelled the failure steps. It goes through every check of a manual restore: that person's permission at that moment, approval, open-run quotas and freezes. A restore that cannot be made leaves the run as it is and says why on the run page, in the audit log and in the finished message: `Could not restore automatically: <reason>` (`internal error` when something unexpected broke; the run log has the details). A run that changed nothing gets no restore. The finished message says `Restore run #N started automatically` when one was made. The restore run has no failure steps and never restores itself, and "Run the failed services again" builds a fresh run with its own failure steps. After an automatic restore of a partly failed run, start a full run instead: re-running only the failed services would leave the environment mixed (the failed services on the new version, the others restored to the old one).

### on_success and always

```yaml
on_success:
  steps:
    - name: tell-team
      use: slack-message
      group: backends
      channel: "#deploys"
      text: "{service} {version} is live in {env}"

always:
  steps:
    - name: start-cron-again
      use: events-rule
      group: schedulers
      do: enable
```

`on_success` holds steps that run only after a run whose ordinary steps all succeeded (tell the team, tag the release). `always` holds steps that run whatever the outcome (switch a scheduler back on, lift a maintenance page). Each block has only the key `steps`, which is required. There is no `restore` here.

- **Steps.** The rules of `on_failure.steps`: at most 10 each, written like ordinary steps (`needs`, `when`, `retry`, `timeout` and the fields of their action work), the same refused actions (`copy-config`, `ecs-deploy`, `lambda-deploy`, `lambda-alias`, `lambda-shift`, `s3-publish`, `ecr-promote`: `step "x" uses ecs-deploy, which on_success.steps does not allow: they cannot deploy a version`), no `include`, names unique across the whole job. A step may `need` only steps of its own block, so no step waits across blocks, and a step reads `{steps.<name>.<output>}` only from a step of its own block (an ordinary step may have failed or been skipped, and the plan cannot tell). `{input.<name>}` is checked in every block.
- **Switching traffic.** `on_failure` and `always` steps may use `cf-origin`, `route53-record` and `github-workflow`, and every other action except the seven refused above, so a job can switch traffic or start a workflow after a failed deploy if its author writes that. Nothing else in Yumdrake does it for you. The approver sees these steps in the plan, under "If the run fails" and "In every case", marked by block, and approves them with the run.
- **Planned and approved with the run.** Both blocks are in the plan, under "When the run succeeds" and "In every case", with their locks, accounts and capacity taken like any step's, and approved with the run. A step whose `when` is false for a service, or whose group has no selected service, has no leg.
- **When they run.** Once every ordinary leg is final, in this order: the `on_success` steps if every ordinary leg succeeded, or the `on_failure` steps if the run would end `failed` or `partially_succeeded`; then the `always` steps; then the automatic restore of `on_failure.restore`, if it applies. A block runs once, even across restarts of the orchestrator, and starts when the one before it is over, whether or not that one succeeded. While they run the run page says `Running the steps for a finished run` (the `on_failure` text stays for its own steps) and the run keeps its locks. A person can cancel them: the `always` steps then do not run, and the end reason ends with `The always steps did not run: the run was cancelled.` (the finished message repeats it). Neither block runs after a cancel before the ordinary steps ended, or while a leg is `unknown`: once a person settles the unknown leg the run goes on where it was. The `on_success` steps of a failed run and the `on_failure` steps of a succeeded run are skipped, and so is a block that was never released when a person releases the run's locks by hand (the run says so in its note).
- **How the run ends.** A run whose ordinary steps all succeeded and whose `on_success` or `always` step then failed ends `failed` with the reason `Failed afterwards: <step>` (several steps are listed with commas). The deploy itself did not fail, so this does not start the `on_failure` steps (no loop) and does not start an automatic restore; the finished Slack message says `Failed afterwards: <step> for <service>`. A run that failed or partly failed keeps its state and reason, with ` Also failed afterwards: <step>` added when an `always` step failed too, and its automatic restore still runs. The steps of these blocks do not count towards "services updated" or "top failing services". A leg of these blocks with an unknown outcome sends the run to `needs_reconciliation`; its final outcome is announced once more (a second finished message) after a person settles it.
- **Run the failed services again.** It builds a fresh run of the job with its own blocks, for the services whose ordinary steps failed, were skipped or were cancelled. A step of these blocks that failed never selects a service: a run whose only failure is one of them is refused, because a run of the ordinary steps would change nothing.

### retry

```yaml
- name: smoke
  use: verify
  group: backends
  url: "https://{service}.{env}.example.com/health"
  retry:
    attempts: 3
    wait: 30s
```

- **Where.** Only on actions that are safe to repeat: `verify`, `git-checkout`, `run-code`, `cf-invalidation`, `ecs-scale`, `ecr-promote`, `k8s-wait` and `s3-action` with `do: get`. Elsewhere: `retry is not allowed on <action> steps: repeating them is not known to be safe`, and on the other `s3-action` steps `retry is only allowed on s3-action steps with do: get`.
- **What is retried.** A leg that ended `failed`, for that service alone. Not retried: an `unknown` outcome (use "check again"), a cancelled leg, a leg of a run being cancelled, and a failure of the plan stage. A leg that fails with tries left does not fail the run: it waits `wait` and is queued again as a new try that starts clean, with nothing remembered from the failed one. `timeout` applies to each try.
- **Shown.** The log says `Try 1 of 3 failed: <reason>. Trying again in 30s.` The run page shows `try 2 of 3` on the leg, and `succeeded on try 2` once it passed after a retry. After the last try the run fails with the last reason prefixed `after 3 tries: `.
- Steps that `need` the step wait through its retries and see only the final result. `run-code` keeps its own `retries_on_interruption` for a Spot reclaim inside one try; `retry` counts whole failed tries on top of it. Restore and "run the failed services again" are not affected.
- A bad `retry` is refused with `retry attempts ...` (not 2 to 5), `retry wait "x" is not a duration such as 30s or 2m` or `retry wait "x" must be between 0s and 10m`.

### allow_failure

```yaml
- name: warm-cache
  use: lambda-invoke
  group: functions
  allow_failure: true
```

For a step that is worth trying but not worth failing a deploy over (warming a cache, posting a marker).

- **What it means.** A leg of the step that ends `failed`, after its `retry` tries, is shown as `failed (allowed)`. It does not fail the run, does not release `on_failure`, never starts the automatic `restore`, and the steps that `need` the step run even though it failed (a step that needs `warm-cache` runs after `warm-cache` failed, with no output from it), for that service and for a whole-step need (`scope: step`). The leg stays a failed leg in the numbers: the analytics "top failing" list counts it, and the leg's own reason is kept.
- **The end.** A run whose only failures are allowed ends `succeeded`, with the end reason `Succeeded with warnings: warm-cache failed for api, web` (up to 5 services per step, then `and N more`). The API's state stays `succeeded`; `summary.allowed_failures` lists the legs, and each leg has `allowed: true`. The run page, the run lists and the command line say `with warnings` beside the status, and the finished Slack message says `Succeeded with warnings` and lists `Allowed to fail: <step> failed for <service> (<reason>)`. A run that also had a real failure ends `failed` or `partially_succeeded` as usual and the message lists the allowed failures after its own. Schedules' last result, analytics and the running-versions record read the run as succeeded.
- **Never allowed.** An `unknown` outcome still waits for a person (`needs_reconciliation`, locks held) and still skips the steps that need it; a cancelled leg is not a failure, and a cancel still cancels. A leg a timeout ended is a failure (or unknown, when the change may have been made) like any other and is allowed only when it is `failed`. A leg skipped because a step it needs failed (without `allow_failure`) is not allowed.
- **Run the failed services again.** A service that failed only legs of steps with `allow_failure` is not run again: the button counts it as updated. A service with a real failure is run again with all its steps, as always.
- **Refused with `on_success`.** When `on_success.steps` holds a step that changes what runs (`cf-origin` or `route53-record`), no ordinary step may have `allow_failure`: `allow_failure is not allowed on step "migrate": step "switch" of on_success.steps changes what runs, and it would run after a failure`. `always` and `on_failure` are not affected.
- **Refused.** A step a deploy step needs, directly or through other steps in the same job: `allow_failure is not allowed on step "migrate": step "deploy" needs it and changes what runs, so it must not run after a failure`; the deploy steps are `copy-config`, `ecs-deploy`, `lambda-deploy`, `lambda-alias`, `lambda-shift`, `s3-publish`, `ecr-promote`, `cf-origin` and `route53-record`. On the actions that change what runs in production: `allow_failure is not allowed on <action> steps: a failed deploy must fail the run` for `copy-config`, `ecs-deploy`, `lambda-deploy`, `lambda-alias`, `lambda-shift`, `s3-publish`, `ecr-promote`, `cf-origin` and `route53-record`. A step that reads the workspace files or an output of a step with `allow_failure` (it needs the step) is refused: `step "x" reads what step "y" writes, and "y" may fail (allow_failure: true), so what it writes may not be there`. In a steps file the value must be `true` or `false` written out: `{param.x}` is refused (`{param.x} cannot be used in allow_failure`).
- **In on_failure.steps.** It works there: a failure step that failed with `allow_failure` is not named in ` Also failed afterwards: ` and does not change how the run ended.
- **The plan.** The approver sees `allow_failure` on the step in the plan (it is part of what the approval is for), in the plan panel and in `yumdrake run` and `runs show`.

### batch

```yaml
- name: deploy
  use: ecs-deploy
  group: backends
  batch:
    size: 2
    wait: 2m
```

Rolls the step out in fixed waves of `size` services, and stops at the first wave that does not pass, so a broken version does not reach every service. `batch` is allowed on every action, unlike `retry`.

| | `max_parallel: 2` | `batch: {size: 2}` |
| --- | --- | --- |
| Shape | A sliding window: when one leg ends, the next one starts. | Fixed waves: the second wave starts only when every leg of the first has ended. |
| A leg fails | The other legs of the step still run. | The legs of later waves are skipped. |
| Pause | None. | `wait` after each wave that passed. |

- **Fields.** `size` is required: a whole number from 1 to 100. `wait` is optional: a duration from `0s` to `1h`, default `0s`. Parser messages: `batch must be a mapping`, `missing required field "size"`, `unknown field "x" in batch`, `batch size is 0, must be between 1 and 100`, `batch wait "soon" is not a duration such as 30s or 2m`, `batch wait "2h" must be between 0s and 1h`.
- **Members and order.** The step's legs (the selected services, after `when` and the block rules) are cut into waves of `size`, in the order the job file lists the group's services; the last wave may be smaller. To send a canary first, list it first in the group and use `size: 1`.
- **A wave passes** when every leg of it has succeeded, or failed on a step with `allow_failure`. The next wave opens once the one before has passed and `wait` has gone by since the last of its legs finished.
- **A wave stops the step** when all its legs are settled and at least one is `failed` (after its `retry` tries), `skipped`, `cancelled` or `unknown`. Every pending leg of the later waves is then skipped, with the reason `not started: batch 2 of 4 did not succeed (api failed)`, and the run log names the skipped waves. A wave that has opened runs to its end: its legs are never cut short.
- **The run** then ends as it does for skipped legs: `partially_succeeded`, or `failed` when nothing succeeded. Steps that `need` the step are skipped, `on_failure` and `always` run, and the automatic restore runs.
- **`retry`.** A failed leg with tries left is not settled, so the wave waits through its tries; only the last failure stops the waves.
- **`allow_failure`.** An allowed failure does not stop the waves, and the run can still end `succeeded` with warnings.
- **`unknown`.** An unknown leg stops the later waves like a failure, and the run waits for a person (`needs_reconciliation`). Settling the leg as succeeded afterwards does not start the skipped waves; "Run the failed services again" does.
- **`needs`.** A need on the whole step waits for every wave. A need with `scope: service` starts for a service as soon as that service's leg has succeeded, without waiting for its wave or `wait`. A leg skipped by its own `needs` stops the later waves.
- **`when`.** Decided when the run is planned, so the waves are made of the legs that exist. A step with one leg, or with `size` at least the number of its legs, has one wave: nothing waits.
- **Locks and limits.** Locks are held through every `wait`. The environment and account limits can hold back legs of an open wave; the wave is over when all its legs are. `timeout` applies to each leg and try, as on any step; `wait` is not part of it.
- **Cancel.** A cancel during a wave or a `wait` cancels the pending legs and ends the run as cancelled, as any cancel does.
- **Restore and "Run the failed services again".** The automatic restore does not batch: it covers what the run changed, as today. "Run the failed services again" starts a new run whose waves are cut again from the services that failed, were skipped or were cancelled, so it covers the failed service and every wave that never started.
- **Refused.** With `max_parallel` on the same step: `step "deploy" sets both batch and max_parallel: batch runs a few services at a time and stops at a failure, max_parallel only limits how many run at once. Use one`. On `run-job`: `batch is not allowed on run-job steps: the step makes a single leg for the run`. In `on_failure`, `on_success` or `always`: `batch is not allowed on steps of <block>: they run after the run and are not rolled out in batches`.

### slack-message

```yaml
- name: tell-support
  use: slack-message
  group: backends
  channel: "#support"
  text: "{service} {version} is going to {env}"
  needs: [migrate]
```

Tells a channel something at a chosen point of a run. Today Slack otherwise hears only that a run started and how it ended.

- `channel` starts with `#`; in quotes, as an unquoted `#` starts a YAML comment. `text` is 1 to 2000 characters. Parser messages: `channel "x" must start with #`, `text must not be empty`, `text is 2001 characters, at most 2000 are allowed`, `retry is not allowed on slack-message steps: repeating them is not known to be safe`, `channel is only allowed on slack-message` and `text is only allowed on slack-message` on other actions.
- **One message per distinct text.** The step has one leg per service, like every step. Legs of one step with the same channel and the same filled-in text post one message between them: a text without `{service}` or `{version}` is posted once for the group, one with them once per service.
- **The token stays in the orchestrator.** The message goes through the notification queue that sends the other Slack messages, with a link to the run under it. The leg succeeds when the message is queued, and its log says `Queued for #support.` A message Slack later refuses is reported with the failed notifications (Admin, System health) and does not fail the run.
- The text you write is sent as written, so the job's author can write a mention such as `<!channel>`. Values filled in from vars and placeholders cannot add mentions or links: `<`, `>` and `&` in them are escaped. The plan and the command line show the values as they are.
- When Slack is not connected the plan fails: `step "x" posts to Slack, but Slack is not connected (Admin, Slack)`.
- The step changes nothing in AWS: it is no change to another account and needs no account. `retry` is not allowed on it.

### ssm-command

`ssm-command` runs one shell command on the EC2 instances that a service's `ec2` block selects by tag, through AWS Systems Manager (`AWS-RunShellScript`), and waits until every instance has run it successfully. The fields are in the table above. The rules:

- **Plain text.** `command` is never a template. Braces are the shell's (`${HOME}`, a block `{ ...; }`), and nothing is filled in. A steps-file param inside it is replaced as plain text.
- **Values only through `env`.** Before the command the runner writes one `export NAME='value'` line per entry, with the value in single quotes and each `'` written as `'\''`. A value is always data to the shell, and the command reads it as `$NAME`. A first line of `command` that starts with `#!` stays first.
- **Runs as root** on each instance, with that instance's role, network and disk. Nothing isolates the command: anyone who can change a job, a steps file it includes, or the `ec2` tags of a service can run it on the instances those tags select, so review those files and use the approvals of the environment. See [What ssm-command can reach](security.md#what-ssm-command-can-reach).
- **Pinned instances.** The plan lists the instances, and the run sends one command to exactly those ids, never to whatever carries the tags at send time. If the set has changed, or an instance is offline, nothing is sent.
- **Rolling.** `max_concurrency` (1 to 50, default 1) says how many instances run it at once. After the first failure Systems Manager starts no further instance, so instances already running finish and the others are not started.
- **Timeout.** `timeout` (30s to 1h, default 10m) is how long the command may run on one instance. The plan shows the longest time the leg can take: the number of rounds (instances divided by `max_concurrency`, rounded up) times `timeout` plus a minute. A longer time than 6 hours is refused. At the end of the time, or on a cancel after the send, the command is cancelled once; the step fails if every instance has then stopped, and ends unknown if one may still be running.
- **Lock.** It shares the lock of `ec2-action` for the same tag selector: a run of one waits for a run of the other.
- **Never sent twice.** Once the command is recorded it is only waited on, never sent again. If the send got no answer, Yumdrake searches Systems Manager for the command by its comment: found, the run carries on; not found after a second look, the leg ends unknown and nothing is sent. See [Handle a failed or unknown run](how-to/handle-a-failed-or-unknown-run.md).
- **Output.** The run log shows, for each instance, a header such as `i-0abc (jump-1): Success, exit 0`, then the last 50 lines of its stdout and then of its stderr. Each line is cut to 1000 bytes, control characters are removed, and the run's secret values are masked. Systems Manager keeps only the first 24000 characters of each stream, so later output is not there. These lines are shown to everyone who can see the run. The log holds at most 2000 lines and 256 KiB for a leg.
- **Never put a secret in `command` or `env`.** Yumdrake masks only the values of secrets that the run's `run-code` steps use. Let the command read a secret with the instance's own role. Commands and `env` values stay in the account's Systems Manager command history for 30 days.
- **Size.** The script the instances receive, with the `env` exports and the values filled in, is at most 61440 bytes. The plan checks it (`command size <step>`).
- **Platforms.** Linux only. The plan checks that each instance is managed by Systems Manager (`managed by Systems Manager <step>`) and is Linux (`Linux <step>`). An instance that is listed but not online yet is a note; the leg waits up to 2 minutes for it.
- **Not restorable.** Yumdrake cannot know what a command changed. The plan says `Runs as root on each instance. Not restorable.`
- **Outputs.** `command_id` and `instances`, see [Outputs of other actions](#outputs-of-other-actions).
- **Access.** Only the runner calls Systems Manager, with the environment's deployment role. The role needs `ssm:SendCommand` on the `AWS-RunShellScript` document and on the instances it may reach, and the read and cancel permissions. In the Terraform example set `enable_ssm_command = true` and `ssm_command_instance_tag`. See [Connect an AWS account](how-to/connect-an-aws-account.md).

### terragrunt-plan

`terragrunt-plan` plans Terragrunt units, and changes nothing. It runs one task in a run location (`run_in`) of the environment's account, with the code of the folder `from` (the repository a `git-checkout` step wrote). The task needs the image's Terragrunt (1.0.0 or later), Terraform or OpenTofu, and `sh`, `tar`, `curl` and `openssl`. The rules:

- **One unit or all.** Without `all`, `path` is one unit and the task runs `terragrunt run -- plan`. With `all: true` it runs `terragrunt run --all` over every unit below `path`, with the parallelism of Admin, Terragrunt.
- **What the plan shows.** Per unit: the number of resources to add, change, destroy, and the addresses in order. No value of any resource or output is shown; see [Terragrunt steps](security.md#terragrunt-steps).
- **Expect.** `expect: no-changes` fails the leg on any change, and the run page shows the changes that failed it. Without `expect` the step succeeds with any plan.
- **Retries.** The plan task is started again up to two times when Spot takes it; `retries_on_interruption` is not offered.
- **Timeout.** The plan timeout of Admin, Terragrunt, unless `timeout` is set (at most `6h`).
- **Outputs.** None. The result shows the counts as the run page's Terragrunt block.

### terragrunt-apply

`terragrunt-apply` plans the same way as `terragrunt-plan`, then applies exactly what it planned, and only after an approval. In order:

1. The plan task runs, and its plan files are kept encrypted in the run's workspace.
2. A plan that destroys anything fails the leg before any approval, unless `allow_destroy: true`.
3. A plan with no change ends the leg succeeded. Nothing is asked of an approver. With `outputs`, the outputs are still read, in a short output task, so later steps get them.
4. Otherwise the leg waits for the approval named by `approve`. The request shows the path, the commit and one line per unit with its counts; it shows no value. Rejected or expired, the leg fails. Cancelled, the leg is cancelled.
5. The apply task runs the saved plan files, with `terragrunt run -- apply <plan file>` (or `terragrunt run --all ... apply` with `all: true`). It never plans again. A saved plan that Terraform refuses as stale fails the leg with `the saved plan is stale: Terraform refused it, and Yumdrake never plans again in the same leg; run the job again`.
6. With `outputs`, the listed Terraform outputs are read and given to later steps as `{steps.<step>.<name>}`.

The rules:

- **Retries.** None. A reclaimed apply task fails the leg, because an apply is never repeated. `allow_failure` is refused (`allow_failure is not allowed on terragrunt-apply steps: a failed deploy must fail the run`).
- **Timeouts.** Without `timeout`, the plan task has the plan timeout of Admin, Terragrunt and the apply task has its apply timeout. `timeout` (at most `6h`) replaces both the plan and the apply timeout of the step's tasks. The approval waits for the approval timeout of Admin, Terragrunt, and is then expired.
- **Outputs.** Each name in `outputs` is one Terraform output of the unit, `[a-z][a-z0-9_]*`. `outputs` is refused with `all: true` (`outputs cannot be used together with all: true: with all, every unit has its own outputs`). An output the plan marks sensitive fails the leg before the approval, and a sensitive value is never given.
- **Cancel.** A cancel before the apply task starts ends the leg; the plan task is stopped, and the pending approval is withdrawn. Once the apply task has started, the leg waits for it to end.
- **Not restorable.** A run of the step cannot be undone by Restore.

A failed task ends with its own exit status, 10 to 17, which the run page words for each failure. See [Troubleshooting](troubleshooting.md#terragrunt-steps).

### helm-diff

`helm-diff` shows what a Helm release would change, and changes nothing. It runs one task in a run location (`run_in`) of the environment's account, with the EKS access of the location's task role on the cluster. Its steps:

- **Inspect.** The task renders the chart (a folder of `from`, an `oci://` chart or a repository chart at `version`) with its `values` and `set`, and runs `helm diff upgrade` against the release. It keeps the list of resources (kind, namespace, name and the change) and the release's current revision. Renders and values stay in the task.
- **Expect.** With `expect: no-changes` a diff that changes anything fails the leg: `the diff changes N resources; expect: no-changes`.
- **Outputs.** `add`, `change` and `remove`.

Rules: `image`, `cpu`, `memory`, `path`, `outputs` and `all` are not allowed. `helm-diff` takes `cluster`, `namespace`, `release`, `chart`, `repo`, `version`, `values`, `set` and `from`, as the table above says. Its wait for the inspect task is the diff timeout of Admin, Helm; `timeout` does not change it, and on `helm-diff` `timeout` is the step's time limit (at most `6h`). `allow_failure` is refused on `helm-upgrade`, `helm-rollback` and `helm-uninstall`.

### helm-upgrade

`helm-upgrade` installs or upgrades a release, after the same inspect task as `helm-diff`:

1. The inspect task runs. A diff with no change ends the leg succeeded, with `changed: false`, and nothing is asked of an approver.
2. Otherwise the leg waits for the approval of `approve`, when the step has one. The request shows the release, the namespace, the cluster, the chart and its version, the short commit of `from`, the counts of resources to add, change and remove, and one line per resource (kind, namespace and name, up to 50).
3. The act task pulls the chart again. It refuses to go on unless the chart digest, the release's revision and the diff's hash are the ones the inspect task found, and fails with exit status 16 when one moved, with the message "the release, chart or values changed since the diff; nothing was changed; run the job again". It then runs `helm upgrade --install --atomic --wait --timeout`, with the helm timeout of Admin, Helm (the task has ten minutes more).
4. The outputs are `revision` (the new revision) and `changed: true`.

Rules: `approve` is optional. Without it, a change goes straight to the act task. `allow_failure` is refused. The act task has no retries, and a cancel after it started waits for it to end; `--atomic` rolls a failed upgrade back.

### helm-rollback

`helm-rollback` rolls a release back to `revision`, or to the previous revision when `revision` is left out. It diffs the rollback first, then, when the step has `approve`, asks for it even when the rollback changes nothing (`helm-rollback` has no no-change shortcut), and then rolls back, unless the release moved since the diff. It fails when the release or the revision does not exist. Its output is `revision`. `chart` is refused on it.

### helm-uninstall

`helm-uninstall` removes a release. It lists the resources the release has, and then:

- A release that is not installed ends succeeded, with nothing asked (`not_installed`).
- Otherwise the step needs `approve`: a step without it is refused when the file is read, with `step "x" uses helm-uninstall, which needs approve: ...`. The approvers see the resources the uninstall removes, and the leg runs `helm uninstall` only after their approval.

`helm-uninstall` has no outputs, and `chart` is refused on it.

### The k8s steps

The k8s steps run `kubectl` in a one-off Fargate task of a run location (`run_in`) of the environment's account, with the EKS access of the location's task role, exactly as the helm steps do: the same image (it also holds `kubectl`), the same allowed clusters in Admin, Helm, and a `kubectl` version that Admin, Helm pins (the field `kubectl version`) and the task checks. [Run Kubernetes steps from a job](how-to/run-kubernetes-steps-from-a-job.md) explains each step with an example.

Rules for all eight:

- `run_in`, `cluster` and `namespace` are required. `run_in` and `cluster` are written out; `namespace` takes placeholders and `default` is refused, also once the placeholders are filled in.
- `approve` is optional on every k8s step but `k8s-wait`, which refuses it.
- The plan fails when Admin, Helm has no image or no `kubectl` version, or does not allow `cluster` for `run_in`.
- A step that changes the cluster takes a lock on the account, cluster, namespace and object it changes, so two runs never change the same object at once: the lock is `k8s:<account>:<cluster>:<namespace>/<object>`. `k8s-shutdown` and `k8s-resume` take `k8s:<account>:<cluster>:<namespace>/`, a namespace-wide prefix lock that conflicts with every k8s lock of that namespace, in both directions, across runs. Within one job, the plan refuses two steps that meet in a namespace (a namespace lock and another k8s lock there) unless one step needs the other. `k8s-apply` locks `apply/<step name>`, so two jobs with the same step name serialise. `k8s-job` locks its manifest or CronJob, and the others their workload or CronJob. `k8s-wait` takes none. A different namespace or cluster is not held.
- Nothing sensitive leaves the task: the run page and the log show kinds, names, counts, statuses and replica numbers. Secret and ConfigMap data, environment values, rendered manifests and diffs are never printed or kept (`k8s-apply` reads its rendered manifests, and `kubectl diff` fetches the live objects, but only the SHA-256 of the render and of the diff body leave the task). See [Kubernetes steps](security.md#kubernetes-steps).
- A failed task ends with an exit status from 10 to 20: see [Troubleshooting](troubleshooting.md#kubernetes-steps).
- `kubectl set image` and `kubectl exec` have no step. Change an image with `helm-upgrade` or `k8s-apply`.

### k8s-job

`k8s-job` runs one Job and waits for it. It takes `manifest` and `from` (a `.yaml` or `.yml` file inside the folder of a `git-checkout` step, holding exactly one `batch/v1` Job), or `from_cronjob` (the Job template of a CronJob of the namespace, run once); exactly one of `manifest` and `from_cronjob`, and `from` only with `manifest`. The Job gets a run-unique name (the step's name, or the CronJob's, cut to 63 characters with the run, leg and attempt added), the labels `yumdrake.io/run` and `yumdrake.io/step`, and `ttlSecondsAfterFinished: 3600`. Every container and init container must set `cpu` and `memory` requests and limits: otherwise exit status 14. `spec.activeDeadlineSeconds` is set to the step's `timeout` unless the manifest asks for a smaller one, so a timeout may show as the Job failing (exit status 18). It waits up to `timeout`: a Job that fails ends with exit status 18, one still running with exit status 17 and is deleted, and the last 50 log lines of either are printed. Cancelling deletes the Job, and the cleanup deletes only a Job that carries `yumdrake.io/run=<this run>`. Outputs: `job`, `status` and `exit_code`.

### k8s-restart

`k8s-restart` runs `kubectl rollout restart` on `workload` (`deployment/<name>`, `statefulset/<name>` or `daemonset/<name>`) and waits for the rollout up to `timeout` (exit status 17). A StatefulSet with `updateStrategy` `OnDelete` is refused (exit status 14), because a restart would change nothing. It has no outputs.

### k8s-scale

`k8s-scale` sets `replicas` (0 to 1000) of a `deployment/` or `statefulset/` workload, or `min` and/or `max` (1 to 1000, `min` at most `max`) of an `hpa/` workload. An inspect task reads the current values; when they already are the wanted ones the step ends succeeded with nothing asked, otherwise it asks for `approve` (when set) and changes exactly what was inspected (exit status 15 when the workload moved). A deployment or statefulset is then waited for until its rollout is ready (a StatefulSet with `updateStrategy` `OnDelete` has no rollout, so the step waits until `readyReplicas` equals `replicas`); an `hpa/` change ends once patched. Outputs: `previous_replicas`, or `previous_min` and `previous_max` for an HPA.

### k8s-shutdown

`k8s-shutdown` scales the deployments and statefulsets of the namespace (or of `selector`) that have replicas to 0 and suspends their CronJobs that are not suspended. Before it lowers anything it writes the annotation `yumdrake.io/resume` on each object it will change, `replicas=<n>/run=<id>` or `suspend=<true|false>/run=<id>`; an object that already has one keeps it. It waits until the workloads have no replicas (exit status 17 on a timeout) and deletes nothing. It never changes an HPA: an HPA does not scale a target whose replicas are 0 (its `ScalingActive` condition turns `False`), and takes over again once `k8s-resume` restores the replicas. HPAs are listed in the inspection (`min` and `max`) for information only. An HPA that changes the replica count between the inspection and the shutdown leaves a record from a moment earlier, which the HPA corrects after the resume. A failure part way ends with exit status 20 and keeps the records. More than 500 objects are refused (exit status 14: narrow it with `selector`). Outputs: `workloads` and `cronjobs`.

### k8s-resume

`k8s-resume` restores, on each object of the namespace (or of `selector`) that carries the annotation, the recorded replicas or suspend setting, waits until the restored workloads are ready (a StatefulSet with `updateStrategy` `OnDelete` is waited for until `readyReplicas` equals `replicas`), and then removes the annotations. Objects without one are left alone; an annotation that cannot be read ends the step with exit status 14 and nothing changed. It takes the same `selector` as the shutdown it undoes, and refuses more than 500 objects as the shutdown does. Outputs: `workloads` and `cronjobs`.

### k8s-wait

`k8s-wait` waits for each of `workloads` (1 to 20 items, in order, within one `timeout`) and changes nothing. Without `condition` it waits until the rollout of a deployment, statefulset or daemonset is complete; with `condition` it runs `kubectl wait --for=condition=<condition>`, and `job/<name>` and `pod/<name>` are allowed (and need `condition`). A missing workload ends with exit status 13, a timeout with exit status 17. It refuses `approve` and has no outputs.

### k8s-apply

`k8s-apply` applies the manifests of `manifests` (a file or folder inside `from`, default `.`). A folder with a `kustomization.yaml`, `kustomization.yml` or `Kustomization` file is rendered with Kustomize, and `kustomize: true` requires one (exit status 19 without); any other folder is read as the `.yaml` and `.yml` files directly in it. The inspect task renders the objects labelled with `yumdrake.io/apply-set` as JSON, keeping every object, diffs them with a server-side dry run and keeps kinds, names, counts and the render's SHA-256. With no change the step ends succeeded, `changed: false`. With `expect: no-changes` a diff that changes anything fails the leg before any approval: `the diff changes N objects; expect: no-changes`. Otherwise it asks for `approve` (when set), renders again and stops with exit status 15 when the render's SHA-256, the diffed objects, the prune candidates or the live diff (the SHA-256 of the `kubectl diff` body, kept as `render_diff`, without its headers, without the body of an object being added (the render hash and the object list already pin it, and the server fills a fresh `uid`, `creationTimestamp` and address into each dry-run create) and without the `uid`, `creationTimestamp`, `resourceVersion` and `generation` lines) differ from what was inspected, with nothing changed, then applies server-side as the field manager `yumdrake`. It does not wait for a rollout. Every object must be a namespaced kind in the step's namespace: another namespace, a cluster-wide kind, a `List` or an object without a name is refused (exit status 14). With `allow_prune: true` it then deletes the objects that carry this step's `yumdrake.io/apply-set` label and are no longer in the manifests, except objects that have an owner; each prune delete is scoped by the label and the name (`-l yumdrake.io/apply-set=<set> --field-selector metadata.name=<name>`); more than 500 objects to prune is refused. Outputs: `add`, `change`, `remove` and `changed`.

### k8s-cronjob

`k8s-cronjob` takes `cronjob` and `do`. `suspend` and `resume` set the CronJob's `spec.suspend` (nothing changes when it already is as asked) and have no outputs. `trigger` creates a Job from the CronJob's template, named, labelled and timed as `k8s-job`'s, with the same rule for requests and limits; with `wait: true` it waits up to `timeout` like `k8s-job`, otherwise it ends once the Job exists. `spec.activeDeadlineSeconds` is capped by `timeout` and the cleanup deletes only a Job with `yumdrake.io/run=<this run>`, as for `k8s-job`. Cancelling a `trigger` deletes the Job. `wait` is refused with `suspend` and `resume`. Outputs of `trigger`: `job` and `status`.

### eks-nodegroup

`eks-nodegroup` updates the version of a managed node group or changes its sizes. It runs no task: the runner calls EKS with the deployment role of the run's account, in the region of the run location (`run_in`). `cluster` must be allowed for that location in Admin, Helm.

```yaml
- name: upgrade-workers
  use: eks-nodegroup
  run_in: prod-eu
  cluster: prod-1
  nodegroup: workers
  do: update-version
  kubernetes_version: "1.30"
  approve: {groups: [platform]}
- name: size-workers
  use: eks-nodegroup
  run_in: prod-eu
  cluster: prod-1
  nodegroup: workers
  do: scale
  min: 2
  max: 10
  desired: 4
```

- **`do: update-version`** needs at least one of `kubernetes_version` and `release_version`. **`do: scale`** needs at least one of `min`, `max` and `desired`, and the sizes keep `min` <= `desired` <= `max`. `kubernetes_version` and `release_version` are refused with `scale`, and `min`, `max` and `desired` with `update-version`.
- **The plan** checks the cluster is active and the node group is `ACTIVE` or `DEGRADED`, and pins what it found. See [Update EKS node groups and add-ons](how-to/update-eks-node-groups-and-add-ons.md#what-the-plan-checks).
- **The leg** reads the node group again. If it is not `ACTIVE` or `DEGRADED` (and no change from an earlier attempt is pending) it fails with nothing changed. If the targets are already in place it ends succeeded, with nothing asked. Otherwise it waits for the approval of `approve`, when the step has one, reads the node group again after the approval (already at the targets: succeeded with `changed: false`; no longer `ACTIVE` or `DEGRADED`: failed with nothing changed), makes the change and waits for the EKS update to be `Successful`. Cancelling the run cannot stop an EKS update that has started: the leg keeps waiting so that the outcome is known.
- **Timeout:** `timeout` defaults to 1 hour, at most `6h`. It bounds the wait for the update, counted from when the update is started; the approval wait does not count (Admin, Helm's approval timeout bounds it). `allow_failure` is allowed.
- **Outputs:** `update_id`, `status` and `changed`.
- **Lock:** one node group takes one change at a time. Two services of the step that fill in to the same node group are refused: `services "a" and "b" change the same node group in step "x": one node group takes one change at a time`.
- Not restored by Restore.

### eks-addon

`eks-addon` updates an EKS add-on to an exact version. Like `eks-nodegroup` it runs no task and calls EKS with the deployment role of the run's account.

```yaml
- name: cni
  use: eks-addon
  run_in: prod-eu
  cluster: prod-1
  addon: vpc-cni
  version: v1.18.3-eksbuild.1
  resolve_conflicts: preserve
```

- **`version`** is an exact version; `latest` is refused. The plan checks that the add-on is installed (`ACTIVE`, `DEGRADED` or `UPDATE_FAILED`) and that EKS offers the version for the cluster's Kubernetes version.
- **`resolve_conflicts`** is `none` (default), `preserve` or `overwrite`. `overwrite` replaces settings that were changed outside the add-on's own configuration, so it needs `allow_overwrite: true` in the step; without it the file is refused.
- **The leg** reads the add-on again. If it is not `ACTIVE`, `DEGRADED` or `UPDATE_FAILED` (and no change from an earlier attempt is pending) it fails with nothing changed. It ends succeeded with nothing asked when the add-on is already at `version`. Otherwise it waits for the approval of `approve`, when the step has one, reads the add-on again after the approval (already at `version`: succeeded with `changed: false`; no longer `ACTIVE`, `DEGRADED` or `UPDATE_FAILED`: failed with nothing changed), updates the add-on and waits for the EKS update to be `Successful` and the add-on `ACTIVE` at the version. A cancel after the call is only noted.
- **Timeout:** default 20 minutes, at most `6h`. It bounds the wait for the update, counted from when the update is started; the approval wait does not count (Admin, Helm's approval timeout bounds it). `allow_failure` is allowed.
- **Outputs:** `update_id`, `version` and `changed`.
- **Lock:** one add-on takes one change at a time. Two services of the step that fill in to the same add-on are refused with `... change the same add-on in step "x": one add-on takes one change at a time`.
- Not restored by Restore.

### The workspace

Steps that move files use the run's workspace: files and folders kept in the S3 bucket of `YUMDRAKE_WORKSPACE_BUCKET`, one set for each service of each run, deleted when the run ends. `s3-action get`, `git-checkout` (`to`) and `run-code` (`keep`) write entries; `s3-action put`, `s3-publish` and `run-code` read them. A path is relative, `/`-separated, at most 512 characters, with no empty, `.` or `..` part, backslash, brace or control character. A step may read a path only when a step it needs (directly or through others, in the same group) writes exactly that path; otherwise the file is refused with `step "x" reads "p" from the workspace, but no step it needs writes that path`. A `run-code` step is given every entry at or below its `path`. A reader is held to the object the writer recorded: `the workspace entry <path> changed after the step that made it finished`.

### Changing another account

Reading from another connected account (`versions.account`, `source_account`, `from_account`) is always allowed. A step that changes an account other than the run's own (`to_account`, `account` of a delete, the account in a `distribution` or in any item of `distributions`, `zone_account`) needs the job to be allowed in an environment of that account (one of its labels is in `environment.labels`): `step "x" changes AWS account N, but the job may not run in any environment of that account (its labels are ...); seen when it runs in ...`. The person starting the run needs `run` in every such environment, the run follows those environments' approvals and freezes, and every account must be one of `accounts.yaml`. See [Concepts](concepts.md#changing-another-aws-account).

Two steps of one run may not write the same S3 location, and a folder may not be written together with a location inside it: `the run writes to s3://... more than once` and `the run writes to s3://... and also to s3://..., which lies inside it`.

## Common mistakes

| Message | Cause |
| --- | --- |
| `aws_account 111111111111 must be written as a quoted string` | Write `"111111111111"`. |
| `approval.slack "..." must be a channel starting with # or none` | Write the channel in quotes, such as `"#prod-approvals"`, or `none`. An unquoted `#name` is a YAML comment. |
| `service name "x" must equal the file name "y"` | Rename the file or the `name`. |
| `ecs_service ... is in account ... but environment ... is account ...` | The ARN belongs to another account than the environment. |
| `source_env_path "..." is invalid: expected <owner>/<repo>/<path>` | The path needs the owner, the repository and a file path. |
| `source_env_path "..." is invalid: the path must not contain ...` | Remove `.` or `..` segments, backslashes, percent signs and control characters from the path. |
| `timeout is not allowed on copy-config steps, but step "x" uses "copy-config"` | Remove `timeout` from the `copy-config` step. |
| `stable_for is only allowed on verify steps, but step "x" uses "y"` | Remove `stable_for` or use `verify`. |
| `count is only allowed on ecs-resume and asg-action steps, but step "x" uses "y"` | Remove `count` or use `ecs-resume` or `asg-action`. |
| `min is only allowed on asg-action and ecs-scale steps, but step "x" uses "y"` | Remove `min`, `max` and `desired` or use `asg-action` (with `do: set`) or `ecs-scale`. |
| `step "x" has none of min, max, desired` | An `ecs-scale` step needs at least one of the three. |
| `pattern is only allowed on log-check steps, but step "x" uses "y"` | Remove `pattern`, `watch` (and `max` unless the step is `asg-action` or `ecs-scale`) or use `log-check`. |
| `timeout is not allowed on log-check steps, because watch is its length` | Remove `timeout` and set `watch` (1m to 1h). |
| `retry is not allowed on log-check steps: repeating them is not known to be safe` | Remove `retry`. A leg that failed on the count would get a second window and could pass; read errors are already repeated inside the leg. |
| `pattern cannot use an input: whoever starts the run could switch the check off` | Write the pattern in the file, or with a var or a `{param.x}`. |
| `watch 30s must be between 1m and 1h` | Set `watch` from `1m` to `1h`. |
| `pattern is 501 characters, at most 500 are allowed` | Shorten the pattern. The same limit applies once placeholders are filled in. |
| `step "x" uses log-check, but no service of group "g" has a logs block or an ECS service in an environment the job may run in` | Add a `logs` block, or an `ecs_service`, to a service of the group. |
| `command is only allowed on ecs-run-task steps, but step "x" uses "y"` | Remove `command` (and `container`) or use `ecs-run-task`. |
| `command has 51 entries, at most 50 are allowed` | Keep the command to 50 items. |
| `entrypoint is only allowed on ecs-run-task steps, but step "x" uses "y"` | Remove `entrypoint` or use `ecs-run-task`. |
| `step "x": entrypoint is written out: it takes no placeholders` | Write the program out; put values in `command`. |
| `step "x" runs in "r", but account N (environment "e") has no run location "r"` | Add the location to that account in `accounts.yaml`, or make the job run only in environments whose account has it. |
| `run_in cannot be used together with cache: true: a reused build starts no task, so there is nowhere to run it` | Remove `cache` or `run_in`. |
| `step "x": run_in is written out: it takes no placeholders` | Write the location's name in the file; it cannot come from a placeholder, an input or an output. |
| `step "x": run_in "R" is invalid: use lower-case letters, digits and hyphens, starting with a letter or digit, at most 63 characters` | Use the name of a location of `accounts.yaml` in that form. |
| `secret "x" is in account A, but step "y" runs in account B` | Create the secret in the account the task runs in, and point its entry under **Admin, Secrets** at it. |
| `command item 0 is 1030 characters once the placeholders are filled in, at most 1024 are allowed` | Shorten the item or the value its placeholder fills in. |
| `step "x" uses verify with health, but no service of group "g" has a health block in an environment the job may run in` | Add a `health` block with a `url` to a service of the group, or give the step a `url` instead. |
| `a verify step takes health or url, not both` | Write `health: true` or a `url`, not both. |
| `step "x" uses ec2-action, but no service of group "g" has an ec2 block in an environment the job may run in` | Add an `ec2` block with `region` and `tags` to a service of the group (`asg` for `asg-action`, `events` for `events-rule`). |
| `command of an ssm-command step is one text, not a list: write the lines in a block (command: \|)` | Write `command: \|` and the lines under it. |
| `retry is not allowed on ssm-command steps: repeating them is not known to be safe` | Remove `retry`. |
| `timeout <d> is outside 30s to 1h on an ssm-command step` | Write a timeout from `30s` to `1h` (per instance), or leave it out for 10 minutes. |
| `the command with its env is <n> bytes once filled in, at most 61440 are allowed` | Shorten the command or the `env` values. The check runs at plan (`command size <step>`) and again when the leg starts. |
| `i-0abc is not managed by Systems Manager: it needs the SSM agent and an instance profile that allows it` | Give the instance the SSM agent and an instance profile that allows Systems Manager (check `managed by Systems Manager <step>`). |
| `i-0abc is a Windows instance; ssm-command runs shell commands on Linux only` | Remove the instance from the `ec2` tags, or run the command another way. Windows is not supported. |
| `i-0abc is a MacOS instance; ssm-command runs shell commands on Linux only` | As for Windows: only Linux instances are supported. |
| `2 of 3 instances are not online now; the leg waits up to 2m for them when it starts` | A note in the plan, not a refusal. If they do not come online in 2 minutes the leg fails before anything is sent. |
| `the step could take up to <d> (<n> instances, <c> at a time, timeout <t>), more than the 6h allowed: raise max_concurrency or lower timeout` | Raise `max_concurrency`, or lower `timeout` (check `longest time <step>`). |
| `i-0abc is not reachable through Systems Manager (ConnectionLost); nothing was sent` | The instance's SSM agent or network is down. Nothing was sent, so the run can be started again once it is back. |
| `the command failed on 1 of 3 instances (i-0abc: exit 3); 1 instance was not started` | The run failed; the log shows each instance's output. The instances counted as not started never ran the command. |
| `2 instances had not finished after <d>` | The command was cancelled after the longest time and the run failed. |
| `the command may still be running on i-0abc` | The leg ends unknown: an instance did not report a final status after the cancel. Check it in Systems Manager before you decide. |
| `could not confirm that the command was sent` | The send got no answer and the command was not found in Systems Manager by its comment. The leg ends unknown and nothing was sent. Check again searches once more; see [Handle a failed or unknown run](how-to/handle-a-failed-or-unknown-run.md). |
| `output of <n> more instances is left out; see command <id> in Systems Manager` | The run log holds at most 2000 lines and 256 KiB for a leg. The full output stays in Systems Manager under the command id. |
| `services "a" and "b" name the same Lambda function in environment "e"` | Give each service its own function. |
| `payload is not valid JSON once the placeholders are filled in: ...` | A var holds a quote or a brace that breaks the JSON. Change the var or the payload. |
| `alias "x" is invalid: ...` / `qualifier "x" is invalid: ...` | Use an alias name (letters, digits, `-`, `_`, not only digits) or a version number. |
| `function "x" does not exist in <region>` / `alias "y" does not exist on function "x": create it first, Yumdrake does not create aliases` | Create the function or alias first; Yumdrake creates neither. |
| `bucket b is in <region>, but function "x" is in <region>: Lambda reads its code from a bucket in its own region` | Use a bucket in the function's region. |
| `alias "x" points at version <n> now, not at version <m> that run #<r> set: it was changed since, so it is left as it is` | Somebody moved the alias after the run; the restore leaves it. |
| `services "a" and "b" select the same EC2 instances in environment "e"` | Give the two services different tags. |
| `step "x" uses rds-action, but no service of group "g" has an rds block in an environment the job may run in` | Add an `rds` block with `region` and `tags` to a service of the group. |
| `services "a" and "b" select the same RDS databases in environment "e"` | Give the two services different tags. |
| `timeout 8h is more than 6h on an rds-action step` | Set `timeout` to 6h or less. |
| `retry is not allowed on rds-action steps: repeating them is not known to be safe` | Remove `retry`. |
| `step "b" also takes a snapshot of group "g": a job takes one snapshot per group` | Keep one `do: snapshot` step per group, and take the other snapshot in another job or group. |
| `<n> databases match, at most 10 are allowed` | Narrow the tags of the `rds` block. |
| `no RDS database in <region> has the tags <k=v, ...>` | Check the region and the tags, and that the databases exist. |
| `orders-1 belongs to cluster orders, which does not have the tags: tag the cluster` | A tagged member's cluster must carry the same tags, or the member must not be tagged. |
| `<id> has read replicas or is one: RDS cannot stop it` | Leave the database out of the tags: RDS does not stop a read replica or an instance that has read replicas. |
| `<id> is a Multi-AZ DB cluster: RDS cannot stop it` | Leave the cluster out of the tags. |
| `<id> is a cluster: reboot works on instances only in this version` | Tag only instances for `reboot`. |
| `<id> is stopped, not available: nothing was rebooted` | Start the database first, or leave it out of the `reboot` tags. |
| `<id> is stopped, not available: no snapshot was taken` | Start the database first, or leave it out of the `snapshot` tags. |
| `the databases changed since planning: <n> found, <m> planned` | A database was added, removed or changed kind between the plan and the run. Plan again. |
| `snapshot name <name> is taken by a snapshot this run did not make` | A snapshot with that name already exists and is not this run's. Nothing is overwritten; check the snapshot. |
| `<id> is still <state> after <timeout>; nothing was called for it` | The database stayed in a state that does not allow the call. Nothing was changed for it; run the job again when the database is settled. |
| `snapshot <name> is still creating after <timeout>` | The snapshot goes on in AWS. Check it there before you act on the run. |
| `group "x" takes no version: none of its steps deploys a version` | A version was given for a group that only restarts, checks, stops or starts services. |
| `needs scope "service" requires the same group` | A service-scoped need links two steps of different groups. |
| `steps form a dependency cycle` | Remove one of the `needs`. |
| `unknown placeholder {x}` | The name is neither built in nor a var of the service in an environment the job may run in. |
| `var name "x" is a built-in placeholder; pick another name` | Rename the var. |
| `<field> is only allowed on <action> steps, but step "x" uses "y"` | The field belongs to another action. |
| `<field> is only allowed with do: <get or put or delete>, but step "x" has do: <y>` | The field belongs to another value of `do`. |
| `step "x" reads "p" from the workspace, but no step it needs writes that path` | A step must write `p` (`get` `to`, or `run-code` `keep`) and be in `needs`, with the same text. |
| `to "s3://b/site" must end with /: it names the folder the site is published into` | An `s3-publish` destination is a folder. |
| `target "..." is refused: its key is only placeholders ...` | Write part of the key out. |
| `image "x:latest" uses the latest tag, which moves: pin a tag or a digest` | Pin a tag or a digest. |
| `missing required field "run_in"` | A Terragrunt step names its run location: add `run_in`. |
| `step "x": run_in is written out: it takes no placeholders` | Write the location's name out. |
| `path "/live/vpc" is invalid: it must be relative: no leading /` | Write the folder inside `from` without a leading `/`. |
| `path "live/../vpc" is invalid: it must not have an empty, "." or ".." segment` | Remove the `..` or the empty part. |
| `expect "changes" is invalid: the only value is no-changes` | Write `expect: no-changes`, or leave `expect` out. |
| `outputs cannot be used together with all: true: with all, every unit has its own outputs` | Remove `outputs`, or give each unit its own step. |
| `step "apply" uses terragrunt-apply, which needs approve: name the groups or users who approve its change` | Add `approve` with `groups` or `users`. |
| `approve must name groups or users` | Name at least one group or person. |
| `allow_failure is not allowed on terragrunt-apply steps: a failed deploy must fail the run` | Remove `allow_failure`. |
| `timeout 7h is more than 6h on a terragrunt-apply step: ...` | Set `timeout` to 6h or less. |
| `the saved plan is stale: Terraform refused it, and Yumdrake never plans again in the same leg; run the job again` | The state or the code changed after the plan was approved. Run the job again to plan and approve the change. |
| `namespace default is refused: name the namespace the release belongs to` | Name the namespace the release lives in. A helm step never runs in `default`. |
| `version "x" is not an exact chart version: pin one (for example 1.4.2); ranges and latest are refused` | Write one exact version, such as `1.4.2`. |
| `step "x" uses helm-uninstall, which needs approve: ...` | Add `approve` with `groups` or `users`. |
| `namespace default is refused` on a k8s step | Name the namespace the objects belong to. A k8s step never runs in `default`. |
| An `eks-nodegroup` or `eks-addon` field on another step, or a field that belongs to the other `do` (`kubernetes_version` with `scale`, `min` with `update-version`) | The file is refused. Remove the field or use the step it belongs to. |
| `resolve_conflicts: overwrite` without `allow_overwrite: true` | Write `allow_overwrite: true` in the step, or use `none` or `preserve`. `allow_overwrite` is refused with any other `resolve_conflicts`. |
| An `eks-addon` `version` of `latest` | Write one exact version, such as `v1.18.3-eksbuild.1`. |
| An unquoted `kubernetes_version: 1.30` | Write `"1.30"` in quotes: YAML reads `1.30` as the number 1.3. |
| `timeout ... is more than 6h on a run-code step: ...` | A `run-code` step is at most 6 hours. |
| `versions.from "..." must contain {version} exactly once` | One `{version}`, as a whole path segment. |
| `versions.sort: pushed cannot be used with versions.from` | Use `semver`. |
| `versions.from "..." is invalid: expected github://<owner>/<repo> ...` | Write the owner and the repository out, with nothing after them. |
| `versions.account cannot be used with a github:// versions.from` | Remove `versions.account`: the owner's GitHub connection lists the branches. |
| `repo "..." is invalid: must be owner/name ...` | `git-checkout` and `github-workflow` take `owner/name`, written out. |
| `workflow "..." must end with .yml or .yaml` | `workflow` is the file name of the workflow, without a path. |
| `repo "..." : placeholders are not allowed in a repository` | Write the repository out; only `ref` takes placeholders. |
| `no GitHub connection for owner "x": add one in Admin, GitHub` | Add a connection for the owner of the repository. |
| `branch or tag "x" not found in o/r` | The ref names no branch or tag; check the version chosen for the run. |
| `retry is not allowed on ecs-deploy steps: ...` | Only `verify`, `git-checkout`, `run-code`, `cf-invalidation`, `ecs-scale`, `ecr-promote` and `s3-action` with `do: get` may be tried again. |
| `method "GET" is not allowed on an http-request step: use POST, PUT, PATCH or DELETE (verify is the step that only reads)` | Write one of the four methods, in capitals. To read an address, use `verify`. |
| `retry is not allowed on http-request steps: repeating them is not known to be safe` | Remove `retry`. A request that got no answer may have been received; only a new run sends again. |
| `timeout 10m is more than 5m on an http-request step` | Set `timeout` to at most `5m`. |
| `url cannot use {input.x}: the address is fixed by the files; put the value in the body` | Write the address from the files (vars, `{env}`, `{service}`) and send the typed value in `body`. |
| `url must be an https address when the step sends secrets` | Use `https`, or remove `secrets`. |
| `url points at a private address (reach a private network by a host name the operator allows)` | Write a host name, not an IP, and ask the operator to list it in `YUMDRAKE_HTTP_REQUEST_ALLOW`. |
| `header "Host" is set by Yumdrake` | Remove the header. Yumdrake sets `Host`, `Content-Length`, `Content-Type`, `Transfer-Encoding`, `Connection`, `Upgrade`, `Expect`, `TE`, `Trailer`, `User-Agent` and `Proxy-*` itself. |
| `header "Authorization" carries a credential: put it under secrets` | Move `Authorization`, `Proxy-Authorization`, `Cookie`, `X-Api-Key` or `X-Auth-Token` to `secrets` and keep the value in AWS Secrets Manager. |
| `"X-Token" is set by both headers and secrets` | Keep the header in one of the two. |
| `body is not valid JSON once the placeholders are filled in: ...` | A var, input or output holds a quote or a brace that breaks the JSON. Change the value or the body. |
| `channel "x" must start with #` | Write the channel in quotes, such as `"#support"`. |
| `step "x" posts to Slack, but Slack is not connected (Admin, Slack)` | Connect Slack, or remove the step. |
| `expect_status needs url: ...` | `expect_status` and `expect_text` need `url`. |
| `step "x": when must be a quoted text, for example when: '{label} == "prod"'` | Write the condition in quotes. YAML reads an unquoted `{label} == "prod"` as a mapping. |
| `step "x" never runs: its when is false for every service of group "g" ...` | The condition is false everywhere. Check the case of the text (`"Prod"` is not `"prod"`) and the label. |
| `step "x" changes AWS account N, but the job may not run in any environment of that account` | See [Changing another account](#changing-another-account). |
| `<field> "N" is not an account in accounts.yaml` | List the account or fix the number. |
| `requires[0] asks for a run in staging before a run in staging; it could never start` | The entry is on the job itself and its `when.labels` contains its own target (`label`, or the label of `environment`). Put in `when.labels` the labels of the runs the rule is for, such as `[prod]`, and keep the target out of it. |
| `requires[0].within "7 days" is not a time such as 12h or 7d (1h to 365d)` | Write the window as a whole number and `h` or `d`: `12h`, `7d`, `365d`. Weeks and words such as `days` are not accepted. |
