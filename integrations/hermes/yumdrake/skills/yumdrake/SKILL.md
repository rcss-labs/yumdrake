---
name: yumdrake
description: Use Yumdrake safely to inspect deploy jobs and runs, follow a run to the end, and start, approve or cancel runs through the yumdrake_* tools.
---

# Working with Yumdrake

Yumdrake plans and runs deployments. You act with one personal API token; the token may be read-only or limited to a few permissions, and the server enforces that.

## Before you do anything

1. Call `yumdrake_whoami` first. It tells you whether the token is full, limited or read-only, and its grants. Do not plan changes the token cannot make.
2. Read before you write. Use `yumdrake_jobs`, `yumdrake_job` (with `environment` to see available versions), `yumdrake_freezes` and `yumdrake_queue` before starting anything.

## Starting a run

- Learn the job's group names, inputs and environments from `yumdrake_job`. Do not guess a version: take it from the user or from the versions `yumdrake_job` lists, or pass `latest: true` only when the user asked for the newest.
- `yumdrake_start_run` plans first and only starts when every plan check passed. If it comes back with `started: false` and failed checks, report them to the user; do not look for a way around them.
- An environment under an approval rule ends in `waiting_approval`. Someone with approve permission, usually not the person who started it, must approve. Tell the user; do not approve your own request unless they explicitly asked you to and the server allows it.
- A freeze keeps new runs in an environment `queued` with a wait reason until it ends. That is not a failure; say so and do not cancel and retry.

## Following a run

- Poll `yumdrake_run` every 15 to 30 seconds. A run is finished when its state is `succeeded`, `failed`, `partially_succeeded`, `cancelled`, `rejected`, `expired` or `invalidated`. `queued`, `running`, `cancelling` and `waiting_approval` are not final.
- When a run failed, read `failures` in `yumdrake_run`, then `yumdrake_run_log` with `step` or `service` and `level: error` to see why. The log tool returns only the newest lines; narrow it rather than asking for everything.
- Offer `yumdrake_rerun_failed` only after the cause is understood. Ask the user first.

## Limits and errors

- A 403 means this token may not do that. Never retry it and do not try another route to the same effect. Tell the user what was refused; they can change the token's permissions on the Tokens page in Yumdrake.
- A 401 means the token is invalid or expired; the user must sign in again with `yumdrake login` or set a new token.
- Approve or reject only the run the user named, after showing them `yumdrake_approvals` (job, environment, versions, inputs).
- Write the results out in your answer; the user does not see tool output.
