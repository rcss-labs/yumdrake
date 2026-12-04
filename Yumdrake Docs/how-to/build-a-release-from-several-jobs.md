# Build a release from several jobs

A release is often several jobs: backends, then frontends, then a cache clear. Each job stays runnable alone, and one job starts the others with a `run-job` step.

## Write the release job

```yaml
id: release
title: Release
labels: [staging, production]
groups:
  - id: backends
    title: Backends
    services: [api, worker]
    versions: { from: ecr }
steps:
  - name: deploy-backends
    use: run-job
    job: deploy-backends
    versions: same
  - name: deploy-frontends
    use: run-job
    job: deploy-frontends
    versions: { site: "{input.site_version}" }
    inputs: { clear_cdn: "true" }
    needs: [deploy-backends]
```

`job` names another job of the repository, written out. `versions: same` gives each group of that job the version of the group with the same id here. The started job runs in the same environment and must offer its label.

## What you see and approve

The plan of the release shows the plan of every job it starts under its step. One approval covers all of them, and it is given by someone who may approve every job in it. If you may not run one of the jobs, creating the run is refused and names it.

## While it runs

The release holds the locks of all the jobs for the whole run, so nobody can touch those services between the steps. Each started job is a run of its own, marked "Started by run N", and you can open it from the step. The step ends when that run ends: if it fails or is cancelled, the step fails and says which run and how it ended.

Cancelling the release cancels the run it started. Cancelling the started run fails the step.

## Limits

A job cannot start itself, directly or through others, and the chain may be 3 jobs deep. `run-job` is refused in `on_failure`, `on_success` and `always` and in steps files, and `on_failure.restore: true` is refused in a job that has one. A step of the release that changes a service a started job changes must be ordered against the `run-job` step with `needs`; otherwise the run is refused and names both steps and the service. When the step ordered before the `run-job` step has changed the service, the started job does not take that for a foreign change: before it starts, a run still checks that its targets are as they were when the release was planned, and a task definition or a config file that an earlier step or run of the same release left (its operation ended, and the service or file now holds exactly what it wrote) counts as the planned state. The started run records that state as the one it replaces, so restoring it from its own page puts back what the earlier step left, and what it deploys is still what was approved. A change made by anyone outside the release, or left half-way by a step that did not end, invalidates the started run as before. Restoring a release is not built yet: restore the started runs from their own pages, last started first.
