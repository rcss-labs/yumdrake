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

When every ordinary step is over and no service was updated, the run page says `Running the steps for a failed run`. The run keeps its locks until they finish and then ends `failed` with its original reason. If one of them fails too, the reason ends with ` Also failed afterwards: <step>`.

The steps do not run when the run succeeded or partly succeeded, when it was cancelled, or while a leg is `unknown` (settle it first, see [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md)). You can cancel them; the run still ends `failed`.

## 4. The automatic restore

With `restore: true`, Yumdrake then creates a restore run as the person who asked for the run, for the services the run changed. It follows the same rules as pressing Restore yourself, so it may wait for approval or a freeze lift, and it is refused if that person may no longer restore or has too many open runs. A refusal shows on the run page and in the finished Slack message as `Could not restore automatically: <reason>`; the run stays `failed`. See [Restore a previous version](restore-a-previous-version.md).
