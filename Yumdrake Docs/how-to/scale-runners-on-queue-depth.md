# Scale runners on queue depth

On ECS, the runner service adds runners when legs wait for one, and removes them when they sit idle. A runner that is running legs is never removed. This guide explains what drives the scaling, which variables set its limits and timing, what happens when a runner stops, and how to check that it works.

You need the Terraform example applied, and access to the AWS account's CloudWatch and ECS. For the metrics and the runner settings, see [Scaling runners](../operations.md#scaling-runners) and [Monitoring and metrics](../operations.md#monitoring-and-metrics). For the variables, see [Installation](../installation.md).

## What scales and on what

The runner service has an Application Auto Scaling target between `runner_min_count` and `runner_max_count`. A target-tracking policy follows the CloudWatch metric `RunnerUtilization` in the namespace `Yumdrake`, with the dimensions in `metric_dimensions`. It aims at `runner_utilization_target` percent (70 by default).

`RunnerUtilization` is the legs that are queued, claimed or running, as a percentage of the slots of the runners seen recently. A slot is one leg a runner executes at once, set by `runner_concurrency` (8 by default). The value is above 100 while legs wait for a runner. With no live runner, it is 100 while any leg waits, so scaling adds one runner, and 0 otherwise.

The metric already counts the queued legs, so no separate policy on queue depth is needed. It also counts the legs in flight and the slots each runner adds. A policy on queued legs alone would ignore both.

The orchestrator writes the metric once a minute by default (see `metrics_interval_seconds` below), as CloudWatch embedded metric format, when `YUMDRAKE_METRICS` contains `emf` (the `metrics_mode` variable). If you run several orchestrators, only the one that holds the PostgreSQL advisory lock writes the metrics, so the numbers are never doubled.

The first `runner_on_demand_count` runners (2 by default) run on Fargate. Every runner above that runs on Fargate Spot.

## How fast scaling reacts

Application Auto Scaling target tracking reads the metric at one-minute granularity and has no setting for a shorter period. The Terraform provider (6.74) has none either, and a newer provider would not help, because the AWS API behind it has no such field. The alarms it creates need three one-minute data points above the target to scale out, so the first runner starts after about three minutes plus the time a Fargate task needs to start.

The variable `metrics_interval_seconds` (default `60`) sets `YUMDRAKE_METRICS_INTERVAL`. With `10` or `30` the metrics are high resolution and the orchestrator writes a line every 10 or 30 seconds. Target tracking still evaluates one-minute data, so it takes the `Maximum` of the six (or two) points in each minute. That sees a short spike that a single point might miss, but it does not cut the three-minute wait on its own. For faster scale-out, turn on the fast scale-out policy below.

### Fast scale-out

To scale out in about 30 seconds, set both variables and apply:

```hcl
metrics_interval_seconds = 10
runner_fast_scale_out    = true
```

`runner_fast_scale_out` (default `false`) adds a step-scaling policy and a CloudWatch alarm next to the target-tracking policy. It needs `metrics_interval_seconds` of `10` or `30`; with any other value Terraform stops with an error, because an alarm with a period of 60 seconds or more is no faster than target tracking.

- The alarm `<name_prefix>-<environment>-runner-fast-scale-out` watches `RunnerUtilization` (`Maximum`, dimensions `metric_dimensions`) with a period of `metrics_interval_seconds`. It fires after 3 data points in a row above 100, that is after about 30 seconds of legs waiting at `10` (90 at `30`). Missing data does not count as breaching.
- The policy then adds runners by how far utilization is above 100: `+1` at 100 to 200, `+2` at 200 to 400, `+4` above 400. The steps are fixed. A 60-second cooldown lets the new runners start and report before the next step, and `runner_max_count` still caps the total.
- Target tracking stays and still scales in, by its own slow low alarm. When both ask for more runners, AWS applies the larger change. Do not edit the alarms AWS manages for target tracking.
- The cost is one high-resolution CloudWatch alarm, on top of the cost of the high-resolution metrics.

