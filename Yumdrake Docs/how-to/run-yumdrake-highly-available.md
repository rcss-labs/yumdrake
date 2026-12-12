# Run Yumdrake highly available

A run survives the loss of an orchestrator or a runner. Whether the step that was running is resumed, checked or left for a person depends on where it was. This guide shows the layout that is tested, what happens on each failure, what to watch, and which settings matter.

PostgreSQL and Valkey are not covered by the test, and the test does not stop them. Run them with their own high availability, for example RDS Multi-AZ and an ElastiCache replication group, as the Terraform example does.

## The tested layout

- Two orchestrators behind a load balancer.
- Three runners.
- One PostgreSQL.
- One Valkey.

The orchestrators share the database and Valkey, and they must have the same `YUMDRAKE_VALKEY_KEY_PREFIX`. The runners need no load balancer: they connect to PostgreSQL and Valkey only.

The Terraform example runs `orchestrator_desired_count = 2` by default. Compose sets the runner count with `YUMDRAKE_RUNNER_REPLICAS`.

Proof: `test/e2e/ha_test.go`. Its four `TestHA...` tests start this layout as real processes. Run them with `make test-ha`; CI runs them as the "high availability (chaos)" job.

## Load balancer health checks

Send traffic only to orchestrators whose `GET /readyz` answers `200`. `/readyz` checks PostgreSQL and Valkey. `/healthz` only says that the process is up. Use it for the container's liveness check: the images' `healthcheck` command uses `/healthz`.

The Terraform load balancer checks `/readyz` every 15 seconds, with 2 healthy and 3 unhealthy results, a 5-second timeout and a 60-second deregistration delay. An orchestrator whose process exits on ECS is taken out of the target group at once. One that hangs but keeps running fails its checks: with these numbers it keeps getting requests for up to about 45 seconds. Lower the interval and the thresholds for faster failover.

No sticky sessions are needed. Sessions are in Valkey, so either orchestrator serves any signed-in person.

Proof: `test/e2e/ha_test.go` › `TestHAOrchestratorKilledMidRunLeavesTheRunsToTheOther` (a run created through the load balancer after the kill succeeds); `internal/health/health_test.go`.

## What happens when a process dies

| Failure | What happens | How long | Tested by |
| --- | --- | --- | --- |
| A runner dies while a step waits, after its change (for example `ecs-deploy` waiting for the service to be stable). | Its lease runs out. An orchestrator's sweep puts the leg back in the queue. Another runner takes it, finds the change already recorded as done, and only waits again. The change is made once. | Up to `YUMDRAKE_LEASE` (30s) + `YUMDRAKE_SWEEP_INTERVAL` (2s) + `YUMDRAKE_RUNNER_POLL` (2s). | `test/e2e/ha_test.go` › `TestHARunnerKilledWhileWaitingIsResumedAndChangesOnce`; `test/e2e/engine_test.go` › `TestRunnerKilledMidLegIsResumedByTheOther`; `internal/queue/queue_integration_test.go` › `TestSweepRequeuesThenMarksUnknownAtFiveAttempts` |
| A runner dies in the middle of a change: the AWS call was sent, and no answer was recorded. | The next runner finds the change "intended" and checks the real system. Real steps look for what they did: `ecs-deploy` finds its tagged task definition, and `ecs-run-task` adopts its task. They then carry on. When a step cannot tell, the leg ends `unknown` and the run waits in `needs_reconciliation` for a person. It never sends the change a second time on a guess. The test uses a step whose earlier change is not visible, so it shows the unknown path. See [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md). | The same as the first row, then the run waits for a person. | `test/e2e/ha_test.go` › `TestHARunnerKilledMidChangeEndsUnknownAndIsNotRepeated`; `internal/runner/runner_integration_test.go` › `TestShutdownDuringChangeLeavesOperationAmbiguousForNextAttempt`; `internal/steps/ecsdeploy/ecsdeploy_test.go` › `TestAmbiguousRegisterLooksForTaggedRevisionFirst`; `internal/steps/ecsruntask/ecsruntask_test.go` › `TestRunTaskTakeoverAfterAnIntendedStartAdoptsTheTaskWithoutCallingRunTask`; `internal/steps/lambdadeploy/lambdadeploy_test.go` › `TestAnUnansweredPublishIsFoundByItsDescriptionAndNotMadeTwice` |
| A runner only stalled (a long pause or a network cut), and comes back after its leg was taken. | Every write it makes is fenced by the leg's generation, and it is refused. It cannot overwrite the new attempt. | At its next write. | `internal/queue/queue_integration_test.go` › `TestStaleGenerationIsRejectedEverywhere`, `TestStaleCompleteDoesNotOverwriteNewerResult`; `internal/runner/runner_integration_test.go` › `TestLeaseLostCancelsExecutorAndDropsItsResult` |
| A leg's lease runs out five times. | The leg becomes `unknown`. A step that keeps killing its runner does not loop for ever. | Five lease expiries. | `internal/queue/queue_integration_test.go` › `TestSweepRequeuesThenMarksUnknownAtFiveAttempts` |
| An orchestrator dies. | The other orchestrator keeps advancing every active run on its timer, sweeps leases and fires schedules. Nothing is handed over, because nothing is owned by one orchestrator. Wake-ups sent to the dead one are lost; the timer (`YUMDRAKE_SWEEP_INTERVAL`) covers them. | Runs: within seconds. The runner's wake-up reaches the other orchestrator through Valkey, and the sweep timer is the backstop. Requests: the load balancer's detection time (see above). | `test/e2e/ha_test.go` › `TestHAOrchestratorKilledMidRunLeavesTheRunsToTheOther`; `test/e2e/engine_test.go` › `TestTwoOrchestratorsProduceOneConsistentRun`; `internal/engine/advance_integration_test.go` › `TestTwoAdvancersNeverQueueALegTwice`; `internal/engine/schedule_integration_test.go` › `TestTwoSweepsAtOnceFireADueScheduleExactlyOnce`; `internal/engine/trigger_integration_test.go` › `TestListingsAreSharedAndTwoOrchestratorsDoNotBothFire` |
| An orchestrator and a runner die together. | Both of the rows above apply. | Both of the above. | `test/e2e/ha_test.go` › `TestHAOrchestratorAndRunnerKilledTogether` |
| A graceful stop: a deploy, a scale-in, or `docker compose stop`. | The runner stops claiming new legs. It gives running legs `YUMDRAKE_SHUTDOWN_TIMEOUT` (20s) to finish, and hands the rest back to the queue at once, without waiting for the lease. These releases do not count toward the five expiries. Keep the container stop timeout longer than that: Compose `stop_grace_period` 30s, ECS `stopTimeout` 30. | Up to `YUMDRAKE_SHUTDOWN_TIMEOUT`. | `internal/runner/runner_integration_test.go` › `TestShutdownReleasesUnfinishedLegs`, `TestShutdownLetsLegFinishWithinTheTimeout`; `internal/queue/queue_integration_test.go` › `TestReleasesDoNotConsumeTheExpiryBudget` |

