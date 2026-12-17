# Deploy an ECS service blue/green

ECS can deploy a service blue/green: it starts the new tasks next to the old ones, shifts traffic, waits for a bake time and rolls back by itself when an alarm fires. Yumdrake does not do this for you. It follows the service's own deployment configuration and waits for ECS's verdict.

## What Yumdrake does and does not do

`ecs-deploy` changes one thing: the image of the containers that come from the service's `ecr_repository`, in a new task definition revision. It never changes the service's deployment configuration. It leaves these as they are:

- the strategy (`ROLLING`, `BLUE_GREEN`, `LINEAR` or `CANARY`);
- the bake time;
- the lifecycle hooks;
- the deployment circuit breaker and its rollback;
- the alarms.

Terraform owns them, as it owns the task definitions. If Yumdrake also set them on each deploy, the two would fight: the next `terraform apply` would put back what Terraform says, and the next deploy would change it again. One owner keeps the service's settings in one place, where the approver can read them.

So the job file does not set the strategy. It can only say what it expects. The optional step field `strategy` takes `rolling` or `blue-green`, written out. Left out, the step follows whatever the service has. With it, Yumdrake checks that the service deploys that way, and fails the plan or the leg when it does not. See the `strategy` row of [the job file fields](../yaml-reference.md#job-files).

## Set it up in Terraform

Set the strategy, the bake time and the lifecycle hooks in `deployment_configuration` of `aws_ecs_service`, and the green target group and listener rules in `advanced_configuration` of its load balancer. The argument names below match the AWS provider documentation (December 2026); check them against your provider version:

```hcl
resource "aws_ecs_service" "api" {
  # ...
  deployment_configuration {
    strategy             = "BLUE_GREEN"
    bake_time_in_minutes = 10

    lifecycle_hook {
      hook_target_arn  = aws_lambda_function.smoke_test.arn
      role_arn         = aws_iam_role.lifecycle_hook.arn
      lifecycle_stages = ["POST_TEST_TRAFFIC_SHIFT"]
    }
  }

  load_balancer {
    target_group_arn = aws_lb_target_group.blue.arn
    container_name   = "api"
    container_port   = 8080

    advanced_configuration {
      alternate_target_group_arn = aws_lb_target_group.green.arn
      production_listener_rule   = aws_lb_listener_rule.prod.arn
      test_listener_rule         = aws_lb_listener_rule.test.arn
      role_arn                   = aws_iam_role.ecs_infrastructure.arn
    }
  }
}
```

Apply the change through the usual Terraform run. Yumdrake reads the service's settings on its next run.

## The job

Add `strategy` to the `ecs-deploy` step. Set a `timeout` longer than the bake time:

```yaml
apiVersion: yumdrake/v1
kind: Job
name: deploy-api
groups:
  backends:
    services: [api]
steps:
  - name: deploy
    use: ecs-deploy
    group: backends
    strategy: blue-green
    timeout: 45m
```

`strategy` is written out: `blue-green` or `rolling`, with no placeholders. On any other action it is refused.

## What the plan says

The plan shows the check `deployment strategy` for every ECS service the run deploys with the ECS deployment controller. It says what the service has, for example:

- `rolling, with the deployment circuit breaker and rollback: the leg waits for ECS's verdict and fails when ECS rolls back`
- `blue/green, bake time 10 minutes, lifecycle hooks at POST_TEST_TRAFFIC_SHIFT; the leg waits for ECS's service deployment to finish, bake time included. ecs-deploy follows the service's deployment configuration and does not change it`

When the step asks for a strategy the service does not have, the check fails and nothing is deployed:

- `the step asks for strategy blue-green, but the service deploys with ROLLING; ...`

The plan also warns when the step's `timeout` is not longer than the bake time, because the leg would end before ECS finishes the bake.

The leg checks the strategy again just before it updates the service. If someone changed the service after the plan, the leg fails with `the service's deployment strategy changed since the plan`, and the service is not updated.

## What the run shows

On the run page each service is one line, which names the stage ECS is in while the leg runs. Open the arrow beside a service to see:

- the ECS deployment status, the strategy and the bake time;
- the stage, and ECS's reason when it gives one;
- the circuit breaker, for example `Monitoring: 1 of 3 failed tasks`, when the service uses one;
- the alarms, when the service uses them;
- the rollback reason, when ECS rolls back;
- the lifecycle hooks.

These details open by themselves when the leg failed, ECS rolled back, the circuit breaker or an alarm was triggered, or a pause hook is waiting.

A blue/green leg (and a linear or canary one) waits for ECS's service deployment. It ends:

- **succeeded** when ECS's deployment is `SUCCESSFUL`. The bake time is part of ECS's deployment, so the leg does not wait for a stable window of its own.
- **failed** with `another revision replaced this one` when ECS's deployment is `SUCCESSFUL` but the service now runs another revision (a later deploy took over).
- **failed** with `the ECS deployment was stopped` when the deployment's status is `STOPPED`.
- **failed** with `timed out after ...` at the timeout, or **unknown** when ECS is still rolling back or stopping the deployment at that moment.
- **failed** with `ECS rolled back` when ECS rolls back. While ECS is rolling back, the leg keeps waiting and shows the rollback reason.
- **unknown** with `ECS could not roll back` when ECS's rollback itself fails (`ROLLBACK_FAILED`). Check the service in ECS before you deploy again.

When the step has no `timeout`, the leg waits for the runner's rollout timeout plus the bake time.

A lifecycle hook of type `PAUSE` stops the deployment until someone continues it or rolls it back in ECS. The leg says so while it waits. Yumdrake does not continue or roll back a deployment by itself.

## Rolling with the circuit breaker

A service that deploys `ROLLING` with the deployment circuit breaker and rollback needs no `strategy` field. The leg then no longer applies its own rule for stopped tasks. It waits for ECS's verdict, and still stops at the timeout.

- When ECS rolls back, the leg fails with `ECS rolled back`. The detail names the circuit breaker, for example `circuit breaker TRIGGERED (3 of 3 failed tasks)`, the alarms that fired, and ECS's reason.
- When ECS's rollback itself fails (`ROLLBACK_FAILED`), the leg ends **unknown** with `ECS could not roll back`, as a blue/green leg does. Check the service in ECS before you deploy again.
- When the deployment is stopped without a rollback (`STOPPED`), the leg fails with `the ECS deployment was stopped`.
- Without a circuit breaker, or with one that does not roll back, the leg judges the rollout itself: three stopped tasks of the new revision fail it.

## Restore

A restore puts the previous task definition back. If ECS is still deploying the service at that moment (for example a deploy leg that timed out or ended unknown), and rolling that deployment back lands on the previous task definition, the restore has ECS roll it back. The restore waits until ECS reports `ROLLBACK_SUCCESSFUL`. The leg shows `ECS is rolling back the deployment in progress`, then `ECS rolled back the deployment in progress` once ECS reports `ROLLBACK_SUCCESSFUL`. If ECS's deployment ends without a rollback, the leg fails with `ECS did not roll the deployment back`; if ECS rolls back to a revision other than the previous one, it fails with `ECS rolled back to another revision`; if the rollback fails, it ends unknown with `ECS could not roll back`.

In any other case the restore updates the service as before. ECS then deploys the previous revision with the service's own strategy, hooks and bake time. See [Restore a previous version](restore-a-previous-version.md).

## IAM

The deployment role needs these actions on ECS:

- `ecs:ListServiceDeployments`
- `ecs:DescribeServiceDeployments`
- `ecs:DescribeServiceRevisions`
- `ecs:StopServiceDeployment`

The example in `deploy/terraform/example/target-account/iam.tf` grants them for the named clusters.

Without the read actions, a rolling deploy still works: the leg judges from the service alone and logs once that it could not read the service deployment. A blue/green deploy cannot be judged, so its leg ends unknown and names the missing action.

## Testing

Floci, the local AWS emulator, answers the ECS service deployment reads, so a rolling deploy and a restore that updates the service run against it. It has no circuit breaker, blue/green or other native strategy, lifecycle hooks or `StopServiceDeployment`, so that behaviour is covered by unit tests on recorded ECS answers.
