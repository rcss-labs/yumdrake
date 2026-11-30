# YAML reference

New to YAML or to Yumdrake? Start with the beginner's guide, [Write the YAML files](how-to/write-the-yaml-files.md); this page is the full reference.

Yumdrake reads three kinds of YAML file from GitHub:

- `accounts.yaml`: the AWS accounts you deploy to and the environments in each.
- `services/<name>.yaml`: one file per service.
- A job file anywhere in a repository: one file per job.

The inventory is `accounts.yaml` plus the service files. You tell Yumdrake where it lives (repository, branch, and the path of the folder that holds `accounts.yaml` and `services/`) under **Admin, Git sources**. Each job file is registered separately on the **Jobs** page.

The examples on this page are the test fixtures in `internal/spec/testdata/valid`.

## Rules for every file

- `apiVersion: yumdrake/v1` and `kind` must both be present, in any position in the file. `kind` is `Accounts`, `Service` or `Job`.
- A file is at most 1 MiB, holds exactly one YAML document, is nested at most 32 levels deep, and does not use YAML aliases.
- Keys that are not listed here are errors, and so are duplicate keys. Misspelled fields are never ignored.
- Service files must end in `.yaml`. A file under `services/` that is not a valid Service is a problem, not ignored: `yumdrake validate` exits 1 and sync rejects the commit. A `services/*.yml` file is reported as a problem for the same reason.
- Names (environments, services, jobs, steps, groups) use lower-case letters, digits and hyphens, start with a letter or digit, and have at most 63 characters.
- Durations are written like `15m` or `24h` and must be greater than zero.

Problems are reported with the file and line, for example `services/orders.yaml:7: unknown field "ecs_servic" in service environment (allowed: ...)`.

## Check your files

```sh
yumdrake validate <inventory-dir> [--job <file>]...
```

