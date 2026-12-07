# Promote only what staging ran

A job can say that a run is allowed only when another run has already done the work: production starts only for versions that a staging run finished, or only after a backup succeeded. The rule is `requires` in the job file. Use it when promotion has been a habit and you want the tool to refuse a version that staging never ran.

The rule is checked when a run is created, and again when a queued run is about to start. It is not a button or an override: to get past a refusal you run the required job, or you change the rule in the YAML.

## The staging-to-prod rule

`deploy-backends` deploys to staging and to production. A run in a `prod` environment starts only when every service it deploys has, in a `staging` environment, finished a run of `deploy-backends` with the same version, not more than 7 days ago.

```yaml
apiVersion: yumdrake/v1
kind: Job
name: deploy-backends
environment:
  labels: [staging, prod]
groups:
  backends:
    services: [api, worker]
requires:
  - job: deploy-backends
    label: staging
    when:
      labels: [prod]
    within: 7d
steps:
  - name: roll
    use: ecs-deploy
    group: backends
  - name: smoke
    use: ecs-run-task
    group: backends
    command: ["./smoke", "--quick"]
    needs: [roll]
    timeout: 5m
```

Read it as: "a run of this job in an environment labelled `prod` starts only if, in an environment labelled `staging`, a run of `deploy-backends` succeeded with the same version of each service within the last 7 days."

- `job` may be the job itself, and must be a job in the same repository.
- `label` or `environment` names where the earlier run must have happened; write one of them, not both.
- `when.labels` says which runs of this job the rule is for. Runs in environments with none of these labels are not checked.
- `same_version` is `true` by default, so it does not need to be written. It needs at least one group of the job that takes a version, as `backends` does here.
- `within` is optional with `same_version: true`. It limits how old the staging run may be: `1h` to `365d`.

### Put the smoke check in the deployed group

The rule looks at the services a run deploys. A check that lives in another group's service does not count for those services, so a smoke test kept in a different group does not block a promotion of the services it does not cover. Put the check in the group it tests, as `smoke` is in `backends` above, so the staging run that passed it is the one that counts.

## A run that only needs another run to have happened

Some rules do not compare versions. "The backup job ran here in the last hour" is a rule with `same_version: false`. It needs `within`, and it does not look at services or versions: it asks for a run of the required job that succeeded in the time given, and that is the newest run of that job in the matching environment.

```yaml
apiVersion: yumdrake/v1
kind: Job
name: migrate-database
environment:
  labels: [prod]
groups:
  backend:
    services: [api]
requires:
  - job: backup-db
    label: prod
    when:
      labels: [prod]
    same_version: false
    within: 1h
steps:
  - name: migrate
    use: ecs-run-task
    group: backend
    command: ["./manage", "migrate"]
    timeout: 10m
```

Here `backup-db` must have a run in a `prod` environment that succeeded within the last hour, and that run must not have been restored. A job with no group that takes a version can use `same_version: false`.

## What the Run form shows

On the job's **Run** tab, when the rule applies to the environment you chose, a note sits above the groups: `Only versions that deploy-backends finished in staging can run here.`

- A version that does not qualify is greyed out, with the reason as its tooltip. It stays in the list and can still be selected, so you can see the reason before you press Run.
- While a selected service has a version that does not qualify, the **Run** button is disabled, and the reasons are listed under it, one line per service.

The server's answer when the run is created stays the authority: if the page and the server disagree, the server decides.

## What a refusal looks like

A refused run names the rule and each service that is not met, one line each:

```
This run needs deploy-backends to have succeeded in staging first (requires):
api 1.4.2: no run of deploy-backends in staging has deployed it
worker 1.4.2: run #812 in stg-01 did not succeed for it (partially succeeded)
```

The lines are shown on the web Run form, in the API answer (`409`, with the lines in `problems`), and by the command line when a run is refused. For `same_version: false` the whole sentence is the header and there are no service lines: `This run needs a run of backup-db in prod that succeeded in the last 1h (requires): there is none.`

The lines name runs by number and environment, but no log text and no step names. You need `view_logs` to read a run's logs.

## What satisfies the rule

- **A run counts** only if it is a deploy run of the required job in an environment that has the entry's label (or is the named environment). A run that ended `failed` never counts, and a run that was restored does not count for the services it restored. A restore run never counts.
- **The newest attempt decides, per environment.** If staging later runs the same version and it fails, that failure replaces the earlier success for that environment. A success in another matching environment still counts.
- **The environment label is read from today's inventory.** If an environment has been relabelled since the staging run, the run counts for the label the environment has now.
- **Runs started any way count**: by a person, a schedule, a trigger, a `run-job` step, or a re-run of failed services.

## Triggers and schedules

A `new-version` trigger on a job whose rule applies to the trigger's environment will normally be refused. The new version has not run in staging yet, so nothing can satisfy the rule when the trigger fires. As before, the trigger does not fire again for that version. The sync warns about this when it reads the file: `trigger new-backend will be refused until deploy-backends has run in staging (requires)`. The warning does not stop the job from running by hand. A schedule or a webhook firing is refused the same way, with the reason recorded.

## When a queued run is refused

A run can wait in the queue, for a freeze, a lock or an approval, before it starts. The rule is checked again when the run is about to start. If the staging run was restored while the prod run was waiting, the prod run ends `failed` with the reason `No longer allowed by requires: ...`, and nothing is changed on the environment.

## There is no override

Nobody can start a run that the rule refuses, administrators included. The ways out are the intended ones:

- run the required job in the environment the rule names, so that a qualifying run exists; or
- change the rule in the job file, which is reviewed in Git and visible in the job's history.

A restore is never refused by this rule, so getting back from a bad state does not depend on it. Restores of a job, and automatic restores after a failure, go through even when the rule is not met.

## Things to know

- The rule is checked on the job's pinned definition. Removing the rule from the file does not release a run that was created while it was in place; adding a rule does not stop a run that is already running.
- Restore and automatic restore are never refused. A restore of the staging run withdraws it: the prod run needs a new staging deploy.
- The same version can be promoted only when staging finished it in the time window. Choose `within` to match how long a staging run should stay valid for prod.
- For the file format, see [the job files in the YAML reference](../yaml-reference.md#job-files). For freezes and approvals, which stop runs in other ways, see [Freeze an environment](freeze-an-environment.md) and [Require approvals](require-approvals.md).
