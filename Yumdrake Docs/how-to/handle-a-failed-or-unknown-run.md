# Handle a failed or unknown run

Find the run under **Runs**, or with `yumdrake runs list --state failed --state needs_reconciliation`. Open it and read **What failed**: it names the service, the step, and the reason.

## The run is `succeeded` with warnings

A step with `allow_failure: true` failed for some services and the run went on. The run page says `with warnings` beside `succeeded`, the end reason names the steps (`Succeeded with warnings: warm-cache failed for api`) and the leg is shown as `failed (allowed)`. Nothing needs doing; look at the leg's log if the step matters to you. **Re-run failed** is not offered for such a leg: the service counts as updated. See [allow_failure](../yaml-reference.md#allow_failure).

## The run is `failed` or `partially_succeeded`

Some or all services did not update. The reasons are on the run page, and `yumdrake runs show RUN` prints each failure in full. The log of the failing service is in the console; filter by service and level `error`.

Typical causes and what to do (the exact wording on the run page varies):

| Reason | What to do |
| --- | --- |
| Health checks failed, or the rollout was not stable | The new version does not start or fails its health checks. Fix the image; ECS has already rolled the service back. |
| The task definition cannot be registered | The deployment role lacks a permission, for example `iam:PassRole` for the task role. Fix the role. |
| A config file could not be written | The deployment role cannot write the destination bucket, or the bucket's KMS key is not allowed. |
| "the person who started the run no longer has permission" | The requester lost the `run` permission, or was disabled, before the run took its locks. |
| `<url> answered 503, expected 201`, or an answer without the text `expect_text` names (`http-request`) | The other system answered, and the answer was not the expected one. The request was sent once and is never sent again by itself: fix the other side or the expectation, then run the job again. Look at the other system first, since it may have acted on the request anyway. |
| `could not reach <url>` (`http-request`) | Nothing was written to a connection: the name did not resolve, or the connection or TLS failed. The request was not sent, so running the job again is safe. |
| `the URL resolves to …` (`http-request`, at send) | The name resolved to an address that is not allowed when the request was about to be sent. Nothing was sent. |

