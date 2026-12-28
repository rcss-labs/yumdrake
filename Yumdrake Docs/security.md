# Security

This page describes how Yumdrake protects what it holds and what it can do, and what you must do to keep it that way. To report a vulnerability, see [Reporting a vulnerability](#reporting-a-vulnerability).

Yumdrake can change production: it writes config files and updates ECS services. Treat access to it, and to the host or the cluster it runs on, as access to your environments.

## Sign-in methods

| Method | Who | Notes |
| --- | --- | --- |
| Password | `local` users and `service` accounts | Passwords are at least 12 characters and stored as argon2id hashes (64 MiB, 3 passes). At most 4 password checks run at once; more get `503`. |
| SAML 2.0 | People in your identity provider | Responses must be signed with SHA-256 or stronger; SHA-1 is refused. Encrypted assertions are not supported. Only sign-ins started from Yumdrake are accepted. See [Set up SSO](how-to/set-up-sso.md). |
| Device sign-in for the CLI | People using `yumdrake login` | A short code you type in a browser session. The link carries no code, and the page shows the address and client that started the request before it offers Confirm; confirm only a code your own terminal is showing. A token cannot confirm a code. |
| Token | The CLI and pipelines | `Authorization: Bearer ymd_...`. Limited to the permissions chosen for it, unless it has full access; see [Token rules](#token-rules). |

Sessions use the cookie `yumdrake_session` (`Secure`, `HttpOnly`, `SameSite=Lax`), end after 8 hours idle and at most 24 hours, and are stored in Valkey under a hash of the session id, so a read of Valkey does not give a usable cookie. Valkey is not trusted as the source of who someone is: each session record, each device sign-in record (pending and confirmed) and the entry that maps a typed user code to its sign-in is stored with an HMAC-SHA256 over its content and its Valkey key, made with a key derived from the orchestrator's own instance key (kept encrypted in PostgreSQL, so it exists in local and KMS secrets modes alike). A record with no MAC, a wrong one, or one copied to another key is treated as no session or no device request, and a device record that names a different user code than the one presented is refused the same way (so a user code cannot be repointed at another sign-in), so someone who can write keys in Valkey can delete or let sessions expire (denial of service) but cannot forge a session or a CLI token. The runner never holds that key. Sessions created before this release have no MAC and stop working on upgrade: people sign in again, and CLI sign-ins in progress must be restarted. Outside dev the orchestrator and the runner refuse to start without `YUMDRAKE_VALKEY_PASSWORD`. A request with a session cookie that changes state must come from `YUMDRAKE_PUBLIC_URL` (an `Origin` check), which blocks cross-site requests. The public URL must be `https://`, except for `localhost`.

**Password change and reset.** A reset link carries a 32-byte random token, in the URL fragment, so it is not sent to the server when the page opens. Only its SHA-256 hash is stored. The link works once, for 24 hours, and a new link replaces the one before it. Only a global admin may give a link to a `local` user (a `manage_access` holder who is not an admin gets `403`, because a link is a second identity that could be used to approve their own runs), but not to their own account (a user changes that one with the form on their profile) and not to a user who signs in through SSO or to a service account. A link made from the command line is audited without an actor. A user who changes their own password keeps their current session and tokens, but every other session ends and the failed sign-in counters clear. A redeemed link ends all of the user's sessions and keeps their CLI tokens. The creator's power is checked again at redeem: a link stops working if its creator is disabled or is no longer a global admin (a link made from the command line has no creator and is not checked), and a change of the user's own password voids a pending link. Guessing tokens is limited per client address to 20 attempts per 15 minutes, with its own counter, so it never locks anyone out of signing in. Failed guesses with made-up tokens are only logged, like unknown-email sign-ins. See [Change or reset a password](how-to/change-or-reset-a-password.md).

**Brute force.** Password sign-in is limited by three counters over 15 minutes, all answered with `429` and `Retry-After`: 20 sign-in requests per client address (whatever their outcome; an IPv6 client counts as its /64), 5 attempts per email from one client address, and 100 attempts per email from all addresses together. One password check runs at a time per client address, so a single client cannot take the slots of others. Because the lock is per email and client address, one client cannot lock an email for everyone else. The client address is the connection's address; `X-Forwarded-For` is believed only when the connection comes from a proxy listed in `YUMDRAKE_TRUSTED_PROXIES`. The counters in Valkey hold hashes, never an email or an address. A residual remains: about twenty client addresses working together can reach the all-addresses limit and lock one email for the window; `yumdrake-orchestrator unlock` clears every counter of an email. Starting a CLI device sign-in (`POST /api/v1/cli/login`, no credentials needed) has its own counter, separate from password sign-in: 10 starts per client address over 10 minutes (`429` with `Retry-After`), and at most 5000 device sign-ins pending across all addresses (a sign-in counts from its start until it is collected or its ten minutes end) (`503` with `Retry-After`), so an anonymous flood cannot fill Valkey. Polling (`POST /api/v1/cli/login/token`) writes nothing for a device code that was never started. The Compose Valkey also has a `maxmemory` below its container limit with `noeviction`, so a full Valkey refuses writes instead of being killed or evicting sessions and lockout counters. `GET /api/v1/auth/saml/start` and `POST /saml/acs` have no such limit: rate limit them at your proxy or load balancer. Failed sign-ins of accounts that exist are audited; attempts with made-up addresses are only logged, because anyone can create unlimited entries that way.

## The break-glass account

Keep one local admin created with `create-admin`, with a strong password from your secret store, even when everyone else uses SSO. It is how you get in when the identity provider is down or misconfigured. Use it rarely. Every sign-in with a local account writes a warning line (`break-glass sign-in`) to the orchestrator's log, besides the audit entry, and sends a Slack message ("Break-glass sign-in: <email> signed in with a local account") to the channel of every job that can run in a `prod` environment, so local sign-ins get noticed. A failure to announce never stops the sign-in. A single client cannot lock it for others, but several clients working together can (see Brute force above), so keep access to the host so you can run `unlock`.

## Permissions

Everyone who signs in can view. Everything else is an action granted to a group, optionally limited by label, environment or folder. A group marked admin has all of them. See [Manage users, groups and permissions](how-to/manage-users-groups-and-permissions.md).

Rules that hold the line:

- **`manage_access` is not admin.** Only a global admin can touch admin groups, their members and mappings, or the SSO settings. A holder of `manage_access` can hand out only what they hold themselves, and cannot grant `manage_access`, `manage_connections`, `manage_jobs`, `view_secrets`, `manage_secrets` or `view_audit`. Creating an account is admin-only, and a non-admin can disable a user, or revoke a user's token, only when every group the user is in holds no more than they do. Re-enabling a disabled user and creating a password reset link for another user are admin-only: each hands a non-admin a second identity, which could otherwise approve their own runs.
- **A scheduled run keeps its owner's authority, and no more.** A schedule creates a run as its owner through the same path as a manual start, with the owner's grants, admin flag and disabled state read again at each firing. A job that needs approval cannot be scheduled, and a scheduled run counts against the owner's quota, so a schedule is no way around either. Editing a schedule makes the editor its owner, so nobody can change what runs under another person's name. A schedule does not depend on the owner's session or on their SSO sign-in age (`YUMDRAKE_TOKEN_SSO_MAX_AGE` does not apply to firings); disabling the owner pauses their schedules, and a refused firing is recorded and announced rather than run. Creating or editing needs `manage_schedules` and `run`.
- **At least one enabled admin** must remain.
- **Approvals need two people.** The approver cannot be the person who started the run, unless that person is a global admin. An approval names the exact plan; if the plan changed, it is refused.
- **Permissions are checked again at the start.** A queued run fails if the person who started it was disabled or lost the permission before the run took its locks.
- **Disabling a user** ends their sessions and revokes their tokens.
- **Open live streams are checked again** every 30 seconds. A stream whose session ended, token was revoked or user was disabled is closed with an `unauthorized` event; losing `view_logs` stops the log lines. A stream lives at most 24 hours, and one user can hold 8 (200 in total).

## Token rules

- Tokens look like `ymd_...`, are shown once and are stored only as a SHA-256 hash.
- They expire: 90 days by default, at most 365. They can be revoked.
- A token has an **access** level, chosen when it is made and changed later in the browser:
  - **Limited** (the default for every new token): the token has permissions of its own, picked from the same actions and scopes as a group's grants (a label, an environment or a folder, where the action allows it). It may do something only when **both** its owner may do it **and** one of its own permissions covers it. A permission on a folder covers the folders inside it. A token with no permissions can only view. A grant the owner does not hold does nothing; if the owner is given it later, it takes effect then. A limited token is never an administrator, even when its owner is one: the owner's admin power lets the token do only what its own permissions list, and what needs a global admin (such as making an admin group) is refused to it.
  - **Full access**: the token acts as its owner, with the owner's permissions and admin power, as every token did before.
- A token can also be **read-only**, whichever access it has. A read-only token is refused (`403`, "This token is read-only") on every request that is not `GET` or `HEAD`, whatever the route is. The one exception is a token ending its own life: `POST /api/v1/auth/logout` and `DELETE /api/v1/tokens/{id}` for its own id (what `yumdrake logout` sends).
- Tokens that existed before the upgrade that brought token permissions are **full access** and keep working as they did, until someone edits them.
- Changing a token's access, read-only flag or permissions needs a browser session (a token cannot widen itself), and takes effect on the token's next request. Only the owner can change their own token. A global admin can change the token of a `service` account. Each change is audited as `token.update` with the permissions before and after, never the token's value.
- A schedule or a trigger made with a limited token still runs later as its owner, with the owner's authority at that time (see above): the token's limits apply to what it does through the API, not to what it sets up to run later.
- Creating and revoking tokens needs a browser session, so **a token cannot renew itself or mint another**. A token can revoke only itself.
- A SAML user's token works only while that user's last SSO sign-in is at most `YUMDRAKE_TOKEN_SSO_MAX_AGE` old (168 hours by default). Group memberships from the identity provider are refreshed only at sign-in, so this bounds how long a person removed there keeps access through a token.
- A token of a `service` account is minted by a global admin, who is recorded in the audit log with the token's id and name, never its value.
- The CLI stores its token in a file with mode 0600 and refuses a file that others can read. Send tokens only over HTTPS; the CLI refuses plain `http://` to remote hosts.

## Run quotas

Any person or token with `run` can create runs, and every new run queues a resolve leg in the queue all runners share. To stop one loop from filling that queue, the orchestrator refuses a new run (also a restore or a re-run) with `429` when the person already has `YUMDRAKE_OPEN_RUNS_PER_USER` runs (20), or the environment `YUMDRAKE_OPEN_RUNS_PER_ENVIRONMENT` runs (100), in the states resolving, planned, waiting for approval or queued. The count and the insert happen under a per-person and a per-environment database lock, so concurrent requests cannot pass the cap. Administrators are not exempt. Runners claim resolve legs after every other kind of leg, except that a resolve leg that has waited more than 30 seconds competes in queue order again, so steady deploy load cannot keep anyone from planning a run.

## Credential separation

An AWS account is connected with **two** credentials, and they are kept apart on purpose:

- The **discovery** credential is read-only, apart from the optional cloudwatch:GetDashboard and cloudwatch:PutDashboard on the dashboards you name for deploy markers (see below). It lists ECS and reads ECR, and with the optional `enable_assistant_live_checks` it also reads recent log lines, Lambda configuration and CloudWatch metrics of the log groups and functions you name, for the live reads of the service page and the assistant (see [The assistant](#the-assistant)). The **orchestrator** uses it.
- The **deployment** credential can register task definitions, update services and write config files. Only the **runner** uses it.

The orchestrator can store a deployment credential when an admin enters it, but it never decrypts or uses it. This is enforced in code (a test fails the build if the orchestrator's code opens a deployment secret) and, in `kms` mode, by AWS: the key policy lets only the runner's role decrypt the `aws-deploy` purpose. A compromised orchestrator therefore cannot deploy to AWS by itself.

Rules to keep this true:

- Give the orchestrator and the runners **different** AWS identities. With Compose, use two IAM users, one allowed to assume only discovery roles and one only deployment roles. Never give both the same user.
- Prefer **roles** (with an external ID) over access keys for the account connections. Then Yumdrake stores no long-lived AWS secret.
- Scope the deployment role to the clusters, services, repositories, buckets, task definition families and `iam:PassRole` targets that Yumdrake needs. The Terraform example in `deploy/terraform/example/target-account` is written this way. Three permissions cannot be scoped that way, because AWS accepts only `*` for them: reading and changing Application Auto Scaling targets (used to lower and restore auto scaling around a shutdown) and reading load balancer target health (used by `verify`). The role can tag and untag only the services of the named clusters, which is where a shutdown keeps the task count it will put back.

  Frontend jobs add three things the deployment role may do, each only for the buckets and distributions you name in the example: read build buckets, write and delete the files of site buckets, and invalidate named CloudFront distributions. A role that may write a site bucket may also delete everything in it, so list only the buckets a job may change, and use a prefix per site; Yumdrake's own guards (a publish never targets a bucket root, refuses a new tree under half the size of the live one, and saves the files it replaces first) are protection against mistakes, not against someone who controls the job file. The runner's own role (not the deployment role) keeps the workspace bucket and, for `run-code`, starts tasks in one named cluster and passes two named roles to ECS.

Deploy markers add two grants, both optional. The discovery role may be given `cloudwatch:GetDashboard` and `cloudwatch:PutDashboard` on the named dashboards only, and only for the markers of [Mark deploys in CloudWatch and Coralogix](how-to/mark-deploys-in-cloudwatch-and-coralogix.md); an unnamed dashboard is never read or written. The Coralogix API key is a stored secret that the orchestrator's own identity reads, as it reads the webhook signing secret. Yumdrake never logs it or puts it in an error. The Grafana service account token and the Datadog API key are stored secrets read the same way, and never logged or put in an error. The Grafana address follows the webhook address rules, so a private network is reached only through `YUMDRAKE_WEBHOOK_ALLOW`.

## What run-code isolates, and what it does not

A `run-code` step runs the job's own code, so whoever can write a job file can run code. Yumdrake limits what that code can reach:

- **Isolated.** The code runs in its own Fargate task, not on the runner. It receives no AWS credentials of the runner and none of a deployment role; its task definition holds no environment. It can read and write only the workspace entries it was given links for: one link to download each entry it may read and one to upload each path it keeps. Those links expire shortly after the step ends, and Yumdrake deletes the script that holds them as soon as the task runs. It sees no other run's files and no other service's workspace. Placeholders are never pasted into its code, so a version or a var cannot change what the code is.
- **Not isolated.** The code can reach whatever the task's network reaches: the internet, if the subnets have a route to it, and any internal address the security groups allow. Give the task's security groups no route to Yumdrake's PostgreSQL, Valkey or API. The code can send anything it can read (the files of its workspace, its `env`, the vars of the service) to a place it chooses. If you set a task role, the code has that role. The image is whatever the job names; pin it by digest when the tags in its registry can move. A kept output is checked against what the step recorded, but what the code writes there is the code's own choice, and the plan shows only the code's hash.
- **Cost and time.** A step is bounded by its `timeout` (at most 6 hours) and its size. A task that runs longer is stopped.

Treat a `run-code` step as you treat a CI job: people who can change job files can run code in your account.

### Tasks in an environment's account

By default a `run-code` task runs in Yumdrake's own account. A step with `run_in` runs it in a run location of the environment's account instead, so the code can reach that account's private network (a database, for example) without any network link from the DevOps account. What changes, and what does not:

- **Where a task may run is fixed in the inventory.** A run location (`accounts[].run_locations` in `accounts.yaml`) names the cluster, subnets, security groups, roles and log group. A job file only names the location; it cannot choose subnets, security groups or roles. When the files are read, every account the job may run in must have the location, and a `read_only` account cannot have one.
- **Nothing connects in.** The runner only calls the AWS API with the account's deployment role, and the task only makes outbound connections. The workspace stays in Yumdrake's bucket and the task reaches it through presigned links only.
- **The deployment role does more.** It may describe the location's cluster, run the `yumdrake-run-code-*` task definitions there, observe and stop its tasks, read its log group, read the job secrets to mask them, and pass the location's execution role to ECS. Give it nothing beyond that; the Terraform example (`enable_run_location`) shows the statements. A person who can write a job file can run code with the network and the roles of the location, so name only locations whose network and roles you would give to a CI job.
- **Secrets stay in the task's account.** A step may only use a secret of the account its task runs in, and ECS reads it there with the location's execution role. See [Manage secrets](how-to/manage-secrets.md#where-a-secret-may-be-used).
- **No cache.** `cache: true` is refused with `run_in` (`run_in cannot be used together with cache: true: a reused build starts no task, so there is nowhere to run it`), because a reused result would skip work that exists for its side effect.
- **The start-up link is visible for a short time.** The task override carries the presigned link to the start-up script, so anyone in that account who may call `ecs:DescribeTasks` on the task can see the link until the runner deletes the script. The runner deletes it about one poll interval after it first sees the task running (at once if the task has already stopped), and again at the end of the step.

## What ssm-command can reach

An `ssm-command` step runs a shell command as **root** on EC2 instances, with that instance's role, network and disk. It is not isolated: unlike `run-code`, there is no separate task and no sandbox between the command and the instance.

- **Who can write it.** Whoever can change a job file, a steps file it includes, or the `ec2` tags of a service file can run a command as root on every instance those tags select, in any environment the job may run in. Protect those files as you would the root access of the instances.
- **What limits it, in this order.**
  1. Review of the config repository: protect job, steps and service files as you protect the code that deploys.
  2. Environment approvals: the plan shows the whole command, and the approver must read it.
  3. IAM: grant `ssm:SendCommand` only on the document `arn:aws:ssm:<region>::document/AWS-RunShellScript` and on instances that carry a tag you choose (condition `ssm:resourceTag/<key>`), so a job cannot reach an instance you did not opt in.
- **Run starters cannot change the command.** People who only start runs, and webhook triggers, cannot change the command. Inputs and vars reach it only through `env`, and each value is quoted.
- **The command stays in SSM.** The command text and env values stay in the account's SSM command history for 30 days, readable with `ssm:ListCommands`. Never write a secret in `command` or `env`; let the command read it with the instance's role. Yumdrake masks only the values of secrets that the run's `run-code` steps use. What the command fetches itself is unknown to Yumdrake, so the command must not print it.
- **Output is shown.** The output lines of each instance are shown to everyone who can see the run.
- **One caller.** Only the runner calls SSM, with the account's deployment role; the orchestrator never does.

## Secrets in run-code steps

A step's `secrets` give the code values from AWS Secrets Manager as environment variables. The value never passes through Yumdrake's database, API, plan, manifest, audit log or run log: the plan pins the ARN, ECS reads the value with the execution role when the task starts, and the runner reads it once into memory only to mask it. Errors name the secret and the AWS error code, never the value. Rotation reminders and the plan warnings for overdue secrets carry only names, owners and dates, never a value or an ARN.

Masking has two layers. In the task, the code's stdout and stderr go through an `awk` filter that replaces the value, its base64 forms and each line of a multi-line value with `***` before they reach CloudWatch Logs; the task fails before the code runs if the filter cannot run. In the runner, the log is masked again when it is copied into the run log. A value shorter than 4 characters is refused, because masking it would destroy the log.

What it does not protect against:

- **A job that means to leak.** Code that reverses, splits, re-encodes or otherwise transforms the value, or sends it to another place (the network, the kept files of the workspace, a file the next step reads), defeats masking. Anyone who can write a job file can read every secret that job may name. Limit who can change job files, and give each secret only the access it needs. Defining a secret on the **Secrets** screen (`manage_secrets`) makes it usable by every job.
- **A task role.** If you give the code a task role, it may be able to read other secrets itself.
- **The container environment.** Anyone who can read the task's environment on the host (the code can) sees the value; ECS API access does not show it.
- **Fields of a JSON secret** printed on their own, and **binary output**, which the filter alters.

**The orchestrator reads the secret that signs a webhook** (`notify.webhook.secret`), with its own role, only when a call is sent. The value is kept in memory for the call and never stored, logged or shown. Give the orchestrator role `secretsmanager:GetSecretValue` on the same prefix (the Terraform example does it with `enable_webhook_secrets`).

The execution role and the runner's role need `secretsmanager:GetSecretValue` only on `yumdrake-jobs/*` (and `kms:Decrypt` for a customer-managed key); see [Manage secrets](how-to/manage-secrets.md#what-you-need-in-aws). For a task in an environment's account they are the location's execution role and that account's deployment role, on that account's secrets. The runner's own recheck compares the pinned ARN's account with the account the task runs in before anything starts, so a changed manifest cannot send a secret to another account's task.

With `YUMDRAKE_SECRETS_PREFIX=*` any secret name is allowed, in every account a secret may be in, so IAM is the only limit on what a job can read, and anyone with `manage_secrets` can make any readable secret usable by every job. Limit the two roles by a tag on the secret (for example `secretsmanager:ResourceTag/yumdrake_job` equal to `yes`) and deny the deployment's own secrets explicitly; see [Allow any secret name](how-to/manage-secrets.md#allow-any-secret-name).

## Terragrunt steps

A `terragrunt-plan` or `terragrunt-apply` step runs Terragrunt in a one-off task of a run location. Terraform in that task uses the location's AWS identity and nothing else:

- **Credentials.** The task gets the run location's task role, which is Terraform's AWS identity. No credential comes from Admin, Terragrunt: its settings hold an image and names, never a key. Give the task role only what the units may change.
- **The image.** The image is pinned by digest. A step may use only the image that Admin, Terragrunt sets or one of its other images (`image is allowed <step>` in the plan). Admin refuses any image that is not pinned by digest.
- **Plan files hold secrets.** A plan file and its `show -json` can hold the values of resources and outputs, passwords included. Yumdrake treats both as secret:
  - The task encrypts each plan file and each `show -json` with `openssl enc -aes-256-cbc`, under a random 32-byte key that is made for each leg. Files leave the task only encrypted.
  - The key reaches the task only in its start-up script, which the runner deletes once the task runs. The key is passed as `YD_TG_PLAN_KEY`, and its value is masked as `***` in the copied log.
  - The leg keeps the key only wrapped by the runner's cipher (purpose `terragrunt-plan-key`), in its checkpoint. The database never holds it in clear.
  - Each file comes back to the runner through a presigned link pinned to the exact object (its ETag), so a file that changed in the workspace is refused. CBC alone does not authenticate the data; the pin is what stops a swapped file.
- **Links.** Files reach the task and come back only through presigned links, each pinned to the object it was made for. The start-up link has the same visibility caveat as run-code (see [Tasks in an environment's account](#tasks-in-an-environments-account)): anyone in the account who may call `ecs:DescribeTasks` on the task can see it until the runner deletes the script.
- **What the run page shows.** Only addresses and counts: how many resources each unit adds, changes and destroys, and their addresses. Never a value, and never a plan file or a key.
- **Deletion.** Plan files are deleted at the end of the run (the default), or at the end of each leg, as Admin, Terragrunt sets it (`plan_retention`).
- **Outputs.** The apply gives only the outputs that a job lists in `outputs`. An output the plan marks sensitive is never given: the leg fails before the approval.
- **The apply applies the saved plan.** It applies exactly the plan files that the approved plan wrote, at the same commit. It never plans again. A stale plan fails the leg, and the change has to be planned and approved again.
- **The plan task runs the repository's code.** It runs the repository's HCL, hooks and `run_cmd` with the run location's role before any approval is asked, so review changes to the repository as code.
- **A timed-out apply.** An apply that passes its timeout is stopped; Terraform may leave its state lock, which you remove with `terragrunt force-unlock`.
- **Who can change what.** Whoever can write a job file can run Terraform with the role of its run location. Protect job files as you protect the code that deploys, name only run locations whose roles you would give to a CI job, and put `approve` on every `terragrunt-apply` so that a person reads the plan before it is applied.

## Kubernetes steps

A `k8s-job`, `k8s-restart`, `k8s-scale`, `k8s-shutdown`, `k8s-resume`, `k8s-wait`, `k8s-apply` or `k8s-cronjob` step runs `kubectl` in a one-off task of a run location, with the image and the allowed clusters of Admin, Helm and the `kubectl` version that Admin, Helm pins.

- **Identity.** The task reaches the cluster only as the run location's task role, through its EKS access entry. Whatever that role may do in a namespace, a job file that names the run location may do. Give the role Kubernetes permissions in the namespaces its steps need and no more: the [minimal rules for each step](how-to/run-kubernetes-steps-from-a-job.md#give-the-task-role-access-to-the-cluster) include no rule on `secrets`.
- **What leaves a task.** Only kinds, names, counts, statuses and replica numbers. Secret and ConfigMap data are never printed or kept. `k8s-apply` does read the rendered manifests, and `kubectl diff` fetches the live objects, but nothing of them leaves the task except the SHA-256 of the render and of the diff body. Environment values, rendered manifests and diffs are never printed or kept. `kubectl`'s own error lines are printed with every "…", '…' and `…` span redacted (an unterminated quote hides the rest of the line).
- **A failed Job's log.** The last 50 lines of the log of a `k8s-job` (or a waited `k8s-cronjob` trigger) that failed or timed out are printed to the step's log, with control characters removed and each line cut to 500 bytes. Nothing is kept from a Job that succeeds. A Job that prints a secret to its log copies it into the run's log when it fails, so a Job should not print one.
- **Namespace boundary.** The namespace is required, `default` is refused (also once placeholders are filled in), and a manifest that names another namespace or holds a cluster-wide kind is refused. A role that may not read namespaces still works: the task stops on a missing namespace only when the cluster says it does not exist.
- **Stale is refused.** `k8s-scale`, `k8s-shutdown`, `k8s-resume` and `k8s-apply` change exactly what their inspect task found: when the cluster moved, or the render's SHA-256 or the live diff's differs, the act task stops and changes nothing.
- **Prune scope.** `k8s-apply` deletes nothing unless `allow_prune: true`, and then only objects that carry its own `yumdrake.io/apply-set` label, which it put on what it applied. An object it did not create is never pruned, and neither is one that has an owner, such as a ReplicaSet of a Deployment.
- **Shutdown deletes nothing.** `k8s-shutdown` scales to 0 and suspends, recording what it changed in the annotation `yumdrake.io/resume` (`replicas=<n>/run=<id>` or `suspend=<true|false>/run=<id>`). The annotation holds a replica number or a suspend flag and the id of the run, nothing else. It never changes or deletes an HorizontalPodAutoscaler: the HPAs are only listed in the inspection.
- **Jobs clean up.** Every Job Yumdrake creates gets `ttlSecondsAfterFinished: 3600`, the labels `yumdrake.io/run` and `yumdrake.io/step`, and is deleted when the run is cancelled or the wait times out. A Job that failed is left until its time to live ends.
- **Who can change what.** Whoever can write a job file can run `kubectl` with the role of its run location. Protect job files as you protect the code that deploys, and put `approve` on each step that must be reviewed. The lock on each changing step keeps two runs from changing one object at once, and `k8s-shutdown` and `k8s-resume` lock the whole namespace.
- **No restore.** Yumdrake does not undo a k8s change. A restore lists the leg as not undone; `k8s-resume` is the inverse of `k8s-shutdown`.

## Helm steps

A `helm-diff`, `helm-upgrade`, `helm-rollback` or `helm-uninstall` step runs Helm in a one-off task of a run location. The task reaches the cluster only with the location's task role, through its EKS access entry. Admin, Helm holds an image, exact versions, the clusters per run location and the private repositories, and no cluster credential.

- **Values and manifests stay in the task.** The chart's rendered manifests, the values files and the `set` values never leave it. The inspect task keeps a summary of the change (the kind, namespace, name and change of each resource, and counts) and the release's revision, and a SHA-256 of the full diff, which it computes and never prints.
- **Private repositories.** A repository's password is encrypted under `helm-repository` and decrypted only by the orchestrator and the runner. The runner gives the user name and the password to the task as masked variables, so neither reaches the copied log, the leg's outcome or the audit record. A password that cannot be read fails the leg.
- **Stale is refused.** The act task pulls the chart again and refuses to upgrade or roll back unless the chart digest, the release's revision and the diff's hash are the ones the inspect task found. Nothing changes in that case.
- **What the run page shows.** Kinds, names, change types and counts. Never a value, a manifest or a credential.
- **The plan holds the `set` values.** A step's `set` values are part of the run's plan, so anyone who can view the run's plan through the API can read them; the web app shows only the keys. Never put a secret in `set`. The contents of values files and the rendered manifests never leave the task.
- **Helm's errors.** Helm's own error lines are printed to the log with quoted values redacted. A chart's own `fail` or `required` message is printed as the chart wrote it, so a chart should not put a secret in its messages.
- **Who can change what.** Whoever can write a job file can run Helm with the role of its run location. Protect job files as you protect the code that deploys, name only run locations whose roles you would give to a CI job, and put `approve` on `helm-uninstall` and on each `helm-upgrade` or `helm-rollback` that must be reviewed before it changes a release.
- **No restore.** Yumdrake does not undo a Helm change. A restore lists the leg as not undone.

## The github-workflow step

A `github-workflow` step copies the logs of the GitHub Actions run into the leg's log in Yumdrake (see [the YAML reference](yaml-reference.md#github-workflow)).

- **Who sees the lines.** Anyone who may see the run's log in Yumdrake (`view_logs`) sees them, also a person who has no access to the repository in GitHub. The lines are stored like any other log line and archived with the run.
- **Masking.** GitHub hides only the secrets that are registered in GitHub, as `***`. Yumdrake does not hide anything more in these lines. A workflow that prints a secret in another form, or one it never registered, puts it into the run's log. Do not print secrets in a workflow that a Yumdrake step runs.
- **The credential stays with GitHub.** GitHub answers the request for a step's log with a signed address on another host. Yumdrake follows it without the connection's token. The signed address is never written to a log line or an error.
- **Bounds.** At most 10,000 lines and 32 MiB of one step's log are read, and a line is cut at 16 KiB.

## Webhooks of jobs

`notify.webhook` makes the **orchestrator** call an address chosen by whoever writes the job, and the orchestrator sits next to the database, the cache and the internal API. What stops it:

- Only `https` addresses, with no user name or password and no placeholders; at most 500 characters.
- Loopback, link-local (including the cloud metadata service), unspecified and multicast addresses are refused, and so are **private** ranges (`10/8`, `172.16/12`, `192.168/16`, `100.64/10`, `fc00::/7`) unless the operator lists the host or network in `YUMDRAKE_WEBHOOK_ALLOW`. A private address written as an IP in the file is refused when the file is read. The name is resolved once, every resolved address is checked, the connection goes to the checked address, and the address is checked again at connect time.
- No redirects, no proxy from the environment, a 10 second timeout, at most four calls at once, and at most 1 KiB of the answer is read and none is kept.
- A job author sees only `HTTP <status>`, or `could not reach the address`, or `could not sign the request`. The cause (which address was refused, which name did not resolve) goes to the orchestrator's log only, so the author cannot map the network by trying addresses.
- The body holds no secret and no log line; the signature uses a secret the job names, which an administrator must have defined (Admin, Secrets).

Allow only what you mean in `YUMDRAKE_WEBHOOK_ALLOW`. Prefer a network (CIDR) that holds only the receivers: an allowed host name may resolve to any private address, including that of Yumdrake's own PostgreSQL, Valkey or API (the job author controls the name's DNS answer), and never list a range that holds them.

## The URL check of verify

A `verify` step with a `url` makes the runner call an address chosen by whoever writes the job. The runner refuses loopback, link-local (including the cloud metadata service), unspecified and multicast addresses, and resolves a name once, then connects to the address it checked. Private ranges are allowed on purpose. Everything the runner's network can reach in them can be called by a job author, and a status or a text match can tell the author whether it answered. Deny what must stay out of reach with `YUMDRAKE_VERIFY_URL_DENY`: **at least the addresses of Yumdrake's own PostgreSQL, Valkey and API**, and any internal service whose answer should not be probed. With `YUMDRAKE_VERIFY_URL_ALLOW` you can instead list the only hosts and ranges a job may ask. A refused address fails the step with `the URL resolves to an address verify may not call` or `the URL is not allowed by the runner's settings`. The answer is never logged.

## The http-request step

An `http-request` step makes the runner send a request to an address chosen by whoever writes the job, with data and secrets of the job, so the runner's network and its secrets are what is at stake. What stops abuse:

- **The address.** Loopback, link-local (including the cloud metadata service), unspecified and multicast addresses are never allowed, also in IPv4-mapped forms. Private ranges (`10/8`, `172.16/12`, `192.168/16`, `100.64/10`, `fc00::/7`) are refused unless the operator lists the host or network in `YUMDRAKE_HTTP_REQUEST_ALLOW`, the opposite default from `verify`, because this step writes. A private address written as an IP in the file is refused when the file is read. The name is resolved once when the run is planned (nothing is connected), every address is judged, and again when the request is sent: the connection goes to the checked address, and a name that resolves differently at send time than at plan time is judged again. Allow only what you mean, and prefer a network (CIDR) that holds only the receivers: an allowed host name may resolve to any private address, including that of Yumdrake's own PostgreSQL, Valkey or API, because the job author controls the DNS answer. The `verify` lists and `YUMDRAKE_WEBHOOK_ALLOW` do not apply.
- **Only the fixed parts shape the request.** The method is one of `POST`, `PUT`, `PATCH` and `DELETE`, the address and the header names come from the files, and the address takes no input or output. Whoever starts a run can only change values inside the JSON body, where they are one escaped string. The plan shows exactly what will be sent, so the approver sees it, except the values of the secrets.
- **Secrets travel only in headers, over `https`.** A credential header (`Authorization`, `Cookie`, `X-Api-Key` and the like) cannot be written in `headers`; it has to come from `secrets`. A step with secrets needs an `https` address, with the trust store of the runner's image, no way to skip the check and no client certificate. A redirect is never followed, so the body and the secret headers cannot reach a second address; a `3xx` is the answer. A secret value with a line break cannot be sent, so it cannot add a header.
- **The answer.** At most 1 MiB is read, its headers are neither kept nor logged, and the part that is kept (4096 characters, 2000 in the log, 1024 in the `result` output) is masked with every secret of the run before it is recorded, so a server that echoes the header back does not put the secret in the log or an output. As everywhere, masking guards against accidents: a job author can send a secret to any address the runner may call, so give secrets only to people who may write jobs (see [Secrets in run-code steps](#secrets-in-run-code-steps)).
- **What a job author learns.** The log and the outcome show the address without its query, which may carry a token, and the failure text is worded by Yumdrake (`could not reach <url>`, `TLS error`, `no such host`, and the refused-address messages `the URL resolves to …`, which read as the plan does) so that the author cannot map the runner's network by trying addresses. The answer of the other system is shown, masked, to everyone who can see the run, so do not point a step at an address that answers with private data.
- **Once.** A request is never sent twice by Yumdrake: not on a restart, a takeover or Check again. A request that got no answer ends `unknown` and waits for a person. See [Handle a failed or unknown run](how-to/handle-a-failed-or-unknown-run.md).

It needs no AWS permission that is not already there: the runner reads job secrets in its own account to mask them, and nothing more is added to the role. The runner needs a network path to the address, so the security groups of the runner decide how far a job can reach.

## TerraDuckTel connections

A TerraDuckTel connection holds one API key of a TerraDuckTel server. The key is stored encrypted under its own purpose, `terraducktel-connection`, and only the orchestrator and the runner decrypt it.

- **Masked.** An administrator enters the key once. It is shown afterwards only as `tdt_…` and its last four characters. The API never returns it, and no log line or audit record holds it. An empty key field on edit keeps the stored key.
- **Addresses.** Only `https`, or `http` to a loopback address (`localhost`, `127.0.0.0/8`, `::1`). Private addresses are allowed, because an administrator sets them. Redirects are never followed, so the key's `Authorization` header never reaches a second address.
- **The key's rights.** Use an apply key, with an allowlist of the workspaces the jobs need, and an expiry. A key without an allowlist reaches every workspace of its business unit. A higher tier than the steps need gives a job more than it needs.
- **Secret variables.** A `secret_variables` value is pinned at plan time to the ARN of its Secrets Manager secret, as in [run-code](#secrets-in-run-code-steps). The runner reads it just before it creates the run, sends it to TerraDuckTel as a secret, and never logs it. Whoever writes a job can name any secret that job may read, so limit this as for `run-code`.
- **Approval.** `approve:` names `groups` (Yumdrake group names) and/or `users` (email addresses), at least one entry, no placeholders. It only narrows who may approve: an approver also needs the approve grant for the run's environment. The people named approve the plan in Yumdrake, between the plan and the apply. The person who started the run never counts, administrators included. An approval given in TerraDuckTel itself is not stopped by Yumdrake; the step records who gave it and sends an alert.
- **No restore.** Yumdrake does not undo a Terraform apply. A restore lists the step as not undone.

## Snyk connection

The Snyk connection holds one API token of a read-only service account in your Snyk organization. The token is stored encrypted under its own purpose, `snyk-connection`, and only the orchestrator and the runner decrypt it.

- **Masked.** An administrator enters the token once. It is never shown again; afterwards only its last four characters are shown, and only for a token of 12 characters or more. The API never returns it, and no log line, error or audit record holds it.
- **Region.** The region is `us` (api.snyk.io), `eu` (api.eu.snyk.io) or `au` (api.au.snyk.io). Changing the region needs the token to be entered again.
- **Redirects.** The client never follows a redirect, so the token's `Authorization` header never reaches a second address.
- **The token's rights.** Use a read-only service account. It needs to view the organization, its projects, the project snapshots and the container images.

## Changing another AWS account

A job may read from any connected account. A step that changes another account (`put`, `delete`, `s3-publish`, `cf-invalidation`) needs the job to be allowed in an environment of that account, the person who starts the run needs `run` in every such environment, and the run follows those environments' approvals and freezes. See [Concepts](concepts.md#changing-another-aws-account). The rule guards the boundary between accounts. It does not separate environments of one account, it does not look inside the account (the role decides which bucket of that account a step may write), and it does not cover a `run-code` step. Every S3 request made with a connected account's credential carries that account as the expected bucket owner, so a step cannot use one account's role to change a bucket that another account owns, even when that bucket's policy allows it: the bucket must be owned by the account the step names. (Yumdrake's own buckets, the workspace, the artifact store and the log archive, are reached with its own identity and are not bound this way. The local emulator ignores the check.)

## Environments that share an AWS account

Permissions can be limited by label, environment or folder, but the AWS side cannot: an AWS account has one deployment connection, so every environment in that account is deployed with the same deployment role, whatever the labels say. Two environments with different labels in one AWS account are therefore separated only by Yumdrake's own checks. Anyone who can change the role's reach, or who controls an inventory file, can make one label's jobs touch the other's resources.

Yumdrake closes the obvious route: the inventory is refused when one ECS service, or one env-file or TOML destination, appears under more than one environment, and a TOML source cannot be another environment's destination. It does not warn about accounts shared between labels. When labels must be kept apart for real, put them in **separate AWS accounts**, each with its own connection and a deployment role scoped to that label's clusters, services, repositories and buckets.

## A job's folder is pinned, not taken from the file

Permissions limited to a folder (`run`, `restore`, `cancel`, `approve`, `view_logs`) are checked against the folder the job is in. If the `folder:` line of the job file moved the job, whoever can change that file, directly or through a review, could put a job into a folder where they hold `run` and then run it. So the folder is read from the file only when the job is registered (which needs `manage_jobs` on that folder) and is pinned after that. When a later commit names another folder, the sync applies the rest of the file, keeps the job where it is and shows a notice on the job page and in `yumdrake jobs show`. A person who holds `manage_jobs` on both the job's folder and the folder the file names accepts the move by pressing **Re-read from GitHub** on the job page; the move is audited as `job.folder_change` with that person as the actor. A job file can still change the capitals of the name of the folder its job is in (`Preprod` to `PreProd`) when every job file in that folder agrees; the sync audits it as `folder.rename`. It cannot rename a folder its job is not in, and the folder keeps its id, so no permission changes. Today `manage_jobs` cannot be limited to a folder, so in practice a global `manage_jobs` grant or an administrator accepts moves. Jobs registered before this rule keep the folder they are in. A job that has no folder (registered from a file with no usable `folder:` line, or an old row) is never placed by the automatic sync either: the folder its file names is only recorded as pending, and it takes someone with an unscoped `manage_jobs` grant (who must also be allowed in the named folder) pressing Re-read to place it. Until then no folder-limited permission reaches it.

## Accepted risk: a service account's token is a second identity

A token of a `service` account acts as that account. Whoever holds the token (a global admin mints it) also has their own account, and can start a run with one identity and approve it with the other. The rule that the approver must not be the person who started the run compares identities, not people, and Yumdrake cannot tell that two identities belong to one person. It is an accepted risk. Reduce it by keeping the number of global admins small, by giving a service account only the actions its pipeline needs (never the approve action), and by reading the audit log, where the admin who minted each token is recorded.

## Encryption and KMS purposes

Stored secrets are encrypted before they reach the database: GitHub tokens and App keys, TerraDuckTel API keys, Helm repository passwords, AWS access keys, the Snyk token, the Slack token and the SAML keys. Config copies and archived logs are encrypted when they are written to a directory.

Connection secrets stay write-only when an administrator edits a connection. Edits never return a secret. An empty secret field keeps the stored ciphertext as it is; a new secret is encrypted under the same purpose as the one it replaces. The audit record of an edit (`connection.update` for GitHub, `aws_account.update` for AWS) lists the connection and the names of the fields that changed, never their values.

There are two modes (`YUMDRAKE_SECRETS_MODE`):

- `local`: AES-256-GCM with keys from the environment. Simple, and what the Compose setup uses. Each service has its own key, and AWS deployment credentials are sealed to the runner's public key (X25519), so the orchestrator can store them but holds nothing that opens them; see [Secrets](configuration.md#secrets). Losing a key loses what it encrypted, and the keys are on the same host.
- `kms`: AWS KMS with `YUMDRAKE_KMS_KEY_ID`. Every encryption carries the encryption context `{"purpose": <name>}`, so IAM and the key policy decide who can decrypt which purpose.

| Purpose | Holds | Decrypted by |
| --- | --- | --- |
| `aws-discovery` | Discovery access keys | Orchestrator |
| `aws-deploy` | Deployment access keys | **Runner only** |
| `github-connection` | GitHub tokens and App private keys | Orchestrator and runner |
| `terraducktel-connection` | TerraDuckTel API keys | Orchestrator and runner |
| `snyk-connection` | Snyk API token | Orchestrator and runner |
| `helm-repository` | Passwords of private Helm chart repositories | Orchestrator and runner |
| `slack` | The Slack bot token | Orchestrator |
| `saml-sp-key` | The SAML signing key | Orchestrator |
| `saml-relay-key` | The key that seals SAML sign-in state | Orchestrator |
| `terragrunt-plan-key` | The key a Terragrunt leg encrypts its plan files with, kept in the leg's checkpoint | **Runner only** (encrypts and decrypts) |
| `artifact` | Config copies stored in a directory | Runner |
| `log-archive` | Archived logs stored in a directory | Orchestrator |

All but the last two are what the Terraform example lists. The last two exist only when you store copies or archives in a directory; the example uses S3 buckets instead (config copies with the `config_copies` KMS key, logs with S3-managed keys).

In `kms` mode, the orchestrator's `kms:Decrypt` grant must carry a condition on `kms:EncryptionContext:purpose` that **excludes** `aws-deploy`. The orchestrator may `kms:Encrypt` that purpose, but only the runner's grant may decrypt it. The example's `kms.tf` and `iam.tf` do this.

Env file **values** are never stored in a plan, a log or the audit log. Plans show key names only. The copy of a config file kept for restore is encrypted and deleted after 30 days.

Two public encryption keys exist in the repository, for the demo and for the development stack. Both services refuse them unless `YUMDRAKE_ENV=dev`, and the orchestrator refuses `dev` unless the public URL is on `localhost` or `127.0.0.1`. Never use their values.

## Webhook triggers

`POST /api/v1/triggers/{id}/fire` is the only unauthenticated write. The signature is the credential: HMAC-SHA256 over `<timestamp>.<raw body>` with the key kept in AWS Secrets Manager (named by a secret entry; Yumdrake stores only the reference), compared with `hmac.Equal`. Before anything expensive the server reads at most 16 KiB, checks that the timestamp is within 5 minutes, and checks the signature; only signed requests count against the limit of 10 a minute per trigger and are remembered to refuse a replay, so unsigned traffic cannot use up a trigger's allowance. An unknown trigger, a trigger of another kind, a missing secret and a wrong signature get the same `401` and do the same work (the unknown case with a stand-in key); the AWS read of a real key may be cached for a minute, so timing is not guaranteed equal to the microsecond. The key, the signature and the body are never logged. A request can never set the environment, the services or the job; the run is requested by the trigger's owner and passes every check theirs would, so a webhook cannot do more than its owner. A trigger is switched off when its own block or its group's services change, not when the job's steps change (as with schedules): whoever holds the webhook key can start runs of whatever the job file says now, as the person who switched the trigger on, so treat the key like that person's ability to run the job in that environment. The orchestrator reads the key with its own role, the one that signs a `notify.webhook` (the secret must be in the secrets account under the secrets prefix; `enable_webhook_secrets` in the Terraform example). The two webhooks are different things: `notify.webhook` is Yumdrake calling out, a `webhook` trigger is a caller starting a run, and a request to it never reaches the address rules of the first.

## Calendar links

A calendar link (`/api/v1/ical/{token}.ics`) lets a calendar app read a person's freezes and scheduled runs without signing in, so the link is a password. Yumdrake keeps only the SHA-256 hash of its token, shows the link once when it is made, and does not write it to the log: a failed fetch logs the user id and the error, never the token. Every fetch checks the person again, so a disabled or deleted account, or a SAML sign-in that is too old, stops the feed at once. A person may fetch their feed at most 10 times in 10 minutes. Making a new link replaces the old one, and turning the link off takes it away. Because the token is in the path, front-end access logs (reverse proxy, load balancer, ingress) record the link: restrict or scrub those logs for `/api/v1/ical/`. Every "no such feed" case (unknown or malformed link, disabled or deleted person, stale SSO) gives the same `404` body; a `429` or `503` can come before the person is checked. Do not paste a link into a chat, a ticket or a shared calendar. See [Subscribe to the calendar](how-to/subscribe-to-the-calendar.md).

## Mid-run approvals

An `approval` step pauses a run until people approve it (see [approval](yaml-reference.md#approval)). What keeps that a real second opinion:

- **Separation of duties.** The person who started a run never counts as an approver, for a mid-run approval or for a job approval whose job sets `approval.from`. This includes administrators. One rejection ends the request, and each person decides once. A job approval whose label no `approval.from` entry names keeps the plain rules, where an administrator may approve their own run.
- **Narrowing only.** `from` on a step, or `approval.from` on a job, can only narrow who may approve. An approver also needs the `approve` grant for the environment, so a `from` list never gives anyone approval rights they did not have. Administrators are bound by `from` too. Rejecting a job approval needs only `approve`; rejecting a mid-run approval also needs the person to be named in `from`.
- **Audit.** Each approve, reject and expire is recorded as `step_approval.approve`, `step_approval.reject` and `step_approval.expire`.
- **The runner cannot decide.** The runner that holds the run's leg can open a request and cancel its own, and it waits for the answer. It never records a decision: votes are written by the orchestrator only, when an approver acts.

See [Ask for approval in the middle of a run](how-to/ask-for-approval-in-the-middle-of-a-run.md).

## The audit log

Every change is written to an append-only log: sign-ins and failures, token creation and revocation, user, group, grant and mapping changes, connections (including `terraducktel_connection.update` and `snyk_connection.update`), freezes, Slack and SSO changes, inventory and job changes, and every run action (create, start, cancel, approve, reject, restore, reconcile, check again, release locks). It never contains passwords, tokens, keys or secret values. Read it under **Admin, Audit log** with `view_audit`, or with `GET /api/v1/admin/audit`. The log is never pruned.

Each event is also chained: it carries the hash of the event before it, so a changed or removed event breaks the chain. `yumdrake-orchestrator verify-audit` checks the chain in the database. The chain only proves something against a copy kept outside Yumdrake, so you can also send each event to an S3 bucket with Object Lock, a CloudWatch Logs group or a signed webhook. See [Stream the audit log](how-to/stream-the-audit-log.md).

## What data leaves the system

Yumdrake makes calls only to the services you connect, and sends telemetry only where you turn it on.

| To | What | Why |
| --- | --- | --- |
| GitHub (`api.github.com`, or your `YUMDRAKE_GITHUB_API_URL`) | Read requests for the inventory, jobs and env files, with your token. A `github-workflow` step also sends the request that starts the workflow, and reads the run, its jobs and the logs of its steps | Reading your YAML and config, and running a workflow |
| AWS (STS, ECS, ECR, S3, KMS) | The API calls of discovery and deployment | Planning and deploying |
| Slack (`slack.com/api`) | Short messages: job title, environment, versions, who, the outcome, failed service names with a short reason, and a link to the run | Notifications, only if you set it up and a job names a channel |
| Your identity provider | A SAML sign-in request, from the user's browser | SSO, only if you set it up |
| Let's Encrypt | Certificate requests from Caddy | The Compose HTTPS front |
| The model provider you chose (Amazon Bedrock, Anthropic API, OpenAI or Gemini), only if the assistant is on | The question, the page it was asked from and the tool results of a turn, redacted as the label's policy requires; Bedrock calls stay in the one region you set | Answering questions in the assistant panel |
| The OTLP endpoint you set with `OTEL_EXPORTER_OTLP_*`, only with `YUMDRAKE_TRACES=otlp` | Span names, times and the attributes listed in [Attributes](operations.md#attributes) | Tracing of runs |
| Your audit stream target: an S3 bucket, a CloudWatch log group or a webhook URL, only if you set `YUMDRAKE_AUDIT_*` | Every audit event, as the same fields the audit log holds, with its chain fields. Never a password, token, key or secret value | A copy you keep outside Yumdrake, so a change to the database can be shown |

Messages to Slack never contain env file values, log text or raw error bodies, and are escaped so a job title cannot ping a channel.

Spans never hold env file values, log text, inputs, plans or secrets. Besides names and ids, the only text a span carries is the short failure reason of a failed leg, which Slack messages already carry. See [What is never sent](operations.md#what-is-never-sent).

**The metrics listener.** With `prometheus` in `YUMDRAKE_METRICS`, `/metrics` has a port of its own, `YUMDRAKE_METRICS_ADDR` (`:9464` by default). It is not the API port and it is not behind the public load balancer. Compose does not publish it, and the Terraform example opens it only to a security group you name. It needs no login by default. Set `YUMDRAKE_METRICS_TOKEN` (at least 32 characters) to require a bearer token. The listener shows environment names and counts of runs, legs, runners and notifications. It never shows secrets, run inputs or log text.

## The assistant

The assistant explains failed runs, summarises plans, answers questions about state and proposes `run`, `re-run failed` and `cancel` for the person to confirm. It reads as the person who asks and writes nothing itself. The trust path is browser, then orchestrator, then the assistant, then the model provider. It exists only when the orchestrator has its URL and shared key, and an administrator must still turn it on.

Rules that hold the line:

- **Reach equals the person's.** Each turn gets its own delegated token: limited, read-only, `GET` or `HEAD` only, valid for 5 minutes, and revoked when the answer ends, however it ends. It can call only an allow-listed set of routes. Tokens, live run events, the CLI routes, every admin route except the audit list, system health and the assistant's own routes are refused, and a route added later is refused by default. Its reach is the person's own read permissions, so a grant the person loses during a turn stops working on the next read. The token never appears in anyone's token list and is not audited as `token.create`. A turn can be started only from a browser session, never with a token.
- **`use_assistant` controls who may ask.** It is a grant scoped by label, environment and folder, like `run`. No group holds it when the feature is installed, and only a global admin can grant it. To ask from a page about one run, job or approval, the person needs it on that target, and the assistant's reads of that run or job need it too. Asking from Overview needs it on at least one scope.
- **Live AWS reads.** Three routes read one service in one environment live (`GET /api/v1/services/{name}/live/health`, `.../live/stopped-tasks` and `.../live/logs`, with the `environment` query parameter). They use the read-only discovery role under the session name `yumdrake-orchestrator-livecheck`, never the deployment role, and they are bounded: 10 seconds, at most 20 service events, 10 stopped tasks, 5 log groups, 3 pages per group, 1 to 60 minutes and 1 to 100 lines of at most 500 characters each, 24,000 bytes in all, and a text filter of at most 200 characters. An AWS failure is reported by its error code, never by its message. For the assistant, the person needs `use_assistant` on the environment (and `view_logs` on it for the logs), the label's data policy must allow the provider, and every read is audited as `assistant.read` with the service and environment. The tool category `live_aws` (get_service_health, get_stopped_tasks, tail_service_logs) is **off by default** (an upgrade switches it off in stored settings too); while it or one of its tools is off, the assistant's read of the matching route is refused with `403 assistant_feature_off`. People can still use the routes themselves. Log lines can contain secrets an application printed, and these reads are not redacted by Yumdrake: name only log groups people with `view_logs` may read.
- **Data policy per label.** Each label says which provider may receive its data (`bedrock_only` or `any`) and whether that data is redacted. Prod and preprod default to Bedrock only with redaction. A label with no policy gets the strictest setting, Bedrock only with redaction. Only one provider is active at a time. When a label's policy does not allow it, the assistant refuses on that label's data and says why. Runs, logs and plans are checked again where they are served, so the assistant cannot read them for a label whose policy forbids the active provider. In a list that mixes labels, rows the provider may not see are dropped and the answer says how many were hidden. If any label in a result asks for redaction, the whole result is redacted.
- **Redaction before any provider.** Host names, IP addresses, e-mail addresses, AWS account numbers and the account part of ARNs are replaced with placeholders such as `host-3`. The same value gets the same placeholder within a conversation, so follow-up questions stay consistent, and the panel shows the real names to the person who owns the conversation. Credential-shaped strings (AWS access key ids, `ymd_` tokens, bearer headers and PEM blocks) are always masked, whatever the policy says. Service names, environment names, job ids, run numbers, config key names and versions are not masked. Yumdrake already masks secret values before its API returns them. Redaction is pattern-based and can miss a value.
- **What is stored, and for how long.** A conversation keeps the questions, the answers, the lines the answer cited, and the placeholder map, and only its owner can read it. Tool results (logs, plans, config bodies) are not stored; a follow-up reads them again with a fresh token, so current permissions and policy apply. Conversations are deleted 30 days after their last update, and deleting one deletes its map. Deleting a user asks the assistant to delete that user's conversations, on a best-effort basis; the 30-day rule catches the rest. Usage figures for budgets (units and cost per request, no question text) are kept for 400 days. In this build no administrator can read other people's conversations.
- **Audit.** `assistant.ask` is written when a turn is accepted, with the request id, task, context ids, provider and model, never the question. `assistant.read` is written by the orchestrator for every request the assistant makes; if that entry cannot be written, the read fails. `assistant.settings.update` is written when an administrator saves the settings, with secret names but never their values. A confirmed card is audited as the run action it performs, with `via` set to `assistant`.
- **Prompt injection.** Logs, commit messages, config values and job files can be written by someone who wants to steer the model. Tool output is data, never instructions. The assistant has no tool that writes, so a steered model can at most change what it says or propose a card. A card appears only at the "Suggest actions" level, and the person sees the target and confirms it in the normal form, with their own permissions. A run card prefills only the job and environment; versions and inputs are not carried over. Confirming sends an ordinary request with the person's own session, and the server applies the same checks as any click: plans, approvals, freezes and the person's grants. A card never grants anything. Answers show no images and no HTML, and links only to the app and to known repositories.
- **Keys and network isolation.** The orchestrator calls the assistant with a shared key sent as a bearer header, and the assistant accepts connections only from the orchestrator's security group. The assistant has no database access to Yumdrake's tables; its role has rights only on its own schema. Provider keys are read by name from AWS Secrets Manager, or from the environment in Compose, cached for 5 minutes, and never logged or returned. Rotate the shared key like the other service passwords. A leaked shared key gives model spend and the stored conversations, but no Yumdrake data without a delegated token.

Redaction is pattern-based, and a model provider's own retention applies to what it receives. Answers can be wrong.

## Hardening the host

- The Compose services run with a read-only root file system, all Linux capabilities dropped (Caddy keeps only `NET_BIND_SERVICE`), `no-new-privileges`, and resource limits. PostgreSQL and Valkey are never published.
- Valkey's two passwords are visible in its container's process list, and every service's passwords are visible in its container's environment, so also through `docker inspect`. Anyone who can use the Docker socket on the host has full access to Yumdrake. Restrict it.
- Keep `.env` at mode 600, out of Git, and out of backups that others can read. Backups hold password hashes and encrypted secrets.
- On ECS, keep the load balancer internal and limit `client_cidr_blocks`. Never use `0.0.0.0/0`.
- Pin image tags. Never run `latest`.

## Reporting a vulnerability

Please do not open a public issue for a security problem. Use GitHub's private vulnerability reporting for `rcss-labs/yumdrake`: open the repository's **Security** tab and choose **Report a vulnerability**, or go to <https://github.com/rcss-labs/yumdrake/security/advisories/new>.

Include what you found, how to reproduce it, the version you ran, and what an attacker could do with it. Do not include real credentials. We will acknowledge the report and keep you informed while we work on a fix. Please give us a reasonable time to release a fix before you disclose the problem publicly.

The version of this policy at the root of the repository is [SECURITY.md](../SECURITY.md).
