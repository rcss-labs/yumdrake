# Find flaky steps

A step that fails and then passes when it is run again teaches people to press **Run again** without reading the failure. The **Step health** page shows which steps do that, how often, and what it costs in time.

## Open the report

Open **Step health** in the sidebar, after **Overview**. Choose the **Environment label**, the **Environment** and the **Period**: 7, 14 or 30 days, as whole UTC days ending today. Everyone who can sign in can see the report, as with the Overview.

## Read the table

Each row is one step type for one service:

- **Step type**: the `use` of the step, such as `verify` or `ecs-deploy`.
- **Service**: the service the step ran for. A step that is not run per service shows **no service**.
- **Attempts**: every try counts, so a step that ran three times for one deploy counts three.
- **Failure rate**: failed tries divided by attempts.
- **Passed on retry**: the share of retries that passed, and how many retries there were.
- **Median** and **p90**: the run time of the last try of each step, at the median and at the 90th percentile.
- **Time lost**: the time the failures and retries cost. See [How time lost is counted](#how-time-lost-is-counted).

Click a column header to sort by it. The default is **Time lost**, most first.

## What counts as flaky

A step is **Flaky** when it failed and then passed on a retry with nothing changed.

A retry is either:

- a later try of a step that has [`retry:`](../yaml-reference.md#retry), or
- the next run of the same job in the same environment that ran the same step for the same service.

Nothing changed means the same job commit, inventory commit, inputs and version. A retry after any of those changed is not counted. It is not flaky, and it is not a retry in the **Passed on retry** figure.

## How time lost is counted

Time lost for a step is the sum of:

- the run time of each failed try,
- the wait between tries of a `retry:` step,
- the run time of the retry that passed.

Tries of a `retry:` step that were given up before this version was installed count no run time.

## See the runs behind a row

Click the step type in a row to open its panel. It lists the newest 20 runs in which that step failed, with what the retry did:

- **Passed in the same run**: a later try in the same run passed.
- **Passed on re-run #**: the next run with nothing changed passed. The number is that run.
- **Failed again in #**: the next run with nothing changed failed.
- **Re-run after a change**: the next run had a changed commit, inputs or version, so it is not a retry.
- **No re-run yet**: the step was not run again in a later run. This includes a step whose `retry:` tries in the same run all failed, so no later run has tried it yet.

To decide what to do with a failing step, see [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md).

## From the API

- `GET /api/v1/analytics/step-health` returns the rows of the report.
- `GET /api/v1/analytics/step-health/failures` returns the runs of one step type and service.

Both are described in the [API reference](../api-reference.md).
