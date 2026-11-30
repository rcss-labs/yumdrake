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

Yumdrake reads a service's env files from a Git branch named after the version being deployed: version `1.4.2` reads branch `v1.4.2`. `config_fallback` decides what happens when that branch does not exist.

| Value | What happens when the branch is missing |
| --- | --- |
| `true` | The environment reads the branch `dev` instead, and the plan shows a warning. |
| `false` | The run cannot start. |
| Left out | `true` for the label `dev`, `false` for every other label. |

> **Why does it exist?** In development you often deploy a build before anyone has cut a config branch for it, and falling back keeps you moving. In production a missing branch is more likely a mistake, and it is safer to stop.

The account's display name is not in this file. An administrator sets it in the web application under **Admin, AWS accounts**.

## Services

A service file describes one service: where it runs in each environment and which config files it needs there. It lives at `services/<name>.yaml`, and the `name` inside must equal the file name. This one is `services/worker.yaml`.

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

> **Why filter tags at all?** A repository usually also holds tags nobody should deploy, such as `latest` or a tag per commit. The pattern keeps them out of the list, so the person deploying sees only real releases.

Leave the whole block out when the defaults suit you. Use `sort: pushed` when your tags are not version numbers, for example dates or build numbers.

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

### Rules that span service files

Yumdrake checks the inventory as a whole, and refuses it when:

- a service uses an environment that is not in `accounts.yaml`;
- the account in an `ecs_service` ARN is not the account of its environment;
- two config files in one environment have the same destination, even in different services;
- the same ECS service or the same destination appears under two environments.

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
| `folder:` | The folder the job is shown in. A single name such as `Shop`, or a path such as `Shop/Payments`, up to 8 levels. |

You do not create folders anywhere. Yumdrake creates a folder the first time a job names it, and moves the job when you change the line.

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

