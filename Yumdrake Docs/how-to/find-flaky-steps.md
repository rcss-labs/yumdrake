# Find flaky steps

A step that fails and then passes when it is run again teaches people to press **Run again** without reading the failure. The **Step health** page shows which steps do that, how often, and what it costs in time.

## Open the report

Open **Step health** in the sidebar, after **Overview**. Choose the **Environment label**, the **Environment** and the **Period** at the top: 7, 14 or 30 days, as whole UTC days ending today. They apply to every level of the page. Everyone who can sign in can see the report, as with the Overview.

## Read the step types

The first level of the page shows the whole period at a glance:

- Four tiles: **Step attempts**, **Failure rate** (with the number of failed attempts), **Flaky step types** (with the share of retries that passed with nothing changed) and **Time lost**.
- **Failures per day**: the failed attempts of each day. The part marked **Passed on retry** is the failures whose step then passed when it was run again; the rest is **Failed**.
- **Where time is lost**: the six step types that lost the most time. Click one to open it.
- A table with one row per step type:
  - **Step type**: the `use` of the step, such as `verify` or `ecs-deploy`, with a **Flaky** tag when it is.
  - **Used by**: how many services and jobs ran it. A step that is not run per service shows **no service**.
  - **Attempts**: every try counts, so a step that ran three times for one deploy counts three.
  - **Failure rate**: failed tries divided by attempts.
  - **Passed on retry**: the share of retries that passed, and how many retries there were.
  - **Median · p90**: the run time of the last try of each step, at the median and at the 90th percentile, over all its services.
  - **Time lost**: the time the failures and retries cost. See [How time lost is counted](#how-time-lost-is-counted).
  - A small chart of the failures of each day.

Click a column header to sort by it. The default is **Time lost**, most first. The bar above the table also filters it, for example to the flaky step types. See [Filter and sort a list](filter-and-sort-a-list.md).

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

## Open one step type

Click a step type to see where its failures come from. The page shows the same tiles and failures per day for that step type alone, the services or jobs that lost the most time, and a table with one row per service. Switch **By service** to **By job** to split it by the job that ran it instead. Each row has the attempts, failure rate, passed on retry, median and p90, time lost and when it last failed.

## See the runs of one service or job

Click a row to see every run of that step type on that service (or job) in the period, passing ones too. The page shows the number of runs, how many failed and how many passed on a retry, the median duration, a chart of the duration of the last 20 runs coloured by outcome, and a table of the runs. Choose **Failures and retries only** to hide the runs that passed first time.

Each run shows its job (or service), environment, when it ran, how long the last try took, how many tries it needed and its outcome:

- **Passed**: the first try passed.
- **Passed on retry**: a later try in the same run passed.
- **Failed**: the step failed. The last column gives the failure and what the next attempt did:
  - **Passed on re-run #**: the next run with nothing changed passed. The number is that run.
  - **Failed again in #**: the next run with nothing changed failed.
  - **Re-run after a change**: the next run had a changed commit, inputs or version, so it is not a retry.
  - **No re-run yet**: the step was not run again in a later run. This includes a step whose `retry:` tries in the same run all failed, so no later run has tried it yet.

The page keeps the open step type, service or job and the filters in its address, so a link to it opens the same view and the browser's back button goes up a level.

To decide what to do with a failing step, see [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md).

## From the API

- `GET /api/v1/analytics/step-health` returns the rows of the report, one per step type and service.
- `GET /api/v1/analytics/step-health/types` returns one row per step type, with the failures of each day.
- `GET /api/v1/analytics/step-health/breakdown` returns one step type split by service or by job.
- `GET /api/v1/analytics/step-health/runs` returns every run of one step type on one service or job.
- `GET /api/v1/analytics/step-health/failures` returns the recent failing runs of one step type and service.

All of them are described in the [API reference](../api-reference.md).
