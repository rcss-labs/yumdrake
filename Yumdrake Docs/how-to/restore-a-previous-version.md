# Restore a previous version

A restore puts the services a finished run changed back to what they were before that run: the **previous task definition** and the **previous config files**. It is a new run; from the web it starts as soon as its plan is ready.

You need the `restore` permission for the environment's current label and the job's current folder (not those the run had when it ran). A restore is refused if the job is no longer registered, or the environment is gone or now points at another AWS account. It works while the job's YAML has problems.

## When you can restore

- The source run must be finished: `succeeded`, `partially_succeeded`, `failed` or `cancelled`. (Runs that were rejected, expired or invalidated changed nothing.)
- It must have a plan and must have changed at least one service. A service is "changed" when its config was written or its ECS service was updated.

## Restore from the web

1. Open the finished run.
2. Select **Restore**. Choose the services to restore, or all that the run changed, and confirm. The confirmation says the restore starts now.
3. A new run opens in `resolving` and then starts by itself. The plan shows, for each service, the task definition it returns to, and the config files. A file that cannot be restored is shown with the reason and left in place.
4. If the job requires approval for the label, the restore waits in `waiting_approval` for an approver like any run.

You can also start from the **service page**, which links to the last run a restore can start from.

## ECS's own rollback

When ECS is still deploying a service (a deploy that timed out or ended unknown), a restore can ask ECS to roll that deployment back instead of starting a new one. This happens only when the rollback lands on the previous task definition. The restore then waits for ECS to report `ROLLBACK_SUCCESSFUL`. The leg shows `ECS is rolling back the deployment in progress`, then `ECS rolled back the deployment in progress` once ECS reports `ROLLBACK_SUCCESSFUL`. If ECS's deployment ends without a rollback, the leg fails with `ECS did not roll the deployment back`; if ECS rolls back to a revision other than the previous one, it fails with `ECS rolled back to another revision`; if the rollback fails, it ends unknown with `ECS could not roll back`. In every other case the restore updates the service as described below, and ECS deploys the previous revision with the service's own strategy, hooks and bake time. See [Deploy an ECS service blue/green](deploy-an-ecs-service-blue-green.md#restore).

## Restore from the CLI

```sh
yumdrake restore 12 --service billing --yes --watch
```

Without `--service`, every service run 12 changed is restored. Without `--yes` the command shows the plan and asks.

## What Restore does not undo

Restore puts versions and config files back. It does not undo `ecr-promote`, `ecs-restart`, `verify`, `ecs-shutdown`, `ecs-resume`, `ecs-scale`, `ecs-run-task`, `log-check`, `ec2-action`, `rds-action`, `asg-action`, `eks-nodegroup`, `eks-addon`, `events-rule`, `github-workflow`, `lambda-invoke` or `http-request`: they change no version, so a run made only of them has no **Restore** button. To undo a shutdown, run a job with `ecs-resume`; to undo an EC2 stop, an RDS stop or an Auto Scaling stop, run a job with `do: start`; to take back a request sent by `http-request`, write the opposite request in `on_failure.steps` of the job (Yumdrake cannot know what the other side did). A database snapshot is restored by hand, see [Restore a database from a snapshot](#restore-a-database-from-a-snapshot). See [Stop and start services](stop-and-start-services.md).

It does not undo `s3-action`, `run-code` or `cf-invalidation` either: a `put` and a `delete` are not recorded for restore, a build changes nothing outside its workspace, and an invalidation cannot be taken back. A run that publishes a site with `s3-publish` can be restored: Restore puts back the files a publish replaced or removed and removes the files it added, leaving alone anything changed since. See [Deploy a frontend](deploy-a-frontend.md).

## Restore a Lambda function

A run of `lambda-deploy` with an `alias` can be restored: the restore run has a step `restore-lambda-<step>` that points the alias back at the version it held before the run. The plan shows both versions. It moves the alias only while the alias still points at the version the run set; if a later deployment moved it, the plan fails with a check naming both versions and nothing is changed. A deploy without `alias` has nothing to restore to and gets no **Restore** button. A run of `lambda-alias` or `lambda-shift` is restored the same way: each alias goes back to the version and weights it had before the run, only while it still holds what the run set. A run that moved several functions is restored for each function: if an alias was moved before the restore is planned, the plan fails and nothing is restored, as for one function; only an alias moved between the plan and the run is left as it is while the others are restored, and the restore then fails at the end naming it. Moves that a run undid itself, when a later function's move failed, are not restored. See [Deploy a Lambda function](deploy-a-lambda-function.md) and [Shift Lambda traffic gradually](shift-lambda-traffic-gradually.md).

## Restore a switched origin

A run of `cf-origin` that switched a behaviour can be restored: the restore run has a step `restore-cf-origin-<step>` that points the behaviour back at the origin it used before the run. The plan shows both origins. It switches the behaviour only while it still uses the origin the run set; if somebody switched it since, the plan fails with a check naming both origins and nothing is changed. A `cf-origin` step that found the behaviour already on the origin changed nothing and has nothing to restore. The restore sends the distribution's configuration back as it reads it, with only that behaviour changed, and waits until the distribution is deployed. A distribution in another account needs the restore permission in every environment of that account, as for a published site.

## Restore a Route 53 record

A run of `route53-record` that changed a record can be restored: the restore run has a step `restore-route53-record-<step>` for each record the run changed, that puts back the weights (or the alias target) the record held before the run's first change. The plan shows both. It changes the record only while every record the run changed still holds exactly what the run set (weight, TTL, values, alias target); if somebody changed it since, the plan fails naming both and nothing is changed. For an alias record, the restore points the record back at the target it had before the run, and only while it still points at the target the run set. A `route53-record` step that found the record already at its weights (or already at its target) changed nothing and has nothing to restore. A record in a zone of another account needs the restore permission in every environment of that account, as for a published site. A restore is a DNS change like any other: lower-TTL caveats in [route53-record](write-the-yaml-files.md#action-route53-record) apply to it too.

## Restore a published site

When a run published a site with `s3-publish`, Restore puts that site back the way the publish found it.

Before a publish changes anything, it saves the files it will replace or remove, and the list of files it adds. Restore works from that saved copy, file by file:

- A file the publish replaced or removed is put back, with its headers.
- A file the publish added is removed.
- A file that someone changed since, by a later publish or by hand, is left alone. The plan and the run's log name it with "changed since run #N".

A file counts as changed when its content or its headers (Content-Type, Cache-Control) are not what the publish wrote, so a file whose Cache-Control somebody edited in place is left alone too. For a publish made before headers were recorded, only the content is compared.

A publish that stopped part-way, for example because the runner died or an answer from S3 was lost, can be restored too, once its run has finished (a run in `needs_reconciliation` has not: check it again or reconcile it first, see [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md)). Restore puts back what the publish did change and leaves everything it never reached as it is. A publish that stopped before it saved the previous files changed nothing and has nothing to restore.

If no file can be put back or removed, the restore fails before it changes anything. Before its first change, a restore saves what it is about to replace or remove, so a restore can itself be restored.

Three limits apply:

- The saved copy is kept for 30 days, like config copies. After that, or if the copy is missing or damaged, the plan fails and nothing is changed. A service that also deployed to ECS in that run cannot be restored either until then; restore the other services of the run.
- Only files under the folder the publish wrote to are touched.
- If the site lives in another AWS account than the run's environment, you need the `restore` permission in the run's environment and in every environment of that account the job may run in. Approval and freezes of those environments apply. See [Concepts](../concepts.md#changing-another-aws-account).

## Restore a database from a snapshot

Restore does not cover `rds-action`. A run of `rds-action` with `do: snapshot` takes one snapshot of each database it selects, named `yumdrake-<run id>-<database>`, and the run page shows the snapshot names on the leg. A Restore of a run that also deployed puts versions and config back and leaves databases and snapshots untouched.

Restoring from a snapshot always creates a new database with a new endpoint, and it drops every write made to the old database since the snapshot was taken. So it is a person's decision, never a button. To restore one yourself:

- **Console:** RDS > Snapshots > select `yumdrake-<run id>-<database>` > Actions > Restore snapshot.
- **CLI:** `aws rds restore-db-instance-from-db-snapshot --db-instance-identifier <new> --db-snapshot-identifier <snapshot>`. For a cluster, run `aws rds restore-db-cluster-from-snapshot ...` to create the cluster, then create an instance in it.

Yumdrake never deletes snapshots. An AWS account holds 100 manual snapshots per region by default; delete old yumdrake-… snapshots yourself or with a lifecycle of your own.

## What is not restored

The plan warns about each config file it leaves alone:

| Reason | Meaning |
| --- | --- |
| "did not exist before run #N; left in place" | The run created the file, so there is nothing to go back to. |
| "was not restored by run #N; left in place" | The run did not change that file. |
| "config copy expired; only the task definition is restored" | The previous contents are kept for 30 days, and that time has passed. |

Restore never touches an environment or service the source run did not change, and it touches no ECR repository.

## Restore a restore

A restore run cannot be re-run. If a restore fails partway, restore the original run again.

See [Concepts](../concepts.md#restore-and-re-run).