To investigate with Claude Code, use **Investigate in Claude Code** on the run page: with the Yumdrake CLI it copies `yumdrake investigate run RUN`, which writes the evidence to a folder and starts `claude` in your repository; without it, **Copy full prompt** copies everything as one prompt to paste. See [`yumdrake investigate run`](../cli-reference.md#yumdrake-investigate-run).

When the cause is fixed:

- **Re-run failed** (web), or `yumdrake runs rerun-failed RUN --yes --watch`, plans a new run for the services that failed, were skipped or were cancelled, at the versions they had. It needs `run`.
- **Restore** puts the services that did change back as they were. See [Restore a previous version](restore-a-previous-version.md).

### A batched step stopped

A step with `batch` rolls out in waves and stops at the first wave that does not pass. The legs of the waves after it never start: they are `skipped` with a reason such as `not started: batch 2 of 4 did not succeed (api failed)`, the run page says `stopped at batch 2 of 4`, and the run log names the batches and services that were not started (`Batches 3 and 4 are not started: worker, cron, mailer.`). The run ends `partially_succeeded`, or `failed` when nothing succeeded. Fix the cause, then **Re-run failed**: it covers the services that failed and every batch that never started, and the new run cuts its waves again from that selection.

## The run is `invalidated`, `rejected` or `expired`

Nothing was changed. `invalidated` means the environment moved between the plan and the start (someone else deployed, or a config file changed), so the plan no longer holds. **Run again** and review the new plan.

## The run is `needs_reconciliation`

A leg ended `unknown`: Yumdrake cannot tell whether its change happened. For example, a write to S3 returned no answer, or a runner died in the middle of a step. **The run keeps its locks** so nobody else touches those resources while the state is uncertain, and the run waits for a person with the `restore` permission.

The run page shows each unknown leg with **what was intended** and **why it is unknown**. For each one:

1. **Look at the service.** In ECS, see which task definition revision the service uses and whether the rollout finished; in S3, see whether the file has the new content.
2. **Check again**, if you are not sure: the leg is queued once more, and a runner asks AWS what the world looks like now and settles the leg as `succeeded`, `failed` or, still in doubt, `unknown` again. (An `http-request` leg is different: nothing asks the other system, see its entry below.) From the CLI: `yumdrake runs check-again RUN --leg ID`.
3. **Reconcile**: record what really happened, **Mark succeeded** or **Mark failed**. From the CLI: `yumdrake runs reconcile RUN --leg ID --outcome succeeded` (or `failed`). The text output of `yumdrake runs show RUN` does not print leg ids; get them with `yumdrake runs show RUN -o json | jq '.summary.failures[] | {leg_id, service, state}'`.

For the actions that do not deploy a version, look at different things:

- **`s3-publish`:** the publish saved the files it would replace or remove before its first change, and uploads and removals can be made again safely. Check again first: it carries on with the saved plan and settles the leg. If you cannot or will not, look at the site, then reconcile the leg (as failed when the site is not what you want published). When the run has finished, **Restore** puts back what the publish did change, leaving alone anything it never reached and anything changed since. See [Restore a previous version](restore-a-previous-version.md#restore-a-published-site).
- **`ecs-restart`:** in ECS, see whether the service has a new deployment and whether it completed. Check again can settle it.
- **`ecs-shutdown`:** see the service's desired count and its `yumdrake:resume` tag. The tag is written before anything changes, so a service with the tag and a count above 0 was not yet stopped. To finish a half-done shutdown, run the shutdown job again for that service: it reuses the recorded count and does not record the lowered one. To undo it, run a resume job.
- **`ec2-action`:** in the EC2 console, see the state of the instances with the step's tags. `stop` and `start` are settled by asking AWS again, so Check again can finish them. A `reboot` whose call got no answer is never repeated by Yumdrake: look at the instance's uptime or status checks, then reconcile the leg yourself.
- **`rds-action`:** a leg ends unknown when a reboot or a create call got no answer, or when it fails while a call it made is still unsettled (an operation is still intended). **Check again** re-runs the leg and asks AWS what the databases are now: a reboot is never repeated, the leg only waits for the database to become available, and a snapshot is found by its fixed name `yumdrake-<run id>-<database>` and its run tag, so a second snapshot is never made. In the RDS console, look at the databases with the step's tags: a database that should be stopped is in state `stopped`, and one that should be running is `available`. For a `snapshot`, look under Snapshots for `yumdrake-<run id>-<database>` and check that it is `available`. For a `reboot`, look at the database's events and status before you reconcile the leg yourself.
- **`ssm-command`:** Yumdrake never sends the command again. **Check again** searches Systems Manager for the command by its comment, `yumdrake run <run> leg <leg> <key>`, and waits on it if it is found. If it is not found, nothing was sent and the leg stays unknown until you reconcile it. To do that by hand, open **Systems Manager > Run Command**, find the command in the history by its comment, and read each instance's status and output there. Mark the leg succeeded only when every instance shows success. A timeout or a cancel of the step makes Yumdrake send one `CancelCommand`. The leg ends `failed` (on timeout) or `cancelled` only when every instance has finished; if one may still be running, the leg is unknown and names it, for example `the command may still be running on i-0abc`. Check that instance's status in Run Command again before you reconcile the leg.
- **`events-rule`:** see the rule's state and its `yumdrake:resume` tag in the EventBridge console. A `disable` writes the tag before it switches the rule off, so a rule that has the tag and is still enabled was not yet switched off, and running the step again finishes it. An `enable` removes the tag after it switches the rule on, so an enabled rule that still has the tag only needs the tag removed; Check again does that. A rule without the tag was never disabled by Yumdrake and is left as it is.
- **`ecs-run-task`:** look at the cluster's tasks for one tagged `yumdrake:run` and `yumdrake:leg` with this run and leg. The step never starts a second task: Check again follows the one it finds. A task that is still running was not undone by a cancel that failed to reach it; stop it in ECS. A migration that ran only partly is not undone either: read the leg log, which shows the last 50 lines of the container's log, before running it again.
- **`log-check`:** it only reads, so nothing needs undoing. Check again carries on the same watch from where it stopped, with the start time and the count the leg had saved; a new run of the job watches from its own start.
- **`ecs-scale`:** read the service's desired count and its auto scaling minimum and maximum. Both changes are safe to repeat, so running the step again sets what is still missing.
- **`lambda-deploy`:** in the Lambda console, see which code the function holds and which version each alias points at; the published version has the description `yumdrake run <run> leg <leg>`. The step finds its own version again and never publishes a second one, so mark the leg succeeded only once the alias points where the step meant.
- **`github-workflow`:** open the workflow's runs in GitHub (Actions tab of the repository, workflow runs started by hand). The unknown outcome lists up to five runs that could be the one the leg started; the leg never follows a run it has no id for, because it could belong to another service's leg or to someone else. A run you recognise as this leg's means the start went through: mark the leg succeeded or failed by what that run did. If none is yours, nothing started: run the job again for a new start.
- **`lambda-invoke`:** see the function's log in CloudWatch for the time of the call. The call is never repeated; to call again, run the job again.
- **`http-request`:** the request was written to the connection but no complete answer came back (a timeout, a reset, a runner that stopped, or an answer that could not be recorded), so the other side may or may not have acted. The leg says `no answer from <url>: the request may have been received, so it was not sent again`, or, after a restart or a takeover, `an earlier attempt sent the request and its answer was not recorded: it may have been received, so it was not sent again`. **Look at the other system**: its own log, its status page, the flag or the record the request was meant to change. Then reconcile the leg: Mark succeeded when the request took effect, Mark failed when it did not. **Check again** does not ask the other system anything, so it can only settle a leg whose answer was recorded (it judges that answer again and does not send); when no answer was recorded it ends `unknown` again. Nothing ever sends the request again but a new run: if the other side did not get it, run the job again. For a request that should have been sent once, remember that a group with several services sends one request for each service, so look for each service's leg.
- **`asg-action`:** see the group's min, max and desired and its `yumdrake:resume` tag. A `stop` writes the tag before it lowers the sizes, so a group with the tag and sizes above 0 was not yet stopped, and running the step again keeps the recorded sizes. For `refresh`, the instance refresh history of the group shows whether one started after the leg began; Check again adopts it instead of starting another.
- **`eks-nodegroup` and `eks-addon`:** in the EKS console, see the node group's or add-on's version and sizes and the list of its updates. An EKS update cannot be cancelled, so it ends by itself; a leg that ended unknown may have started one. Check again adopts an update of the right type that the earlier attempt started instead of starting another.
- **`ecs-resume`:** see the desired count. The tag is removed only after the service is running again, so a service that still has the tag can be resumed again.

`verify` changes nothing and never ends unknown: it either succeeds or fails.

Reconciling never resumes the run. Services that depended on the unknown leg stay skipped. When no leg is unknown any more and all legs are settled, the run ends as `succeeded`, `partially_succeeded` or `failed`, and its locks are released. Then use **Re-run failed** for what was skipped. If the unknown leg belonged to a batched step, the batches after it were skipped too: marking the leg succeeded does not start them, and **Re-run failed** does.

### Release the locks without reconciling

If you cannot or will not reconcile, a **global admin** can **Release locks**. The run then fails, with the reason "locks released by <name> without reconciliation", and the resources are free again. Use it only when you have looked at the services yourself: nothing checks them for you. It is refused while a leg is still being checked again. The API route is `POST /api/v1/admin/runs/{id}/release-locks`.

## A run seems stuck

| Where it waits | Why |
| --- | --- |
| `resolving` for a long time | No runner is available. Check **Admin, System health** and the Queue page. |
| `queued`, wait reason `frozen: ...` | A [freeze](freeze-an-environment.md) applies. |
| `queued`, another run named as blocking | Another run holds the same ECS service or config destination. |
| `queued` or `running`, "waiting for capacity in <environment>" or "waiting for capacity in AWS account <account id>" | The per-environment or per-account limit is reached. |
| `running` but no log lines | The step is waiting for the rollout, up to 15 minutes by default. |
| `running`, the step shows "batch 2 of 4 starts in ..." | A batched step waits for the `wait` set on it after the batch before. The run keeps its locks meanwhile. |

See [Troubleshooting](../troubleshooting.md) for more.
