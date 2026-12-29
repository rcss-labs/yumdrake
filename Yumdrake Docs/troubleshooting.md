# Troubleshooting

Start with **Admin, System health** (it lists problems in words) and the run's log. For service logs, `docker compose logs <service>` or CloudWatch Logs. See [Read logs and the System health page](how-to/read-logs-and-system-health.md).

## Installation and start-up

| Symptom | Likely cause and fix |
| --- | --- |
| `required variable ... is missing a value` | A variable in `.env` is unset. Compare with `.env.example`. |
| `docker compose` rejects `!reset` | Compose is older than v2.24. Upgrade Docker. |
| A service exits with `config: YUMDRAKE_...: ...` | The message names the variable and why. All problems are listed at once. The value is never echoed. See [Configuration](configuration.md). |
| `is still the <placeholder> from .env.example` | A password in `.env` was not replaced. |
| `is a public key from the repository; it is allowed only with YUMDRAKE_ENV=dev` | You used the demo's or the development stack's encryption key. Generate your own with `openssl rand -base64 32`. |
| The orchestrator refuses `YUMDRAKE_ENV=dev` | `dev` is allowed only when `YUMDRAKE_PUBLIC_URL` is on `localhost` or `127.0.0.1`. |
| `orchestrator` stays `starting` or unhealthy | `docker compose logs orchestrator`. A wrong database or Valkey password shows there. |
| Runners wait for the schema | The orchestrator has not finished its migrations. Wait, or read its log. |
| A service is `unhealthy` | `docker compose logs <service>`; most often a wrong password in `.env`. |
| No certificate, Caddy ACME errors | The DNS name does not point at this host, or ports 80 and 443 are not reachable. `docker compose logs caddy`. |
| `YUMDRAKE_ARTIFACT_BUCKET or YUMDRAKE_ARTIFACT_DIR is required` | The runner needs exactly one of them. |
| `YUMDRAKE_LOG_BUCKET cannot be combined with YUMDRAKE_LOG_ARCHIVE_DIR` | Set only one archive. |
| `YUMDRAKE_HEARTBEAT must be shorter than YUMDRAKE_LEASE` | Lower the heartbeat or raise the lease. |

## Signing in

