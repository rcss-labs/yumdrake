# Shift Lambda traffic gradually

This page shows how to send a Lambda alias's traffic to a new version in steps, with CloudWatch checked at each step, and how to roll back. The field reference is in [yaml-reference.md](../yaml-reference.md#job-files) and the outputs in [Outputs](../yaml-reference.md#outputs); here you see the recipe, what happens when a check fails, and what the runner does if it dies in the middle.

Function configuration (environment variables, memory, timeout, layers, role, provisioned concurrency) stays Terraform's. No step here changes it: the shift changes only which version an alias sends traffic to.

## Before you start

- The function and the alias exist, and the alias points at one version alone. Yumdrake does not create functions or aliases.
- The service has a `lambda` block in the environment, and the target account has `enable_lambda` set to `true`. The IAM actions are listed at the end of this page.
- The alias is not split. A shift needs one version at the start; if an earlier run left the alias split, reset it first (see [Roll back a stuck canary](#roll-back-a-stuck-canary)).

## The canary recipe

Publish the new code without moving the alias, then shift to the version it published:

```yaml
steps:
  - name: deploy
    use: lambda-deploy
    group: fns
    from: "s3://builds-{env}/{service}/{version}.zip"

  - name: canary
    use: lambda-shift
    group: fns
    needs: [deploy]
    alias: live
    to:
      step: deploy
    steps: [10, 50, 100]
    interval: 10m
    check:
      max_error_rate: 1
      max_p99_ms: 800
      alarms: [orders-handler-errors]
      min_invocations: 50
```

- `lambda-deploy` without `alias` updates the code and publishes a version. No alias moves, so all traffic stays on the old version.
- `to: {step: deploy}` is the version that `deploy` published for each function in this run. The step must be in `needs`, in the same group, and must not name the shift's alias.
- `steps: [10, 50, 100]` sends 10%, then 50%, then 100% of the alias's traffic to the new version. The last percentage must be 100.
- `interval: 10m` is the wait at each percentage before the next. The default is 5m.
- The shift counts the new version's invocations only. Without `check` it only waits the intervals.

## What a shift does

1. It checks that the alias is on one version alone. Otherwise it fails and changes nothing.
2. For 10%, it moves the alias so that 10% of the traffic goes to the new version and 90% stays on the old one.
3. It watches the check and the alarms for the whole interval. An alarm in `ALARM` fails the shift early.
4. At the end of the interval, when the check has a metric condition (`max_error_rate`, `max_throttles`, `max_p99_ms` or `max_iterator_age_ms`, with the `min_invocations` that comes with them), it waits two more minutes, so CloudWatch has published the metrics, and then judges the interval. A check with only `alarms`, or no check, skips the wait.
5. If the interval passes, it moves on to the next percentage. At 100% the alias points at the new version alone, and the step succeeds.

The timeout counts the intervals and the two-minute waits. Its default is (number of steps minus 1) times (interval plus 2 minutes), plus 15 minutes. With `[10, 50, 100]` and a 10-minute interval the default is 39 minutes. The timeout counts from the first change, after any approval. A `timeout` shorter than the intervals and waits needs is refused when the file is read.

## What the check reads

The check reads the function's metrics for the alias with the `ExecutedVersion` dimension set to the new version. Errors and latency of the old version do not count against the new one. CloudWatch does not split throttles by version, so `max_throttles` is read over the whole alias, both versions.

`min_invocations` (default 1) is the fewest invocations of the new version the interval must have. At 10% of a quiet function that may be none. Raise the interval, or lower `min_invocations`, for such a function; `0` lets a function with no traffic pass.

Each alarm must be `OK`. An alarm in `INSUFFICIENT_DATA` fails the check unless `allow_insufficient_data: true` is set.

## When a shift fails

On a failed check, an alarm in `ALARM`, a cancel or a timeout, the shift puts every function's alias back on the old version before it ends. Then the step fails and names the function and the failure. The new version stays published; nothing is deleted.

- A cancel ends the step `cancelled`, once the aliases are back on the old version.
- If a move back cannot be confirmed, the step ends `unknown` and keeps its locks until a person settles it.
- An alias that somebody else moved to a third version is left as it is, and the step names it.

Set `allow_failure` on a shift and the file is refused: a failed shift must fail the run.

## If the runner dies

The shift records each move and the step it is on. If the runner dies, the next attempt reads those records and each function's alias from AWS. It resumes the interval that was running from where it started (it does not restart the interval), finishes a revert it had begun, and puts the aliases back on the old version before it ends.

## Roll back a stuck canary

A stuck canary is an alias that still splits traffic. Put it on one version with a `lambda-alias` step:

```yaml
steps:
  - name: rollback
    use: lambda-alias
    group: fns
    alias: live
    to:
      version: 41
```

`to: {version: 41}` is the version the alias should point at. The step sets the alias to that version alone, whatever its weights were. It is refused when the version does not exist. If the alias already points at that version alone, the step succeeds, asks no approval and changes nothing.

`to: {alias: staging}` points the alias at the version another alias of the same function points at, read when the plan is made. That alias must point at one version alone.

## Several functions

When the `lambda` block has `functions`, the shift moves every function's alias at the same time: each percentage is set on all functions before the interval starts. If the check fails on any function, every function is reverted. To shift only some of them, name them:

```yaml
  - name: canary
    use: lambda-shift
    group: fns
    needs: [deploy]
    alias: live
    functions: [orders-api-prod]
    to:
      step: deploy
    steps: [10, 100]
```

The other functions of the service keep their aliases.

## Check without shifting

`lambda-check` reads the same metrics once and changes nothing. Its conditions are written on the step itself:

```yaml
  - name: gate
    use: lambda-check
    group: fns
    needs: [deploy]
    qualifier: live
    window: 10m
    max_error_rate: 1
    max_throttles: 0
    alarms: [orders-handler-errors]
    wait: true
    timeout: 30m
```

- `window` (default 5m, from 1m to 1h) is the time the metrics are read over.
- `wait: true` checks again every minute until the conditions hold or `timeout` ends (default 15m). Without `wait` it checks once.
- A check needs at least one of `max_error_rate`, `max_throttles`, `max_p99_ms`, `max_iterator_age_ms` or `alarms`.
- `lambda-check` takes no lock, cannot be restored, and is not a change for approval.

## Locks

Each function has one lock, the same one `lambda-deploy` takes, and `lambda-alias` and `lambda-shift` take the locks of the functions they move. Two runs that change the same function take turns on it. `lambda-check` takes no lock.

## IAM actions

The deployment role of the target account needs, for the functions the steps act on:

- `lambda:GetAlias` and `lambda:UpdateAlias` for `lambda-alias` and `lambda-shift`, with `lambda:GetFunction` for the function checks.
- `cloudwatch:GetMetricData` for `lambda-check` and `lambda-shift` checks.
- `cloudwatch:DescribeAlarms` for `alarms`.

The Terraform of the target account grants the CloudWatch actions when `enable_lambda` is `true` and `lambda_function_names` is not empty, so every function of a `functions` list must be in `lambda_function_names`. A missing permission is named in the plan, for example `the deployment role needs cloudwatch:GetMetricData`.

During a shift, throttles are counted for the whole alias, both versions, since a throttled request never runs on a version.
