# Introduction

Yumdrake puts the right config files in place and rolls a new image version onto Amazon ECS services. It is a narrow tool for a narrow job: a general-purpose CI server can do the same work, but slowly and without telling you in advance what will change.

DevOps engineers describe the environments, services and jobs in YAML kept in Git. Developers and QA run those jobs from a web page or from the `yumdrake` command line tool. Before anything starts, Yumdrake shows a plan: which version each service moves from and to, which config files change and which keys inside them, and the result of the checks it ran.

## Who it is for

- **DevOps engineers** write the YAML, connect AWS and GitHub, set who may do what, and keep Yumdrake running.
- **Developers and QA** pick a version, read the plan and start a run, or run the same thing from a pipeline.
- **Approvers** look at a plan for a sensitive environment and approve or reject it.

## How it works

Yumdrake has four parts:

- The **orchestrator** serves the web application and the HTTP API, reads your YAML from GitHub, plans runs and keeps the state in PostgreSQL.
- One or more **runners** do the work: they read ECS, ECR, S3 and GitHub to build a plan, then write config files and update ECS services. Runners hold the only credentials that can change an environment.
- The **`yumdrake` CLI** talks to the API. It also checks YAML offline with `yumdrake-validate`.
- **PostgreSQL** holds everything durable. **Valkey** holds sessions, sign-in counters, version caches and wake-up signals; losing it does not lose data.

## The model

| Term | Meaning |
| --- | --- |
| Environment | A place you deploy to, such as `prod-01`. It has a name, a label (such as `dev`, `preprod` or `prod`) and an AWS account. |
| Service | One thing you deploy. A service file says, for each environment it exists in, which ECS service and ECR repository to use (or, for a website, which values belong to the environment) and which config files go with it. |
| Job | A saved recipe: which services, in which groups, which steps in which order, and which labels need approval. |
| Folder | A way to group jobs, set by `folder:` in the job file; folders can be nested. Permissions can be limited to a folder and cover the folders inside it. |
| Run | One execution of a job in one environment, with chosen versions. A run has a state, a plan and a log. |
| Step | One kind of action in a job: `copy-config` writes config files, `ecs-deploy` rolls a service, `ecs-restart` starts its containers again, `verify` checks it is healthy, `ecs-shutdown` stops it and `ecs-resume` starts it again; `ecs-scale` sets its size, `ecs-run-task` runs its code once with another command, such as a migration, and `log-check` watches its log for a while and fails when a pattern shows up too often. `ec2-action` starts, stops or reboots EC2 instances found by tag, `ssm-command` runs one shell command on them, and `asg-action` stops, starts, resizes or refreshes Auto Scaling groups found by tag. `eks-nodegroup` updates the version or the sizes of an EKS node group and `eks-addon` updates an EKS add-on, both in a cluster that an administrator allowed. `rds-action` stops, starts, reboots or snapshots RDS databases found by tag. `events-rule` switches EventBridge rules found by tag off and on again. The actions for files, builds and websites are `s3-action` (copy or delete S3 objects), `run-code` (run your code in a container), `s3-publish` (make an S3 folder equal a folder of the run), `cf-invalidation` (clear a CDN cache) and `verify` with a `url`. |
| Leg | One step for one service, or one of the two system steps (resolving the plan and revalidating it). Legs are what runners claim and run. |

A job is defined in a YAML file. Its steps name a group of services, so a step such as `roll-backends` becomes one leg per selected service of the `backends` group. Steps can wait for other steps, either as a whole or service by service, and `max_parallel` limits how many legs of a step run at once.

A run goes through these phases:

1. **Plan.** A runner reads ECS, ECR, GitHub and S3, and pins exactly what will happen: image digests, config file contents, previous task definitions. The result is the plan, identified by a plan ID.
2. **Review.** A person reads the plan. If the job needs approval for the environment's label, a second person must approve that exact plan.
3. **Run.** The run takes locks on the ECS services, config destinations and S3 locations it touches, a runner checks that nothing changed since the plan was made, and then the steps run.
4. **Finish.** Locks are released, the state settles, and Slack is told if you set that up.

See [Concepts](concepts.md) for the details.

## What Yumdrake deliberately does not do

- It does **not build images**. It deploys images that already exist in ECR.
- It does **not create infrastructure**. ECS clusters, services, task roles and buckets must exist. A deployment registers a new revision of the service's existing task definition with the new image and updates the service.
- It does **not start a run on a Git push or on any other event**. The only triggers are `new-version` (a new version of a group's services appears) and `webhook` (a signed request from a pipeline). A job declares them in its file, a person switches each one on and becomes its owner, and each is for one environment: see [Start a run from a trigger](how-to/start-a-run-from-a-trigger.md). A person or a pipeline can still start a run by hand, or a person [schedules](how-to/schedule-a-run.md) one for a time, once or weekly.
- It does **not deploy to several environments in one run**. A run targets one environment.
- It does **not store application secrets**. Plans show the names of changed keys in env files, never their values.
- It is **not a general workflow engine**. Jobs use a fixed set of step actions for ECS services: they write config, deploy, restart, verify, shut down and resume.

## Where to go next

- [Quick start](quick-start.md) to see it work.
- [Concepts](concepts.md) for how runs behave.
- [YAML reference](yaml-reference.md) to write your own inventory and jobs.