| Symptom | Likely cause and fix |
| --- | --- |
| Sign-in fails with an origin error ("cross-origin request refused") | `YUMDRAKE_PUBLIC_URL` does not match the address in the browser, including the port. A script must send `Origin: <public URL>`. |
| "invalid email or password" for a right password | The user is disabled, or is a `saml` user (SSO users cannot use a password). |
| `429` "too many sign-ins from this address" or "too many failed sign-ins for this email" | The first counts every sign-in, successful or not: 20 from your client address in 15 minutes. The second counts failures: 5 for that email from your client address, or 100 for the email from all addresses, in 15 minutes. Both say how long to wait. Behind a proxy, check `YUMDRAKE_TRUSTED_PROXIES`. Wait, or run `unlock` on the host; see [Operations](operations.md#orchestrator-and-runner-commands). |
| `503` "Sign-in is temporarily unavailable" | Valkey is down, or too many sign-ins are being checked. CLI tokens keep working. |
| After SSO, no permissions | The identity provider's groups are not mapped; see [Set up SSO](how-to/set-up-sso.md). |
| SSO fails at the identity provider | Not signed with SHA-256 or better, an encrypted assertion, or an IdP-initiated sign-in. |
| The CLI says "Sign in again with SSO: yumdrake login" | Your last SSO sign-in is older than `YUMDRAKE_TOKEN_SSO_MAX_AGE`. Run `yumdrake login`. |
| The CLI says the config file can be read by other users | `chmod 600` the file it names. |
| The CLI refuses a plain `http://` server | Use HTTPS, or `--insecure-http` for a test host. |

## Syncing and jobs

| Symptom | Likely cause and fix |
| --- | --- |
| The inventory is "rejected" | A problem in your YAML. The page lists each with file and line. Run `yumdrake-validate`. The last good inventory stays active. |
| A job cannot run, "has problems or was never read" | The job file has problems, or the inventory is missing. Open the job to see them. |
| A sync error next to a source | GitHub could not be reached or refused the token. Check **Admin, GitHub**. |
| `service "x" must equal the file name` | The file `services/x.yaml` has a different `name`. |
| `aws_account ... must be written as a quoted string` | Quote the account ID. |
| A new commit does not show up | Syncing runs every `YUMDRAKE_SYNC_INTERVAL` (60 seconds). Use a sync button, or wait. |

## Plans and runs

| Symptom | Likely cause and fix |
| --- | --- |
| The run cannot be created: an account is not connected | Connect the environment's AWS account, and the account of each ECR repository. See [Connect an AWS account](how-to/connect-an-aws-account.md). |
| `422` "the selection cannot be planned" | The selection names an unknown group, service or environment, or one the job's labels do not allow. The response lists each problem. |
| Plan check "image exists" fails | The tag is not in ECR, or the discovery role cannot read the repository. |
| Plan check "service exists" fails | The ECS service ARN is wrong, or the role cannot see it. |
| Plan check "config source" fails | The env file path or the branch for the version does not exist. Only environments with `config_fallback` on (the default for label `dev`) fall back to the `dev` branch. |
| Plan check "destination readable" or "write permission" fails | The deployment role cannot read or write the S3 destination, or the bucket's KMS key is not allowed. |
| The run is `resolving` for a long time | No runner is running, or none can reach Valkey or the database. See System health. |
| The run is `queued` with "frozen: ..." | A [freeze](how-to/freeze-an-environment.md) applies. |
| The run is `queued` with "outside change window: ..." | A [change window](how-to/limit-changes-to-change-windows.md) applies and none is open. See [A run waits with outside change window](#a-run-waits-with-outside-change-window). |
| The run is `queued` and another run is named | Another run holds the same ECS service or config destination. It will go on when that run finishes. |
| "waiting for capacity in <env>" or "waiting for capacity in AWS account <account id>" | The per-environment or per-account limit is reached. |
| "The plan changed. Reload and review it again." | The run was planned again after you opened it. Reload and approve the new plan. |
| The run ends `invalidated` | The environment changed between the plan and the start. Run again. |
| The run ends `expired` | Nobody started it within an hour, or nobody approved it in time. |
| The run is `needs_reconciliation` | A leg ended `unknown`. See [Handle a failed or unknown run](how-to/handle-a-failed-or-unknown-run.md). |
| A run was in flight during an upgrade or restart | It is resumed by another runner or ends `unknown`; check the run page. |
| "the person who started the run no longer has permission" | The requester was disabled or lost `run` while the run waited. |

### A run refused by requires

A job's [requires](yaml-reference.md#requires) rule refuses a run that is not preceded by the runs it names. The refusal is shown when the run is created (also for a schedule, a trigger or a webhook firing), and a queued run that the rule no longer allows ends `failed`. The refusal has a header line and one line for each service, for example:

```
This run needs deploy-backends to have succeeded in staging first (requires):
api 1.4.2: no run of deploy-backends in staging has deployed it
```

| Line after the header | What it means and what to do |
| --- | --- |
| `api 1.4.2: no run of deploy-backends in staging has deployed it` | No run of the required job in staging has that version of the service. Run `deploy-backends` in staging with `1.4.2` first, then run this job again. |
| `worker 1.4.2: run #812 in stg-01 did not succeed for it (partially succeeded)` | The newest attempt there did not succeed for this service. Rerun the failed services of run #812 (or deploy the version to staging again), then run this job again. |
| `billing 1.4.2: run #790 in stg-01 was restored by run #795` | A restore of the staging run withdrew it for this service. Deploy `1.4.2` to staging again. A restore never counts as a deployment. |
| `web 1.4.2: run #700 in stg-01 succeeded 9 days ago; the limit is 7d` | The staging run is older than the `within` of the rule. Run the required job in staging again, or change `within` in the job's YAML (reviewed in Git). |

With the environment written in the rule, the line says `in stg-01` in place of the label. Run numbers are links in the web app.

A rule with `same_version: false` has no service lines; its header is the whole sentence:

- `This run needs a run of backup-db in prod that succeeded in the last 1h (requires): the newest, run #640, finished 3h ago.` The newest finished run is too old, or did not succeed. Run the required job again so that a succeeded run is the newest one.
- `This run needs a run of backup-db in prod that succeeded in the last 1h (requires): there is none.` No run of the required job in the matching environment has succeeded within the limit. Run it.

Other messages about a refusal:

- A queued run that ends `failed` with the end reason `No longer allowed by requires: billing 1.4.2: run #790 in stg-01 was restored by run #795` was allowed when it was created, but its required run was restored or superseded while it waited. Nothing else changed. Once the required run exists again, start a new run.
- A schedule or trigger firing that the rule refuses is recorded with the reason `the job's requires rule is not met: <lines joined with "; ">` and reported to Slack like other refusals. Schedules are not checked when they are saved, only when they fire.
- A `new-version` trigger on a job whose rule applies to the trigger's environment is normally refused, because the new version cannot have run in the required environment yet. The sync shows the warning `trigger new-backend will be refused until deploy-backends has run in staging (requires)`; the job can still run. The trigger does not fire again for that version, so run the job by hand, once the rule is met.

Nothing overrides the rule, not even for administrators. See [FAQ](faq.md#can-i-force-a-run-past-requires).

### A run waits with outside change window

The run is `queued` with a reason such as `outside change window: Prod hours; next opens 2026-12-15 08:00 UTC`. An enabled [change window](how-to/limit-changes-to-change-windows.md) applies to its environment or label, and none of the windows is open. The run starts by itself when one opens, so it is not stuck. A run that is already running is not affected when a window closes.

Wait for the next opening shown in the reason (UTC), or plan the run for a time a window is open. If it must go now, a person with permission to start the run can ask for an emergency start with a reason, and a second person who may approve the run (`approve` on its environment, and wherever another AWS account it changes needs approval) confirms it. Both steps are in the audit log. An emergency start does not lift a freeze, so check the run for a `frozen` reason too.

If the wait does not make sense, open **Admin, Change windows** (administrators only) and check the windows for the environment or label: a window that names the wrong label or environment, a wrong time zone, or a window you meant to turn off still enabled. The reason lists the windows that apply.

## Frontend steps

| Symptom | Likely cause and fix |
| --- | --- |
| Plan check `workspace configured` fails: `step x uses the run workspace, but YUMDRAKE_WORKSPACE_BUCKET is not set on the runner` | Set `YUMDRAKE_WORKSPACE_BUCKET` (see [Configuration](configuration.md#what-to-set-up-for-each-action-at-a-glance)). |
| Plan check `run-code is configured` fails and lists settings | Set the listed `YUMDRAKE_RUN_CODE_*` variables on the runner. |
| The step ends with status 96, 97, 98 or 99 | 96: the task could not fetch its script (it started more than 10 minutes late, or the subnet cannot reach S3). 97: an input could not be downloaded, or the image has no `curl` or `tar`. 98: a path in `keep` is missing, is a link, or could not be uploaded. 99: the code itself exited with 96 to 99. The log shows the line `yumdrake: ...`. |
| `the object changed since planning`, or `the objects under <target> changed since planning: <n> found, <m> planned` | Something wrote to the source or the target between the plan and the step. Nothing was changed. Plan and run again. |
| `the workspace entry <path> changed after the step that made it finished` | The file a step produced was replaced before the next step read it. Nothing was changed. Run again. |
| `cannot verify <path>: run the job again` | The run holds no record of who wrote that workspace path (an older run). Run the job again. |
| `cannot verify <path>: no step that writes it succeeded in this run` | Every step that writes that path was left out by its `when`, or did not succeed, for this service. Check the `when` of those steps and what this run was started with. |
| `cannot verify <path>: steps "a" and "b" both wrote it and neither waits for the other; make one need the other` | Both steps ran for this service and wrote the same path, so nothing says whose files are meant. Add a `needs` between them, or a `when` that lets only one run. |
| `refusing to publish N files over M: the new tree is less than half the live one; set allow_shrink: true if that is intended` | The build is much smaller than the live site. Look at the build first; set `allow_shrink: true` only when it is right. Nothing was changed. |
| `nothing to publish: <folder> holds no files` | The build step produced an empty folder. Fix the build. |
| `the site changed while it was being published: <key>` | Something else wrote under the destination during the publish. The step ends `unknown`; the archive of the previous state names what was replaced. Check the site, then use Check again or Reconcile. |
| `the URL resolves to an address verify may not call`, or `the URL is not allowed by the runner's settings` | The address is loopback, link-local or similar, or the operator's `YUMDRAKE_VERIFY_URL_DENY` or `_ALLOW` excludes it. Use an address the runner may call. |
| `could not reach <url>` | The runner cannot connect to the address (refused, timed out, no route). Check the address and the runner's network. |
| `http-request`: `the URL resolves to a private address; the operator can allow it with YUMDRAKE_HTTP_REQUEST_ALLOW` (at plan or at send) | The host name resolves to a private address. Ask the operator to list the host or its network in `YUMDRAKE_HTTP_REQUEST_ALLOW` on the runner. A private address written as an IP is always refused: use a host name. |
| `http-request`: `the URL resolves to an address http-request may not call` (at plan or at send) | The address is loopback, link-local, metadata or similar: it can never be allowed. Use another address. |
| `http-request`: `could not resolve status.example.com` | The name does not resolve from the runner. Check the name and the runner's DNS. |
| `http-request`: `could not reach <url>: TLS error` | The certificate is not trusted by the runner's image (a private certificate authority must be added when the image is built), has expired, or does not match the name. There is no setting that skips the check. Nothing was sent. |
| `http-request`: `<url> answered 503, expected 201` | The other system answered with another status. The request was sent once and is not sent again by the runner: look at the other system, fix it, and run the job again. |
| `http-request`: `no answer from <url>: the request may have been received, so it was not sent again` | The request was written but no answer came back. The leg is `unknown`: look at the other system, then Mark succeeded or Mark failed. Check again only settles a leg whose answer was recorded. See [Handle a failed or unknown run](how-to/handle-a-failed-or-unknown-run.md). |
| `http-request`: `an earlier attempt sent the request and its answer was not recorded: it may have been received, so it was not sent again` | A restart or a takeover found a send with no recorded answer. Same as above: a person settles it. |
| `http-request`: `secret "x" cannot be sent as a header: its value has a line break or a control character`, or a secret shorter than 4 characters | Nothing was sent. Store the value without a line break (a trailing newline counts) and with at least 4 characters. |
| `http-request`: `the step uses secrets, but YUMDRAKE_SECRETS_ACCOUNT is not set on the runner`, or `secret "x" is in account 111111111111, but step "y" runs in Yumdrake's own account` | Set the account on the runner, and create the secret in Yumdrake's own account (the step is sent by the runner). See [Manage secrets](how-to/manage-secrets.md#where-a-secret-may-be-used). |
| `<url> answered 404, expected 200` | The page is not there yet or is not at that address; check `url`, `expect_status` and the invalidation. |
| `step "x" changes AWS account N, but the job may not run in any environment of that account`, or `this job changes AWS account N ... and you may not run jobs in E there` | See [Working across AWS accounts](how-to/write-the-yaml-files.md#working-across-aws-accounts). |
| A version is "not in this environment" or `invalid versions.from` | The service has no block for that environment, or `versions.from` has no `{version}` segment. |

## Terragrunt steps

The task of a `terragrunt-plan` or `terragrunt-apply` step ends with one of these exit statuses (10 to 17). The run page words each failure; the status is in the step's log. Nothing in the log or the run page shows a value of a plan.

| Status | Meaning | What to do |
| --- | --- | --- |
| 10 | The image lacks `terragrunt`, `terraform` or `tofu` (one of the two), or `openssl`. | Use an image that has them (see [Run Terragrunt from a job](how-to/run-terragrunt-from-a-job.md#what-you-need)). Admin, Terragrunt lists the image. |
| 11 | `terragrunt --version` is older than 1.0.0. | Use an image with Terragrunt 1.0.0 or later. |
| 12 | There is no unit at `path`: no `terragrunt.hcl` there. With `all: true`, no unit was found below `path`. | Check `path`, and that the unit folder is in `from` (the checkout). |
| 13 | A plan failed. | Read the log of the task: the error is Terragrunt's or Terraform's own. Fix the code or the state, and run again. |
| 14 | Terraform refused the saved plan as stale: the state changed after the plan was approved. Nothing was planned again. | Run the job again, to plan and approve the change that is current. |
| 15 | An apply failed. | Read the log. Some resources may have changed. Fix the cause, then run again: the plan is new. |
| 16 | `terragrunt output -json` failed after the apply. | Check the unit's outputs. The apply succeeded; the outputs are missing. |
| 17 | A plan file or the outputs could not be encrypted or decrypted. | Check that the image has a working `openssl`. Run again. |

Other failures of these steps come from the plan, before any task starts (`terragrunt is configured`, `image is allowed` and `run location is allowed` in the plan), and are listed in [yaml-reference.md](yaml-reference.md#common-mistakes).

## Helm steps

The task of a `helm-diff`, `helm-upgrade`, `helm-rollback` or `helm-uninstall` step ends with one of these exit statuses (10 to 19). The run page words each failure, and the status is in the step's log. Nothing in the log or on the run page shows a value, a rendered manifest or a credential.

| Status | Meaning | What to do |
| --- | --- | --- |
| 10 | The image lacks `helm`, the helm-diff plugin, `aws` or `sha256sum`. | Use the image built as in [Run Helm from a job](how-to/run-helm-from-a-job.md#build-the-runner-image). |
| 11 | The image's `helm` or helm-diff is not the version Admin, Helm pins. | Rebuild the image with the versions in Admin, Helm, or change the versions there. |
| 12 | The kubeconfig could not be made, or the cluster refused the run location's task role. The run page names the cluster: `the run location's task role could not reach cluster X: check its EKS access entry`. | Check the EKS access entry and the access policy of the task role, as in [Give the task role access to the cluster](how-to/run-helm-from-a-job.md#give-the-task-role-access-to-the-cluster). |
| 13 | A registry or repository login failed. | Check the repository's user name and password in Admin, Helm, and the ECR pull permissions of the task role. |
| 14 | The chart could not be pulled or packaged. | Check the chart reference, and that the version exists in the repository or registry. |
| 15 | `helm diff` failed. | Read the log. Fix the chart or the values, then run again. |
| 16 | The release, the chart or the values changed since the diff. Nothing was changed. The run page says: `the release, chart or values changed since the diff; nothing was changed; run the job again`. | Run the job again, so the diff and the approval are of the current state. |
| 17 | The run page says `helm upgrade failed; --atomic rolled it back; see the log` (an upgrade, which Helm rolled back), `helm rollback failed; see the log` or `helm uninstall failed; see the log`. | Read the log, fix the cause, then run again. |
| 18 | `helm-rollback`: the release or the revision does not exist. | Check `release` and `revision` against the release's history. |
| 19 | The change was made, but the release's new revision could not be read. The run page says: `the change was made, but the release's new revision could not be read; check it with helm history`. | Check `helm history` on the release. Do not run the job again blindly: the change is already in the cluster. |
| (no exit status) | The run page says: `repository X's URL changed since the plan; run the job again`. The URL of the private repository in Admin, Helm changed after the plan, so the step was not run with it. | Run the job again, so the plan uses the current URL. |

A `helm-diff` step with `expect: no-changes` fails with `the diff changes N resources; expect: no-changes` when the diff changes anything. That is the drift gate working, not an error in the task.

## Kubernetes steps

The task of a k8s step ends with one of these exit statuses (10 to 20). The run page words each failure, and the status is in the step's log. Nothing in the log or on the run page shows a Secret or ConfigMap value, an environment value or a rendered manifest; only a failed Job's last 50 log lines are printed. Error lines are shown with every "…", '…' and `…` span redacted (an unterminated quote hides the rest of the line).

| Status | Meaning | What to do |
| --- | --- | --- |
| 10 | The image lacks `kubectl`, `aws`, `sha256sum` or a shell tool the task uses (`diff`, `date`, `sleep` and `cut` among them). | Use the image built as in [Run Helm from a job](how-to/run-helm-from-a-job.md#build-the-runner-image), with `kubectl` added. |
| 11 | The image's `kubectl` is not the version Admin, Helm pins. | Rebuild the image with the version in Admin, Helm, or change the kubectl version there. |
| 12 | The kubeconfig could not be made, or the cluster refused the run location's task role. | Check the EKS access entry and the access policy of the task role, as in [Give the task role access to the cluster](how-to/run-kubernetes-steps-from-a-job.md#give-the-task-role-access-to-the-cluster). |
| 13 | The namespace, workload, CronJob or HPA the step names does not exist (or the role cannot read it). A role that may not read namespaces does not fail on the namespace: the missing object does. | Check `namespace` and the object's name, and the role's `get` rules. |
| 14 | Refused: see the log for why; nothing was changed. The causes: not exactly one object, not a `batch/v1` Job, a container without `cpu` and `memory` requests and limits, another namespace, a cluster-wide kind, a `List` or an object without a name, more than 500 objects to prune (`k8s-apply`) or to shut down or resume (narrow it with `selector`), a Job of that name that this run did not create, a `yumdrake.io/resume` annotation that cannot be read, or a StatefulSet with `updateStrategy` `OnDelete` given to `k8s-restart`. | Fix the manifest, the annotation or the workload, or narrow the `selector`. Every container of a Job needs `cpu` and `memory` requests and limits. |
| 15 | The cluster changed since the inspect task (or the render's SHA-256 or the live diff differs). Nothing was changed. | Run the job again, so the inspection and the approval are of the current state. If it recurs on `k8s-apply`, the manifests render differently each time (a random or time-based generator). |
| 16 | A `kubectl` command failed. | Read the log's error line; usually a missing Kubernetes permission or a rejected object. Fix it, then run again. |
| 17 | The Job, rollout or readiness did not finish within `timeout` (a Job still running is deleted; `k8s-shutdown` and `k8s-resume` keep their records). | Look at the workload (`kubectl describe`), or raise `timeout` (at most 6 hours). |
| 18 | The Job failed (a Job that ran past the step's `timeout` fails too, as Yumdrake caps `spec.activeDeadlineSeconds` at it). The last 50 lines of its log are in the step's log. | Read the log tail and fix the Job. |
| 19 | The manifests could not be read, or Kustomize failed: the file or folder is missing, the folder holds no `.yaml` or `.yml` file or no object, or `kustomize: true` was given for a file or for a folder without a kustomization file. | Check `from`, `manifests` and the kustomization, and that the checkout step wrote the folder. |
| 20 | The change was started but not finished, for example some workloads were scaled and then a command failed, or `k8s-apply` applied and then a prune delete failed. The log names how far it got. | Read the log. For `k8s-shutdown` and `k8s-resume`, the records are kept: run the step again, or run `k8s-resume` after a shutdown (the annotation `yumdrake.io/resume` on each object holds what it was). Do not run the rest of the job again blindly. |

A `k8s-apply` step with `expect: no-changes` fails when the diff finds anything to change. That is the drift gate working, not an error in the task.

## EKS steps

`eks-nodegroup` and `eks-addon` call EKS from the runner with the deployment role of the run's account. They start no task, so there is no exit status; the plan and the run page name the failure.

| What you see | What to do |
| --- | --- |
| `AccessDenied` in the plan or the run page, naming an `eks:` action | The deployment role lacks the EKS permissions. Set `enable_eks_actions = true` in the target-account Terraform and have it applied. See [Update EKS node groups and add-ons](how-to/update-eks-node-groups-and-add-ons.md#iam-actions). |
| The check `cluster is allowed` fails | The cluster is not allowed for the step's `run_in` in Admin, Helm. Add it there. |
| The check `node group is ready` or `add-on is installed` fails | The node group or add-on was not found, or is in a status the step refuses (for example `UPDATING`). Check it in the EKS console and run again when it is settled. |
| The run page says the update was still `InProgress` after the timeout | The step's `timeout` passed. The EKS update goes on; check it in the EKS console, and raise `timeout` next time. |

## Lambda steps

`lambda-deploy`, `lambda-alias`, `lambda-shift` and `lambda-check` call Lambda, CloudWatch and CloudWatch alarms with the deployment role of the run's account. `lambda-check` only reads metrics and alarms; `lambda-alias` and `lambda-shift` move aliases.

| What you see | What to do |
| --- | --- |
| `alias "x" of function "y" splits traffic between versions` (`lambda-deploy`), or the `alias on one version` check of `lambda-shift` fails | The alias is split between two versions, usually left by a shift that did not finish. Reset it to one version with a `lambda-alias` step (`to: {version: N}`) and run again. See [Roll back a stuck canary](how-to/shift-lambda-traffic-gradually.md#roll-back-a-stuck-canary). |
| A check fails with `N invocations in 5m, at least 10 are needed` | The window had too little traffic to judge the error rate. Give it a longer `window` or a longer `interval`, or lower `min_invocations`. `min_invocations: 0` lets a function with no traffic pass. |
| A check fails because an alarm is `INSUFFICIENT_DATA` | The alarm has no data yet: it is new, or its metric has no dimensions that match the function. Check the alarm and its metric in CloudWatch. Set `allow_insufficient_data: true` only if an alarm with no data should count as fine. |
| `AccessDenied` in the plan or the run page, naming a `lambda:`, `cloudwatch:` action | The deployment role lacks the permission. See [Shift Lambda traffic gradually](how-to/shift-lambda-traffic-gradually.md#iam-actions). |
| A shift ended with the alias back on the old version and the step failed | A check, an alarm, a cancel or the timeout stopped it. The new version is still published; the run page names which. The shift puts every alias back on the old version before it ends. If it could not confirm a move back, the step ends `unknown` and keeps its locks until a person settles it. An alias somebody else moved to a third version is left as it is, and the step names it. |

## Data and encryption

| Symptom | Likely cause and fix |
| --- | --- |
| After a restore, connections cannot be decrypted | One of the local secret keys (`YUMDRAKE_LOCAL_SECRET_KEY`, `YUMDRAKE_LOCAL_SHARED_SECRET_KEY`, `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY`) is not the one used when the data was written. |
| Old logs are not readable | The archive was written with another key, or the archive volume was not restored. |
| A restore run says "config copy expired" | Config copies are kept 30 days. Only the task definition is restored. |
| In `kms` mode: `AccessDenied` on decrypt | The role is not allowed for that purpose, or the key policy blocks it. See [Security](security.md#encryption-and-kms-purposes). |

## Notifications

| Symptom | Likely cause and fix |
| --- | --- |
| No Slack messages | The job has no `notify.slack`, no token is stored, the bot is not in the channel, or Slack revoked the token. See System health, Connections. |
| Messages are late | They are sent every `YUMDRAKE_NOTIFY_INTERVAL` (5 seconds) and retried; look at Notifications on System health. |

## Behind a proxy

| Symptom | Likely cause and fix |
| --- | --- |
| The run page does not update live | The proxy buffers or closes the event stream. Disable buffering for `/api/v1/runs/*/events` and raise the idle timeout (the Terraform example uses 300 seconds). |
| Everyone appears to sign in from the same address, or everyone gets `429` at once | `YUMDRAKE_TRUSTED_PROXIES` does not list your proxy, so every client looks like the proxy and shares one set of sign-in limits. See [Behind a proxy](operations.md#behind-a-proxy). The other sign-in routes have no limit of their own; rate limit them at the proxy. |

If none of this helps, collect the orchestrator and runner logs around the time of the problem (without secrets) and open an issue. For a security problem, see [Security](security.md#reporting-a-vulnerability).
