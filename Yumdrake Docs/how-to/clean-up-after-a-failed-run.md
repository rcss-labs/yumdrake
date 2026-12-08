# Clean up after a failed run

A deploy that fails half way can leave things as it found them only if something puts them back: a scheduler you switched off, a service left scaled down, an on-call who has not been told. The job's `on_failure` block does that, and can also restore what the run changed.

## 1. Add the block

```yaml
steps:
  - name: stop-cron
    use: events-rule
    group: schedulers
    do: disable
  - name: deploy
    use: ecs-deploy
    group: backends
    needs: [stop-cron]

on_failure:
  steps:
    - name: start-cron-again
      use: events-rule
      group: schedulers
      do: enable
    - name: tell-oncall
      use: slack-message
      group: backends
      channel: "#oncall"
      text: "Deploy of {service} to {env} failed (run {run})"
      needs: [start-cron-again]
  restore: true
```

Failure steps are ordinary steps (up to 10) apart from `copy-config`, `ecs-deploy`, `lambda-deploy`, `s3-publish` and `ecr-promote`. See [the YAML reference](../yaml-reference.md#on_failure).

## 2. Read the plan

The plan lists the failure steps under "If the run fails", with their locks, and they are approved with the rest of the run. A failure step that changes another AWS account asks for the same approval as an ordinary step would.

## 3. When a run fails

When every ordinary step is over and some service did not get through, the run page says `Running the steps for a run that failed or partly failed`. That is a run that ends `failed` (no service was updated) or `partially_succeeded` (some were, some were not). The run keeps its locks until they finish and then ends in the state its ordinary steps give it, with its original reason. If one of them fails too, the reason ends with ` Also failed afterwards: <step>`.

The steps do not run when the run succeeded or was cancelled, or while a leg is `unknown` (settle it first, see [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md)). You can cancel them; the run still ends `failed` or `partially_succeeded`. If an administrator releases the run's locks by hand, the failure steps and the automatic restore are skipped.

## 4. The automatic restore

With `restore: true`, Yumdrake then creates a restore run as the person who asked for the run, for every service the run changed, what the Restore button does for that run. This also happens after you cancelled the failure steps. It follows the same rules as pressing Restore yourself, so it may wait for approval or a freeze lift, and it is refused if that person may no longer restore or has too many open runs. A refusal shows on the run page and in the finished Slack message as `Could not restore automatically: <reason>`; the run keeps its end state. The message names the restore run when one was started. See [Restore a previous version](restore-a-previous-version.md).

After an automatic restore of a partly failed run, do not use "Run the failed services again": it updates only the services that failed, so the environment would be left mixed (the failed services on the new version, the others back on the old one). Start a full run of the job instead. The run page shows this as a hint next to the button.

## Steps that run after a successful run, or in every case

The same mechanism has two more blocks next to `on_failure`: `on_success`, for steps that should run only when every ordinary step succeeded (tell the team, tag the release), and `always`, for steps that must run whatever the outcome (switch a scheduler back on, lift a maintenance page).

```yaml
on_success:
  steps:
    - name: tell-team
      use: slack-message
      group: backends
      channel: "#deploys"
      text: "{service} {version} is live in {env}"
always:
  steps:
    - name: start-cron-again
      use: events-rule
      group: schedulers
      do: enable
```

- They are ordinary steps with the limits of failure steps (up to 10 each, the same refused actions, `needs` only inside the block) and are planned, locked and approved with the run. The plan lists them under "When the run succeeds" and "In every case".
- After the ordinary steps, a run that succeeded runs its `on_success` steps and a run that failed or partly failed runs its `on_failure` steps. Then the `always` steps run, and last the automatic restore. The run page says `Running the steps for a finished run` while they run. After a cancel, or while a leg is `unknown`, none of them runs.
- If an `on_success` or `always` step fails on a run whose steps all succeeded, the run ends `failed` with the reason `Failed afterwards: <step>` and the finished message says so. The deploy did not fail, so no `on_failure` step runs and nothing is restored; look at the failed step and fix what it does. On a run that had already failed, a failed `always` step adds ` Also failed afterwards: <step>` and the restore still happens.
- "Run the failed services again" cannot re-run only these steps: it updates the services whose ordinary steps failed, with the job's blocks planned again, and says so when only an `on_success` or `always` step failed.
- `on_failure` and `always` steps may use `cf-origin`, `github-workflow` and `http-request`, so a job can switch traffic, start a workflow or send a request after a failed deploy if you write that step. A request cannot be restored, so this is how to take one back: write the opposite request in `on_failure.steps`, and close a maintenance window on a status page in `always`, which runs after a success too. The approver sees these steps in the plan, under "If the run fails" and "In every case", and approves them with the run.
- If a person cancels the run while the `on_success` or `on_failure` steps run, the `always` steps do not run; the run keeps the state its ordinary steps gave it and its reason ends with `The always steps did not run: the run was cancelled.`