To watch it, look at the alarm state in CloudWatch, and list what scaling did:

```sh
aws application-autoscaling describe-scaling-activities \
  --service-namespace ecs \
  --resource-id service/<cluster>/<runner-service> \
  --profile <profile> --region <region>
```

A step-scaling activity names the `runner-fast-scale-out` policy in its cause.

The cost of a short interval: the orchestrator's log volume is 6 times larger at `10`, high-resolution custom metrics cost more than standard ones, and alarms with a period under 60 seconds cost more than standard alarms. The example alarms keep a 60-second period, with `Sum` for the counters, so they mean the same at any interval.

## Set the limits

| Variable | Default | Meaning |
| --- | --- | --- |
| `runner_min_count` | `2` | The fewest runner tasks. Keep two or more so one runner can resume the legs of another. |
| `runner_max_count` | `10` | The most runner tasks the scaling may start. Must be at least `runner_min_count`. |
| `runner_utilization_target` | `70` | The percentage of the slots in use that the policy aims at. Above it, more runners start. |
| `runner_concurrency` | `8` | Legs one runner executes at once. |
| `runner_on_demand_count` | `2` | Runners on Fargate. The rest run on Fargate Spot. |
| `runner_scale_out_cooldown_seconds` | `60` | Seconds after a scale-out before the policy may scale out again. |
| `runner_scale_in_cooldown_seconds` | `300` | Seconds after a scale-in before the policy may scale in again. |
| `metrics_interval_seconds` | `60` | How often the orchestrator writes the metrics: `10`, `30` or a multiple of `60`. See [How fast scaling reacts](#how-fast-scaling-reacts). |
| `runner_fast_scale_out` | `false` | Adds the step-scaling policy and alarm that scale out in about 30 seconds. Needs `metrics_interval_seconds` of `10` or `30`. See [Fast scale-out](#fast-scale-out). |
| `runner_stop_timeout_seconds` | `120` | How long ECS waits after SIGTERM before it stops the runner task. |

To save money between releases, lower `runner_min_count` to what a quiet week needs. Keep it at 2 or more. Raise `runner_max_count` to what release day needs. Apply the change with your Terraform run.

## Cooldowns

The two cooldowns make scaling fast up and slow down.

- The scale-out cooldown is short, so a burst of queued legs gets runners quickly.
- The scale-in cooldown is longer, so a pause between the jobs of one release does not remove the runners the next job needs.

Target tracking also scales in more slowly by itself. AWS creates two CloudWatch alarms for the policy. Their names start with `TargetTracking-service/<cluster>/<service>-AlarmHigh-` and `TargetTracking-service/<cluster>/<service>-AlarmLow-`. The low alarm needs about 15 minutes of data below the target before the service scales in. Do not edit or delete these alarms. AWS manages them, and the policy stops working if they are changed.

## What happens at scale-in

Scale-in never stops a runner that is running a leg.

- While a runner has at least one leg in flight, it turns on ECS scale-in protection for its own task. It sets the protection through the ECS agent endpoint (`$ECS_AGENT_URI/task-protection/v1/state`) for 60 minutes, and renews it every 20 minutes. When the runner is idle, it turns the protection off. Scale-in stops only unprotected tasks, so it stops idle runners.
- The runner task role allows `ecs:GetTaskProtection` and `ecs:UpdateTaskProtection`.
- A protected task also holds up an ECS deployment of a new runner image until it is idle. The runner renews the protection while it is busy and keeps claiming legs until it gets SIGTERM, so under constant load a deploy waits until the load stops. The 60-minute expiry only frees a task whose runner stopped renewing it.

A runner can still be stopped. A Fargate Spot reclaim gives two minutes of warning. A leg can also be claimed in the moment after ECS chooses the task and before the protection is set. In both cases ECS sends SIGTERM to the runner, and then:

1. The runner stops claiming new legs.
2. It gives the running legs `YUMDRAKE_SHUTDOWN_TIMEOUT` to finish. Terraform sets this to `runner_stop_timeout_seconds` minus 30 seconds, so 90 seconds by default. The 30 seconds cover the stop grace, the releases, the runner's last status write, the log flush and the span export.
3. When the time runs out, it stops the legs still running and releases them to the queue. It logs `shutdown timeout reached; releasing unfinished legs`.
4. Another runner claims the released legs and resumes them.

Terraform sets the runner container's `stopTimeout` to `runner_stop_timeout_seconds`. The value must be between 40 and 120 seconds. 120 is the Fargate maximum, and it covers a Spot reclaim's two-minute warning.

## Watch it

Use these five views together. Replace the placeholders with the names from the Terraform example, your AWS profile and your region.

1. **RunnerUtilization.** Graph the metric `RunnerUtilization` in the namespace `Yumdrake`, with the dimensions of `metric_dimensions`. Statistic `Maximum`, period 1 minute. Add a horizontal annotation at `runner_utilization_target`. Above the line for long periods, the service is under-provisioned.

2. **Queued legs per runner.** Add two metrics and a math expression:
   - `m1`: `QueueDepth`, statistic `Maximum`, period 1 minute.
   - `m2`: `ActiveRunners`, statistic `Maximum`, period 1 minute.
   - Expression: `IF(m2 > 0, m1 / m2, m1)`.

   This shows how many legs wait for each runner. Hide `m1` and `m2` so only the expression is plotted.

3. **Desired and running tasks.** In the ECS console, open the runner service and check the Events tab. Or use the ECS service metrics in ContainerInsights, if you have Container Insights on.

4. **Scaling activities.** This command lists the scale-outs and scale-ins, with the reason for each:

   ```sh
   aws application-autoscaling describe-scaling-activities \
     --service-namespace ecs \
     --resource-id service/<cluster>/<runner-service> \
     --profile <profile> --region <region>
   ```

   Use the cluster and runner service names from the Terraform example.

5. **The two target-tracking alarms.** In CloudWatch, open the alarms whose names start with `TargetTracking-service/<cluster>/<service>-`. The high alarm is in ALARM when the utilization is above the target. The low alarm is in ALARM when it stays below the target for about 15 minutes (AWS sets its threshold a little lower than the target). Do not change them.

Runner log lines show what each runner does. On start, the runner logs `scale-in protection follows the busy slots`. If it cannot set the protection, it logs `could not set scale-in protection`. When it releases legs at the end of its shutdown timeout, it logs `shutdown timeout reached; releasing unfinished legs`.

## Troubleshooting

**The service never scales out.** Check two things. First, `metrics_mode` must contain `emf`. Without it the orchestrator writes no `RunnerUtilization`. Second, `metric_dimensions` must match `YUMDRAKE_METRICS_DIMENSIONS`. If they differ, the policy sees no data. The alarms then show `INSUFFICIENT_DATA`.

**The service scales in too slowly.** This is expected. The scale-in cooldown (300 seconds by default) and the low alarm's wait of about 15 minutes both apply. Shorten `runner_scale_in_cooldown_seconds` only if the extra runners cost more than the risk of a slow start for the next job.

**A runner image deploy waits.** This is expected. The deploy waits for the protected tasks, which run legs, to become idle. Under constant load that can take a long time, because a busy runner renews its protection and keeps claiming legs. Deploy the runner image when the queues are quiet.

**Legs are released when a Spot runner is reclaimed.** This is expected. The legs go back to the queue, and another runner resumes them. Check that `runner_min_count` is 2 or more, so that a runner is free to take them.

**`could not set scale-in protection` appears in the runner log.** The ECS agent refused or did not answer the call. Check that the task role has `ecs:UpdateTaskProtection`. Without protection, scale-in can stop that runner while it has legs in flight. Then the legs are released and resumed, as in a Spot reclaim.
