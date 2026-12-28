# Write the YAML files

This guide teaches you to write every file Yumdrake reads, starting from nothing. It explains each block, shows an example of it, and says why the block exists. You do not need to know Yumdrake or YAML before you start.

When you only need to look up one field, use the tables in [Every field at a glance](#every-field-at-a-glance) at the end.

## What you are going to write

Yumdrake deploys your services to AWS. It does not guess anything: you describe your setup in three kinds of YAML file, kept in GitHub, and Yumdrake reads them.

| File | How many | The question it answers |
| --- | --- | --- |
| `accounts.yaml` | One | Which AWS accounts do we deploy to, and which environments are in each? |
| `services/<name>.yaml` | One per service | Where does this service run in each environment, and which config files does it need? |
| A job file | One per job | Which services are deployed together, in which order, and under which rules? |

`accounts.yaml` and the `services` folder together are called the **inventory**. They sit side by side in one folder of one repository:

```text
yumdrake-config/
  accounts.yaml
  services/
    api.yaml
    worker.yaml
  jobs/
    deploy-shop.yaml
```

Job files may live anywhere, in any repository. Keeping them in a `jobs` folder next to the inventory, as above, is only a habit.

> **Why three kinds of file?** Each one changes for a different reason. Accounts change when your company adds an AWS account. A service file changes when one team moves or renames its service. A job changes when you decide to deploy differently. Keeping them apart means a small change touches one small file.

Write them in this order, because each one builds on the one before:

1. `accounts.yaml`, which names the environments.
2. The service files, which use those environment names.
3. The job files, which use the service names.

## YAML in two minutes

YAML is a way to write structured data as plain text. You need only four ideas.

**A key and a value.** The key is on the left of the colon, the value on the right. There is one space after the colon.

```yaml
name: api
```

**A mapping** is a set of keys that belong together. The keys inside it are indented by two spaces. Always indent with spaces, never with tabs.

```yaml
versions:
  sort: semver
  limit: 100
```

**A list** is several items in order. Each item starts with a hyphen and a space. A short list may also be written on one line in square brackets. These two mean the same:

```yaml
labels:
  - dev
  - prod
```

```yaml
labels: [dev, prod]
```

**Quotes** keep a value exactly as you typed it. Without quotes, YAML reads `012345678901` as a number and drops the leading zero. Put quotes around AWS account numbers, around any text that starts with `#` (YAML would treat it as a comment) and around regular expressions.

```yaml
aws_account: "012345678901"
slack: "#deployments"
```

A line that starts with `#` is a comment. Yumdrake ignores it, so use comments to leave notes for your colleagues.

## Rules for every file

Every Yumdrake file starts with the same two lines. They say which version of the format the file uses and what kind of file it is.

```yaml
apiVersion: yumdrake/v1
kind: Service
```

`kind` is `Accounts`, `Service` or `Job`.

The other rules hold everywhere:

- **Names** of environments, services, jobs, steps and groups use lower-case letters, digits and hyphens. They start with a letter or a digit and have at most 63 characters. `backend-api` is a name; `Backend_API` is not.
- **Durations** are a number and a unit, such as `15m` for fifteen minutes or `24h` for twenty-four hours.
- **Unknown keys are errors.** If you type `ecs_servic` instead of `ecs_service`, Yumdrake tells you the file and the line. It never ignores a key it does not know.
- A key may appear only once in a mapping.
- A file holds one YAML document and is at most 1 MiB.
- A job has at most 200 steps and 100 groups. A group has at most 200 services, a step at most 50 `needs`, and `keep`, `paths`, `last`, `cache_control` and the label lists at most 100 entries each. A service has at most 50 environments and at most 100 `env_files` and 100 `tomls` per environment.
- A `title`, a group `label`, `notify.slack`, a step `image` and the `name` of an env file or toml are one line of text without control characters.

> **Why so strict?** A deployment tool that silently skips a misspelled key would deploy something other than what you wrote. Yumdrake refuses the file instead, and keeps using the last good version until you fix it. A mistake in a file never breaks what was already working.

## Accounts

This file lists your AWS accounts and, under each account, the environments that live in it. An **environment** is one place a service can run, such as a development cluster or the production cluster.

```yaml
apiVersion: yumdrake/v1
kind: Accounts
accounts:
  - aws_account: "111111111111"
    environments:
      - name: dev-01
        label: dev
  - aws_account: "222222222222"
    environments:
      - name: prod-01
        label: prod
```

Line by line:

| Line | Meaning |
| --- | --- |
| `accounts:` | The list of AWS accounts. You need at least one. |
| `aws_account: "111111111111"` | The 12-digit AWS account number, in quotes. Each account is listed once. |
| `environments:` | The environments inside this account. You need at least one per account. |
| `name: dev-01` | The name you give the environment. It must be unique in the whole file. Service files and the web application use this name. |
| `label: dev` | The kind of environment this is. You choose the word. |

An account may also list `run_locations`: named places in it where a `run-code` step can start its task. You need them only when a job must run code inside the account's own network (see [Run code in an environment's account](#run-code-in-an-environments-account)). Every field is in the [YAML reference](../yaml-reference.md#run-locations).

### What a label is for

A **label** groups environments that should be treated the same way. If you have `dev-01`, `dev-02` and `dev-03`, give all three the label `dev`. Rules are then written once, for the label:

- A job says which labels it may run in.
- A job can require an approval for some labels, usually `prod`.
- A permission can be limited to a label, so that a person may deploy to `dev` but not to `prod`.

A label uses lower-case letters, digits and hyphens, starts with a letter and has at most 32 characters. `dev`, `preprod` and `prod` are common, but any word works.

> **Why not write rules per environment?** Environments come and go. When you add `dev-04` with the label `dev`, every job, approval rule and permission written for `dev` covers it at once, and nobody has to edit them.

### The optional block: config_fallback

```yaml
      - name: dev-01
        label: dev
        config_fallback: true
```

Yumdrake reads a service's env files from the Git branch with the same name as the version being deployed: version `v1.4.2` reads branch `v1.4.2`, and `dev` reads `dev`. `config_fallback` decides what happens when that branch does not exist.

| Value | What happens when the branch is missing |
| --- | --- |
| `true` | The environment reads the branch `dev` instead, and the plan shows a warning. |
| `false` | The run cannot start. |
| Left out | `true` for the label `dev`, `false` for every other label. |

> **Why does it exist?** In development you often deploy a build before anyone has cut a config branch for it, and falling back keeps you moving. In production a missing branch is more likely a mistake, and it is safer to stop.

The account's display name is not in this file. An administrator sets it in the web application under **Admin, AWS accounts**.

## Services

A service file describes one service: where it runs in each environment and which config files it needs there. It lives at `services/<name>.yaml`, and the `name` inside must equal the file name. This one is `services/worker.yaml`.

With many services, put the files in folders under `services/`, as deep as you like: `services/shop/payments/worker.yaml` is read the same way. Folders only keep the files tidy. The service is still called `worker`, and no other file in any folder may use that name.

### The smallest service

```yaml
apiVersion: yumdrake/v1
kind: Service
name: worker
environments:
  dev-01:
    ecs_service: arn:aws:ecs:eu-central-1:111111111111:service/dev-01/worker
    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/worker
  prod-01:
    ecs_service: arn:aws:ecs:eu-west-1:222222222222:service/prod-01/worker
    ecr_repository: 222222222222.dkr.ecr.eu-west-1.amazonaws.com/worker
```

| Line | Meaning |
| --- | --- |
| `name: worker` | The service's name. It equals the file name without `.yaml`, and it is unique in the inventory. |
| `environments:` | One entry for each environment the service runs in. |
| `dev-01:` | The name of an environment from `accounts.yaml`. |
| `ecs_service:` | The full ARN of the ECS service that runs the containers. This is what Yumdrake updates when it deploys. |
| `ecr_repository:` | The full address of the ECR repository that holds the service's images. Yumdrake lists the versions you can pick from here. |

An **ARN** is AWS's full name for a resource. For an ECS service it has this shape: `arn:aws:ecs:<region>:<account>:service/<cluster>/<service>`. You can copy it from the ECS page of the AWS console.

A service does not have to exist in every environment. List only the ones it runs in; a job deploys it only where it exists.

> **Why full ARNs and addresses and not short names?** A full ARN names exactly one thing in one account and one region, so Yumdrake can never deploy to a service with the same short name somewhere else. It also lets Yumdrake check that the account in the ARN is the account the environment belongs to, and refuse the file when it is not.

### A service that is not an ECS service

Not everything you deploy runs in ECS. A static website, for example, is a set of files in an S3 bucket. Such a service has no `ecs_service` and no `ecr_repository`. It only has `vars` (see the next section), and, if it needs them, config files.

```yaml
apiVersion: yumdrake/v1
kind: Service
name: landing
environments:
  dev-01:
    vars:
      bucket: example-landing-dev
  prod-01:
    vars:
      bucket: example-landing-prod
```

| Line | Meaning |
| --- | --- |
| `name: landing` | The service's name, equal to the file name. |
| `vars:` | Values this service has in this environment. Jobs read them as `{bucket}`. See [Block: vars](#block-vars). |

`ecs_service` and `ecr_repository` come as a pair: write both or neither. With only one of them Yumdrake says that the other is missing.

A step that acts on an ECS service, such as `ecs-deploy`, cannot run for a service without one. The parser says so when you write the job: `step "roll" uses ecs-deploy, but service "landing" has no ecs_service in environment "dev-01"`. The actions for this kind of service are `s3-action`, `run-code`, `s3-publish`, `cf-invalidation`, `copy-config` and `verify` with a `url` or with `health: true`.

> **Why allow a service with no ECS fields?** A job is a list of services and what to do with them. A website is a service too: it has a name, it exists in some environments, it has a version and it has config. Treating it as a service means it gets the same plan, approval, permissions and history as everything else.

### Blocks: ec2, asg and events

A service can also be a set of EC2 instances, Auto Scaling groups or EventBridge rules that you find by tag. This is how a job stops a jump host at night, runs a command on the machines, or resizes a group, without naming each machine.

```yaml
apiVersion: yumdrake/v1
kind: Service
name: jumphost
environments:
  dev-01:
    ec2:
      region: eu-central-1
      tags:
        Role: jumphost
        Env: dev-01
```

```yaml
apiVersion: yumdrake/v1
kind: Service
name: workers
environments:
  dev-01:
    vars:
      workers_max: "6"
    asg:
      region: eu-central-1
      tags:
        Role: workers
        Env: dev-01
```

| Line | Meaning |
| --- | --- |
| `ec2:`, `asg:` or `events:` | Which machines or rules this environment has: EC2 instances, Auto Scaling groups, or EventBridge rules. A service may have any of them together, and may also have ECS fields. |
| `region:` | The AWS region the machines are in. Required. The account is the environment's own. |
| `bus:` | Only in `events:`. The name of the event bus the rules are on. Left out: the default event bus. Letters, digits, `/`, `.`, `-` and `_` (so a partner bus such as `aws.partner/example.com/1234/my-bus` works), at most 256 characters; an ARN is not accepted. |
| `tags:` | 1 to 10 tags. A machine or rule is selected only when it has all of them. Keys and values are not empty, a key is at most 128 characters, a value at most 256, and a key does not start with `aws:`. |

An `events` block looks like this:

```yaml
environments:
  dev-01:
    events:
      region: eu-central-1
      tags:
        Role: nightly-jobs
        Env: dev-01
      # bus: custom-bus
```

Two services in one environment cannot have the same selector (the same region and the same tags; for `events`, also the same bus): Yumdrake refuses the inventory, naming both services. Selectors that differ but overlap, such as `Role: web` and `Role: web, Env: dev`, are allowed, and a machine that matches both can be acted on by two jobs; the run locks are per selector, so those runs do not wait for each other. Terminated instances are ignored. The machines are found again every time a job is planned, so a new instance with the right tags is picked up without a change to the file.

### Block: logs

The `log-check` step reads a CloudWatch log group. Without a `logs` block a service that has an ECS service uses the log groups of its current task definition: the `awslogs` driver's `awslogs-group` of each container, in the region its options name or the service's own. Add a block to name the group yourself, for a service that logs elsewhere or has no ECS service:

```yaml
environments:
  dev-01:
    logs:
      group: /yumdrake/worker
      region: eu-central-1
```

| Line | Meaning |
| --- | --- |
| `group:` | The log group's name: letters, digits and `. - _ / #`, at most 512 characters. Required. |
| `region:` | The AWS region of the group. Required. The account is the environment's own. |

A service with neither a `logs` block nor an ECS service gets no `log-check` leg. If no service of the group has either in an environment the job may run in, Yumdrake refuses the job.

### Block: vars

`vars` are named values that belong to one service in one environment. Steps use them to say "the bucket of this environment" without the job file naming every bucket.

```yaml
    vars:
      site_bucket: example-site-dev
      distribution_id: E1DEV0EXAMPLE
      site_url: https://dev.example.com/
```

| Line | Meaning |
| --- | --- |
| `site_bucket:` | The name of the variable, then its value. A step writes `{site_bucket}` and Yumdrake puts the value of the environment the run is in. |

The rules:

- A name uses lower-case letters, digits and underscores, starts with a letter and has at most 32 characters. `site_bucket` is a name; `Site-Bucket` is not.
- A name must not be one of the built-in placeholders (`env`, `label`, `service`, `version`, `account`, `run`). Yumdrake says `var name "env" is a built-in placeholder; pick another name`.
- An environment has at most 64 vars. A value is text of at most 256 bytes without control characters. Write numbers and account numbers in quotes.
- Every environment of the service writes its own value. A job that uses `{site_bucket}` is refused when a service of its group has no such var in an environment the job may run in.

Vars are not secrets. They are shown in the plan and in the run page. Keep passwords and keys out of them.

`run-code` steps also receive every var, as an environment variable named `YD_VAR_` and the name in upper case: `site_bucket` arrives as `YD_VAR_SITE_BUCKET`.

> **Why per environment?** The job is written once and used in every environment. Only the values change: the bucket in `dev-01` is not the bucket in `prod-01`. Keeping the values in the service file, next to the environment they belong to, means the job file never has to be copied.

### Block: env_files

Add this block when the service reads settings from an env file. This and the following examples are `services/api.yaml`.

```yaml
apiVersion: yumdrake/v1
kind: Service
name: api
environments:
  dev-01:
    ecs_service: arn:aws:ecs:eu-central-1:111111111111:service/dev-01/api
    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/api
    env_files:
      - name: api.env
        source_env_path: example-org/env-config/dev-01/api/api.env
        destination_env_path: s3://dev-01-config/env/api/api.env
```

| Line | Meaning |
| --- | --- |
| `env_files:` | A list. A service may have several env files in one environment. |
| `name: api.env` | A short name for the file, shown in the plan. No `/`, and unique within this service and environment. |
| `source_env_path:` | Where Yumdrake reads the file: `<owner>/<repository>/<path>` on GitHub. The branch is chosen from the version, as described under `config_fallback`. |
| `destination_env_path:` | Where Yumdrake writes the file: `s3://<bucket>/<key>`. Your ECS task definition reads it from there. |

> **Why does Yumdrake copy the file and not let the service read GitHub itself?** The copy happens as part of the run, so the config and the image change together, the plan shows which keys will be added, removed or changed before anything happens, and a restore can put the previous file back. The plan shows key names only, never values.

### Block: tomls

Add this block when the service reads a TOML file that already sits in S3 and must be copied to the environment's own bucket.

```yaml
    tomls:
      - name: api.toml
        source_toml_path: s3://main-config-bucket/dev-01/api.toml
        destination_toml_path: s3://dev-01-config/toml/api.toml
```

| Line | Meaning |
| --- | --- |
| `name: api.toml` | A short name for the file. No `/`, and unique within this service and environment. |
| `source_toml_path:` | Where the file is read: `s3://<bucket>/<key>`. |
| `destination_toml_path:` | Where the file is written: `s3://<bucket>/<key>`. |
| `source_account:` | Optional. The AWS account whose connection reads the source, in quotes. Without it, the account of the environment reads it. See [Working across AWS accounts](#working-across-aws-accounts). |

The only difference from `env_files` is the source: env files come from GitHub, TOML files come from S3.

### Block: versions

A **version** is an image tag in the ECR repository, such as `1.4.2`. This optional block decides which tags Yumdrake offers when someone starts a run. It sits at the top level of the service file, next to `name`.

```yaml
versions:
  pattern: '^v?\d+\.\d+\.\d+$'
  sort: semver
  limit: 50
```

| Line | Meaning | When left out |
| --- | --- | --- |
| `pattern:` | A regular expression. Only tags that match it are offered. | Tags such as `1.4.2`, `v1.4.2` and `1.4.2-rc.1` are offered. |
| `sort:` | `semver` puts the highest version first. `pushed` puts the most recently pushed tag first. | `semver` |
| `limit:` | How many tags to list, from 1 to 1000. | `100` |
| `from:` | Only for a service without ECR. List the folders of a bucket instead of the ECR tags. See [Versions from S3](#versions-from-s3). | Tags of the ECR repository |
| `account:` | The account whose connection reads `from`. Needs `from`. | The account of the environment |

> **Why filter tags at all?** A repository usually also holds tags nobody should deploy, such as `latest` or a tag per commit. The pattern keeps them out of the list, so the person deploying sees only real releases.

Leave the whole block out when the defaults suit you. Use `sort: pushed` when your tags are not version numbers, for example dates or build numbers.

### Versions from S3

A service that is not an ECS service has no image tags, but it can still have versions: a build is often a file in a bucket, in a folder named after the version. Add `from` to the `versions` block, and Yumdrake lists the folders instead of the ECR tags.

```yaml
versions:
  pattern: '^\d+\.\d+\.\d+$'
  from: s3://example-builds/site/{version}/site.zip
  account: "111111111111"
```

| Line | Meaning |
| --- | --- |
| `from:` | Where the builds are: `s3://<bucket>/<key>`. The key holds `{version}` exactly once, as a whole part of the path. `{service}` is filled in with the service's name if you write it. The bucket name is written out, with no placeholder. |
| `account:` | Optional. The account whose connection reads the bucket, in quotes. Without it, the account of the environment is used. It needs `from`. |

With the layout in the example, a bucket that holds these objects:

```text
site/2.0.0/site.zip
site/2.1.0/site.zip
site/2.1.0/notes.txt
site/draft/site.zip
```

offers the versions `2.1.0` and `2.0.0`. `draft` does not match the pattern. Yumdrake lists only the folders that match `pattern` and that hold the object the template names, newest first by `semver`. If the template ends at `{version}`, the folder alone is the version.

`sort: pushed` cannot be used with `from`, because an S3 folder has no push time. Use `semver`.

A version a person chooses must match the service's `pattern` and must not contain a `/`. This is checked when the run is planned, and the plan has a check `version exists` that looks for the object in the bucket.

> **Why can the account be different?** Builds are often kept in one account, for example a build account, and deployed to several others. `account` says which connection reads them. See [Working across AWS accounts](#working-across-aws-accounts).

### A complete service file

Here is `services/api.yaml` with every block, in two environments:

```yaml
apiVersion: yumdrake/v1
kind: Service
name: api
versions:
  pattern: '^v?\d+\.\d+\.\d+$'
  sort: semver
  limit: 50
environments:
  dev-01:
    ecs_service: arn:aws:ecs:eu-central-1:111111111111:service/dev-01/api
    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/api
    env_files:
      - name: api.env
        source_env_path: example-org/env-config/dev-01/api/api.env
        destination_env_path: s3://dev-01-config/env/api/api.env
    tomls:
      - name: api.toml
        source_toml_path: s3://main-config-bucket/dev-01/api.toml
        destination_toml_path: s3://dev-01-config/toml/api.toml
  prod-01:
    ecs_service: arn:aws:ecs:eu-west-1:222222222222:service/prod-01/api
    ecr_repository: 222222222222.dkr.ecr.eu-west-1.amazonaws.com/api
    env_files:
      - name: api.env
        source_env_path: example-org/env-config/prod-01/api/api.env
        destination_env_path: s3://prod-01-config/env/api/api.env
```

### A complete service file for a frontend

Here is `services/site.yaml`: a website that is built from a zip in a bucket and published to a bucket per environment.

```yaml
apiVersion: yumdrake/v1
kind: Service
name: site
versions:
  pattern: '^\d+\.\d+\.\d+$'
  sort: semver
  limit: 50
  from: s3://example-builds/site/{version}/site.zip
  account: "111111111111"
environments:
  dev-01:
    vars:
      site_bucket: example-site-dev
      distribution_id: E1DEV0EXAMPLE
      site_url: https://dev.example.com/
    tomls:
      - name: site.toml
        source_toml_path: s3://example-config/dev-01/site.toml
        destination_toml_path: s3://example-site-dev/config/site.toml
        source_account: "222222222222"
  prod-01:
    vars:
      site_bucket: example-site-prod
      distribution_id: E1PROD0EXAMPLE
      site_url: https://www.example.com/
```

The next section of the jobs, [Placeholders](#placeholders), shows how a job uses these vars.

### Rules that span service files

Yumdrake checks the inventory as a whole, and refuses it when:

- a service uses an environment that is not in `accounts.yaml`;
- the account in an `ecs_service` ARN is not the account of its environment;
- two different config files in one environment have the same destination, even in different services. The same file (same source, same destination) may be listed under every service that reads it, for example one TOML shared by 50 services;
- the same ECS service or the same destination appears under two environments;
- a `versions.account` or a `source_account` names an account that is not in `accounts.yaml`.

> **Why?** Each of these would make two deployments overwrite each other, or send one environment's deployment to another. They are caught when you write the file, not during a run.

## Jobs

A **job** is a deployment you can run: a set of services, the steps that deploy them, and the rules around them. When someone runs a job they pick an environment and a version, and Yumdrake does the rest.

### The smallest job

```yaml
apiVersion: yumdrake/v1
kind: Job
job: deploy-worker
title: "Deploy the worker"
folder: Shop

environment:
  labels: [dev, prod]

groups:
  workers:
    services: [worker]

steps:
  - name: roll
    use: ecs-deploy
    group: workers
```

This job has every required block and nothing else. It deploys the `worker` service to any environment labelled `dev` or `prod`.

The sections below explain each block, then the optional ones.

### Block: job, title and folder

```yaml
job: deploy-worker
title: "Deploy the worker"
folder: Shop
```

| Line | Meaning |
| --- | --- |
| `job:` | The job's id. It is a name with at least one letter, so `7` is refused and `deploy-7` is fine. It is what you type in the command line: `yumdrake run deploy-worker`. |
| `title:` | The text people see in the web application. Write it for a person. |
| `folder:` | The folder the job is shown in. A single name such as `Shop`, or a path such as `Shop/Payments`, up to 8 levels. Yumdrake reads it when the job is registered and keeps the job there; if you change it later, the job stays put and its page shows a notice until someone who may manage jobs in both folders presses Re-read from GitHub. |

You do not create folders anywhere. Yumdrake creates a folder the first time a job is registered into it. The capitals you write in `folder:` are the ones people see: if you change `Preprod` to `PreProd` in every job file of that folder, the folder is renamed on the next sync. It stays the same folder, so permissions and jobs are not affected. If two files in one folder spell it differently, the folder keeps its name and both jobs show a warning on their page, and in `yumdrake-validate` when you check the files together, until you make the files agree. A warning does not stop the job from running. If you change the line later, the job stays where it is until someone who may manage jobs in both folders presses Re-read from GitHub on the job page.

> **Why is the folder required?** Folders are how permissions are divided. An administrator can let a team run only the jobs in `Shop/Payments`. A job without a folder would belong to nobody, so Yumdrake asks you to decide.

### Block: environment

```yaml
environment:
  labels: [dev, prod]
```

The labels this job may run in. When someone starts the job, only environments with one of these labels are offered. You need at least one label.

> **Why labels and not environment names?** The job keeps working when environments are added or removed. Leave `prod` out of the list and the job can never be run in production, whoever tries.

### Block: groups

```yaml
groups:
  backends:
    label: Backend services
    services: [api]
  workers:
    label: Background workers
    services: [worker]
```

A **group** is a set of services that are deployed together and normally get the same version. The key (`backends`, `workers`) is the group's id; steps refer to it.

| Line | Meaning |
| --- | --- |
| `backends:` | The group's id, a name. |
| `label:` | Optional. The text people see for the group in the web application. |
| `services:` | The services in the group. Each must exist in the inventory, and a service may be in only one group of a job. |

When someone starts a run, they choose one version per group, as long as a step of the group deploys a version. From the command line that looks like this:

```sh
yumdrake run deploy-shop --env dev-01 --set backends=2.31.0 --set workers=1.4.2
```

> **Why groups?** Services that are released together would otherwise need the same version typed many times. One group means one choice. Groups also let a person run part of a job, for example only `backends`, and let steps be written once for many services.

A group whose steps only restart, check, stop or start services does not deploy a version, so it asks for none. The web application shows no version picker for it, and `yumdrake run` needs no `--set` for it. Giving it a version is an error. A group that also has a `copy-config` or `ecs-deploy` step, or a step that writes `{version}` in one of its fields, asks for a version as before.

How to choose your groups:

- Put services in one group when they share a version number and are released together.
- Use separate groups when the versions differ, or when one set must be deployed before another.
- One group that holds every service is fine for a small system.

### Block: steps

Steps are the work. Each step does one action for every service of one group.

```yaml
steps:
  - name: config
    use: copy-config
    group: backends
  - name: roll
    use: ecs-deploy
    group: backends
    needs: [config]
```

| Line | Meaning |
| --- | --- |
| `name:` | The step's name, unique in the job. It is shown on the run page and used by `needs`. |
| `use:` | The action the step performs, such as `copy-config` or `ecs-deploy`. See [The actions a step can use](#the-actions-a-step-can-use). |
| `group:` | The group whose services the step works on. |
| `needs:` | Optional. The steps that must succeed first. |
| `max_parallel:` | Optional. How many services the step works on at once. See [Optional: max_parallel](#optional-max_parallel). |
| `batch:` | Optional. Rolls the step out in waves of services, stopping at the first wave that does not pass. See [Optional: batch](#optional-batch). |
| `timeout:` | Optional. How long the step waits for one service. Not allowed on `copy-config`. See [Optional: timeout](#optional-timeout). |
| `stable_for:` | Optional. Only on `verify`. How long the service must stay healthy. See [Optional: stable_for](#optional-stable_for). |
| `count:` | Optional. Only on `ecs-resume`. The number of tasks to start when nothing was recorded. See [Optional: count](#optional-count). |

The actions that work with files have more fields, such as `from`, `to` and `code`. Each is described with its action.

A step runs once for each service in its group. With three services in `backends`, the step `roll` does three separate pieces of work, one per service. Each piece is called a **leg**, and the run page shows every leg with its own state and log.

### Placeholders

A **placeholder** is a name in curly braces, such as `{env}`, that Yumdrake replaces with a value when it plans a run. It lets one job file work in every environment.

```yaml
    from: "s3://{build_bucket}/site/{version}/site.zip"
```

For a run of the service `site` in `prod-01` at version `2.1.0`, with a var `build_bucket` of `example-builds`, this becomes `s3://example-builds/site/2.1.0/site.zip`. Put quotes around a value that starts with a placeholder or has a `{`, because YAML reads a bare `{` as the start of a mapping.

The built-in placeholders:

| Placeholder | Value |
| --- | --- |
| `{env}` | The name of the environment the run is in, such as `prod-01`. |
| `{label}` | The label of that environment, such as `prod`. |
| `{service}` | The name of the service the step is working on. |
| `{version}` | The version chosen for the service's group. |
| `{account}` | The AWS account number of the environment. |
| `{run}` | The number of the run. |

Every var of the service in that environment is a placeholder too. See [Block: vars](#block-vars).

The rules:

- A step is filled in once for every service, so the same step can name a different bucket for each service.
- A name that is neither built in nor a var is an error: `unknown placeholder {site_buket}`. Yumdrake checks every environment the job may run in when you write the file, so the typo is found before anyone runs the job.
- A step that writes `{version}` needs a version, like `copy-config` and `ecs-deploy` do: its group asks for one when the run is started.
- `{run}` cannot be used in an account (`an account cannot depend on {run}`), because Yumdrake works out which accounts a run changes before the run exists.
- To write a brace itself, write it twice: `{{` and `}}`.

Placeholders work in these fields, and only in these:

| Action | Fields |
| --- | --- |
| `s3-action` | `from` and `from_account` with `do: get`; `to` and `to_account` with `do: put`; `target` and `account` with `do: delete`. |
| `lambda-deploy` | `from`, when it is an `s3://` address. |
| `github-workflow` | `ref` and the values of `inputs`. `repo` and `workflow` are written out. |
| `lambda-invoke` | `payload`, which is JSON: here `{name}` is a placeholder only when `name` is a var or one of the usual names, and any other brace is JSON. The result must be valid JSON; a var that holds a quote or a brace can break it, and the plan then refuses the step. |
| `http-request` | `url` (vars, `{env}`, `{service}`, `{version}` and the like, but not `{input.x}` or `{steps.x.y}`), the values of `headers` (also `{input.x}`) and `body`, which is JSON like the `payload` of `lambda-invoke`. `method`, the header names and the secret names are written out. |
| `asg-action` | `min`, `max` and `desired` with `do: set`. The text must fill in to a whole number from 0 to 10000. |
| `eks-nodegroup` | `nodegroup`, `kubernetes_version`, `release_version`, and `min`, `max` and `desired` with `do: scale`. Each must fill in to a value of the shape the field has. |
| `eks-addon` | `addon` and `version`. Each must fill in to a value of the shape the field has. |
| `ecs-scale` | `min`, `max` and `desired`, as for `asg-action`. |
| `ecs-run-task` | Every item of `command`. |
| `log-check` | `pattern`. A JSON filter pattern writes its braces doubled, `'{{ $.level = "ERROR" }}'`; a single brace is a placeholder. |
| `run-code` | The values of `env`. |
| `s3-publish` | `to` and `to_account`. |
| `cf-invalidation` | `distribution`, every item of `distributions` and every item of `paths`. |
| `cf-origin` | `distribution`, `behaviour` and `origin`. |
| `route53-record` | `zone`, `zone_account`, `record`, the `name` of `alias_target` and each weight. |
| `verify` | `url`. The `url` of a service's `health` block takes only `{env}`, `{label}`, `{service}`, `{account}` and the service's vars (not `{input.x}`, `{version}`, `{run}`, `{steps.x}` or `{param.x}`). The plan still checks that the service's ECS service exists when it has one, also for a job with only health steps. |

The output of an earlier `run-code` step, `{steps.<step>.<name>}`, works only in the values of `env` of `run-code`, `text` of `slack-message`, the items of `command` of `ecs-run-task`, `payload` of `lambda-invoke` and `body` of `http-request`, and is filled in when the leg starts, not when the run is planned. See [Pass a value from one step to the next](pass-a-value-from-one-step-to-the-next.md).

A path in the workspace (`to` of a get, `from` of a put or a publish, `path`, `keep`) is never filled in. It must be plain text, so that the files a step reads can be matched with the files another step wrote.

**Placeholders do not work inside `code`.** Yumdrake does not change the text of the code you wrote. To give the code a value, put the placeholder in `env` and read the environment variable in the code:

```yaml
    env:
      SITE_URL: "{site_url}"
    code: |
      echo "building for $SITE_URL"
```

> **Why not in `code`?** The code is a program. If values were pasted into its text, a version or a var containing a quote or a semicolon could change what the program does. An environment variable is data: the shell never reads it as a command. The code stays the same text in every run, which is also what lets Yumdrake and the people reviewing the plan know exactly what will run.

### The workspace

Some steps move files: one downloads a build from S3, another unpacks and builds it, another uploads the result. They need a place to hand the files to each other. That place is the **workspace**.

The workspace is a private set of files that belongs to one run. It is kept in an S3 bucket that your administrator set up for Yumdrake. It is not your bucket and nothing you publish ever comes from anywhere else.

- **Each service of each run has its own workspace.** With three services in a group, there are three workspaces, and the steps of one service never see the files of another.
- **It is empty when the run starts and gone when the run ends.** Yumdrake deletes it, and the bucket also expires old files as a second safety.
- **It holds files and folders.** An entry is either one file or one folder with files in it. Each entry has a path such as `site.zip` or `public`. The path is relative, written with `/`, and has no `.` or `..` parts, no backslash and no braces.
- **A step can only read what a step it needs wrote.** `s3-action get` and `run-code` (with `keep`) write entries. `s3-action put`, `s3-publish` and `run-code` read them. If a step reads `public` and no step it needs writes `public`, Yumdrake refuses the job when you write it: `step "publish" reads "public" from the workspace, but no step it needs writes that path (a step writes with s3-action get or run-code keep, and must be listed in needs, directly or through other steps)`.

A path must match exactly: an entry `public` is not found by a step that reads `public/index.html`. A `run-code` step is the exception: it works on a disk, so it is given every entry at or below its `path`.

The steps that wrote an entry record exactly which object they wrote. A step that reads it later reads only that object. If something replaced the object in between, the step fails with `the workspace entry <path> changed after the step that made it finished`.

> **Why a workspace and not "run this on the build machine"?** Each step is its own piece of work with its own log, state and timeout. A failed build leaves nothing half-published, a restart of a step starts from files that are known, and the person approving a run can see the order of the steps: where the files come from, what builds them and where they go.

### The actions a step can use

An **action** is the kind of work a step does. You choose it with `use:`. The sections below describe each action: what it does, when to use it, and an example. The first group works on ECS services. The second group, from `s3-action` on, works on files, builds and websites, and does not need an ECS service.

### Action: copy-config

`copy-config` puts a service's config files in place. For each service in the group it takes the env files and TOML files listed in the service file and writes them to their S3 destinations.

```yaml
steps:
  - name: config
    use: copy-config
    group: backends
```

What happens for each service:

1. Yumdrake takes the files the plan pinned: the env files from GitHub and the TOML files from S3, exactly as they were when the run was planned.
2. It writes each file to its destination. A file that already has the right content is left alone.
3. It reads each file back and checks that what was written is what was planned.

The destination buckets must be owned by the account of the environment: a bucket of another account is refused, even if its policy allows the role, and nothing is written.

Use it when the services in the group have `env_files` or `tomls`. A service with no config files simply has nothing to copy, so a `copy-config` step over a mixed group is harmless.

`copy-config` does not restart anything. The running containers keep the config they started with; the new config is read by the containers that the next `ecs-deploy` step starts.

### Action: ecs-deploy

`ecs-deploy` changes the version that is running. For each service in the group it tells ECS to run the image of the version chosen for the run, and waits until the new containers have replaced the old ones.

```yaml
steps:
  - name: roll
    use: ecs-deploy
    group: backends
    timeout: 20m
```

What happens for each service:

1. Yumdrake creates a new revision of the service's task definition. It is a copy of the current one with the new image.
2. It updates the ECS service to that revision. ECS starts new containers and stops the old ones.
3. It waits and watches the rollout until ECS reports that it has finished or failed, or until the `timeout` passes (15 minutes when you do not set one).

Use it in every job that deploys a version: this is the action that changes what is running.

Only the containers that run the service's own image are changed. Yumdrake looks at the image of each container in the task definition. Every container whose image comes from the service's `ecr_repository` gets the new image, pinned by its digest. A container from another repository, such as a logging sidecar, is left as it is. If no container uses the service's repository, the step fails with `no container uses the service's repository`.

Yumdrake remembers the task definition the service had before, so a later restore can put it back.

> **Why are copying config and deploying separate steps?** Because the order matters and you control it. New containers read their config when they start, so the config must be in place before the rollout begins. Writing two steps and joining them with `needs` makes that order explicit, and when something fails, the run page shows which half failed.

### Action: ecs-restart

`ecs-restart` starts the containers of a service again without changing anything about them. For each service in the group it tells ECS to replace the running tasks with new ones from the same task definition, and waits until the new tasks are running.

```yaml
steps:
  - name: restart
    use: ecs-restart
    group: backends
    timeout: 10m
```

What happens for each service:

1. Yumdrake reads the service. If its desired count is 0, nothing runs, so there is nothing to restart and the step succeeds at once.
2. It tells ECS to start a new deployment of the service. The task definition stays the same, so the version stays the same.
3. It waits and watches that deployment until ECS has replaced the old tasks and the new ones are running, or until the `timeout` passes (15 minutes when you do not set one).

Use it when the containers must start again but the version must not change. The usual case is new config: containers read their config only when they start, so after a `copy-config` step they need a restart to see it. See [Change config without a new version](#change-config-without-a-new-version).

Two things to know. `ecs-restart` changes no version, so a group with only this action asks for no version. And a restart is not a deployment: it cannot be undone with Restore, because there is nothing to put back.

### Action: verify

`verify` checks that a service is healthy and changes nothing. For each service in the group it reads the state of the service, again and again, until the service has been healthy for a while without a break. With a `url` it can ask a web address instead of ECS, or as well; see [Checking an address](#checking-an-address).

```yaml
steps:
  - name: check
    use: verify
    group: backends
    stable_for: 1m
    timeout: 10m
```

What happens for each service:

1. Yumdrake reads the service from ECS. The service is healthy when it is active, its desired count is above 0, as many tasks run as it wants, its one deployment is complete, and no task has stopped since the step began. When the service has a load balancer, every target must also be healthy.
2. If the service is healthy, the step starts a clock. If it stops being healthy, the clock starts again from zero.
3. If a task crashes, the clock also starts again. At the third crash the step fails at once with `tasks keep stopping (3 crashed)` and says why the last one stopped. A crash is a container that exited, a task that could not start, or a task that failed its health checks. Crashes of the same deployment from before the step count too, such as those during the rollout, for as long as ECS lists the stopped tasks (about an hour). Old crashes alone never fail the step: one must happen while it looks.
4. When the service has stayed healthy for `stable_for` (30 seconds when you do not set one), the step succeeds. If that has not happened by the `timeout` (15 minutes when you do not set one), the step fails and says what was wrong at the last look.

Use it after a rollout, so that a deployment is only called a success when the service is really up. Use it on its own to find out whether an environment is in good shape.

Two things to know. `verify` never changes anything, so it is safe to run at any time. And it fails at once on a service that is shut down (desired count 0), because a service with no tasks is not healthy; it does not wait for the timeout.

#### Checking an address

`verify` can also ask a web address instead of ECS, or as well. If every job asks the same address of a service, write it once on the service, as a `health` block, and let the steps point at it (see "One address for every job" below). Use it for a website: the question is not whether a service is running, but whether the page is there.

```yaml
steps:
  - name: check-site
    use: verify
    group: site
    url: "{site_url}"
    expect_status: 200
    expect_text: Welcome
    stable_for: 30s
    timeout: 5m
```

| Line | Meaning |
| --- | --- |
| `url:` | The address, `http://` or `https://`. Placeholders work. |
| `expect_status:` | Optional. The status the address must answer. Default 200. Needs `url`. |
| `expect_text:` | Optional. Text that must be in the first 1 MiB of the answer, at most 1024 bytes. Needs `url`. |

What happens for each service: Yumdrake asks the address from the runner on every look. The answer is healthy when the status is the expected one and the text, if you gave one, is in the page. As with ECS, the step succeeds when the answer has been healthy for `stable_for`, and fails when the `timeout` passes. When the service also has ECS fields, both must be healthy at the same time. A service without ECS fields is checked by its address alone, and a step with no `url` for such a service fails with `verify has nothing to check: the service has no ECS fields and the step names no url`.

The address is asked from the runner, so it must be one the runner can reach. Yumdrake refuses addresses that would turn the check against the runner itself or the cloud: loopback (`127.0.0.1`), link-local (including the metadata service at `169.254.169.254`), unspecified, multicast and the IPv6 metadata range. The step fails at once with `the URL resolves to an address verify may not call`. Private addresses (`10.x`, `172.16.x`, `192.168.x`) are allowed, so you can check an internal site. Your administrator can narrow this further; then a refused address fails with `the URL is not allowed by the runner's settings`.

The check sends no credentials, follows redirects only within the same host name, and never writes the answer to a log. A connection that fails says `could not reach <url>`, whatever the reason.

**One address for every job.**

Put the address on the service, in the environment it belongs to:

```yaml
# services/api.yaml
environments:
  dev-02:
    ecs_service: arn:aws:ecs:eu-central-1:111111111111:service/cluster/api
    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/api
    health:
      url: "https://api.dev-02.example.com/health"
      expect_status: 200
      expect_text: '"ok"'
```

```yaml
# a job
  - name: check
    use: verify
    group: backends
    health: true
```

| Line | Meaning |
| --- | --- |
| `health:` (service) | The address of this service in this environment. `url` is required and an `http://` or `https://` address like a step's `url`, but only `{env}`, `{label}`, `{service}`, `{account}` and the service's vars work in it; any other placeholder (`{input.x}`, `{version}`, `{run}`, `{steps.x.y}`, `{param.x}`) is refused when the service file is read. `expect_status` and `expect_text` are optional and mean what they mean on the step. |
| `health: true` (step) | Check the service's `health` block instead of the ECS service. Not together with `url`. `false` is the same as leaving it out. |

The step takes the block's address, status and text. A value on the step wins over the block's: with `expect_status: 204` on the step and `expect_status: 200` in the block, 204 is expected. `stable_for`, `timeout`, `retry` and `when` work as on a step with a `url`. The step checks only the address: it reads nothing of the ECS service. It runs only for services that have a `health` block in the run's environment, and a service without one gets no leg for it, so one job can cover services with and without the block. A group in which no service has the block in any environment the job may run in is refused when the files are read. The plan shows the filled-in address for each service, and the service's page in the inventory shows the block.

> **Why does the step ask again on every look and not once?** A site can be up for a second and then break. A page that was cached before the invalidation, or a deployment that is still spreading, can answer wrongly for a short time. Asking again until the answer has been right for `stable_for` is how a person would check it too.

### Action: ecs-shutdown

`ecs-shutdown` stops a service without deleting it. For each service in the group it remembers how many tasks the service had, sets the desired count to 0, and waits until the tasks have stopped.

```yaml
steps:
  - name: stop
    use: ecs-shutdown
    group: everything
    timeout: 10m
```

What happens for each service:

1. Yumdrake reads the service and, if the service has auto scaling, its scaling settings.
2. It writes down what it found: the number of tasks and, with auto scaling, the minimum, the maximum and which scaling is suspended. It writes this as a tag named `yumdrake:resume` on the ECS service itself.
3. If the service has auto scaling, it lowers the minimum to 0 and suspends the scaling, so that auto scaling does not start the tasks again.
4. It sets the desired count to 0 and waits until no task is running, or until the `timeout` passes (15 minutes when you do not set one).

Use it to switch an environment off, for example at night or while something is repaired. A service that is already at 0 with nothing written down succeeds and nothing is changed.

> **Why is the count written on the service, and before anything changes?** The count has to survive until someone starts the service again, which may be days later and in a different run. A tag on the service stays with the service, so no other storage can get out of step with it. It is written first, so that if Yumdrake stops halfway, the count is never lost: running the step again finishes the job.

Two things to know. A shut-down service is not brought back with Restore, because a shutdown is not a deployment. You start it again with a job that uses `ecs-resume`. And a group with only this action asks for no version.

If another tool also manages the tags of your ECS services, for example Terraform, tell it to leave the `yumdrake:resume` tag alone. A tool that removes the tag while the service is stopped removes the only record of the count. A later `ecs-resume` then has nothing to put back and uses the `count` written on its step, so give the resume step a `count` when your services are managed that way.

### Action: ecs-resume

`ecs-resume` starts a service that `ecs-shutdown` stopped. For each service in the group it puts back what was written down, and waits until the service is running again.

```yaml
steps:
  - name: start
    use: ecs-resume
    group: everything
    count: 1
    timeout: 10m
```

What happens for each service:

1. Yumdrake reads the `yumdrake:resume` tag on the ECS service and works out how many tasks to start. It uses the recorded number. When nothing was recorded and the service is already running, it leaves the service as it is. When nothing was recorded and the service is stopped, it uses the step's `count`. When there is no `count` either, the step fails with `nothing recorded how many tasks this service had, and the step has no count`.
2. If the service has auto scaling and its settings were recorded, it puts them back first: the minimum, the maximum and the suspended scaling.
3. It sets the desired count and waits until the service is running that many tasks, or until the `timeout` passes (15 minutes when you do not set one).
4. Only then does it remove the tag. A resume that fails can therefore be run again.

Use it to start what a shutdown stopped. See [Start it again](#start-it-again).

Two things to know. `count` is only a fallback for a service nothing was recorded for, such as one that was stopped by hand: it never overrides a recorded number. And a group with only this action asks for no version, because the service starts again with the version it already has.

### Action: ecs-scale

`ecs-scale` sets a service's desired count and, when you give them, the bounds of its auto scaling.

```yaml
steps:
  - name: scale-up
    use: ecs-scale
    group: workers
    desired: 6
    min: 2
    max: 10
```

Give at least one of `desired`, `min` and `max`. Each is a whole number from 0 to 10000 or a [placeholder](#placeholders) that fills in to one. `min` and `max` are the bounds of the service's Application Auto Scaling target (`ecs:service:DesiredCount`); the suspended state of that target is left as it is.

What happens for each service:

1. The plan reads the service's desired count and its auto scaling. It fails when the numbers do not fit once applied (min <= desired <= max, with the numbers you leave out taken from the service): `desired 12 is outside the auto scaling range 2 to 10`. It fails when you give `min` or `max` for a service that has no auto scaling: `service "x" has no auto scaling, so min and max cannot be set`. It fails for a service that `ecs-shutdown` stopped: `service "x" was stopped by ecs-shutdown; use ecs-resume to start it`.
2. The bounds are widened first (a lower `min`, a higher `max`, where the new value is wider), then the count is set, then the bounds are tightened to the wanted ones. The count is never outside the bounds auto scaling holds, so it is neither refused nor pushed back.
3. It waits until the service is steady at the count, or until the `timeout` passes (the runner's rollout timeout when you do not set one).

A service that already has the wanted numbers succeeds and nothing is changed. The step asks for no version and is not covered by Restore. It uses the auto scaling permissions the deployment role already has for `ecs-shutdown` and `ecs-resume`.

### Action: ecs-run-task

`ecs-run-task` runs the service's code once with another command and waits for it to exit. The usual use is a database migration before a deploy.

```yaml
steps:
  - name: migrate
    use: ecs-run-task
    group: backends
    command: ["./manage", "migrate"]
    # container: app
    # entrypoint: ["poetry"]
    timeout: 10m
```

`command` is a list of 1 to 50 items, each at most 1024 characters, and each item may use [placeholders](#placeholders). Every item is one argument: the list reaches the container as it is and is never joined and split at spaces, so `"--name=a b"` stays one argument and `"{{"` is a literal brace. `container` names the container of the service's task definition that runs the command. Without it, the task definition must have exactly one essential container, or the plan fails: `task definition "x" has more than one essential container; name one with container`.

`entrypoint` is optional. It replaces the entrypoint of the container that runs `command`: 1 to 10 items, each at most 1024 characters, one item per argument. It is written out in the file, with no placeholders, no inputs and no outputs (no braces at all), because it decides which program runs; put values in `command`. For example, `entrypoint: [poetry]` with `command: [run, migrations]` runs `poetry run migrations`. Without `entrypoint` the container keeps the one its task definition has.

Which code runs:

- The task definition is the service's current revision, pinned by the plan.
- With `entrypoint`, ECS cannot change the entrypoint when it starts a task, so the step registers a one-off revision of the task definition first: the current revision, with the version's image when the group has a version, and the entrypoint of the chosen container replaced. The service is never pointed at that revision. The step deregisters it after the task has ended, whatever the result, so the newest active revision of the family is again one the service can run. The one exception is a leg that ends unknown before any task is known: a takeover may still have to start or find the task, so the revision is kept. A deregistration that fails is logged and does not change the result. The plan says `a one-off task definition revision is registered for this task`.
- When the group has a version (because another step deploys, or a field of the step writes `{version}`), a new revision with that version's image is registered first, by the rule `ecs-deploy` uses, so the migration runs the new code before the deploy. The step itself does not make a group need a version.
- The task gets the service's cluster, network configuration, placement constraints and strategy, launch type or capacity provider strategy and platform version. The plan fails for a deployment controller other than ECS, and for a service that configures volumes at launch (`service "x" configures volumes at launch, which ecs-run-task cannot copy`).
- A service that uses Service Connect is not refused, but the task does not join it: the plan shows a warning and the log says `the task does not join Service Connect; it cannot reach other services by their Service Connect names`. A migration that talks to other services by those names will not reach them.

The step succeeds when the container exits with 0 and the task was stopped only by its own containers exiting or by this step. A task stopped by something else (a Spot interruption, a termination notice, someone stopping it in the console) fails the step with that reason whatever the exit code, because a command may exit 0 when it is told to stop. If `container` names a container that is not essential, ECS leaves the task running when it exits: the step judges the container as soon as it has an exit code, stops the task, and says so in the log. Otherwise it fails with `container "app" exited with code 3`, or, when the container never ran (an image that cannot be pulled, no capacity), with the stop reason, and the leg log shows the last 50 lines of the container's log when it uses the `awslogs` driver with an `awslogs-stream-prefix` (read from `awslogs-region` when it is set; otherwise the log says why no tail is shown). A log that cannot be read is said and does not change the result.

**A task is never started twice.** If the call that starts the task gets no answer, or the runner dies while it waits, Yumdrake looks for the task tagged with this leg and follows it. A start that may have happened and shows no task ends the leg as unknown, and you decide, as for any unknown outcome (see [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md)). A cancel stops the task, and so does the `timeout` (the runner's rollout timeout when you do not set one), counted from the first start, also after a takeover. A migration the cancel interrupted is not undone: the step is not covered by Restore.

**Access.** Set `enable_ecs_run_task = true` (and name the log groups in `log_group_names` to see log lines) in the target account's Terraform. A step with `entrypoint` also registers and deregisters a task definition: registering is already in the deployment role's base policy, and `enable_ecs_run_task` adds `ecs:DeregisterTaskDefinition` on the named families. See [Connect an AWS account](connect-an-aws-account.md).

### Action: log-check

`log-check` watches a service's log for a while and fails when a pattern shows up too often. After a deploy a health URL can be green while the log fills with errors; this step is the check for that. It changes nothing.

```yaml
steps:
  - name: watch-errors
    use: log-check
    group: backends
    pattern: '?ERROR ?panic'
    max: 5
    watch: 5m
    needs:
      - step: deploy
        scope: service
```

| Field | Meaning |
| --- | --- |
| `pattern` | A CloudWatch Logs **filter pattern**: the syntax of the filter box in the console. 1 to 500 characters, placeholders allowed (vars, built-in ones and `{param.x}`, but not `{input.x}`: `pattern cannot use an input: whoever starts the run could switch the check off`). Required. |
| `max` | How many matching lines are allowed: a whole number from 0 to 10000. Left out: 0, so one match fails the step. |
| `watch` | How long the log is watched: from `1m` to `1h`. Required. |

Three patterns to start from (the match is on the text of each log event):

- `ERROR` matches events that contain the word ERROR.
- `?ERROR ?panic` matches events that contain ERROR or panic (each `?` term is an alternative).
- `'{{ $.level = "ERROR" }}'` matches JSON events whose `level` field is ERROR. Braces are doubled because a single brace starts a [placeholder](#placeholders); the pattern reaches CloudWatch with single braces. Write the whole pattern in quotes.

How it counts:

- The leg counts the events that match from the moment it starts until `watch` has passed, reading about every 15 seconds. It fails as soon as the count is above `max`, with `<n> log lines matched "<pattern>" in <group>, more than the <max> allowed`, and succeeds when `watch` has passed otherwise. With several log groups the count is the total.
- An event is counted once, however the reads overlap or the pages split it, and an event that CloudWatch shows a little late is still counted. The last read begins a minute after `watch` has ended, so the step ends about a minute after `watch`; an event stamped inside the watch that CloudWatch shows later than that is not seen.
- The start time is the leg's start. It is kept when a runner dies and another takes the leg over, so the watch does not begin again.
- Cancelling stops the watch. `when` works. `timeout` is not taken (`watch` is the length) and neither is `retry`: a leg that failed on the count would get a second window and could pass. Failed reads are already repeated inside the leg.

Which log groups: the service's `logs` block, or, without one, the `awslogs` groups of the containers of the service's current task definition, read when the leg starts so that a deploy earlier in the run is seen. A service with neither gets no leg. A leg that finds no log group fails (`no log group to watch`), and a leg whose reads fail for more than 2 minutes in a row fails with that reason: the step never reports success without having read. Throttling, server trouble and connection errors are repeated; an error that waiting cannot cure (an invalid pattern, access denied, a log group that does not exist) fails the leg at once with the error code.

**What is shown.** The run log shows the first 5 matching lines, each cut to 300 characters, and the count. These lines are shown to everyone who can see the run, so do not use a pattern that matches lines with secrets or personal data. Nothing else from the log is stored.

**Access.** Set `enable_log_check = true` and name the log groups in `log_group_names` in the target account's Terraform. The permission covers log groups of the account in its configured region only: a container whose `awslogs-region` names another region cannot be read. See [Connect an AWS account](connect-an-aws-account.md).

Not covered: regular expressions beyond what filter patterns give, metric alarms, logs outside CloudWatch, and watching before the step starts.

### Action: ec2-action

`ec2-action` starts, stops or reboots the EC2 instances that a service's `ec2` block selects by tag. `do` says which.

```yaml
steps:
  - name: night
    use: ec2-action
    do: stop
    group: machines
    timeout: 10m
```

| `do` | What it does | The step is done when |
| --- | --- | --- |
| `stop` | Stops the instances that are not already stopped. | Every instance is `stopped`. |
| `start` | Starts the instances that are not already running. | Every instance is `running` and both its instance and its system status checks are `ok`. |
| `reboot` | Reboots the instances. | After at least 30 seconds, both status checks are `ok` again. |

Only the services of the group that have an `ec2` block in the environment of the run get a leg; the others have nothing to do for this step. A group where no service has an `ec2` block is a mistake in the job, and the parser says so.

The plan lists every instance it found, with its ID, its `Name` tag and its state, and it fails before anything changes when:

- no instance matches the tags;
- more than 50 instances match;
- an instance belongs to an Auto Scaling group (the check says `use asg-action for it`, because the group would only start the instance again);
- for `reboot`, an instance is not running.

When the step runs, the instances that match must be the same ones the plan listed. If one was added or removed in between, the step fails with `the instances changed since planning` and calls nothing. An instance that already has the wanted state is left alone, so a step with nothing to do succeeds. There is no force-stop and no hibernation.

**Locks.** A run locks one tag selector, which means one set of tags in one region of one account. Two runs with the same tags wait for each other. Two runs with different tags do not, even if some instance carries the tags of both.

**Not covered by Restore.** A stop, start or reboot is not a deployment. The plan says `Not covered by Restore.` and a run of these steps is never offered a restore. To undo a stop, run a job with `do: start`.

**A reboot is never repeated.** If Yumdrake does not get an answer to the reboot call, it cannot know whether the instance was rebooted. Repeating it could reboot a machine twice, so the leg ends as unknown and you decide, as for any unknown outcome (see [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md)). Stop and start can be repeated safely and are.

**Access.** The deployment role needs the EC2 permissions. In the Terraform example set `enable_ec2_actions = true` in the target account. Starting an instance whose EBS volumes use a customer-managed KMS key also needs `kms:CreateGrant` on that key; without it the instance returns to `stopped` and the step times out. See [Connect an AWS account](connect-an-aws-account.md).

### Action: rds-action

`rds-action` stops, starts, reboots or takes a snapshot of the RDS databases that a service's `rds` block selects by tag. `do` says which. A service gets the block like this:

```yaml
apiVersion: yumdrake/v1
kind: Service
name: orders-db
environments:
  dev-01:
    rds:
      region: eu-central-1
      tags:
        Role: orders-db
        Env: dev-01
```

A job then takes a snapshot, tells the channel which snapshot it was, and stops the databases once the snapshot is done (`needs` orders the two: without it they would run at the same time, and a snapshot of a database that is stopping fails):

```yaml
groups:
  databases:
    services: [orders-db]
steps:
  - name: snap
    use: rds-action
    group: databases
    do: snapshot
  - name: stop-databases
    use: rds-action
    group: databases
    do: stop
    needs: [snap]
  - name: tell
    use: slack-message
    group: databases
    channel: "#deploys"
    text: "snapshot {steps.snap.snapshot} taken before the deploy"
    needs: [snap]
```

The `rds` block takes `region` and `tags`, written exactly as for `ec2`: all tags must match. It selects standalone DB instances and DB clusters. A member instance of a cluster is never acted on by itself (RDS refuses to stop one): it is handled through its cluster. Two services that select the same databases in one environment are refused, naming both services.

| `do` | What it does | The step is done when |
| --- | --- | --- |
| `stop` | Stops each database that is `available`. Databases that are `stopped` or `stopping` are left alone. | Every database is `stopped`. |
| `start` | Starts each database that is `stopped`. Anything running (`available`, `starting`, `backing-up`, ...) is left alone. | Every database is `available`. |
| `reboot` | Reboots each instance, without a forced failover. Clusters are refused in the plan. | After at least 30 seconds, every instance is `available` again. |
| `snapshot` | Takes a snapshot of each database; for a cluster, a snapshot of the cluster, never of its members. | Every snapshot is `available`. |

A database that is busy (for example `backing-up` or `modifying`) gets no call while it is busy; the step waits for it inside its timeout. A database in a state that cannot be acted on, such as `failed`, fails the plan before anything changes.

**Timeout.** The default is 30 minutes for `stop`, `start` and `reboot`, and 1 hour for `snapshot`. The most you can give is `6h`.

**The snapshot.** Each snapshot is named `yumdrake-<run id>-<database identifier>`, for example `yumdrake-1042-orders-db`. Yumdrake writes four tags into the create call: `yumdrake:run`, `yumdrake:job`, `yumdrake:step` and `yumdrake:service`. They mark the snapshot as this run's. No tag is written on the database. The step's output `snapshot` holds the snapshot's identifier; with several databases it holds the identifiers, joined by commas, in database-identifier order. Only `do: snapshot` gives an output. A job takes one snapshot per group, because the name is fixed for the run.

**Restore.** Not covered by Restore. A `stop`, `start` or `reboot` is not a deployment. To start stopped databases again, run a job with `do: start`. Yumdrake does not restore a snapshot: restoring one creates a new database with a new endpoint and drops every write made since. That is a decision for a person, and the console or the AWS CLI does it.

> **Warnings**
>
> - RDS starts a stopped database again by itself after seven days. A stop step does not hold it down: schedule the stopping job at least once a week (a nightly schedule does), or the database comes back up and is billed until the next run.
> - A stopped database still costs its storage and backups.
> - Yumdrake never deletes snapshots. An AWS account holds 100 manual snapshots per region by default; delete old yumdrake-… snapshots yourself or with a lifecycle of your own.
> - `start` starts every stopped database the tags select, including one somebody stopped by hand.

### Action: ssm-command

`ssm-command` runs one shell command on the EC2 instances that a service's `ec2` block selects by tag, through AWS Systems Manager, and waits until every instance has run it successfully. Use it for a small change on a machine, such as reloading a web server or restarting a unit.

```yaml
steps:
  - name: reload-nginx
    use: ssm-command
    group: jumphosts
    command: sudo systemctl reload nginx
    env:
      RELEASE: "{version}"        # read in the command as $RELEASE
    max_concurrency: 1            # the default
    timeout: 2m                   # per instance
```

| Field | What it does |
| --- | --- |
| `command` | The command, as one text. For several lines use a block: `command: \|`. It is plain text and never a template: the braces are the shell's, and nothing is filled in. |
| `env` | Up to 20 variables for the command. The command reads each one as `$NAME`. Values can hold placeholders, and they are always data to the shell: the runner quotes them. |
| `max_concurrency` | How many instances run the command at once: 1 to 50, default 1. |
| `timeout` | How long the command may run on one instance: 30 seconds to 1 hour, default 10 minutes. |

The `command` is never a template, so write `${HOME}` or `{ ...; }` as you would in a shell script. Values go in `env` and nowhere else; a value with quotes, spaces or `$` is still one value. Put a secret in neither: let the command read it with the instance's own role.

The command runs as **root** on each instance. Anyone who can change the job, a steps file it includes, or the `ec2` tags of the service can run it, so protect those files and use the environment's approvals. [What ssm-command can reach](../security.md#what-ssm-command-can-reach) explains what limits it.

The plan lists the instances, with their ID, `Name` tag, platform and whether they are online, and shows the command in full, the `env` names and values, `max_concurrency`, the timeout and the longest time the step can take. It fails before anything runs when an instance is not managed by Systems Manager, when an instance is not Linux (Windows and macOS are refused), when the command with its `env` is larger than 61440 bytes once filled in, or when the longest time is more than 6 hours. An instance that is listed but not online yet is only a note: the run waits up to 2 minutes for it and fails if it does not come online.

When the step runs, one command goes to exactly the instances the plan listed. It is never sent to whatever carries the tags at that moment, and if the set changed since planning, the step fails with `the instances changed since planning` and sends nothing. With `max_concurrency` above 1, instances run it in groups; after the first failure no further instance is started.

The run log shows, for each instance, a header such as `i-0abc (jump-1): Success, exit 0`, followed by the last 50 lines of its output. Lines are cut to 1000 bytes. Everyone who can see the run can read them, so do not print secrets.

**Never twice.** A command is sent once. If Yumdrake does not get an answer to the send, it looks for the command in Systems Manager by its comment: if it is there, the run carries on with it; if it is still not there after a second look, the leg ends unknown and nothing was sent. You then decide, as for any unknown outcome (see [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md)).

**Locks and Restore.** The step shares the lock of `ec2-action` for the same tags: a run of one waits for a run of the other. A command cannot be restored, because Yumdrake cannot know what it changed. The plan says `Runs as root on each instance. Not restorable.`

**Access.** The deployment role of the environment's account needs the Systems Manager permissions for the instances. In the Terraform example set `enable_ssm_command = true` and `ssm_command_instance_tag` in the target account. See [Connect an AWS account](connect-an-aws-account.md).

### Action: asg-action

`asg-action` stops, starts, resizes or refreshes the Auto Scaling groups that a service's `asg` block selects by tag.

```yaml
steps:
  - name: scale
    use: asg-action
    do: set
    min: 2
    max: "{workers_max}"
    desired: 4
    group: pool
```

| `do` | What it does | The step is done when |
| --- | --- | --- |
| `stop` | Writes the group's min, max and desired in a tag named `yumdrake:resume` on the group, then sets min and desired to 0. `max` is left alone. | The group has no instances. |
| `start` | Puts the recorded sizes back, then removes the tag. Nothing recorded: a group that has instances is left alone, an empty group takes the step's `count`, and with no `count` the step fails. | The desired number of instances are in service. |
| `refresh` | Starts an instance refresh with the group's own settings. | The refresh is `Successful`. `Failed`, `Cancelled` or a rollback fails the step. |
| `set` | Sets the `min`, `max` and `desired` you give (at least one). | The desired number of instances are in service. |

As for `ec2-action`, only services with an `asg` block get a leg, and the plan lists each group with its name and its current min, max and desired. For `start` it shows the recorded sizes and for `set` the new ones. The plan fails before anything changes when no group matches, when more than 20 match, when a `set` would break min <= desired <= max once applied (a `desired` above the group's own `max` fails even if you give no `max`), or when `refresh` finds a refresh in progress.

The tag is written before any size changes, so if Yumdrake stops halfway the sizes are not lost, and it is not copied to the instances. A group that is already at 0 keeps the record it has, so stopping twice never replaces the real sizes with zeros. Like `ecs-shutdown`, tell other tools that manage the tags of your groups to leave `yumdrake:resume` alone.

`min`, `max` and `desired` are whole numbers from 0 to 10000, or a [placeholder](#placeholders) that fills in to one. `count` is from 1 to 10000.

The same rules as for `ec2-action` apply to the limit of changes at plan time, to the locks (per tag selector), to Restore (not covered) and to the permissions (`enable_asg_actions = true`).

### Action: eks-nodegroup

`eks-nodegroup` updates the version of an EKS managed node group, or changes its sizes. It runs no task: the runner calls EKS with the deployment role of the run's account, in the region of the run location `run_in`. `cluster` must be allowed for that location in Admin, Helm. The whole guide is [Update EKS node groups and add-ons](update-eks-node-groups-and-add-ons.md).

```yaml
steps:
  - name: upgrade-workers
    use: eks-nodegroup
    group: platform
    run_in: prod-eu
    cluster: prod-1
    nodegroup: workers
    do: update-version
    kubernetes_version: "1.30"
    approve: {groups: [platform]}
    timeout: 90m
```

| `do` | What it does | The step is done when |
| --- | --- | --- |
| `update-version` | Moves the node group to `kubernetes_version` and/or `release_version` (at least one). | The EKS update is `Successful`. |
| `scale` | Sets the `min`, `max` and `desired` you give (at least one). | The EKS update is `Successful`. |

Write `kubernetes_version` in quotes (`"1.30"`): an unquoted `1.30` is refused. `approve` is optional; `timeout` defaults to 1 hour. The step gives `update_id`, `status` and `changed`, and is not restored by Restore. It needs `enable_eks_actions = true` in the target-account Terraform.

### Action: eks-addon

`eks-addon` updates an EKS add-on of a cluster to an exact version, from the runner, with the deployment role of the run's account.

```yaml
steps:
  - name: cni
    use: eks-addon
    run_in: prod-eu
    cluster: prod-1
    addon: vpc-cni
    version: v1.18.3-eksbuild.1
    resolve_conflicts: preserve
```

`version` is exact (`latest` is refused). `resolve_conflicts` is `none` (default), `preserve` or `overwrite`; `overwrite` needs `allow_overwrite: true` in the step. `approve` is optional; `timeout` defaults to 20 minutes. The step gives `update_id`, `version` and `changed`, and is not restored by Restore. It needs `enable_eks_actions = true`. See [Update EKS node groups and add-ons](update-eks-node-groups-and-add-ons.md).

### Action: events-rule

`events-rule` switches the EventBridge rules that a service's `events` block selects by tag off and on again, for example so that nothing fires while a deploy or a migration is half done. `do` says which.

```yaml
steps:
  - name: stop-cron
    use: events-rule
    do: disable
    group: schedulers
  - name: start-cron
    use: events-rule
    do: enable
    group: schedulers
    needs: [deploy]
```

| `do` | What it does |
| --- | --- |
| `disable` | For each matching rule that is enabled: writes the tag `yumdrake:resume` on the rule (its value is the run number), then disables it. A rule that is already disabled is left alone and gets no tag. |
| `enable` | For each matching rule that has the tag `yumdrake:resume`: enables it, then removes the tag. A disabled rule without the tag is left as it is and the log says `<rule> is disabled but was not disabled by Yumdrake; left as it is`. |

So `enable` only touches what `disable` touched: a rule somebody switched off on purpose stays off. The tag is written before the change on `disable`, and removed after the change on `enable`, so an interruption never loses the record: run the step again (or Check again) and it finishes the work. A step with nothing to do succeeds. The step is done as soon as every call is answered; there is nothing to wait for.

**What the record means.** The tag `yumdrake:resume` says "Yumdrake disabled this rule". A rule that somebody switches back on by hand after Yumdrake disabled it keeps the tag until an `enable` job removes it (that job finds the rule already on and only removes the tag). If a person later disables that rule on purpose, the next `enable` job switches it on, so run `enable` after such a pause, or remove the tag by hand. If a `disable` is refused after the tag was written, Yumdrake takes the tag back; when that fails too, the failure names the rule and the tag to remove by hand.

**Rules in other states.** Only rules that are `ENABLED` or `DISABLED` are acted on. A rule in another state, such as `ENABLED_WITH_ALL_CLOUDTRAIL_MANAGEMENT_EVENTS`, would come back as plain `ENABLED` after an enable and silently stop matching the events it matches now, so it is treated like a rule an AWS service manages: left out, listed in the plan and the log as left alone with the reason `its state cannot be put back by enabling it`, and never called, even when it carries the tag.

Only the services of the group that have an `events` block in the environment of the run get a leg. A group where no service has one is a mistake in the job, and the parser says so.

The plan lists each rule with its name, its state, its schedule (or `event pattern`) and what will happen to it, and it fails before anything changes when no rule matches or more than 50 match. A rule matches when it is on the block's bus and has all the tags. Rules that an AWS service manages (their `ManagedBy` is set) are never changed; the plan lists them as left alone. The tags are read once per rule.

When the step runs, the rules that match must be the ones the plan listed. If one was added or removed in between, the step fails with `the rules changed since planning: <n> found, <m> planned` and changes nothing. Every call names the block's event bus, so a rule with the same name on another bus is not touched.

**Locks.** A run locks one selector: the tags, the bus, the region and the account.

**Not covered by Restore.** The opposite of a `disable` is a job with `do: enable`; the plan says so.

**Access.** The deployment role needs the EventBridge permissions. In the Terraform example set `enable_events_rules = true` in the target account. See [Connect an AWS account](connect-an-aws-account.md). The rules are not created or changed otherwise; EventBridge Scheduler schedules are a different service and are not covered.

### Action: lambda-deploy

`lambda-deploy` puts a package on the Lambda function that a service's `lambda` block names. The package is one of three things, chosen by `from`:

```yaml
steps:
  - name: ship
    use: lambda-deploy
    group: fns
    from: "s3://builds/{service}/{version}.zip"   # a zip in S3
    alias: live
```

- `from: s3://bucket/key.zip` a zip in S3, in the function's own region. The plan pins the object by version id or ETag.
- `from: src/dist` a workspace folder (zipped when the step runs, the same files giving the same bytes) or a `.zip` file, made by an earlier step such as `git-checkout` and `run-code`. At most 50 MB.
- `from` left out: the container image of the service's `ecr_repository` at the group's version, pinned by digest.

With `alias` the step publishes a version and points the alias at it, and it can be restored. The alias must exist: Yumdrake does not create functions or aliases. Without `alias`, the code of the function is replaced and a version is published, but no alias is moved and the step cannot be restored. An alias that splits traffic between two versions is refused. The version description is `yumdrake run <run> leg <leg>, <version>`. The workspace does not keep file modes: only a top-level `bootstrap` is made executable; when other files must be executable, build a `.zip` in `run-code` and deploy that. A file in the workspace must end in `.zip`. The plan fails when the package is the wrong kind (`function "x" is deployed from a container image, but the step gives a zip`) and shows the code hash the function holds now, the alias and the version it points at. Only services with a `lambda` block get a leg. The step takes a lock on the function. Its permissions are `enable_lambda = true` and the function in `lambda_function_names`.

### Action: lambda-invoke

`lambda-invoke` calls a function and checks its answer.

```yaml
  - name: warm
    use: lambda-invoke
    group: fns
    needs: [ship]
    payload: '{"mode": "warm", "env": "{env}"}'
    qualifier: live
    expect_text: '"ok":true'
    timeout: 2m
```

The call waits for the answer, for `timeout` (default 1 minute, at most 15). A function that fails answers with status 200 and a function error; that fails the step with the function's own error type and message, and the tail of its log. A call that got no answer ends unknown and is never repeated, because the function may have run. Restore does not cover it.

### Action: lambda-alias

`lambda-alias` points an existing alias of each function at an existing version: `to: {version: 41}`, or `to: {alias: staging}` for the version that alias points at when the plan is made.

```yaml
  - name: promote
    use: lambda-alias
    group: fns
    alias: live
    to: {alias: staging}
    approve: {groups: [releasers]}
```

The alias moves only while it still points where the plan saw it. An alias that splits traffic is reset to the one version, which is how a stuck canary is rolled back. An alias already on the version alone is left as it is, and no approval is asked. The step can be restored. See [Shift Lambda traffic gradually](shift-lambda-traffic-gradually.md).

### Action: lambda-shift

`lambda-shift` moves an alias's traffic to a version step by step, checking the new version between the steps, and puts every alias back on the old version when a check fails.

```yaml
  - name: canary
    use: lambda-shift
    group: fns
    needs: [ship]
    alias: live
    to: {step: ship}
    steps: [10, 50, 100]
    interval: 5m
    check: {max_error_rate: 1, alarms: [orders-5xx]}
```

See [Shift Lambda traffic gradually](shift-lambda-traffic-gradually.md) for the whole recipe, what the check reads and what happens when a shift fails.

### Action: lambda-check

`lambda-check` reads the CloudWatch metrics and alarms of each function and fails when they are out of bounds. It changes nothing.

```yaml
  - name: healthy
    use: lambda-check
    group: fns
    qualifier: live
    window: 10m
    max_error_rate: 0.5
    max_p99_ms: 800
```

With `wait: true` it reads again every minute until the check passes or the step's `timeout` ends. See [Shift Lambda traffic gradually](shift-lambda-traffic-gradually.md#check-without-shifting).

### Action: github-workflow

`github-workflow` starts a GitHub Actions workflow and waits for its run, so a test suite or a build that already lives in GitHub is one step of a run.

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

`repo` is `owner/name`, written out, and the GitHub connection of the owner reaches it ([Connect GitHub](connect-github.md#let-a-step-start-workflows)). `workflow` is the file name in `.github/workflows`, and the workflow needs the `workflow_dispatch` trigger. `ref` is optional (default: the repository's default branch). `inputs` are at most 10 names with values of at most 1000 characters, placeholders allowed.

The plan checks the workflow, the trigger and the connection's permission, so a missing permission or trigger is a plan problem and not a failure in the middle of a run. The run passes only when the workflow run's conclusion is `success`; its link is in the log, with every job and step of the run and the log lines of each finished step (at most 10,000 lines of a step), and a failed run lists the failed jobs. Anyone who may see the run's log in Yumdrake sees those lines, whether or not they have access to the repository, and GitHub hides only the secrets it knows. The leg follows only the run it started: a re-run in GitHub later is not followed. A start that got no answer is never sent again, and the leg follows only the run whose id GitHub gave it: without one it lists the runs that could be its own and ends unknown for a person to decide. `retry` is not allowed. Every service of the group gets its own leg and so its own start: use a group with one service for a workflow that should start once. See the [YAML reference](../yaml-reference.md#github-workflow).

### Action: http-request

`http-request` sends one request to another system, so a job can tell a status page that a deploy has started, flip a feature flag or call a webhook. `verify` only reads an address; this step writes.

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

| Line | Meaning |
| --- | --- |
| `method:` | Required. `POST`, `PUT`, `PATCH` or `DELETE`, in capitals. There is no `GET`: `method "GET" is not allowed on an http-request step: use POST, PUT, PATCH or DELETE (verify is the step that only reads)`. |
| `url:` | Required. One line, at most 500 characters. `https`, or `http` only when the step has no `secrets`. Vars, `{env}`, `{service}` and `{version}` work; `{input.x}` and `{steps.x.y}` do not, because the address is fixed by the files: put a typed value in the body. A host name only, for the private networks: an address written as an IP, `localhost`, a loopback, link-local or metadata address are refused when the file is read. |
| `headers:` | Optional. At most 10 plain headers; the value may use placeholders and `{input.x}`. `Host`, `Content-Type`, `Content-Length` and the other headers that belong to the connection are set by Yumdrake (`header "Host" is set by Yumdrake`), and a credential header is refused here: `header "Authorization" carries a credential: put it under secrets`. |
| `secrets:` | Optional. At most 5 entries of header name to secret name, for example `Authorization: status_page_token`. The secret is one defined under **Admin, Secrets**; its whole value is the header's value, as it is, so store `Bearer abc…` in it when the other side wants a prefix. See [Manage secrets](manage-secrets.md#use-a-secret-in-an-http-request-step). |
| `body:` | Optional. JSON, at most 6000 characters once filled in, sent with `Content-Type: application/json`. Without it nothing is sent. An input or an output goes inside a JSON string, as in the `payload` of `lambda-invoke`. |
| `expect_status:` | Optional. One code, default exactly `200`. A `201` that you expect must be written. |
| `expect_text:` | Optional. Text that the first 1 MiB of the answer must hold, at most 1024 bytes. |
| `timeout:` | Optional. Default `30s`, at most `5m`. |

The plan shows what will be sent: `POST https://status.example.com/api/maintenance`, the headers, `Authorization ← secret status_page_token`, the body and what is expected. The approver sees everything except the secret's value, which the plan never reads.

**The request is sent once.** There is no `retry`, and nothing sends it again: not a restart of the runner, not a takeover, not **Check again**. A request that was written but got no answer ends **unknown**, because the other side may have received it: `no answer from <url>: the request may have been received, so it was not sent again`. A person then looks at the other system and settles the leg (see [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md)). A `503` or a `429` is an answer, and the step fails with `<url> answered 503, expected 201`; only a new run sends again. A redirect is not followed: a `3xx` is the answer.

**One request for each service.** Like every step, it has one leg for each service of the group, so a group of three services sends three requests. Use a group with one service for a request that should be sent once.

**It cannot be restored.** Yumdrake cannot know what the other side did. To undo it, write the opposite request in `on_failure.steps`, and close a window that every outcome must close in `always` (see the recipe below). Both blocks may use `http-request`.

The answer is available to later steps as `{steps.status-page.status}` and `{steps.status-page.result}` (the first 1024 characters, masked), in the `body` of a later `http-request` and the other fields that read outputs. The address is called from the runner, so it needs a way out to it; a private address needs the operator's `YUMDRAKE_HTTP_REQUEST_ALLOW` (see [Configuration](../configuration.md#runner)). See the [YAML reference](../yaml-reference.md#http-request).

### Action: s3-action

`s3-action` moves files between S3 and the run's [workspace](#the-workspace), or deletes them from S3. What it does is chosen by `do:`, which has three values: `get`, `put` and `delete`.

#### do: get

`get` copies what is in S3 into the workspace, so that a later step can use it.

```yaml
steps:
  - name: get-build
    use: s3-action
    do: get
    group: site
    from: "s3://example-builds/site/{version}/site.zip"
    from_account: "111111111111"
    to: site.zip
```

| Line | Meaning |
| --- | --- |
| `do: get` | Copy from S3 to the workspace. |
| `from:` | The S3 location: `s3://<bucket>/<key>`. A key that ends with `/`, or no key at all, means the whole folder. Placeholders work. |
| `from_account:` | Optional. The account whose connection reads it, in quotes. Without it, the account of the environment. Placeholders work. |
| `to:` | The workspace path to write. Plain text. |

What happens for each service:

1. When the run is planned, Yumdrake looks at what `from` names and writes down each object's key, size and ETag (S3's fingerprint of the content). The plan fails if the object cannot be read.
2. When the step runs, it reads only objects that still match what the plan saw. If one changed or went away, the step fails with `the object changed since planning` and writes nothing.
3. A single object becomes a file in the workspace at `to`. A folder becomes a workspace folder at `to`, holding every object below it, with its path inside the folder.

Use it to bring in a build, a config file or a folder of files.

The one thing a beginner gets wrong is the slash. `from: s3://example-builds/site` names one object called `site`. `from: s3://example-builds/site/` names every object below the folder `site/`.

#### do: put

`put` copies from the workspace to S3. It overwrites objects with the same key and never deletes anything.

```yaml
  - name: put-flags
    use: s3-action
    do: put
    group: site
    from: flags.json
    to: "s3://{site_bucket}/config/"
```

| Line | Meaning |
| --- | --- |
| `do: put` | Copy from the workspace to S3. |
| `from:` | The workspace path to read. A step it needs must have written it. |
| `to:` | The S3 location: `s3://<bucket>/<key>`. For a file, a key that ends with `/` keeps the file's name. For a folder, the key must end with `/`. |
| `to_account:` | Optional. The account whose connection writes it. Changing another account has [a rule](#working-across-aws-accounts). |

What happens for each service: Yumdrake checks that the workspace entry is the one the step that wrote it recorded, then uploads the file, or every file of the folder, to S3. The content type is chosen from the file name. The location in `to` is locked for the run, so no other run writes there at the same time.

#### do: delete

`delete` removes objects from S3.

```yaml
  - name: remove-old
    use: s3-action
    do: delete
    group: site
    target: "s3://{site_bucket}/old/"
    max_objects: 100
```

| Line | Meaning |
| --- | --- |
| `do: delete` | Remove objects. |
| `target:` | What to remove. A key that ends with `/` is every object below that folder. Any other key is that one object, and never a longer key that starts the same way. The key cannot be empty, and part of it must be written out: `s3://{site_bucket}/{x}` is refused, because the placeholder could be empty. |
| `account:` | Optional. The account whose connection deletes. |
| `max_objects:` | Optional. The most objects the step may delete. Default 10000, at most 100000. |

What happens for each service:

1. When the run is planned, Yumdrake lists what `target` matches and writes the list down. If more than `max_objects` match, the plan fails and nothing would be deleted.
2. When the step runs, it lists again. If the list is not the one the plan saw, it deletes nothing and fails with `the objects under <target> changed since planning: <n> found, <m> planned`.
3. It deletes the objects.

Use it to remove an old release or a folder of temporary files.

> **Why is the plan so strict about delete?** A delete cannot be undone. The person who approves a run sees how many objects it will remove and from where, and Yumdrake refuses to remove anything else, even if someone adds a file to the folder between the approval and the run.

Rules for the fields: each is allowed only with some values of `do`. `from_account` only with `get`, `to_account` only with `put`, and `target`, `account` and `max_objects` only with `delete`. The parser says `from_account is only allowed with do: get, but step "x" has do: put`.

An `s3-action` step cannot be restored: a restore does not undo a get, a put or a delete.

### Action: run-code

`run-code` runs your own shell code. It starts a one-off container (a Fargate task, usually on Spot) in Yumdrake's own AWS account, or in a run location of the environment's account with `run_in`. It gives the container the workspace files it needs, runs your code, and takes back the paths you ask to keep.

```yaml
steps:
  - name: build
    use: run-code
    group: site
    image: curlimages/curl:8.23.0
    path: build
    keep: [build/public]
    env:
      SITE_URL: "{site_url}"
    code: |
      unzip -q site.zip
      sh build.sh
    timeout: 20m
```

| Line | Meaning |
| --- | --- |
| `image:` | The container image the code runs in. A tag or a digest is required, and `latest` is refused. The image must have `sh`, `tar` and `curl`; the code can use whatever else it has. |
| `code:` | The shell code, at most 16 KiB. Yumdrake runs it with `sh -e`, so the first command that fails stops it. |
| `path:` | Optional. A workspace path. The code runs in that folder, and receives the workspace entries at or below it. Without it the code runs at the root of the workspace. |
| `keep:` | Optional. The paths, from the root of the workspace, that the code leaves for later steps. Each is a file or a folder. |
| `env:` | Optional. Environment variables for the code. Placeholders work in the values. Names starting `YD_` or `AWS_` are refused. |
| `cpu:` and `memory:` | Optional. The size of the container. Default 2048 and 4096 (MiB). They must make a size Fargate offers, for example 2048 and 4096. |
| `retries_on_interruption:` | Optional. How many times to start again when Spot takes the container away. Default 2, at most 5. It counts only when the task runs on the `FARGATE_SPOT` capacity provider. |
| `cache:` | Optional. `true` reuses the kept files of an earlier run when nothing that could change them is different. Not together with `outputs:` and not together with `run_in:`. |
| `run_in:` | Optional. The name of a run location of the environment's account. The task then starts in that account instead of Yumdrake's own. See [Run code in an environment's account](#run-code-in-an-environments-account). |
| `outputs:` | Optional. Names of values the code hands to later steps: it appends `name=value` lines to the file `$YUMDRAKE_OUTPUTS`. See [Pass a value from one step to the next](pass-a-value-from-one-step-to-the-next.md). |
| `timeout:` | Optional. Default 30 minutes, at most 6 hours. |

What happens for each service:

1. Yumdrake gives the container a short-lived link for each workspace entry it may read, and a link for each path it may write. The container gets nothing else: no AWS credentials, and no way to reach any other file of the workspace.
2. The container downloads the entries, goes into `path`, sets the environment variables and runs the code.
3. When the code ends well, the container uploads each `keep` path. A path the code did not produce fails the step.
4. Yumdrake notes exactly what was uploaded, so that a later step reads that and nothing else.

The code finds these environment variables, besides those in `env`:

| Variable | Value |
| --- | --- |
| `YD_ENV`, `YD_LABEL` | The name and the label of the environment. |
| `YD_SERVICE`, `YD_VERSION` | The service and its version. |
| `YD_ACCOUNT` | The AWS account number of the environment. |
| `YD_RUN` | The run number. |
| `YD_VAR_<NAME>` | One for each var of the service in this environment, with the name in upper case. |
| `YUMDRAKE_OUTPUTS` | Only when the step has `outputs`: the path of an empty file to append `name=value` lines to. |

The log of the container appears in the run page, line by line.

When the container stops with a status of 96, 97, 98 or 99, the problem is in the start or the end, not in your code:

| Status | Meaning |
| --- | --- |
| 96 | The container could not fetch its script. |
| 97 | An input could not be downloaded, or the image has no `curl` or no `tar`. |
| 98 | A kept path is missing, is a link, holds a link that cannot be kept, or could not be packed or uploaded. |
| 99 | Your code itself exited with 96, 97, 98 or 99, which Yumdrake reports as 99 so that the meanings stay clear. |

Use it for work no ready-made action does: unpack an archive, build a site, generate a file.

Things a beginner gets wrong:

- The code runs in a new container each time. Nothing stays except the paths in `keep`. A path that is not in `keep` is gone when the code ends.
- A `keep` path is counted from the root of the workspace, even when `path` is set. With `path: build`, the folder `public` inside it is `build/public`.
- A kept path that is itself a link is refused with status 98. A kept folder may hold a symbolic link to a regular file inside the same folder: it is kept as a copy of that file (the build output of a tool that writes `latest.html` as a link to `index.html` works). A link that points outside the folder, at nothing, or at a folder, and any hard link, is refused with status 98 and the message names the link. The image needs `find` and, when the folder holds a link, `readlink` (any BusyBox or GNU image has them).
- Spot can take the container away, and Yumdrake then starts it again, up to `retries_on_interruption` times. The code must be safe to run twice.

### Run code in an environment's account

Some work must run inside the environment's network: a database dump or restore, for example. Add `run_in` to the step and name a run location of the account:

```yaml
steps:
  - name: dump
    use: run-code
    group: cognitive-db
    run_in: dev-tasks
    image: buildpack-deps:bookworm-curl
    env:
      PGHOST: db.internal.example
      PGUSER: app
    secrets:
      PGPASSWORD: cog_db_password_dev
    code: |
      apt-get update -qq
      apt-get install -y -qq postgresql-client
      pg_dump app > dump.sql
    keep: [dump.sql]
```

The location is defined once per account in `accounts.yaml` (`run_locations`, see the [YAML reference](../yaml-reference.md#run-locations)). It fixes the cluster, the subnets, the security groups, the roles and the log group, so a job file cannot choose them. When Yumdrake reads the files, every account of an environment the job may run in must have a location of that name, or the job is refused: `step "dump" runs in "dev-tasks", but account 222222222222 (environment "dev-02") has no run location "dev-tasks"`.

How it differs from a step without `run_in`:

- The start-up script, the presigned workspace links, `keep`, `outputs`, masking, `timeout` and cancel work as before. The calls to ECS and CloudWatch Logs go through the deployment role of the environment's account, in the location's region.
- The plan shows the account, the location and its region. The check `run location is usable dump` describes the cluster and fails with the AWS error when the deployment role cannot see it.
- `cache: true` is refused together with `run_in`, with `run_in cannot be used together with cache: true: a reused build starts no task, so there is nowhere to run it`. A reused result would skip work that exists for its side effect.
- A secret in `secrets` must live in the environment's account (see [Manage secrets](manage-secrets.md#where-a-secret-may-be-used)).
- Spot retries apply only when the location's capacity provider is `FARGATE_SPOT`. A location uses `FARGATE` unless it says otherwise.
- The task uses the CPU architecture of the runner's `YUMDRAKE_RUN_CODE_CPU_ARCHITECTURE` setting (`X86_64` by default), because a location has no architecture field. The image must support it.
- The workspace stays in Yumdrake's own bucket and the task reaches it only through the presigned links, so the location's subnets need a way out to S3, to the image registry and to CloudWatch Logs.
- Nothing connects from the DevOps account into the environment's network. The runner calls the AWS API, and the task only makes outbound connections.

The image needs `sh`, `tar` and `curl`, and `awk` and `mkfifo` because the step uses `secrets`. `buildpack-deps:bookworm-curl` has all of them but no PostgreSQL client, so this example installs one in `code`. Installing packages at run time needs egress to the package mirror: for Debian's default sources that is port 80, which you must add to `run_location_egress_ports` of the Terraform example next to the database port (its default is only 443). For a real job, build an image of your own that already holds the client and the tools above: it needs no install and no extra port.

**Access.** Set `enable_run_location = true` in the target account's Terraform. See [Connect an AWS account](connect-an-aws-account.md#run-locations-for-run-code).

> **Why does the container get no AWS credentials?** Your code can be anything, including a build tool that runs hundreds of packages. If the container held a deployment role, any of them could use it. The container gets links for exactly the files it was promised, and the deployment itself is done by the later steps, which are written in the job and shown in the plan.

`cache: true` makes Yumdrake keep what the step produced, per environment and service. A later run with the same image, code, path, `keep`, `env`, `YD_` values (except the run number) and workspace inputs reuses it and does not start a container. Anything that differs, including the version, runs the code.

A `run-code` step is not restorable. It changes nothing outside the workspace.

### Action: s3-publish

`s3-publish` makes a folder in S3 hold exactly the files of a folder in the workspace. It is the action for publishing a website.

```yaml
steps:
  - name: publish
    use: s3-publish
    group: site
    from: public
    to: "s3://{site_bucket}/site/"
    cache_control:
      - match: "assets/*"
        value: "public, max-age=31536000"
```

| Line | Meaning |
| --- | --- |
| `from:` | The workspace folder to publish. A step it needs must have written it. |
| `to:` | The S3 folder to publish into: `s3://<bucket>/<key>/`. The key ends with `/` and cannot be empty, so the whole bucket cannot be the target. |
| `to_account:` | Optional. The account whose connection writes. Changing another account has [a rule](#working-across-aws-accounts). |
| `delete:` | Optional. `true` (the default) removes files in `to` that the folder does not have. `false` leaves them. |
| `last:` | Optional. Patterns of files uploaded after all the others. Default `["*.html"]`. |
| `cache_control:` | Optional. A list of `match` and `value`: the `Cache-Control` header for the files that match. The first rule that matches a file wins. |
| `allow_shrink:` | Optional. `true` allows a folder with fewer than half the files that are live now. |
| `replace_all:` | Optional. `true` uploads every file of the folder, also those that are live already with the same content and headers. Default `false`. |

A pattern without a `/` is compared with the name of a file at any depth, so `*.html` means every HTML file of the site. A pattern with a `/` is compared with the whole path, one part at a time; `*` never crosses a `/`, and a part made of two stars in a row means any number of folders.

What happens for each service:

1. Yumdrake unpacks the folder on the runner and lists the files live under `to`.
2. It checks the guards. It refuses an empty folder, a destination with more than 100000 objects, and, unless `allow_shrink` is true, a folder with fewer than half as many files as the live site.
3. **Before it changes anything**, it saves every object it will overwrite or delete, and the names of the files it adds, in an archive, together with the plan. If it cannot save them, it changes nothing.
4. It uploads the files that are new or different (with `replace_all: true`, every file, whether or not an identical one is live). A file with the same content but a different `Content-Type` or `Cache-Control` is uploaded again. Files that match `last` go up after all the others, so a visitor never gets a page that points to files that are not there yet.
5. It removes the live files the folder does not have, when `delete` is true, and only those it listed in step 1 with the content it saw.

If anything under `to` changes while the step runs, for example another process writes a file, the step stops with `the site changed while it was being published: <key>`. The outcome is then `unknown`, and the archive says what was done.

Restore puts back the files a publish replaced or removed and removes the files it added, leaving alone anything changed since.

Use it for a website or any set of files that must equal a folder.

Things a beginner gets wrong:

- `to` needs the final `/`. `s3://bucket/site` is refused; write `s3://bucket/site/`.
- `delete: true` is the default, so the folder in `to` must belong to this site alone. Anything else that lives there is removed.
- A folder with only a few files over a big site is refused on purpose. That is usually a build that went wrong. If it is right, set `allow_shrink: true`.
- A run cannot publish to a folder and also write into it from another step, or publish to a folder and to a folder inside it. Yumdrake says `the run writes to s3://... and also to s3://..., which lies inside it`.

> **Why is the archive made before the upload?** A publish replaces files people are using. If the new site is wrong, the old one must still exist somewhere. Saving it first is the only way to have it when the step fails halfway.

### Action: cf-invalidation

`cf-invalidation` tells CloudFront to forget its cached copies of some paths, so that visitors get the files that were just published.

```yaml
steps:
  - name: clear
    use: cf-invalidation
    group: site
    distribution: "arn:aws:cloudfront::{account}:distribution/{distribution_id}"
    paths: ["/index.html", "/assets/*"]
```

| Line | Meaning |
| --- | --- |
| `distribution:` | The ARN of the distribution: `arn:aws:cloudfront::<account>:distribution/<id>`. The account in it decides which connection is used. Placeholders work. |
| `distributions:` | Instead of `distribution:`. A list of 1 to 100 ARNs, with no duplicates. Give exactly one of the two. |
| `paths:` | Optional. The paths to invalidate, each starting with `/`. Up to 100. Default `["/*"]`, which is everything. With `distributions:`, the same paths are invalidated on each one. |

What happens for each service:

1. When the run is planned, Yumdrake checks that the distribution exists, with the account in the ARN.
2. The step asks CloudFront for one invalidation of the paths, once for each service. If the answer is lost, it asks again with the same request, and CloudFront answers with the invalidation it already made.
3. It waits until CloudFront says the invalidation is complete, or until the `timeout` passes (15 minutes when you do not set one). A timeout does not stop the invalidation: CloudFront may still finish it.

Use it right after `s3-publish`, so that nobody sees an old copy.

An environment with two CDNs can name both in one step:

```yaml
groups:
  site:
    label: The site
    services: [site]

steps:
  - name: clear
    use: cf-invalidation
    group: site
    distributions:
      - "arn:aws:cloudfront::{account}:distribution/{distribution_id}"
      - "arn:aws:cloudfront::{account}:distribution/E2EXAMPLE0000"
    paths: ["/index.html", "/assets/*"]
```

With `distributions`, what happens for each service changes in three places:

1. When the run is planned, Yumdrake checks every distribution. A missing one fails its own check, which names it.
2. The step asks CloudFront for an invalidation on every distribution first, then waits for all of them within one `timeout`.
3. One failure does not stop the others. The step fails and names the distributions that failed. Each account in the list counts as a changed account.

A distribution in another account is a change to that account, with [the same rule](#working-across-aws-accounts) as `put`. A `cf-invalidation` step is not restorable.

### Action: cf-origin

`cf-origin` switches one cache behaviour of a CloudFront distribution from one origin to another, for example from a blue bucket to a green one, and waits until the distribution is deployed.

```yaml
steps:
  - name: switch
    use: cf-origin
    group: site
    distribution: "arn:aws:cloudfront::{account}:distribution/{distribution_id}"
    behaviour: "/app/*"      # or: default
    origin: green
    timeout: 30m             # optional; default 20m, at most 1h
```

| Line | Meaning |
| --- | --- |
| `distribution:` | The ARN of the distribution. The account in it decides which connection is used. Placeholders work. |
| `behaviour:` | `default` for the default behaviour, otherwise the exact path pattern of an existing behaviour. Placeholders work. |
| `origin:` | The id of an origin or an origin group the distribution already has. The plan marks an origin group with `origin group`. Placeholders work. |

What happens for each service:

1. When the run is planned, Yumdrake reads the distribution's configuration and refuses a behaviour or an origin that does not exist, naming the ones that do. The plan shows the origin the behaviour uses now and the new one, and pins that origin and the version of the configuration. When the behaviour already uses the origin, the plan says `the behaviour already uses origin "green"` and the step changes nothing.
2. The step sends the configuration back exactly as it read it, with only that behaviour's origin changed, and the version the plan pinned. If somebody changed the distribution since the plan, CloudFront refuses and the step fails with `the distribution changed since the run was planned`. Nothing is changed then: plan again.
3. It waits until the distribution is deployed, or until the `timeout` passes. A timeout does not undo the switch.

If the answer to the update is lost, the step reads the configuration: when the behaviour uses the new origin it goes on to waiting; when it still uses the old one at the same version it sends the update once more; anything else ends the leg unknown, for a person to settle.

Two `cf-origin` steps on one distribution (two behaviours) must not run at the same time: give the second one `needs` on the first. It then accepts the version the first one left. Two services of one step that name the same distribution (a `behaviour` or `origin` that differs per service) run side by side, so one of them would always find the configuration changed: the plan refuses that unless the step has `max_parallel: 1` or `batch` with `size: 1` (`services "site" and "docs" use the same distribution in step "switch": set max_parallel: 1 or batch size 1 so they switch one after the other`); with it the later service accepts the version the earlier one left. Two services that name the same distribution and the same behaviour are always refused when the run is planned (one behaviour can be switched by one service only), whatever `max_parallel` or `batch` is.

The step reads the configuration and sends it back through the AWS SDK built into Yumdrake, so a CloudFront setting newer than that SDK could be lost in the round trip. Before it sends an update the step compares what the SDK is about to send with what it read; if anything other than the one origin differs, it sends nothing and the leg fails with `the distribution uses a setting this version cannot send back unchanged: <element>`. Update Yumdrake, or switch the origin in the CloudFront console. `retry` is not allowed. A distribution in another account is a change to that account, with [the same rule](#working-across-aws-accounts) as `put`. The run locks the distribution, so two runs never switch it together.

A run with a `cf-origin` step can be restored: Restore points the behaviour back at the origin it used before, and only while it still uses the origin the run set. If somebody switched it since, it is left as it is and the restore says so. See [Restore a previous version](restore-a-previous-version.md).

### Action: route53-record

`route53-record` shifts traffic in DNS. It changes the weights of a weighted record, one per set identifier (blue and green, say, or in stages), or points a simple alias record at another target, and waits until Route 53 reports the change `INSYNC`.

```yaml
steps:
  - name: shift-dns
    use: route53-record
    group: frontends
    zone: "{dns_zone}"                 # hosted zone id, here from the service's vars
    zone_account: "222222222222"       # optional; default: the environment's account
    record: "app.{env}.example.com"
    type: A                            # A (default), AAAA or CNAME
    weights: { blue: 0, green: 100 }   # set identifier: weight
```

```yaml
  - name: point-at-green
    use: route53-record
    group: frontends
    zone: "{dns_zone}"
    record: "app.{env}.example.com"
    alias_target: { name: "green-123.eu-central-1.elb.amazonaws.com", zone: Z215JYRZR1TBD5 }
```

| Line | Meaning |
| --- | --- |
| `zone:` | The hosted zone id, such as `Z0123456789ABCDEFGHIJ`. Not the name: one name can be both a public and a private zone. Placeholders work. |
| `zone_account:` | The account of the zone. Left out: the environment's account. A zone in another account is a change to that account, with [the same rule](#working-across-aws-accounts) as `cf-origin`. |
| `record:` | The full name of the record. Placeholders work. A wildcard such as `*.example.com` is refused. |
| `type:` | `A` (default), `AAAA` or `CNAME`. |
| `weights:` | A weight from 0 to 255 for each set identifier the step names. Set identifiers it does not name keep their weight. Use this or `alias_target`, not both. |
| `alias_target:` | For a simple `A` or `AAAA` alias record: `name` (the target's DNS name), `zone` (the hosted zone id AWS publishes for that target) and optionally `evaluate_target_health`. |

What happens for each service:

1. When the run is planned, Yumdrake reads the hosted zone and the record and refuses what it cannot shift: a record that does not exist, one that is not weighted or has no set identifier of that name, an alias record with a routing policy, a weighted record with more than 100 records in its set, a record that would end with every weight at 0 (Route 53 then answers with all of them equally: `every weight of record "app.x.com" would be 0`), and a record managed by a traffic policy. The plan shows each weight now and after, marks the ones the step does not name as `unchanged`, and pins what it read. When the record already has these weights (or points at the target), the step changes nothing.
2. The step reads the record again. If any record of the set differs from what the plan read, it fails with `the record changed since the run was planned` and sends nothing. Otherwise it sends one batch: for each changed record, a delete of the record exactly as it was read and a create with the new weight or target. Route 53 applies the batch all or nothing and refuses a delete that does not match, so a record changed since the read is never overwritten.
3. It waits until Route 53 reports the change `INSYNC`, or until the `timeout` passes. The default is 5 minutes, and at most 30. A timeout does not undo the change.

If the answer to the batch is lost, the step reads the records again. When they all hold the new values, the change went through: the step succeeds and the log says that Route 53 took the change but whether every DNS server has it could not be watched. When they still hold the old values and the batch was sent once, the step sends the same batch once more. Anything else ends the leg unknown, for a person to settle, as with `cf-origin`.

Things to know before you shift traffic:

- **TTL.** `INSYNC` means Route 53's servers have the change, not that clients do. Resolvers keep the old answer for the record's TTL (60 seconds for an alias record), so some visitors keep the old target for that long, or longer if the TTL was set higher. Put a wait or a `verify` after the step, and lower the TTL in Terraform before you rely on fast shifts. The step never changes a TTL.
- **Name every record you mean to change.** The batch guards only the records it sends. A weight of a record the step does not name that changed between the step's read and its batch is not caught. Partial weights keep the others, so name every set identifier of the record to be safe.
- **Two steps on one record.** Two steps that change the same record: one must need the other (directly or through other steps), or the file has a problem: `steps "a" and "b" change the same record: one must need the other`. Two services of one step that fill in the same record are refused too.
- **Not supported.** Creating or deleting records; changing a TTL, values or health checks; turning a value record into an alias, and changing the alias target of one weighted record (use `weights` for that); latency, failover and geolocation records; wildcard names; other record types. `retry` is not allowed. `timeout` (default 5 minutes, at most 30) and `when` work as on other actions.
- **Permissions.** The deployment role needs the Route 53 access in [Configuration](../configuration.md) and [Connect an AWS account](connect-an-aws-account.md).

Staged shifts are one job with one step per stage. Each step needs the one before it, and a `verify` waits between the stages so that the change has reached the clients before the next one:

```yaml
steps:
  - name: shift-10
    use: route53-record
    group: frontends
    zone: "{dns_zone}"
    record: "app.{env}.example.com"
    weights: { blue: 90, green: 10 }
  - name: check-10
    use: verify
    group: frontends
    url: "https://app.{env}.example.com/health"
    stable_for: 5m                     # at least the record's TTL
    needs: [shift-10]
  - name: shift-50
    use: route53-record
    group: frontends
    zone: "{dns_zone}"
    record: "app.{env}.example.com"
    weights: { blue: 50, green: 50 }
    needs: [check-10]
  - name: check-50
    use: verify
    group: frontends
    url: "https://app.{env}.example.com/health"
    stable_for: 5m
    needs: [shift-50]
  - name: shift-all
    use: route53-record
    group: frontends
    zone: "{dns_zone}"
    record: "app.{env}.example.com"
    weights: { blue: 0, green: 100 }
    needs: [check-50]
```

Each stage names both set identifiers, so no weight is left to one that was not named. A run can be restored: Restore puts the record back to the weights it had before the run's first change, and only while it still holds what the run set. See [Restore a previous version](restore-a-previous-version.md#restore-a-route-53-record).

### Action: slack-message

`slack-message` posts a message to a Slack channel at a chosen point of the run, for example after a migration and before the deploy. It needs Slack to be connected ([Set up Slack notifications](set-up-slack-notifications.md)).

```yaml
steps:
  - name: tell-support
    use: slack-message
    group: backends
    channel: "#support"
    text: "{service} {version} is going to {env}"
    needs: [migrate]
```

Legs with the same channel and the same filled-in text post one message between them: write `{service}` to get one per service, leave it out to get one for the group. Values from vars cannot add mentions or links. The step is done when the message is queued; Slack refusing it later does not fail the run. It cannot be restored, changes nothing in AWS and takes no `retry`. See [Post a message during a run](set-up-slack-notifications.md#post-a-message-during-a-run).

### Putting steps in order: needs

The order of steps in the file means nothing. Steps that do not need each other may run at the same time. To make one step wait for another, use `needs`:

```yaml
  - name: roll
    use: ecs-deploy
    group: backends
    needs: [config]
```

`roll` starts only after `config` has succeeded for every service. If `config` fails, `roll` is skipped and nothing is rolled out.

A step can need several steps, and a step can need a step of another group. This is how you deploy one set of services before another:

```yaml
  - name: roll-workers
    use: ecs-deploy
    group: workers
    needs: [roll-backends]
```

A step cannot need itself, and steps cannot need each other in a circle.

### Waiting per service: scope

By default a step waits for the **whole** other step: every service must finish its config before any service starts rolling. Often that is more waiting than you need. Each service only needs its own config.

```yaml
  - name: roll
    use: ecs-deploy
    group: backends
    needs:
      - step: config
        scope: service
```

| `scope` | Meaning |
| --- | --- |
| `step` | Wait until the other step has finished for every service. This is the default, and what a bare name such as `needs: [config]` means. |
| `service` | Wait only for the same service's leg of the other step. `api` starts rolling as soon as `api`'s config is copied. |

`scope: service` works only between two steps of the same group, because it pairs each service with itself.

> **Why choose one or the other?** `scope: service` is faster, and one service's failed config stops only that service. `scope: step` is safer when the services depend on each other and must all be ready before any of them changes.

### Sharing steps between jobs: include

When the same few steps appear in job after job, write them once in a **steps file** and let each job include it. A steps file is a YAML file of its own, in the same repository as the jobs:

```yaml
# jobs/shared/deploy-and-verify.yaml
apiVersion: yumdrake/v1
kind: Steps
params: [group, health_path]
steps:
  - name: deploy
    use: ecs-deploy
    group: "{param.group}"
  - name: verify
    use: verify
    group: "{param.group}"
    url: "https://{service}.{env}.example.com{param.health_path}"
    needs: [deploy]
```

`params` lists the blanks the file leaves for the job to fill. A step writes `{param.group}` where a value goes: in a group, in part of an address, anywhere a step takes text. A job includes the file in its `steps` list:

```yaml
groups:
  backends:
    services: [api]

steps:
  - name: config
    use: copy-config
    group: backends
  - include: shared/deploy-and-verify.yaml
    as: backend
    with: { group: backends, health_path: /health }
    needs: [config]
  - name: announce
    use: ecs-restart
    group: backends
    needs: [backend]
```

When Yumdrake reads the job, the include is replaced by the steps of the file, so the job has the steps `config`, `backend-deploy`, `backend-verify` and `announce`, exactly as if you had written them out. Everything else, the plan, the run and the definition in the web application, works on those plain steps. The Definition tab says which include a step came from.

- `include` is the path of the steps file, relative to the folder of the job file, in the same repository and at the same commit as the job. It must end in `.yaml`, and it may not start with `/` or have a `..` part: a job can include only files in its own folder and below it.
- `as` is required. Every step of the file is added as `<as>-<name>`, and the `needs` inside the file are renamed the same way, so the same file can be included twice under two names.
- `with` gives every param a text value. A missing or unknown param is a problem. A value may contain the usual placeholders, such as `{env}`; they are filled in as for any step. `{param.x}` works only inside a steps file.
- `needs` on the include goes to every step of the file that needs nothing inside the file.
- Another step may write `needs: [backend]`, the `as` of the include: it then needs the include's last steps, the ones no other step of the file needs. It may also name one step, `backend-verify`.
- A steps file cannot include another file, and at most 20 includes are allowed in a job. The expanded job keeps the limit of 200 steps.
- `when` on the include goes onto every step of the file that has no `when`; a step that has its own gets both, joined with `and`. It is refused, naming the step, when that would mix `and` with `or`. A param can give a whole `when` or part of one in the steps file.
- A problem in an included step is reported at the include's line in the job, naming the file and the step: `include "shared/deploy-and-verify.yaml", step "verify": ...`.

When someone changes a steps file, every job that includes it is read again. If the file is broken, each of those jobs shows the problem and keeps its last good version, as for a job file with a mistake. `yumdrake-validate --job` reads the steps files from the folder of the job file. For a step-by-step example see [Share steps between jobs](share-steps-between-jobs.md).

### Optional: max_parallel

```yaml
  - name: roll
    use: ecs-deploy
    group: backends
    max_parallel: 2
```

How many legs of this step may run at the same time. Without it the step sets no limit of its own, and the services in the group are rolled together.

> **Why limit it?** Rolling everything at once is fastest, but if the new version is broken, everything is broken together. With `max_parallel: 1` services are rolled one after another, so a broken version reaches one service at a time and you have time to cancel the run. A failed service does not stop the others in the same step. To stop at the first failure, put the services in separate groups and join their steps with `needs`, as in [One group before another](#one-group-before-another).

### Optional: batch

```yaml
  - name: roll
    use: ecs-deploy
    group: backends
    batch:
      size: 2
      wait: 2m
```

Rolls the step out in waves: two services at a time, and the next two start only when the first two have passed and two minutes have gone by. The services are taken in the order the group lists them. Without `batch` the step has no waves.

| | `max_parallel: 2` | `batch: {size: 2}` |
| --- | --- | --- |
| How it goes | When one service finishes, the next one starts. | Two at a time in fixed waves: the next wave waits for the whole one before it. |
| When one fails | The other services still run. | The services in the later waves are not started. |
| Pause | None. | `wait` after each wave that passed. |

> **Why batch?** With `max_parallel` a broken version still reaches every service, because a failure does not stop the others. With `batch` the first wave acts as a canary: if it does not pass, the run stops there and the services in the later waves are never changed. List the service you want first in the group and use `size: 1` to send it alone first.

- `size` is required, a whole number from 1 to 100: the services in each wave. The last wave may be smaller. `wait` is optional, from `0s` to `1h`, default `0s`: the pause after a wave that passed.
- A wave passes when all its legs succeeded, or failed on a step with `allow_failure`. A failed leg with `retry` tries left does not stop the wave. A leg that fails for good, is skipped, is cancelled or ends unknown stops the later waves, and their services are skipped with the reason `not started: batch 2 of 4 did not succeed (api failed)`. A wave that started runs to its end.
- The run then ends as it does for skipped services: `partially_succeeded`, or `failed` when nothing succeeded, with `on_failure` and the automatic restore. "Run the failed services again" starts a new run for the failed services and the waves that never started.
- Locks are held through every `wait`. `timeout` still applies to each service on its own.
- Not allowed with `max_parallel` on the same step, on `run-job` steps, or in `on_failure`, `on_success` and `always`. See the [YAML reference](../yaml-reference.md#batch) for every rule and message.

### Optional: timeout

```yaml
  - name: roll
    use: ecs-deploy
    group: backends
    timeout: 30m
```

How long the step waits for one service before it gives up. Without it the wait is 15 minutes, except for `s3-action`, `run-code` and `s3-publish`, which wait 30 minutes. `run-code` accepts at most 6 hours. `timeout` is allowed on every action except `copy-config`, which does not wait for anything, and `log-check`, whose `watch` is its length.

> **Why change it?** A service with many tasks or a slow start-up can need more than 15 minutes to roll. Raise the timeout for that step, so that a slow but healthy rollout is not reported as a failure.

### Optional block: retry

```yaml
  - name: smoke
    use: verify
    group: backends
    url: "https://{service}.{env}.example.com/health"
    retry:
      attempts: 3
      wait: 30s
```

A check that fails once because a service was still warming up, or a download that hit a network blip, would fail the whole run. With `retry` the leg that failed waits `wait` and is tried again, up to `attempts` tries in all, and starts clean each time. The log says `Try 1 of 3 failed: <reason>. Trying again in 30s.`, the run page shows `try 2 of 3`, and a leg that passed later says `succeeded on try 2`. If the last try fails, the run fails with the last reason, starting `after 3 tries: `. `timeout` applies to each try, and steps that `need` this step wait through the tries.

Only for actions that are safe to repeat: `verify`, `git-checkout`, `run-code`, `cf-invalidation`, `ecs-scale`, `ecr-promote` and `s3-action` with `do: get`. An unknown outcome and a cancelled run are never tried again. `run-code` also has `retries_on_interruption` for a Spot reclaim inside one try; `retry` counts whole failed tries on top of it.

### Optional field: allow_failure

A step with `allow_failure: true` may fail without failing the run: warming a cache, posting a marker.

```yaml
- name: warm-cache
  use: lambda-invoke
  group: functions
  allow_failure: true
```

A leg that fails (after its `retry` tries) is shown as `failed (allowed)`. The steps that need the step still run even though it failed: in `- name: tell` with `needs: [warm-cache]`, `tell` runs after `warm-cache` failed. A step that needs an allowed step cannot be a deploy step (`copy-config`, `ecs-deploy`, `lambda-deploy`, `s3-publish`, `ecr-promote`, `cf-origin`, `route53-record`), nor lead to one through other steps: `allow_failure is not allowed on step "migrate": step "deploy" needs it and changes what runs, so it must not run after a failure`. `on_failure` and `restore` do not start, and a run whose only failures are allowed ends `succeeded` with `with warnings` beside it, naming the steps in its reason and in the finished Slack message. An unknown outcome and a cancel are never allowed. It is refused on `copy-config`, `ecs-deploy`, `lambda-deploy`, `s3-publish`, `ecr-promote`, `cf-origin` and `route53-record`, and a step that reads a file or an output the step writes is refused. See the [YAML reference](../yaml-reference.md#allow_failure).

### Optional block: on_failure

`on_failure` sits next to `steps` and holds steps that run only after a run has failed, and whether Yumdrake then restores what the run changed:

```yaml
on_failure:
  steps:
    - name: start-cron-again
      use: events-rule
      group: schedulers
      do: enable
  restore: true
```

Up to 10 steps, any action except `copy-config`, `ecs-deploy`, `lambda-deploy`, `s3-publish` and `ecr-promote`. They may `need` each other but not the ordinary steps, and ordinary steps may not need them. They run when every ordinary step is over and the run failed or partly failed, never for a succeeded or cancelled run or one with an unknown outcome. See [Clean up after a failed run](clean-up-after-a-failed-run.md) and the [YAML reference](../yaml-reference.md#on_failure).

### Optional blocks: on_success and always

`on_success` holds steps that run only after every ordinary step succeeded, and `always` holds steps that run whatever the outcome:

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

Both follow the rules of `on_failure` steps: up to 10, the same refused actions, `needs` only inside the block. After the ordinary steps come the `on_success` steps (or the `on_failure` ones when the run failed), then the `always` steps. A run whose steps succeeded but whose `on_success` or `always` step failed ends `failed` with `Failed afterwards: <step>`, without starting `on_failure` or a restore. See [Run steps after a run](clean-up-after-a-failed-run.md#steps-that-run-after-a-successful-run-or-in-every-case) and the [YAML reference](../yaml-reference.md#on_success-and-always).

### Optional: when

```yaml
  - name: invalidate-cdn
    use: cf-invalidation
    group: frontends
    when: '{label} == "prod"'
    needs: [publish]
```

Run a step only in some environments, or only for some services. The step runs for a service when the condition is true in the environment of the run. Here the CDN is cleared in prod and left alone everywhere else. Write the condition in quotes. It compares `{label}`, `{env}`, `{service}`, `{account}` or a var of the service with a quoted text, using `==` or `!=`, and you may join comparisons with `and` or with `or` (not both in one condition).

> **Why not two job files?** One file keeps the steps in one order. A run shows under its plan which steps it left out and why, so the person who approves sees what will not run. The full rules are in the [YAML reference](../yaml-reference.md#when).

### Optional: stable_for

```yaml
  - name: check
    use: verify
    group: backends
    stable_for: 1m
```

How long a service, or an address, must stay healthy, without a single break, before `verify` succeeds. From 1 second to 1 hour. Without it the time is 30 seconds. `stable_for` is allowed only on `verify` steps.

> **Why wait at all?** A service can look healthy for a moment and then crash. Waiting a little catches the service that starts, serves for ten seconds and stops. A longer time is more certain and slower: a crash that comes after the step has ended is not seen, so for a service that takes two minutes to fail, use more than two minutes.

### Optional: count (on asg-action)

`count` is also allowed on `asg-action` steps with `do: start`. It is the number of instances an empty group gets when nothing was recorded for it, and it never overrides a recorded size.

### Optional: count

```yaml
  - name: start
    use: ecs-resume
    group: everything
    count: 2
```

How many tasks `ecs-resume` starts for a service that nothing was recorded for. From 1 to 10000. `count` is allowed only on `ecs-resume` steps, and it is used only when the service is stopped and has no recorded number.

> **Why a fallback?** A service stopped by hand, or stopped before Yumdrake wrote anything down, has no recorded number. Without a fallback the step would have to guess, and Yumdrake does not guess. With `count` you say what you want in that case.

### Optional block: approval

```yaml
approval:
  when:
    labels: [prod]
  expires: 24h
  slack: "#prod-approvals"
```

A run in an environment with one of these labels does not start by itself. It waits until a second person approves it.

| Line | Meaning |
| --- | --- |
| `when.labels:` | The labels that need an approval. Each one must also be in `environment.labels`. |
| `expires:` | Optional. How long the approver has. Default `24h`. After that the run expires and nothing is deployed. |
| `slack:` | Optional. A channel in quotes, such as `"#prod-approvals"`, for the approval messages. `none` sends them nowhere. Left out, they go to the `notify` channel. |

> **Why?** A second pair of eyes before production. The approver sees the exact plan: which versions, which config keys change. The person who started the run cannot approve it themselves, unless they are a global administrator (unless the job sets `approval.from`, which removes that exception for the labels it names).

The `approval.from` field, which says who may approve each label, is in the [YAML reference](../yaml-reference.md#approval).

### Optional block: notify

```yaml
notify:
  slack: "#deployments"
```

The Slack channel that hears about this job's runs. The name starts with `#` and must be in quotes, because YAML would otherwise read it as a comment. The approval messages go here too, unless `approval.slack` names another channel or `none`. An administrator connects Slack once, under **Admin**.

### A complete job file

This job deploys the `api` service and then the `worker` service. It needs an approval in production.

```yaml
apiVersion: yumdrake/v1
kind: Job
job: deploy-shop
title: "Deploy the shop"
folder: Shop

environment:
  labels: [dev, prod]

groups:
  backends:
    label: Backend services
    services: [api]
  workers:
    label: Background workers
    services: [worker]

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
    timeout: 20m
    needs:
      - step: config-backends
        scope: service
  - name: roll-workers
    use: ecs-deploy
    group: workers
    needs: [roll-backends]
```

Read as a story: copy the backends' config; roll each backend as soon as its own config is in place, two at a time, waiting up to 20 minutes for each; when every backend has rolled, roll the workers.

## Working across AWS accounts

Everything so far happens in the account of the environment the run is in. Some jobs need another account: the builds are in a build account, the website is in a customer account. The files name the account where they need it:

| Field | Where | Meaning |
| --- | --- | --- |
| `versions.account` | Service file | The account that reads the build bucket for the version list and for `version exists`. |
| `source_account` | `tomls` item of a service file | The account that reads the TOML file's source. |
| `from_account` | `s3-action` with `do: get` | The account that reads the objects. |
| `to_account` | `s3-action` with `do: put`, and `s3-publish` | The account that writes. |
| `account` | `s3-action` with `do: delete` | The account that deletes. |
| The account in `distribution`, or in each item of `distributions` | `cf-invalidation`, `cf-origin` (`distribution` only) | The account that asks CloudFront. |
| `zone_account` | `route53-record` | The account of the hosted zone. Left out: the environment's account. |

Write an account as 12 digits in quotes, or as a placeholder that gives them, such as `"{account}"`. Leave it out, and it is the account of the environment. Each account must be listed in `accounts.yaml`: Yumdrake says `from_account "333333333333" is not an account in accounts.yaml` when it is not.

**Reading is always allowed.** A job may read from any connected account: `versions.account`, `source_account` and `from_account` need nothing more.

**A bucket must belong to the account that is named for it.** Every S3 request carries that account (the field above, or the environment's account when you leave it out) as the expected bucket owner. A bucket owned by another account is refused with a 403, even if its bucket policy lets the role in, and the plan says `bucket X is not owned by account N, or cannot be reached with that account's role`. This holds for `s3-action`, `s3-publish`, `copy-config`, `versions` and `tomls` alike. To work in a bucket of another account, name that account.

**Changing another account has a rule.** A step that writes to, deletes in or invalidates an account other than the one of the run's environment *changes* that account. For that:

1. **The job must be allowed to run in that account.** At least one environment of the other account must have a label the job lists in `environment.labels`. Otherwise the parser says `step "put-file" changes AWS account 222222222222, but the job may not run in any environment of that account (its labels are dev); seen when it runs in dev-01`.
2. **The person who starts the run needs `run` in every such environment.** Those are the environments of the other account whose labels the job allows. Without it, the run is refused with the account and the step named.
3. **That account's approvals and freezes apply.** If one of those environments has a label that needs approval, the run waits for an approval, and the approver needs `approve` there too. A freeze on one of them holds the run in `queued`.

The plan, the run page and `yumdrake approvals list` show the accounts a run changes and why it needs an approval.

> **Why a rule for changes and not for reads?** A read cannot break anything in the other account. A write can. The people who decide what may happen in the production account should also decide who can write into it from a job that started somewhere else, and the labels, permissions and approvals they already use are how they do it.

The rule does not cover everything. It guards the boundary between accounts and nothing else:

- It does not separate environments that share one account. A step can change anything in the account of its own environment, whatever the labels.
- It does not look inside the other account. Which bucket or folder a step may write to is decided by the role Yumdrake holds there, not by the job.
- It does not apply to `run-code`, which runs your own code and holds no AWS credentials, or to buckets in other accounts that the environment's own role reaches through a bucket policy.

## Recipes

Pick the shape closest to what you need and change the names. Each recipe shows only `groups` and `steps`; the rest of the job file is as in the complete example.

### One service, no config files

```yaml
groups:
  workers:
    services: [worker]

steps:
  - name: roll
    use: ecs-deploy
    group: workers
```

### Config first, then the rollout

```yaml
groups:
  backends:
    services: [api]

steps:
  - name: config
    use: copy-config
    group: backends
  - name: roll
    use: ecs-deploy
    group: backends
    needs:
      - step: config
        scope: service
```

### Several services, one at a time

```yaml
groups:
  all:
    label: Everything
    services: [api, worker]

steps:
  - name: config
    use: copy-config
    group: all
  - name: roll
    use: ecs-deploy
    group: all
    max_parallel: 1
    needs: [config]
```

### One group before another

```yaml
groups:
  backends:
    services: [api]
  workers:
    services: [worker]

steps:
  - name: roll-backends
    use: ecs-deploy
    group: backends
  - name: roll-workers
    use: ecs-deploy
    group: workers
    needs: [roll-backends]
```

### Deploy, then check it is healthy

```yaml
groups:
  backends:
    services: [api]

steps:
  - name: config
    use: copy-config
    group: backends
  - name: roll
    use: ecs-deploy
    group: backends
    needs:
      - step: config
        scope: service
  - name: check
    use: verify
    group: backends
    stable_for: 30s
    needs:
      - step: roll
        scope: service
```

The run succeeds only when the service is still healthy 30 seconds after the rollout. The check starts for each service as soon as that service has rolled.

### Watch the log after a deploy

```yaml
steps:
  - name: roll
    use: ecs-deploy
    group: backends
  - name: watch-errors
    use: log-check
    group: backends
    pattern: '?ERROR ?panic'
    max: 5
    watch: 5m
    needs:
      - step: roll
        scope: service
```

The check starts for each service as soon as that service has rolled, and fails the run if more than 5 matching lines appear in the next 5 minutes. See [Action: log-check](#action-log-check).

### Change config without a new version

```yaml
groups:
  backends:
    services: [api, worker]

steps:
  - name: config
    use: copy-config
    group: backends
  - name: restart
    use: ecs-restart
    group: backends
    needs:
      - step: config
        scope: service
```

This job copies the config again and then restarts the containers so that they read it. It asks for a version, because `copy-config` needs one: the version whose config branch is copied. Pick the version that is running now.

### Stop an environment

```yaml
groups:
  everything:
    label: Everything
    services: [api, worker]

steps:
  - name: stop
    use: ecs-shutdown
    group: everything
```

This job asks for no version. Run it in an environment and every service of the group is stopped, with its task count written down.

### Start it again

```yaml
groups:
  everything:
    label: Everything
    services: [api, worker]

steps:
  - name: start
    use: ecs-resume
    group: everything
    count: 1
```

Every service gets back the number of tasks that was written down when it was stopped. A service nothing was written down for gets 1.

### Run a database migration before a deploy

```yaml
groups:
  backends:
    label: Backends
    services: [api]

steps:
  - name: migrate
    use: ecs-run-task
    group: backends
    command: ["./manage", "migrate"]
    timeout: 10m
  - name: roll
    use: ecs-deploy
    group: backends
    needs: [migrate]
  - name: check
    use: verify
    group: backends
    needs: [roll]
```

The group has a version because `ecs-deploy` deploys one, so `migrate` runs the new image with the command `./manage migrate`; when it exits with 0 the deploy starts, and when it fails the deploy never does. See [ecs-run-task](#action-ecs-run-task).

### Stop dev machines at night

```yaml
groups:
  machines:
    label: Dev machines
    services: [jumphost, workers]

steps:
  - name: stop-jumphost
    use: ec2-action
    do: stop
    group: machines
  - name: stop-workers
    use: asg-action
    do: stop
    group: machines
```

This job asks for no version. `jumphost` has an `ec2` block and `workers` has an `asg` block (see [Blocks: ec2, asg and events](#blocks-ec2-asg-and-events)), so each step acts on one service and skips the other. Run it from a schedule in the evening. A second job with `do: start` in both steps brings the machines back in the morning, with the group sizes that the stop wrote down.

### Restart everything, one at a time

```yaml
groups:
  everything:
    services: [api, worker]

steps:
  - name: restart
    use: ecs-restart
    group: everything
    max_parallel: 1
```

With `max_parallel: 1` the second service is restarted only after the first one is running again, so the environment is never down all at once.

### Deploy a frontend built at deploy time

The build is a zip in a bucket, and each environment has its own config file. The job gets both, builds the site in a container, publishes it, clears the CDN and checks the address. This uses the `site` service of [A complete service file for a frontend](#a-complete-service-file-for-a-frontend).

```yaml
groups:
  site:
    label: The site
    services: [site]

steps:
  - name: get-build
    use: s3-action
    do: get
    group: site
    from: "s3://example-builds/site/{version}/site.zip"
    from_account: "111111111111"
    to: site.zip
  - name: get-config
    use: s3-action
    do: get
    group: site
    from: "s3://example-config/{env}/site.toml"
    from_account: "222222222222"
    to: site.toml
  - name: build
    use: run-code
    group: site
    image: curlimages/curl:8.23.0
    keep: [public]
    timeout: 20m
    needs:
      - step: get-build
        scope: service
      - step: get-config
        scope: service
    code: |
      unzip -q site.zip -d src
      cp site.toml src/config.toml
      (cd src && sh build.sh)
      mkdir public
      cp -r src/dist/. public/
      files=$(find public -type f | wc -l)
      if [ "$files" -lt 10 ]; then
        echo "only $files files were built, at least 10 are expected" >&2
        exit 1
      fi
  - name: publish
    use: s3-publish
    group: site
    from: public
    to: "s3://{site_bucket}/site/"
    needs:
      - step: build
        scope: service
  - name: clear-cache
    use: cf-invalidation
    group: site
    distribution: "arn:aws:cloudfront::{account}:distribution/{distribution_id}"
    needs:
      - step: publish
        scope: service
  - name: check
    use: verify
    group: site
    url: "{site_url}"
    stable_for: 30s
    needs:
      - step: clear-cache
        scope: service
```

The build step has a guard. If the build produced fewer than ten files, the code exits with an error, the step fails, and nothing is published. `s3-publish` has its own guards, but only your own count knows what a good build of your site looks like. Change `10` to a number that suits your site. The build fails the first time a build tool breaks quietly, and the live site is not touched.

### Publish a ready-made folder

The build already exists as a folder of files in S3, so nothing has to be built.

```yaml
groups:
  site:
    services: [site]

steps:
  - name: get-folder
    use: s3-action
    do: get
    group: site
    from: "s3://example-builds/site/{version}/dist/"
    from_account: "111111111111"
    to: dist
  - name: publish
    use: s3-publish
    group: site
    from: dist
    to: "s3://{site_bucket}/site/"
    needs:
      - step: get-folder
        scope: service
```

The `/` at the end of `from` makes the step copy the whole folder. Without it, it would look for one object called `dist`.

### Copy a file between accounts

Read a file from one account and put it in the account of the environment.

```yaml
groups:
  site:
    services: [site]

steps:
  - name: get-flags
    use: s3-action
    do: get
    group: site
    from: "s3://example-config/shared/{env}/flags.json"
    from_account: "222222222222"
    to: flags.json
  - name: put-flags
    use: s3-action
    do: put
    group: site
    from: flags.json
    to: "s3://{site_bucket}/config/"
    needs:
      - step: get-flags
        scope: service
```

Reading from account `222222222222` is always allowed. The put goes to the account of the environment, so it needs no extra permission. To write into another account, add `to_account` to the put: then [the rule for changing another account](#working-across-aws-accounts) applies.

### Clear a CDN path after a deploy

Make the CDN forget some paths without publishing anything, for example after someone fixed a file by hand.

```yaml
groups:
  site:
    services: [site]

steps:
  - name: clear-cache
    use: cf-invalidation
    group: site
    distribution: "arn:aws:cloudfront::{account}:distribution/{distribution_id}"
    paths: ["/index.html", "/assets/*"]
```

This job asks for no version. To clear the cache after a publish, put the same step at the end of the publishing job, with `needs` on the publish step, as in the first recipe.

### Tell a status page about a deploy

```yaml
groups:
  backends:
    label: Backends
    services: [api]

steps:
  - name: open-window
    use: http-request
    group: backends
    method: POST
    url: "https://status.example.com/api/maintenance"
    secrets: { Authorization: status_page_token }
    body: '{"state": "started", "service": "{service}", "version": "{version}"}'
    expect_status: 201
  - name: roll
    use: ecs-deploy
    group: backends
    needs: [open-window]
  - name: check
    use: verify
    group: backends
    needs: [roll]

on_failure:
  steps:
    - name: report-failure
      use: http-request
      group: backends
      method: POST
      url: "https://status.example.com/api/incidents"
      secrets: { Authorization: status_page_token }
      body: '{"service": "{service}", "text": "the deploy of {version} failed"}'
      expect_status: 201

always:
  steps:
    - name: close-window
      use: http-request
      group: backends
      method: DELETE
      url: "https://status.example.com/api/maintenance"
      secrets: { Authorization: status_page_token }
```

The window opens before the deploy and closes whatever the outcome, because `always` runs after a success, a failure and a partial failure. The group has one service, so each request is sent once. If the deploy fails, `report-failure` tells the page; it is the way to say the opposite of `open-window`, since a request cannot be restored. A request that gets no answer ends unknown and is never repeated: the run waits for a person, who looks at the status page. See [Action: http-request](#action-http-request).

### Reload a web server on its instances

Reloads nginx on every jump host of the group, one at a time, and stops at the first failure.

```yaml
groups:
  jumphosts:
    services: [jumphost]

steps:
  - name: reload-nginx
    use: ssm-command
    group: jumphosts
    command: sudo systemctl reload nginx
    timeout: 2m
```

## Check your files

Check the files on your own computer before you push them. The `yumdrake` command line does this without connecting to anything:

```sh
yumdrake-validate ./yumdrake-config --job ./yumdrake-config/jobs/deploy-shop.yaml
```

The first argument is the folder that holds `accounts.yaml` and `services`. Add `--job <file>` once for each job file. The command prints every problem with its file and line, like this:

```text
services/api.yaml:7: unknown field "ecs_servic" in service environment
```

Fix what it reports and run it again until it prints nothing but `OK`.

## Tell Yumdrake where the files are

Writing the files is not enough: Yumdrake has to be told where they are. Both are done once, in the web application.

1. **The inventory.** Under **Admin, Git sources**, enter the repository, the branch and the folder that holds `accounts.yaml` and `services`.
2. **Each job.** On the **Jobs** page, use the add-job form and enter the repository, branch and path of the job file.

After that Yumdrake reads the files again every minute. To change a deployment you change the file and push; there is nothing to click.

If a pushed file has a problem, Yumdrake keeps using the last good version and shows the problem next to it. A job with problems cannot be run until they are fixed.

## Common mistakes

| Message | What to do |
| --- | --- |
| `aws_account 111111111111 must be written as a quoted string` | Put the account number in quotes: `"111111111111"`. |
| `service name "x" must equal the file name "y"` | Rename the file, or change `name`, so that they match. |
| `unknown field "..."` | A key is misspelled or in the wrong place. Check the spelling and the indentation. |
| `ecs_service ... is in account ... but environment ... is account ...` | The ARN belongs to another AWS account than the environment. Check which account the environment is listed under in `accounts.yaml`. |
| `source_env_path "..." is invalid: expected <owner>/<repo>/<path>` | The path needs three parts: the owner, the repository and the path of the file. |
| `folder is required, for example folder: Backend` | Add a `folder:` line to the job file. |
| `timeout is not allowed on copy-config steps, but step "x" uses "copy-config"` | Remove `timeout` from the `copy-config` step. The other actions accept it. |
| `stable_for is only allowed on verify steps, but step "x" uses "y"` | Remove `stable_for`, or change the step to `use: verify`. |
| `timeout is not allowed on log-check steps, because watch is its length` | Remove `timeout` and set `watch`. |
| `step "x" uses log-check, but no service of group "g" has a logs block or an ECS service in an environment the job may run in` | Add a `logs` block, or an ECS service, to a service of the group. |
| `count is only allowed on ecs-resume steps, but step "x" uses "y"` | Remove `count`, or change the step to `use: ecs-resume`. |
| `group "x" takes no version: none of its steps deploys a version` | You gave a version to a group that only restarts, checks, stops or starts services. Leave the version out. |
| `needs scope "service" requires the same group` | A `scope: service` need joins two steps of different groups. Use the same group, or remove the scope. |
| `steps form a dependency cycle` | Two steps need each other, directly or through others. Remove one of the `needs`. |
| `step "x" uses ecs-deploy, but service "y" has no ecs_service in environment "z"` | The action works on an ECS service and this service has none there. Use an action for files, or add `ecs_service` and `ecr_repository`. |
| `var name "env" is a built-in placeholder; pick another name` | A var cannot be called `env`, `label`, `service`, `version`, `account` or `run`. Pick another name. |
| `unknown placeholder {x}` | The name in braces is not a built-in and not a var of the service in that environment. Check the spelling, and that every environment of the service has the var. |
| `from_account is only allowed with do: get, but step "x" has do: put` | The field belongs to another `do`. `from_account` goes with `get`, `to_account` with `put`, and `target`, `account` and `max_objects` with `delete`. |
| `code is only allowed on run-code steps, but step "x" uses "y"` | Remove the field, or change the step to the action that takes it. |
| `step "x" reads "p" from the workspace, but no step it needs writes that path` | Add the step that writes `p` (a `get` with `to: p`, or a `run-code` with `keep: [p]`) and list it in `needs`. The path must be the same text. |
| `image "x" needs an explicit tag or digest` | Write `image: name:1.2.3`. A tag called `latest` is refused too. |
| `env name "AWS_X" is invalid: names starting with AWS_ are reserved` | Rename the variable. Names starting with `YD_` are reserved as well. |
| `timeout 7h0m0s is more than 6h on a run-code step` | A `run-code` step may take at most 6 hours. |
| `to "s3://b/site" must end with /: it names the folder the site is published into` | Add the final `/` to the `to` of `s3-publish`. |
| `to "s3://b/" has no key: name at least a key prefix, not the whole bucket` | A publish or a delete needs a folder of the bucket. It never takes the whole bucket. |
| `target "s3://b/{x}" is refused: its key is only placeholders` | Write part of the key out, such as `s3://b/{x}/old/`, so that an empty value cannot reach the whole bucket. |
| `versions.from "..." must contain {version} exactly once` | Write `{version}` once, as a whole part of the path, such as `s3://builds/site/{version}/site.zip`. |
| `expect_status needs url: it is the answer expected from that address` | `expect_status` and `expect_text` belong to a `verify` step with a `url`. |
| `step "x" changes AWS account N, but the job may not run in any environment of that account` | The step writes to another account. Add a label of an environment of that account to `environment.labels`, or write in the account of the environment. See [Working across AWS accounts](#working-across-aws-accounts). |
| `method "GET" is not allowed on an http-request step: use POST, PUT, PATCH or DELETE (verify is the step that only reads)` | Write one of the four methods in capitals, or use `verify` to read an address. |
| `retry is not allowed on http-request steps: repeating them is not known to be safe` | Remove `retry`. A request that got no answer may have been received, so only a new run sends again. |
| `header "Authorization" carries a credential: put it under secrets` | Move the header from `headers` to `secrets` and keep its value in AWS Secrets Manager. |
| `url must be an https address when the step sends secrets` | Use `https`, or remove `secrets`. |
| `url cannot use {input.x}: the address is fixed by the files; put the value in the body` | Write the address from vars and the usual placeholders, and send the typed value in `body`. |
| `from_account "N" is not an account in accounts.yaml` | The account is not listed. Check the 12 digits, or add the account to `accounts.yaml`. |

## Every field at a glance

### accounts.yaml

| Field | Required | Rules |
| --- | --- | --- |
| `accounts` | Yes | A list with at least one account. |
| `accounts[].aws_account` | Yes | Exactly 12 digits, in quotes. Each account once. |
| `accounts[].environments` | Yes | A list with at least one environment. |
| `accounts[].environments[].name` | Yes | A name, unique in the whole file. |
| `accounts[].environments[].label` | Yes | Lower-case letters, digits and hyphens, starting with a letter, at most 32 characters. |
| `accounts[].environments[].config_fallback` | No | `true` or `false`. Left out: `true` for the label `dev`, `false` otherwise. |
| `accounts[].run_locations` | No | A mapping of location name to `region`, `cluster`, `subnets` (1 to 16), `security_groups` (1 to 5), `execution_role` and `log_group`, with optional `task_role`, `capacity_provider` (`FARGATE` or `FARGATE_SPOT`) and `assign_public_ip`. At most 10 per account, not on a `read_only` account. See the [YAML reference](../yaml-reference.md#run-locations). |

### Service file

| Field | Required | Rules |
| --- | --- | --- |
| `name` | Yes | A name, equal to the file name without `.yaml`. |
| `versions.pattern` | No | A regular expression that tags must match. |
| `versions.sort` | No | `semver` (default) or `pushed`. |
| `versions.limit` | No | 1 to 1000. Default 100. |
| `versions.from` | No | `s3://<bucket>/<key>` with `{version}` once as a whole path part, and optionally `{service}`. The bucket is written out. Lists folders of a bucket instead of ECR tags. |
| `versions.account` | No | A 12-digit account in quotes, in `accounts.yaml`. Needs `versions.from`. Default: the account of the environment. |
| `environments` | Yes | At least one entry. Each key is an environment name from `accounts.yaml`. |
| `environments.<env>.ecs_service` | With `ecr_repository` | A full ECS service ARN, in the environment's account. Write both or neither. |
| `environments.<env>.ecr_repository` | With `ecs_service` | A full ECR repository address. |
| `environments.<env>.lambda` | With `lambda-deploy` or `lambda-invoke` | `function` (a function name, no ARN, no qualifier) and `region`. Two services of one environment may not name the same function. |
| `environments.<env>.logs` | No | `group` (a CloudWatch log group name, at most 512 characters) and `region`. The group `log-check` reads; without it, the `awslogs` groups of the service's task definition. |
| `environments.<env>.ec2`, `environments.<env>.asg`, `environments.<env>.events` | No | `region` (an AWS region) and `tags` (1 to 10 entries; a key does not start with `aws:`); `events` also takes `bus` (an event bus name, default `default`). Used by `ec2-action`, `asg-action` and `events-rule`. |
| `environments.<env>.vars` | No | Names (lower-case letters, digits, underscores, at most 32, not a built-in) to text of at most 256 bytes. At most 64 per environment. |
| `environments.<env>.env_files[]` | No | `name`, `source_env_path` (`<owner>/<repo>/<path>`) and `destination_env_path` (`s3://<bucket>/<key>`). |
| `environments.<env>.tomls[]` | No | `name`, `source_toml_path` and `destination_toml_path` (both `s3://<bucket>/<key>`), and optionally `source_account`, a 12-digit account in quotes. |

### Job file

| Field | Required | Rules |
| --- | --- | --- |
| `job` | Yes | The job's id, a name with at least one letter. |
| `title` | Yes | Text for people. Not empty. |
| `folder` | Yes | One name, or up to 8 names separated by `/`. |
| `environment.labels` | Yes | At least one label. |
| `groups.<id>.label` | No | Text for people. |
| `groups.<id>.services` | Yes | At least one service. A service is in only one group of a job. |
| `approval.when.labels` | With `approval` | Labels that are also in `environment.labels`. |
| `approval.expires` | No | A duration. Default `24h`. |
| `approval.slack` | No | A channel starting with `#`, in quotes, or `none`. |
| `notify.slack` | No | A channel name starting with `#`, in quotes. Also used for approval messages when `approval.slack` is not set. |
| `steps[].name` | Yes | A name, unique in the job. |
| `steps[].use` | Yes | An action: `copy-config`, `ecr-promote`, `ecs-deploy`, `ecs-restart`, `verify`, `ecs-shutdown`, `ecs-resume`, `ecs-scale`, `ecs-run-task`, `log-check`, `ec2-action`, `ssm-command`, `asg-action`, `eks-nodegroup`, `eks-addon`, `events-rule`, `rds-action`, `lambda-deploy`, `lambda-invoke`, `github-workflow`, `http-request`, `s3-action`, `run-code`, `s3-publish`, `cf-invalidation`, `cf-origin`, `route53-record` or `slack-message`. |
| `steps[].method`, `steps[].url`, `steps[].headers`, `steps[].secrets`, `steps[].body` | With `http-request` (`method` and `url`) | `method` is `POST`, `PUT`, `PATCH` or `DELETE`; `url` is one `https` address (`http` only without `secrets`); `headers` are at most 10 plain headers; `secrets` is at most 5 entries of header name to secret name; `body` is JSON. See [Action: http-request](#action-http-request). (`secrets` and `url` also exist on `run-code` and `verify`, with other rules.) |
| `steps[].alias`, `steps[].qualifier`, `steps[].payload` | No | `alias` on `lambda-deploy`; `qualifier` and `payload` on `lambda-invoke`. See [Action: lambda-deploy](#action-lambda-deploy). |
| `steps[].group` | Yes | A group id from `groups`. |
| `steps[].needs` | No | Step names, or mappings with `step` and `scope` (`step` or `service`). |
| `steps[].max_parallel` | No | At least 1. Left out: no limit. |
| `steps[].batch` | No | A mapping: `size` (1 to 100, required) and `wait` (`0s` to `1h`, default `0s`). Not with `max_parallel`, not on `run-job`, not in `on_failure`, `on_success` or `always`. Left out: no waves. |
| `steps[].when` | No | A one-line condition in quotes, for example `'{label} == "prod"'`. The step runs for a service only when it is true. |
| `steps[].timeout` | No | A duration. On every action except `copy-config` and `log-check`. Left out: 15 minutes (30 for `s3-action`, `run-code` and `s3-publish`; 30 seconds for `http-request`). At most 6 hours on `run-code`, 5 minutes on `http-request`. |
| `steps[].retry` | No | `attempts` (2 to 5) and `wait` (`0s` to `10m`, default `10s`). Only on `verify`, `git-checkout`, `run-code`, `cf-invalidation`, `ecs-scale`, `ecr-promote` and `s3-action` with `do: get`. |
| `steps[].channel`, `steps[].text` | With `slack-message` | The channel, starting with `#` and in quotes, and the message (1 to 2000 characters; placeholders work). |
| `steps[].stable_for` | No | A duration from 1 second to 1 hour. Only on `verify` steps. Left out: 30 seconds. |
| `steps[].count` | No | A whole number from 1 to 10000. Only on `ecs-resume` and `asg-action` steps. Used only when nothing was recorded. |
| `steps[].do` | With `s3-action`, `ec2-action`, `asg-action`, `eks-nodegroup`, `events-rule` and `rds-action` | `s3-action`: `get`, `put` or `delete`. `ec2-action`: `start`, `stop` or `reboot`. `asg-action`: `start`, `stop`, `refresh` or `set`. `eks-nodegroup`: `update-version` or `scale`. `events-rule`: `disable` or `enable`. `rds-action`: `stop`, `start`, `reboot` or `snapshot`. |
| `steps[].min`, `steps[].max`, `steps[].desired` | With `asg-action` `set`, `eks-nodegroup` `scale` and `ecs-scale`, at least one | A whole number from 0 to 10000, or a placeholder that fills in to one. |
| `steps[].nodegroup`, `steps[].kubernetes_version`, `steps[].release_version` | With `eks-nodegroup` | The node group's name (required); with `update-version`, at least one of the quoted Kubernetes version (`"1.30"`) and the AMI release version (`1.30.4-20241109`). |
| `steps[].addon`, `steps[].version`, `steps[].resolve_conflicts`, `steps[].allow_overwrite` | With `eks-addon` | The add-on's name and its exact version (both required; `latest` is refused); `resolve_conflicts` is `none` (default), `preserve` or `overwrite`, and `overwrite` needs `allow_overwrite: true`. |
| `steps[].pattern` | With `log-check` | A CloudWatch Logs filter pattern, 1 to 500 characters; placeholders work. |
| `steps[].watch` | With `log-check` | A duration from `1m` to `1h`. |
| `steps[].max` | No | On `log-check`: how many matching lines are allowed, 0 to 10000, default 0. (On `asg-action` `set`, `eks-nodegroup` `scale` and `ecs-scale` it is a size: see above.) |
| `steps[].command` | With `ecs-run-task` | A list of 1 to 50 texts of at most 1024 characters; placeholders in each. One item is one argument. |
| `steps[].command`, `env`, `max_concurrency` | With `ssm-command` | `command` is one text (1 to 8000 characters), plain text and never a template. `env` is at most 20 variables, read as `$NAME`. `max_concurrency` is 1 to 50, default 1. |
| `steps[].container` | No | `ecs-run-task` only: the container that runs `command`. Left out: the only essential container. |
| `steps[].entrypoint` | No | `ecs-run-task` only: a list of 1 to 10 texts of at most 1024 characters that replaces the container's entrypoint. Written out: no placeholders. |
| `steps[].from` | With `get`, `put` and `s3-publish` | `get`: an S3 location. `put` and `s3-publish`: a workspace path. Placeholders only in an S3 location. |
| `steps[].to` | With `get`, `put` and `s3-publish` | `get`: a workspace path. `put`: an S3 location. `s3-publish`: an S3 folder ending in `/`, never a whole bucket. |
| `steps[].from_account` | No | With `do: get`. A 12-digit account in quotes, or a placeholder. Default: the account of the environment. |
| `steps[].to_account` | No | With `do: put` and on `s3-publish`. As above. Changing another account has a rule. |
| `steps[].target` | With `delete` | An S3 location with a written-out key. A key ending in `/` is a folder. |
| `steps[].account` | No | With `do: delete`. As above. |
| `steps[].max_objects` | No | With `do: delete`. From 1 to 100000. Default 10000. |
| `steps[].image` | With `run-code` | An image with a tag (not `latest`) or a digest. It needs `sh`, `tar` and `curl`. |
| `steps[].code` | With `run-code` | Shell code, at most 16 KiB. No placeholders. |
| `steps[].path` | No | A workspace path where the code runs. |
| `steps[].keep` | No | A list of workspace paths the code leaves for later steps. |
| `steps[].env` | No | Names to text. Placeholders work in the values. No names that start with `YD_` or `AWS_`. |
| `steps[].cpu`, `steps[].memory` | No | A size Fargate offers. Default 2048 and 4096. |
| `steps[].retries_on_interruption` | No | 0 to 5. Default 2. Counts only on `FARGATE_SPOT`. |
| `steps[].run_in` | No | `run-code` only: the name of a run location of the environment's account, written out. Not together with `cache: true`. |
| `steps[].cache` | No | `true` or `false`. |
| `steps[].delete` | No | On `s3-publish`. `true` (default) or `false`. |
| `steps[].last` | No | On `s3-publish`. Patterns of files uploaded last. Default `["*.html"]`. |
| `steps[].cache_control` | No | On `s3-publish`. A list of `match` and `value`. |
| `steps[].allow_shrink` | No | On `s3-publish`. `true` or `false`. Default `false`. |
| `steps[].replace_all` | No | On `s3-publish`. `true` or `false`. Default `false`. |
| `steps[].distribution` | With `cf-invalidation` or `cf-origin` | A CloudFront distribution ARN. On `cf-invalidation`, give exactly one of `distribution` and `distributions`. |
| `steps[].distributions` | With `cf-invalidation`, instead of `distribution` | A list of 1 to 100 distribution ARNs, no duplicates. |
| `steps[].paths` | No | On `cf-invalidation`. Up to 100 paths starting with `/`. Default `["/*"]`. |
| `steps[].url` | No | On `verify`. An `http://` or `https://` address. |
| `steps[].expect_status` | No | On `verify`, with `url`, and on `http-request`. 100 to 599. Default 200. |
| `steps[].expect_text` | No | On `verify`, with `url`, and on `http-request`. Text of at most 1024 bytes. |

The [YAML reference](../yaml-reference.md), in the same documentation folder as this guide, lists every rule in full.

## Ask a question when a run starts

Declare `inputs` in the job and write `{input.name}` where the answer goes, or in a step's `when`. The person starting the run answers in the web form (shown after the selection) or with `--input name=value` on the command line. The answers are kept with the run, shown to approvers and are not secret. See [Inputs](../yaml-reference.md#inputs) for every field and rule.

```sh
yumdrake run resize-workers --env dev-02 --input workers=8 --input reason="peak load"
```
