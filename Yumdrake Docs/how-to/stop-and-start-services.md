# Stop and start services

Yumdrake can switch services off and on again, restart them, and check that they are healthy. This page shows how to do it. You write the jobs once, as in [Write the YAML files](write-the-yaml-files.md#recipes); then anyone with the `run` permission can use them.

None of these jobs deploys a version, so none of them asks for one.

## Stop services

Run a job whose step uses `ecs-shutdown`. For each service it:

1. Writes down how many tasks the service has, and its auto scaling settings if it has any. The note is a tag named `yumdrake:resume` on the ECS service itself.
2. Lowers and suspends auto scaling, so that it does not start the tasks again.
3. Sets the desired count to 0 and waits until no task runs.

The plan shows a **Tasks** column before you start: how many tasks the service has now and that they will stop. A plan check named `scaling readable` fails when Yumdrake cannot read the service's auto scaling, so that a shutdown is never silently undone by scaling.

## Start them again

Run a job whose step uses `ecs-resume`. For each service it:

1. Reads the note left by the shutdown and starts that many tasks. Auto scaling is put back first.
2. Waits until the service is running that many tasks.
3. Removes the note.

If a service has no note, because it was stopped by hand, the step uses its `count` when it runs no tasks, or leaves a service that already runs as it is. With neither, the plan check `resume count known` fails and the run does not start. The plan shows "Will resume to N tasks" for a service with a note.

## Restart services

A job with `ecs-restart` starts the containers of a service again with the same version. Use it after changing config, or to clear a bad state. With `max_parallel: 1` in the job, services restart one at a time.

## Check health

A job with `verify` changes nothing. It succeeds when the service has stayed healthy for `stable_for` and fails when it does not become healthy before the `timeout`. A service that is shut down fails at once.

## Machines found by tag

Machines that are not ECS services are stopped and started the same way, with `ec2-action` (`do: stop`, `start` or `reboot`) and `asg-action` (`do: stop`, `start`, `refresh` or `set`). Add an `ec2` or `asg` block with a `region` and `tags` to the service's environment, see [Blocks: ec2 and asg](write-the-yaml-files.md#blocks-ec2-asg-and-events). An `asg-action` stop writes the group's sizes in its `yumdrake:resume` tag and the matching start puts them back. Pair a stop job and a start job with scheduled runs for "stop dev at night, start it in the morning", see [Stop dev machines at night](write-the-yaml-files.md#stop-dev-machines-at-night). Restore does not cover these steps: the opposite of a stop is a start. EventBridge rules found by tag are switched off and on again the same way, see [Pause scheduled rules during a deploy](pause-scheduled-rules-during-a-deploy.md).

## Databases found by tag

RDS databases are stopped, started, rebooted and snapshotted with `rds-action` (`do: stop`, `start`, `reboot` or `snapshot`). Add an `rds` block with a `region` and `tags` to the service's environment, see [Write the YAML files](write-the-yaml-files.md). The block selects standalone DB instances and Aurora clusters whose tags hold every tag you name. A cluster's member instances are never stopped or started on their own: the cluster is. `reboot` works on instances only in this version, and a run acts on at most 10 databases per step.

A stop job and a start job, run from schedules, give "stop dev at night, start it in the morning" for the databases. The night job:

```yaml
groups:
  databases:
    label: Dev databases
    services: [orders]

steps:
  - name: stop-databases
    use: rds-action
    do: stop
    group: databases
```

The morning job is the same with `do: start`. To stop a database, run a migration and start it again in one job, put the start step under `always`, which runs whatever the outcome of the steps before it:

```yaml
always:
  steps:
    - name: start-databases
      use: rds-action
      do: start
      group: databases
```

Keep these in mind:

- RDS starts a stopped database again by itself after seven days. A stop step does not hold it down: schedule the stopping job at least once a week (a nightly schedule does), or the database comes back up and is billed until the next run.
- A stopped database still costs its storage and backups.
- `start` starts every stopped database the tags select, including one somebody stopped by hand.
- A stop writes no final snapshot. `do: snapshot` takes one of each database, named `yumdrake-<run id>-<database>`; see [Restore a database from a snapshot](restore-a-previous-version.md#restore-a-database-from-a-snapshot). Yumdrake never deletes it.

## What these runs do not do

- **Restore does not apply.** A restore puts a version back. These runs change no version, so the run page has no **Restore** button for them. The opposite of a shutdown is a job with `ecs-resume`.
- **A half-done shutdown can be finished.** The count is written before anything is changed. If a run stops halfway, run the shutdown job again for that service, or run the resume job to put it back.
- **Other tools must leave the tag alone.** The count lives only in the `yumdrake:resume` tag on the ECS service. If Terraform or another tool manages the service's tags and removes it while the service is stopped, the record is gone. Make that tool ignore the tag, and give the `ecs-resume` step a `count` so a start still works without it.
- **The plan warns about auto scaling it cannot put back.** If a service's auto scaling is paused, or still active on a stopped service, and nothing recorded its settings, the plan and the run's log say so and leave it as it is. Set the scaling by hand in that case.
- **They need extra AWS permissions.** `ecs:TagResource`, `ecs:UntagResource` and `ecs:ListTagsForResource` on the services, `application-autoscaling:DescribeScalableTargets` and `application-autoscaling:RegisterScalableTarget` for shutdown and resume, and `elasticloadbalancing:DescribeTargetHealth` for `verify` on a service with a load balancer. See [Installation](../installation.md).

## From the CLI

```sh
yumdrake run stop-services --env qa --only worker --yes --watch
yumdrake run start-services --env qa --only worker --yes --watch
```

`--only` narrows the run to one service. There is no `--set`, because there is no version.

See [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md) when a run does not end well.