A group whose steps only restart, check, stop or start services does not deploy a version, so it asks for none. The web application shows no version picker for it, and `yumdrake run` needs no `--set` for it. Giving it a version is an error. A group that also has a `copy-config` or `ecs-deploy` step asks for a version as before.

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
| `timeout:` | Optional. How long the step waits for one service. Not allowed on `copy-config`. See [Optional: timeout](#optional-timeout). |
| `stable_for:` | Optional. Only on `verify`. How long the service must stay healthy. See [Optional: stable_for](#optional-stable_for). |
| `count:` | Optional. Only on `ecs-resume`. The number of tasks to start when nothing was recorded. See [Optional: count](#optional-count). |

A step runs once for each service in its group. With three services in `backends`, the step `roll` does three separate pieces of work, one per service. Each piece is called a **leg**, and the run page shows every leg with its own state and log.

### The actions a step can use

An **action** is the kind of work a step does. You choose it with `use:`. The sections below describe each action available today: what it does, when to use it, and an example.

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

`verify` checks that a service is healthy and changes nothing. For each service in the group it reads the state of the service, again and again, until the service has been healthy for a while without a break.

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
3. When the service has stayed healthy for `stable_for` (30 seconds when you do not set one), the step succeeds. If that has not happened by the `timeout` (15 minutes when you do not set one), the step fails and says what was wrong at the last look.

Use it after a rollout, so that a deployment is only called a success when the service is really up. Use it on its own to find out whether an environment is in good shape.

Two things to know. `verify` never changes anything, so it is safe to run at any time. And it fails at once on a service that is shut down (desired count 0), because a service with no tasks is not healthy; it does not wait for the timeout.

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

### Optional: max_parallel

```yaml
  - name: roll
    use: ecs-deploy
    group: backends
    max_parallel: 2
```

How many legs of this step may run at the same time. Without it the step sets no limit of its own, and the services in the group are rolled together.

> **Why limit it?** Rolling everything at once is fastest, but if the new version is broken, everything is broken together. With `max_parallel: 1` services are rolled one after another, so a broken version reaches one service at a time and you have time to cancel the run. A failed service does not stop the others in the same step. To stop at the first failure, put the services in separate groups and join their steps with `needs`, as in [One group before another](#one-group-before-another).

### Optional: timeout

```yaml
  - name: roll
    use: ecs-deploy
    group: backends
    timeout: 30m
```

How long the step waits for one service before it gives up. Without it the wait is 15 minutes. `timeout` is allowed on every action except `copy-config`, which does not wait for anything.

> **Why change it?** A service with many tasks or a slow start-up can need more than 15 minutes to roll. Raise the timeout for that step, so that a slow but healthy rollout is not reported as a failure.

### Optional: stable_for

```yaml
  - name: check
    use: verify
    group: backends
    stable_for: 1m
```

How long a service must stay healthy, without a single break, before `verify` succeeds. From 1 second to 1 hour. Without it the time is 30 seconds. `stable_for` is allowed only on `verify` steps.

> **Why wait at all?** A service can look healthy for a moment and then crash. Waiting a little catches the service that starts, serves for ten seconds and stops. A longer time is more certain and slower.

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
```

A run in an environment with one of these labels does not start by itself. It waits until a second person approves it.

| Line | Meaning |
| --- | --- |
| `when.labels:` | The labels that need an approval. Each one must also be in `environment.labels`. |
| `expires:` | Optional. How long the approver has. Default `24h`. After that the run expires and nothing is deployed. |

> **Why?** A second pair of eyes before production. The approver sees the exact plan: which versions, which config keys change. The person who started the run cannot approve it themselves, unless they are a global administrator.

### Optional block: notify

```yaml
notify:
  slack: "#deployments"
```

The Slack channel that hears about this job's runs. The name starts with `#` and must be in quotes, because YAML would otherwise read it as a comment. An administrator connects Slack once, under **Admin**.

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

## Check your files

Check the files on your own computer before you push them. The `yumdrake` command line does this without connecting to anything:

```sh
yumdrake validate ./yumdrake-config --job ./yumdrake-config/jobs/deploy-shop.yaml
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
| `count is only allowed on ecs-resume steps, but step "x" uses "y"` | Remove `count`, or change the step to `use: ecs-resume`. |
| `group "x" takes no version: none of its steps deploys a version` | You gave a version to a group that only restarts, checks, stops or starts services. Leave the version out. |
| `needs scope "service" requires the same group` | A `scope: service` need joins two steps of different groups. Use the same group, or remove the scope. |
| `steps form a dependency cycle` | Two steps need each other, directly or through others. Remove one of the `needs`. |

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

### Service file

| Field | Required | Rules |
| --- | --- | --- |
| `name` | Yes | A name, equal to the file name without `.yaml`. |
| `versions.pattern` | No | A regular expression that tags must match. |
| `versions.sort` | No | `semver` (default) or `pushed`. |
| `versions.limit` | No | 1 to 1000. Default 100. |
| `environments` | Yes | At least one entry. Each key is an environment name from `accounts.yaml`. |
| `environments.<env>.ecs_service` | Yes | A full ECS service ARN, in the environment's account. |
| `environments.<env>.ecr_repository` | Yes | A full ECR repository address. |
| `environments.<env>.env_files[]` | No | `name`, `source_env_path` (`<owner>/<repo>/<path>`) and `destination_env_path` (`s3://<bucket>/<key>`). |
| `environments.<env>.tomls[]` | No | `name`, `source_toml_path` and `destination_toml_path` (both `s3://<bucket>/<key>`). |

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
| `notify.slack` | No | A channel name starting with `#`, in quotes. |
| `steps[].name` | Yes | A name, unique in the job. |
| `steps[].use` | Yes | An action: `copy-config`, `ecs-deploy`, `ecs-restart`, `verify`, `ecs-shutdown` or `ecs-resume`. |
| `steps[].group` | Yes | A group id from `groups`. |
| `steps[].needs` | No | Step names, or mappings with `step` and `scope` (`step` or `service`). |
| `steps[].max_parallel` | No | At least 1. Left out: no limit. |
| `steps[].timeout` | No | A duration. On every action except `copy-config`. Left out: 15 minutes. |
| `steps[].stable_for` | No | A duration from 1 second to 1 hour. Only on `verify` steps. Left out: 30 seconds. |
| `steps[].count` | No | A whole number from 1 to 10000. Only on `ecs-resume` steps. Used only when nothing was recorded for the service. |

The [YAML reference](../yaml-reference.md), in the same documentation folder as this guide, lists every rule in full.
