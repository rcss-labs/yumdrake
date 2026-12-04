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
