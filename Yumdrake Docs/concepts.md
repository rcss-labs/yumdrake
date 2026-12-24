# Concepts

This page explains how Yumdrake behaves. The words are defined in the [Introduction](introduction.md#the-model).

## Environments and labels

Every environment has a name, lives in one AWS account and has one **label**, such as `dev`, `preprod` or `prod`. The label is what rules attach to. A job lists the labels it may run in, a job can require approval for some labels, permissions can be limited to a label.

Environments come from `accounts.yaml`, listed under their AWS account, in your inventory repository. A label is free-form: you choose it, and it must be lowercase letters, digits and hyphens, starting with a letter, at most 32 characters.

## Services per environment

A service file says in which environments the service exists. For each one it names the ECS service (a full ARN), the ECR repository, and optionally the env files and TOML files to put in place. A service need not exist in every environment, and a job only deploys it where it exists. The ECS service must be in the same AWS account as the environment; the inventory is rejected otherwise.

Each service also has a version rule: a regular expression that image tags must match (by default, tags such as `1.4.2` or `v1.4.2-rc.1`), how to sort them (`semver` or `pushed`) and how many to list.

## Jobs and folders

A job is one YAML file in a Git repository. You **register** it in Yumdrake by giving its repository, branch and path. The job file names its own **folder** (`folder: Backend` or a nested `folder: Backend/Payments`); Yumdrake creates the folders when the job is registered and pins the job there: a later change of `folder:` does not move it until someone who may manage jobs in both folders accepts the move (the job page shows a notice). A job registered from a file with no usable folder starts with no folder and is treated the same way: the sync only notes the folder the file names, and someone with an unscoped `manage_jobs` grant places it. Folders only group jobs; they matter because a permission can be limited to a folder. Folders can sit inside folders, up to 8 levels deep, and a name only has to be unique among the folders with the same parent. A permission limited to a folder also covers every folder inside it, but never the folder above it or a sibling. Someone who may manage the job can later point it at another file from the job's page (**Edit source**), or **delete** it; deleting removes the job with its schedules, triggers and every run of it.

Yumdrake reads the inventory and every job again every `YUMDRAKE_SYNC_INTERVAL` (60 seconds by default). A problem in a file never takes down what was working: the last good version stays in use, the problems are shown next to it, and a run can only be created while the job has no problems.

## Runs and their states

A run is one job executed in one environment. Its state tells you where it is:

| State | Meaning |
| --- | --- |
| `resolving` | A runner is working out the plan. |
| `planned` | The plan is ready and waits for a person to start it. It expires after one hour if nobody does. |
| `waiting_approval` | The job needs an approval for this label. No locks are held. |
| `queued` | Started and waiting for its turn: locks, a freeze or capacity. The run's wait reason says which. |
| `running` | Locks are held and the steps are running. |
| `cancelling` | A cancel was requested and legs in flight are stopping. |
| `needs_reconciliation` | At least one leg ended `unknown`. Locks stay held until a person acts. |
| `succeeded` | Every step succeeded. |
| `partially_succeeded` | Some services were updated and some were not. The web application shows it as **Failed**, with the count of updated services ("Failed, 2 of 3 updated"); the API and CLI keep the separate state. |
| `failed` | The run failed. |
| `cancelled` | Cancelled by a person. |
| `rejected` | An approver rejected the plan. |
| `expired` | Nobody started the plan within an hour, or nobody approved it in time. |
| `invalidated` | The environment changed between the plan and the start, so nothing was run. Run again. |

`succeeded`, `partially_succeeded`, `failed`, `cancelled`, `rejected`, `expired` and `invalidated` are final. Locks are released when a run reaches a final state.

A run may be created with "start" set, in which case it starts as soon as its plan is ready, as the person who created it and with the checks a manual start has: if the job needs approval it goes to `waiting_approval`, if a freeze applies it waits in `queued` with the reason, and if the plan's checks fail it ends `failed` before anything changes. The web application always sets it, for **Run**, **Run again**, **Re-run failed** and **Restore**. Without "start", the run waits as `planned` and only the person who planned it can start it, admins included.

## Steps and legs

A job step uses an action. These are the actions available today:

- **`copy-config`** writes the config files of each selected service to their S3 destinations. A file that already holds the planned content is left alone. After writing, the file is read back and its hash checked.
- **`ecs-deploy`** registers a new revision of the service's task definition (the previous revision with the new image and tags that name the run) and updates the ECS service to it. It then polls the rollout until it is judged or the step's `timeout` (default: `YUMDRAKE_ROLLOUT_TIMEOUT`, 15 minutes) passes; that wait is not cut short by a cancel once the service has been updated. Every container whose image comes from the service's `ecr_repository` gets the new image, pinned by digest; containers from other repositories are untouched.
- **`ecs-restart`** forces a new deployment of the service's current task definition, so the containers start again with the same version (for example to read new config), and waits for that deployment to complete. A service with desired count 0 succeeds with nothing to do.
- **`verify`** changes nothing. It waits until the service has stayed healthy for the step's `stable_for` (default 30 seconds) and fails at the step's `timeout`, or at once when tasks of the service keep crashing (the third crash). See [the guide](how-to/write-the-yaml-files.md#action-verify) for what healthy means.
- **`ecs-shutdown`** writes the service's task count (and its auto scaling settings) to the tag `yumdrake:resume` on the ECS service before it changes anything, lowers and suspends auto scaling when the service has it, sets the desired count to 0 and waits for the tasks to stop.
- **`ecs-scale`** sets the service's desired count and, when given, the min and max of its auto scaling: the bounds first when raising, the count first when lowering, then it waits until the service is steady. It refuses a service that `ecs-shutdown` stopped.
- **`ecs-run-task`** runs the service's code once with another command (a migration before a deploy) and waits for the container to exit with 0. In a group with a version it runs a new task definition revision with that version's image. A task is never started twice; a cancel or the timeout stops it.
- **`log-check`** changes nothing. It watches the service's CloudWatch log for the step's `watch` (1 minute to 1 hour) and counts the lines that match its `pattern`; it fails as soon as more than `max` match and succeeds when the watch passes within `max`. It is for the case where a health URL is green while the log fills with errors. See [the guide](how-to/write-the-yaml-files.md#action-log-check).
- **`ec2-action`** starts, stops or reboots the EC2 instances a service's `ec2` block selects by tag; **`ssm-command`** runs one shell command as root on those instances through Systems Manager, sends it once to the instances the plan pinned, and waits until each has run it; **`lambda-deploy`** puts a package (an S3 zip, a workspace folder or an image) on the function a service's `lambda` block names and, with an alias, can be restored; **`lambda-invoke`** calls a function and checks its answer; **`github-workflow`** starts a GitHub Actions workflow and waits for its run, passing only on `success`, and never starts it twice; **`asg-action`** stops, starts, resizes (`set`) or refreshes the Auto Scaling groups its `asg` block selects. A step has a leg only for the services of its group that have the block. The plan pins the instances or groups it found and the run fails, calling nothing, when the live set differs. Runs lock one tag selector (tags, region and account), so two runs with the same tags wait for each other. `asg-action` `stop` records the sizes in the group's `yumdrake:resume` tag first, as `ecs-shutdown` does for a service.
- **`eks-nodegroup`** updates the Kubernetes or AMI release version of an EKS managed node group, or scales it, and **`eks-addon`** updates an EKS add-on to an exact version. Both call EKS from the runner with the deployment role, in the run location's region, and are not restored (see [Update EKS node groups and add-ons](how-to/update-eks-node-groups-and-add-ons.md)).
- **`events-rule`** switches EventBridge rules off (`disable`) and on again (`enable`). The rules are the ones a service's `events` block selects by tag (and bus). `disable` writes the tag `yumdrake:resume` on each enabled rule first and then switches it off; `enable` switches on only the rules that carry the tag and then removes it, so a rule somebody switched off on purpose stays off. Like `ec2-action` it has a leg only for services with the block, pins the rule names in the plan and fails, calling nothing, when the live set differs.
- **`rds-action`** stops, starts, reboots or takes a snapshot of the databases a service's `rds` block selects by tag: standalone DB instances and Aurora clusters, never a cluster's member instance on its own. `stop` and `start` call only for databases in a state that allows it; `snapshot` names each snapshot `yumdrake-<run id>-<database>` and Yumdrake never deletes one. Like `ec2-action` it has a leg only for services with the block, pins the databases in the plan and fails, calling nothing, when the live set differs.
- **`ecs-resume`** puts back what `ecs-shutdown` recorded: auto scaling first, then the count, waits until the service is steady, and then removes the tag. A service with no record keeps the count it has when it already runs, otherwise it gets the step's `count`; with neither, the step fails.

- **`ecr-promote`** copies the version's container image, by digest, from a source ECR repository (possibly in another account) into the service's own repository in the run's environment. The plan pins the digest, so a tag that moves in the source after the plan changes nothing, and a later `ecs-deploy` in the same run deploys exactly that digest. The version tag in the destination is never overwritten, and running the step again is harmless. It cannot be restored and removes nothing.
- **`git-checkout`** puts a GitHub repository in the run's workspace. The plan resolves the branch or tag in `ref` to a commit through the GitHub connection of the owner and pins it, and the run downloads exactly that commit, so a branch that moves after the plan changes nothing. It is read-only and changes nothing outside the workspace.
- **`s3-action`** moves files between S3 and the run's workspace, or deletes from S3. `get` copies an object, or every object under a folder, into the workspace; it reads only what the plan pinned and fails with `the object changed since planning` when an object differs. `put` copies a workspace file or folder to S3 and never deletes. `delete` removes the objects its `target` named when the plan was made, and nothing else: if the objects found when it runs are not the planned ones, it deletes nothing.
- **`run-code`** runs the job's shell code in a one-off container (a Fargate task, usually on Spot) in Yumdrake's own AWS account, or, with `run_in`, in a run location of the environment's account. The container gets links for the workspace files it may read and for the paths it keeps, and no AWS credentials. See [Security](security.md#what-run-code-isolates-and-what-it-does-not).
- **`s3-publish`** makes an S3 folder equal a workspace folder. It saves what it will overwrite or delete first, uploads new and changed files, or every file with `replace_all: true` (HTML last by default) and removes the files the folder lacks. It refuses an empty folder, a much smaller one (unless `allow_shrink`), a destination with more than 100,000 objects and a whole bucket.
- **`cf-invalidation`** asks CloudFront to invalidate paths of a distribution, or of each distribution in a list, once for each service, and waits until all are complete.
- **`cf-origin`** points one cache behaviour of a distribution at another origin (blue to green, say) and waits until the distribution is deployed. It can be restored.
- **`route53-record`** shifts the weights of a weighted Route 53 record (blue to green, say, or in stages) or points an alias record at another target, and waits until Route 53 reports the change `INSYNC`. That means Route 53 has it, not that resolvers do: see [route53-record](how-to/write-the-yaml-files.md#action-route53-record). It can be restored.
- **`verify` with a `url`** also (or, for a service without ECS fields, only) asks a web address from the runner on every look.
- **`http-request`** sends one request (`POST`, `PUT`, `PATCH` or `DELETE`, with an optional JSON body and secrets as headers) from the runner to another system, such as a status page or a feature flag service, and judges the answer by its status and text. It is sent once for each service: a restart, a takeover or Check again never sends it again, and a request that got no answer ends unknown for a person to settle by looking at the other system. It counts as a change, takes no lock and cannot be restored: write the opposite request in `on_failure.steps`, and close a window in `always`. Use a group with one service for a request that should be sent once. Private addresses need the operator's `YUMDRAKE_HTTP_REQUEST_ALLOW`.

A group whose steps are only `ecs-restart`, `verify`, `ecs-shutdown`, `ecs-resume`, `ecs-scale`, `ecs-run-task`, `log-check`, `ec2-action`, `rds-action`, `ssm-command`, `asg-action`, `eks-nodegroup`, `eks-addon` and `events-rule` takes no version: nothing in it deploys one, unless an `env` value of `ssm-command` writes `{version}`. A group that also has `copy-config`, `ecr-promote` or `ecs-deploy`, or a step that writes `{version}` in one of its fields, needs a version as before. Restore does not cover `ecr-promote`, `ecs-restart`, `verify`, `ecs-shutdown`, `ecs-resume`, `ecs-scale`, `ecs-run-task`, `ec2-action`, `rds-action`, `asg-action`, `eks-nodegroup`, `eks-addon`, `events-rule`, `s3-action`, `git-checkout`, `run-code`, `cf-invalidation` and `http-request`: a run made only of them has nothing to restore, and the inverse of a shutdown is a run of a job with `ecs-resume`. Restore of `s3-publish` is below.

### Services without ECS

A service whose environments have no `ecs_service` and `ecr_repository` is not an ECS service. It can have config files, `vars` and versions listed from S3. Only the actions that do not act on an ECS service can run for it. The running-versions page shows it as `not applicable` and the plan has no task definition for it.

### Versions from S3

`versions.from` in a service file lists versions from the folders of a bucket (`s3://<bucket>/<key with {version}>`) instead of the tags of an ECR repository, read with the connection of `versions.account` (default: the environment's account). The list is cached for 60 seconds like an ECR list. A chosen version must match `versions.pattern` and hold no `/` (only a branch of a `github://` source may, see [Versions from GitHub branches](yaml-reference.md#versions-from-github-branches)), and the plan checks that the object exists (`version exists`).

### The workspace

Steps that move files hand them to each other through the run's workspace: files and folders in the bucket `YUMDRAKE_WORKSPACE_BUCKET`, under `<prefix>runs/<run id>/<service>/`. Each service of each run has its own. It is empty at the start, only the steps of the same service use it, and the orchestrator deletes it when the run reaches a final state (a lifecycle rule on the bucket is the backstop). A step may read only a path that a step it needs wrote, and a writer's entry is recorded so that the reader reads exactly that object.

### Placeholders and vars

Fields of steps may hold `{env}`, `{label}`, `{service}`, `{version}`, `{account}`, `{run}` and the `vars` of the service in the run's environment. They are filled in when the run is planned, and the filled-in values are in the plan. They never work inside `code`.

### What can be restored

Restore puts back what a run changed from the copies made when it was planned. It covers `copy-config`, `ecs-deploy`, `s3-publish`, `lambda-deploy` with an alias, `cf-origin` and `route53-record`. Restore puts back the files a publish replaced or removed and removes the files it added, leaving alone anything changed since. `s3-action`, `git-checkout`, `run-code` and `cf-invalidation` cannot be restored: they leave nothing a restore can put back, because a get, a checkout or a build changes nothing outside the workspace, a put and a delete are not recorded for restore, and an invalidation cannot be taken back.

A step runs once per selected service of its group. Each of those is a **leg**. A step can `need` other steps: by default it waits for the whole other step, and with `scope: service` it waits only for the same service's leg of that step. `max_parallel` limits how many legs of one step run at once.

A step with [`batch`](yaml-reference.md#batch) puts its legs in numbered **batches** instead: the legs are cut into waves of the batch size, in group order, and each leg carries its batch number (1 for the first wave). The next batch starts only when every leg of the one before has succeeded (or failed under `allow_failure`) and the step's `wait` has passed. The run keeps its locks through those waits. When a batch does not pass, the legs of the batches after it are `skipped` and the run goes on as it does for any skipped leg.

Two more legs belong to every run and come from the system: a **resolve** leg that builds the plan, and a **revalidate** leg that runs after locks are taken and before the steps, to check that nothing changed since the plan.

A leg is `pending`, `queued`, `claimed`, `running`, `succeeded`, `failed`, `skipped`, `cancelled` or `unknown`. A leg whose dependency failed is `skipped`.

## The plan

The plan (also called the manifest) pins what a run will do:

- For each service: the image tag, the image **digest** at planning time, the ECS service, and the **previous** task definition and version.
- For each config file: where it comes from, where it goes, its checksum and size, whether it changes, and for env files which **key names** are added, removed or changed. Values are never shown or stored in the plan. A name that looks like a value (a very long name, or a long mixed-case name with digits and no underscore) is counted, not shown.
- For a service covered by an `ecs-shutdown` or `ecs-resume` step: how many tasks it has and runs now, its auto scaling settings, and the count recorded by an earlier shutdown.
- The **checks** that were made: that the service exists, that the image exists, that each config source can be read, that each destination can be read, that Yumdrake can write, and that no [freeze](#freezes) applies (the check is named `Frozen`).

The plan has an ID. When someone approves or starts it, they act on that exact plan: if the run is planned again in the meantime, the approval is refused with "The plan changed. Reload and review it again." Just before the steps run, the revalidate leg compares the real environment with the plan, and the run ends `invalidated` if it moved.

## Config files and branches

Env files come from GitHub, named `<owner>/<repo>/<path>`. Yumdrake reads them from the branch with the same name as the version, exactly as chosen: version `v2.213.0` reads branch `v2.213.0`, `1.4.2` reads `1.4.2` and `dev` reads `dev`. Nothing is added to the name.

If that branch does not exist, an environment with `config_fallback` on (the default for label `dev`) falls back to the branch `dev`, and the plan marks the file with a fallback warning. An environment with `config_fallback` off does not fall back: the plan fails its check and the run cannot start. TOML files are read from S3, from the current object version at planning time.

You can choose another branch of the config repository when you start a run. The choice is made for a group, next to its version, and applies to the env files of every service in that group. The plan then reads that branch instead of the one named like the version, shows the branch and commit, and marks the branch as chosen. A chosen branch never falls back: if it does not exist, the plan fails its check, whatever `config_fallback` says, because a branch you picked on purpose must not be replaced by another one without your knowing. The approval covers the chosen branch, so a plan that reads a different branch is a different plan.

A schedule keeps the branch you chose, and so does a re-run of the failed services. A [trigger](how-to/start-a-run-from-a-trigger.md) and a job started by a `run-job` step do not take one: they use the branch named like the version.

## Config copies

When a run is planned, every config file it touches is copied, encrypted, to the runner's artifact store (a directory, or an S3 bucket) so that the run deploys exactly what was reviewed and so that a restore has the previous contents. Copies are deleted after 30 days. A restore after that time can only put back the task definition.

## Approvals

A job can say `approval.when.labels: [prod]`. A run in such an environment goes to `waiting_approval` when it is started, and an approver must approve it within the `expires` window (24 hours by default).

Rules:

- The approver needs the `approve` permission for the run's label, environment and folder.
- The approver must not be the person who started the run. A global admin may approve their own run, unless the job sets `approval.from`: then nobody, administrators included, approves a run they started, and only the people it names may approve. A label of `approval.when` that no `approval.from` entry names keeps the plain rules, so an admin may approve their own run there. Rejecting a job approval needs only the `approve` permission, as before. Mid-run approvals differ: there, rejecting also needs to be named in `from`.
- Approving names the plan the approver saw. If the plan changed, the approval is refused.
- An approval that arrives after the window expires the run instead.

See [Require approvals](how-to/require-approvals.md).

## Requires

Promotion as a rule of the job: a job can say that its run starts only when another job has already succeeded, for example that a production deploy needs the same version to have succeeded in staging within the last 7 days. The job lists these conditions under `requires`. A run that does not meet them is refused when it is created and again when it leaves the queue, so a version that staging never ran cannot reach prod by a person pressing Run, a schedule or a trigger. Nobody can skip the rule, administrators included; the ways out are to run the required job first or to change the rule in the job file.

What counts is a deploy run of the required job that succeeded for each service at that version, not a run that was later restored or failed afterwards. Restores are never refused.

See the [requires reference](yaml-reference.md#requires) and [Promote only what staging ran](how-to/promote-only-what-staging-ran.md).

## Freezes

A freeze blocks deployments to one environment, either every job in it or only the jobs you list, until a time you choose, at most 30 days away. It does not stop planning, approving or starting a run, but the plan shows a failed `Frozen` check while the freeze lasts. A freeze stops a started run from taking its locks. The run waits in `queued` with the wait reason `frozen: <reason>, until <time>` (`frozen: <reason> (<jobs>), until <time>` when the freeze lists jobs), and goes on when the freeze ends or is lifted. Runs that already hold locks are not interrupted. A freeze that lists jobs follows a job whose `job:` line is changed in its file: the sync rewrites the id in the active freezes and audits the change as `job.id_change`. See [Freeze an environment](how-to/freeze-an-environment.md).

## Change windows

A change window says when runs of an environment, or of every environment with a label, may start: on listed weekdays from a start to an end time in a named time zone, following daylight saving. Several windows that apply to one environment unite. When any window applies, a run may leave `queued` only while one of them is open, and otherwise it waits with the reason `outside change window: <names>; next opens <time> UTC`. A running run is not stopped when a window closes. Freezes come first, and restores are never held. An administrator sets the windows; a person who must start a run outside them can ask for an emergency start, which needs a second person to confirm it. See [Limit changes to change windows](how-to/limit-changes-to-change-windows.md).

## Schedules

A schedule saves a job, an environment and a selection of services and versions, and starts a run from it later, once or every week, in a time zone. It is a record of its own with an owner: the person who last saved it. When it comes due, an ordinary run is created and started as the owner, with their permissions read at that moment, so a schedule is never a way around a rule. A job that needs approval in the environment cannot be scheduled, and a scheduled run counts against the owner's quota. The versions, and the env config branch if one was chosen, are fixed when the schedule is saved; the selection is checked again at each firing, so a firing is refused, with the reason, when it no longer holds (for example, a chosen branch for a group whose services no longer have env files). A firing more than 10 minutes late is missed, with no catch-up, and a firing is skipped while the previous run it created is still open; each firing is recorded. See [Schedule a run](how-to/schedule-a-run.md).

## Locks, the queue and capacity

When a started run reaches the front, it takes a lock on every resource it touches: each ECS service, each config destination and each S3 location a step writes (the `to` of a `put` or a publish, the `target` of a delete). Two runs that touch the same resource cannot run at the same time; the later one waits in `queued`. A lock on an S3 folder (a location ending in `/`) conflicts with a lock on the same folder or on any location inside it, in another run. One run may not write the same location twice, or a folder and a location inside it: the plan refuses it. The Queue page shows which run blocks which.

Two limits cap how many legs of other runs are active at once: `YUMDRAKE_LIMIT_PER_ENVIRONMENT` (10) and `YUMDRAKE_LIMIT_PER_ACCOUNT` (20). They are soft limits. A run held back by them shows `waiting for capacity in <environment>`, or `waiting for capacity in AWS account <account id>` when another AWS account that its steps change is at `YUMDRAKE_LIMIT_PER_ACCOUNT`.

Runs that have been asked for but have not started executing (resolving, planned, waiting for approval or queued) are capped too, because each one puts a resolve leg in the queue that every runner shares: 20 per person (`YUMDRAKE_OPEN_RUNS_PER_USER`) and 100 per environment (`YUMDRAKE_OPEN_RUNS_PER_ENVIRONMENT`). Creating, restoring or re-running past a cap is refused with `429` and a message that says how many runs are open; start, finish or cancel some to free a slot. Administrators are not exempt. Runners also claim resolve legs after every other kind of leg, so new plans do not delay legs of runs that are deploying; a resolve leg that has waited more than 30 seconds is claimed in queue order again, so planning is never starved.

A run is also stopped from starting if the person who started it no longer has permission or has been disabled; it fails with that reason.

## Unknown outcomes and reconciliation

Some failures leave a change in doubt: a write to S3 that returned no answer, a rollout that could not be confirmed, a runner that died mid-step. When Yumdrake cannot tell whether the change happened, the leg ends `unknown` and the run goes to `needs_reconciliation`. **Locks stay held**, so nothing else can touch those resources while the state is uncertain.

A runner that loses its lease (no heartbeat for `YUMDRAKE_LEASE`, 30 seconds) lets another runner take the leg over, up to five times; after that the leg is `unknown`.

A person with the `restore` permission has two choices for each unknown leg:

- **Check again** queues the leg once more. The runner asks AWS what the world looks like now and settles the leg as `succeeded`, `failed` or `unknown`.
- **Reconcile** records what really happened, as `succeeded` or `failed`, after the person looked at the service. The run does not resume; services that depended on that leg stay skipped.

A global admin can also **release the locks** of a run stuck in `needs_reconciliation` without reconciling it. The run then fails. See [Handle a failed or unknown run](how-to/handle-a-failed-or-unknown-run.md).

## Changing another AWS account

A step may read from any connected account, but one that changes another account (an `s3-action` `put` or `delete`, an `s3-publish`, a `cf-invalidation`, a `route53-record` whose `zone_account` is another account) names a *changed account* that is not the run environment's own. The job must be allowed to run in that account: at least one of its environments carries one of the job's labels, otherwise the job has a problem (`step "x" changes AWS account N, but the job may not run in any environment of that account`). For a run, the environments of that account the job allows decide three things: you need `run` in every one of them (`this job changes AWS account N (step "x"), and you may not run jobs in E there`), the run needs approval when any of them has a label in `approval.when.labels` (and the approver needs `approve` for the run's own environment and for each of those), and a freeze on any of them holds the run in `queued`. Only the steps of the selected services count, worked out from the job and inventory the run was planned with. The run page, the plan and `yumdrake approvals list` show these accounts. A restore changes no other account. The web app hides Start, Re-run failed, Run again and Restore when this rule refuses you, and says why. A leg that changes another account counts against that account's concurrency limit (`YUMDRAKE_LIMIT_PER_ACCOUNT`) as well as its run's own. The accounts are worked out per step, so every leg of a step that changes another account counts there, even for a service whose own values do not.

What this protects, in plain words: it guards the boundary between AWS accounts. A step may change another account only if the job is allowed to run there, and only people who may run, approve and (when frozen) wait for the environments of that account, judged by the labels the job allows, may do it. It does not separate environments that share one account: a step in one environment can change anything in the same account, whatever the labels. It also does not cover a `run-code` step, which runs your own code with its own access.

A bucket must be owned by the account the step names (its `to_account`, `account` or `from_account`, or the environment's account when the field is left out). Yumdrake sends that account as the expected bucket owner with every S3 request it makes with a connected account's credential, so a bucket owned by another account is refused even when its bucket policy lets the role in, and the plan says `bucket X is not owned by account N, or cannot be reached with that account's role`. Reaching a bucket of account C through account A's role is therefore not a way around C's permissions, approvals and freezes: to write there, name C in the step.

A restore of a published site changes the account the site lives in, so the same rule applies to it, with `restore` in place of `run`: the person needs `restore` in the run's own environment and in every environment of the changed account that the job may run in.

"Check again" on an unknown step of such a run re-queues a step that may write again, so it needs `restore` in the run's own environment and also the same `run` permission in every environment of the changed account that starting the run needed, and it is refused while a freeze applies to one of those environments. Recording what happened ("reconcile") and releasing locks are unchanged: they make no call to AWS.

Rejecting a run that waits for approval needs only `approve` for the run's own environment, as before, because a rejection changes nothing in any account. Approving it also needs `approve` for each environment of the changed account that requires approval.

## Restore and re-run

**Restore** creates a new run that puts the services a finished run changed back to what they were before it: the previous task definition and the previous config copies. You can restore all of them or some. The restore run is planned like any other (it shows warnings for config it cannot restore, such as a file that did not exist before), follows the approval rule of the job's current good version for the environment's current label (approval is required if there is none), and is never started automatically. The permission needed is `restore`, checked on the environment's current label and the job's current folder.

**Re-run failed** creates a new ordinary run for the services of a finished run that failed, were skipped or were cancelled, at the versions they had. It needs `run`. A restore run cannot be re-run; restore the original again instead.

See [Restore a previous version](how-to/restore-a-previous-version.md).

## Permissions in one paragraph

Everyone who signs in can `view`. Everything else is an action granted to a group, optionally limited to a label, an environment or a folder: `view_logs`, `run`, `cancel`, `approve`, `restore`, `freeze`, `lift_freeze`, `manage_schedules`, `manage_jobs`, `manage_connections`, `manage_access`, `view_inventory`, `manage_inventory`, `view_secrets`, `manage_secrets`, `view_audit`, `use_assistant`. A group marked admin has every action. Only an administrator can grant `use_assistant`. See [Manage users, groups and permissions](how-to/manage-users-groups-and-permissions.md).

## The assistant

The assistant answers questions in a panel beside the page. It is a reader, not an actor: it sees what the person who asks may see, with their own permissions, and it only reads. It does not approve, reject, restore, freeze or lift a freeze, and it writes nothing of its own.

It is useful for:

- explaining a failed run: the first real error and the next step;
- summarising a plan for an approver, including what is unusual against the run history;
- answering questions about state, such as why a run is queued or who deployed what;
- explaining a job as Yumdrake reads it, or a sync error by file, line and rule;
- answering how-to questions from these docs and the YAML reference, with links.

Its answers cite the log lines and config keys they rely on. A citation opens that line in the Console, or highlights that key in the plan's diff.

When an administrator sets the assistant's level to **Suggest actions**, an answer can also offer a card: a run, a re-run of the failed services, or a cancel. A card names its target: a run card prefills only the job and environment, and versions and inputs are not carried over. The card itself grants nothing. It runs only when the person presses **Review and confirm** and confirms it, in their own session and under their own grant, and the normal rules still apply: approvals, freezes, `requires` and quotas. At the level **Read and explain** there are no cards.

Using the assistant needs the `use_assistant` grant on the page's target, or, on a page with no target, on at least one label, environment or folder. An administrator turns the assistant on in Admin > Assistant; until then it does not appear.