## What to watch

The metrics come from the Prometheus `/metrics` export and from the CloudWatch metrics. For setup, see [Operations](../operations.md).

- **`yumdrake_lease_expirations_total`** (CloudWatch `ExpiredLeases`): runners that die or stall in the middle of a step. Alert on `increase(yumdrake_lease_expirations_total[10m]) > 0`.
- **`yumdrake_legs{state="queued"}`** (CloudWatch `QueueDepth`) and **`yumdrake_oldest_queued_leg_age_seconds`**: legs waiting for a runner. A queue that grows while `yumdrake_runners_active` drops means runners are gone.
- **`yumdrake_runners_active`** and **`yumdrake_runner_utilization_ratio`**: how many runners are seen, and how full they are.

Every orchestrator reports the same cluster-wide numbers, read from PostgreSQL. Scrape one address, or use `max without (instance)`. Do not use `sum`, which counts each number once per orchestrator.

Proof: `test/e2e/ha_test.go` › `TestHARunnerKilledWhileWaitingIsResumedAndChangesOnce` (the counter rises after the kill); `test/e2e/observability_test.go` › `TestObservabilityTwoReplicasReportTheSameCounters`; `internal/queue/queue_integration_test.go` › `TestSweepRecordsLeaseExpired`.

## Settings that matter

| Setting | Default | Service | Effect |
| --- | --- | --- | --- |
| `YUMDRAKE_LEASE` | 30s | runner | How long a leg stays with a runner without a heartbeat. A shorter lease means a faster takeover. But a runner that stalls for longer than the lease loses its leg. That is safe, because the generation fences it, but it uses one of the five expiries. |
| `YUMDRAKE_HEARTBEAT` | 10s | runner | How often the runner renews its leases. It must be shorter than the lease. Keep it at most a third of the lease. |
| `YUMDRAKE_SWEEP_INTERVAL` | 2s | orchestrator | How often expired leases are swept and every active run is advanced. |
| `YUMDRAKE_RUNNER_POLL` | 2s | runner | How often an idle runner looks for queued legs when no wake-up arrived. |
| `YUMDRAKE_SHUTDOWN_TIMEOUT` | 20s | runner | How long running legs get to finish on a graceful stop. |

The five expiries are fixed. The defaults trade a slower takeover for fewer false expiries. The test runs with a 4s lease, a 1s heartbeat, a 300ms sweep and a 200ms poll, to stay short.

All settings are described in [Configuration](../configuration.md).

## Run the test yourself

```
make dev-up
make test-ha
```

`make dev-up` starts the local PostgreSQL, Valkey and Floci services. `make test-ha` runs the four `TestHA...` tests in `test/e2e/ha_test.go`.
