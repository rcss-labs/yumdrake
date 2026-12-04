# Pause scheduled rules during a deploy

Cron-style EventBridge rules keep firing while a deploy or a migration is half done. A job can switch them off first and on again afterwards, and Yumdrake remembers which rules it switched off, so a rule somebody disabled on purpose is never switched on by mistake.

## 1. Give the rules a tag

Tag the rules you want to pause, for example `Role = nightly-jobs` and `Env = dev-02`. Yumdrake finds rules by tags; it never needs their names.

## 2. Add an `events` block to the service

```yaml
# services/jobs.yaml
environments:
  dev-02:
    events:
      region: eu-central-1
      tags: { Role: nightly-jobs, Env: dev-02 }
      # bus: custom-bus        default: the default event bus
```

A rule matches when it is on the bus and has all the tags. Rules that an AWS service manages, and rules in a state other than `ENABLED` or `DISABLED`, are never changed; the plan lists them as left alone.

The tag `yumdrake:resume` is the record that Yumdrake disabled a rule. A rule somebody switches back on by hand keeps the tag until an `enable` job removes it.

## 3. Add the steps to the job

```yaml
groups:
  schedulers:
    services: [jobs]
  app:
    services: [api]

steps:
  - name: stop-cron
    use: events-rule
    group: schedulers
    do: disable
  - name: deploy
    use: ecs-deploy
    group: app
    needs: [stop-cron]
  - name: start-cron
    use: events-rule
    group: schedulers
    do: enable
    needs: [deploy]
```

## 4. Read the plan, then run

The plan lists each rule with its state, its schedule (or `event pattern`) and what will happen to it: enabled rules will be disabled and tagged `yumdrake:resume`; rules that are already disabled are left as they are. It fails when no rule or more than 50 match.

`enable` switches on only the rules that carry the `yumdrake:resume` tag, and removes the tag. If the run stops halfway, run it again: the tag is written before a rule is switched off and removed after it is switched on, so nothing is lost.

The permissions: set `enable_events_rules = true` in the target account's Terraform, see [Connect an AWS account](connect-an-aws-account.md). Restore does not cover these steps: the opposite of `disable` is a job with `enable`. The full description is in [Action: events-rule](write-the-yaml-files.md#action-events-rule).