`<inventory-dir>` holds `accounts.yaml` and `services/`. Each `--job` file is parsed and checked against the inventory. Job files are cross-checked only when the inventory itself is valid. Exit code `0` means valid, `1` means problems were found, `2` is a usage error. See the [CLI reference](cli-reference.md#yumdrake-validate).

The JSON Schemas in `schemas/` (`accounts.schema.json`, `service.schema.json`, `job.schema.json`) exist for editor completion only. The Go validator is the authority: a file the schema accepts can still fail `validate`. To get completion in an editor with the YAML language server, put a modeline at the top of a file:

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
| `accounts[].environments` | list | Yes | At least one item. Environment names must be unique across the whole file. |
| `accounts[].environments[].name` | string | Yes | A name. |
| `accounts[].environments[].label` | string | Yes | A label you choose, such as `dev`, `preprod` or `prod`: lowercase letters, digits and hyphens, starting with a letter, at most 32 characters. |
| `accounts[].environments[].config_fallback` | boolean | No | When `true` and a version has no env-file branch of its own (`v<version>`), the environment reads the `dev` branch. When `false`, the run fails instead. Omitted: `true` for label `dev`, `false` otherwise. |

The account's name is not in the YAML: it comes from **Admin, AWS accounts**.

## Service files

A service file lives at `services/<name>.yaml` and its `name` must equal the file name without `.yaml`.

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
| `environments` | mapping | Yes | At least one entry. Each key is the name of an environment from `accounts.yaml`. |
| `environments.<env>.ecs_service` | string | Yes | A full ECS service ARN: `arn:aws:ecs:<region>:<account>:service/<cluster>/<service>`. The account must be the one the environment is listed under in `accounts.yaml`. |
| `environments.<env>.ecr_repository` | string | Yes | A full repository URI: `<account>.dkr.ecr.<region>.amazonaws.com/<repository>`. |
| `environments.<env>.env_files` | list | No | Env files to copy from GitHub. |
| `environments.<env>.tomls` | list | No | TOML files to copy from S3. |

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

### Rules across files

- A service may use only environments that exist in `accounts.yaml`.
- Two config files in one environment may not share a destination, even across services.
- Each target belongs to one environment across the whole inventory. The same `ecs_service` ARN or the same destination under two environments, or a `source_toml_path` equal to another environment's destination, is refused. The message names both places.
- The service's own ECS ARN account must equal the account of the environment it is listed under.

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
| `job` | string | Yes | The job id: a name. This is what `yumdrake run <job>` takes. |
| `title` | string | Yes | Shown in the web application. Not empty. |
| `folder` | string | Yes | The folder the job sits in. A single name (`Backend`) or a nested path (`Backend/Payments`): 1 to 8 names separated by `/`, each 1 to 64 characters, trimmed, without control characters. Names are matched ignoring case. Folders that do not exist are created the next time the job is read, and changing `folder` moves the job on the next read. Folders left empty stay, because permissions may point at them. A missing `folder` is a problem: `folder is required, for example folder: Backend`. |
| `environment.labels` | list | Yes | At least one label, each once. Any valid label (see `environments[].label`). Only environments with one of these labels are offered. A label no environment uses yet matches nothing. |
| `groups` | mapping | Yes | At least one group. The key is the group id (a name). |
| `groups.<id>.label` | string | No | A display name. |
| `groups.<id>.services` | list | Yes | At least one service name. Each service must exist in the inventory, appear in only one group of the job and only once, and the group needs at least one service in an environment the job's labels allow. |
| `approval` | mapping | No | When present, `when` is required. |
| `approval.when.labels` | list | Yes, with `approval` | Labels, each also listed in `environment.labels`. A run in an environment with one of these labels needs approval. |
| `approval.expires` | duration | No | How long an approver has. Default `24h`. |
| `notify.slack` | string | No | A channel name starting with `#`. See [Set up Slack notifications](how-to/set-up-slack-notifications.md). |
| `steps` | list | Yes | At least one step. |
| `steps[].name` | string | Yes | A name, unique in the job. |
| `steps[].use` | string | Yes | `copy-config` or `ecs-deploy`. |
| `steps[].group` | string | Yes | A group id defined in `groups`. |
| `steps[].max_parallel` | integer | No | At least 1. How many legs of this step run at once. Not set means no limit. |
| `steps[].timeout` | duration | No | Only on `ecs-deploy` steps. Overrides the runner's rollout timeout for this step. |
| `steps[].needs` | list | No | Each item is a step name, or a mapping with `step` and `scope`. |
| `steps[].needs[].step` | string | Yes | A step of this job, not the step itself. No cycles are allowed. |
| `steps[].needs[].scope` | string | No | `step` (default): wait for the whole other step. `service`: wait only for the same service's leg of that step; both steps must use the same group. |

A bare name in `needs`, as in `needs: [config-backends]`, means `scope: step`.

`timeout` is how long `ecs-deploy` waits for the rollout of one service. Without it the runner's `YUMDRAKE_ROLLOUT_TIMEOUT` (15 minutes) applies; see [Configuration](configuration.md#runner).

## Common mistakes

| Message | Cause |
| --- | --- |
| `aws_account 111111111111 must be written as a quoted string` | Write `"111111111111"`. |
| `service name "x" must equal the file name "y"` | Rename the file or the `name`. |
| `ecs_service ... is in account ... but environment ... is account ...` | The ARN belongs to another account than the environment. |
| `source_env_path "..." is invalid: expected <owner>/<repo>/<path>` | The path needs the owner, the repository and a file path. |
| `source_env_path "..." is invalid: the path must not contain ...` | Remove `.` or `..` segments, backslashes, percent signs and control characters from the path. |
| `timeout is only allowed on ecs-deploy steps` | Remove `timeout` from a `copy-config` step. |
| `needs scope "service" requires the same group` | A service-scoped need links two steps of different groups. |
| `steps form a dependency cycle` | Remove one of the `needs`. |
