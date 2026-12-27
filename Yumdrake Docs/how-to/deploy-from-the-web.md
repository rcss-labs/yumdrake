# Deploy from the web

You need the `run` permission for the environment's label (and folder, if the grant is limited to one). Without it you can look at jobs and runs but not run them.

## 1. Open the job

Open **Jobs** and select a job. The **Run** tab is where you choose what to deploy.

## 2. Choose the environment and versions

1. Choose an **environment**. Only environments whose label the job allows are offered.
2. Pick a version for each group in the version picker. The picker lists tags that every service of the group has in common, newest first, using each service's version rule (see the [YAML reference](../yaml-reference.md#service-files)). No version is chosen for you: the picker starts on **Choose a version**, and **Run** stays off until every selected group that deploys a version has one.
3. To give one service its own version, or to leave some services out, use **Choose services**.
4. To read the env files from another branch of the config repository, fill in **Env config branch** under the group's version. It is shown for a group whose services have env files, and suggests the branches of the repository; you can also type one. Leave it empty to use the branch named like the version. A branch you choose never falls back to `dev`: if it does not exist, the plan fails. The choice stays when you change the version.

A group whose steps only restart, check, stop or start services deploys no version, so it has no version picker. Tick the services you want and run. The plan then shows "no version change" for them, and a Tasks column says what a shutdown or resume will do. See [Stop and start services](stop-and-start-services.md). A frontend job asks for a version too when a step writes `{version}`; its picker lists the folders of a build bucket (see [Deploy a frontend](deploy-a-frontend.md)).

## 3. Run

Select **Run**. The run opens in the state `resolving` while a runner reads ECS, ECR, GitHub and S3, which takes a few seconds, and then starts by itself: there is no separate plan stage to confirm. If the job requires approval for the environment's label, the web application first asks you to confirm that the run will wait for approval.

To start the same run later, once or every week, select **Schedule…** next to **Run** (shown to people with `manage_schedules` for the environment). The New schedule form opens with the environment, services and versions you chose. See [Schedule a run](schedule-a-run.md).

The run page shows the plan the run is working from:

- For each service, the version it moves **from** and **to**, and the previous task definition.
- For each config file, whether it changes, and for env files which key names were added, removed or changed. Values are never shown. Names that look like values are not listed; the plan says how many were left out.
- For each env file, the branch and the start of the commit it was read from, with **chosen** when you picked the branch yourself.
- A warning when a file comes from the `dev` fallback branch because the version's branch does not exist (only in environments with `config_fallback` on, which is the default for label `dev`).
- The checks: the service exists, the image exists, each config source and destination can be read, Yumdrake can write, and no freeze applies (the `Frozen` check, with the freeze's reason). A failed check stops the run: it ends `failed` before anything is changed, and the run page lists the failed checks. Fix the cause and select **Run again**.

## 4. What happens next

The run starts as you, with the same checks as a manual start: your permission at that moment, and only the person who created a run starts it. What happens next depends on the job:

- If the job requires approval for this label, the run waits in `waiting_approval`. An approver must approve it; see [Require approvals](require-approvals.md).
- If a freeze applies, or another run holds the same ECS services or config files, the run waits in `queued` and says why. See [Concepts](../concepts.md#locks-the-queue-and-capacity).
- Otherwise it takes its locks, is revalidated against the real environment, and the steps run.

**Cancel** stops a run that is waiting or running.

Runs created through the API or the CLI without `"start": true` still stop at `planned` for a person to review and start; for such a run the run page offers **Start** and **Discard**.

## 5. Follow the run

The run page updates live. It shows:

- the steps and, for each service, its legs and their states;
- the console with the log, which you can filter by step, service and level, search, and download (needs `view_logs`);
- on a failure, **What failed** with the service, the step and the reason.

When the run ends, the buttons change with its state: **Re-run failed** for a run that failed (a run that updated only some services also shows as **Failed**, with "Failed, 2 of 3 updated" on the run page), **Restore** to put the services back (see [Restore a previous version](restore-a-previous-version.md)), **Run again** for a run that was rejected, expired or invalidated.

If a leg ends **unknown**, the run waits for a person. See [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md).

## The other pages

Every list has the same bar to search, filter and sort it. See [Filter and sort a list](filter-and-sort-a-list.md).

| Page | Shows |
| --- | --- |
| Overview | Success rate, median duration and runs per day, what needs attention, and the last run in each environment. |
| Runs | Every run. Filter them by status, environment, label, job, who started them and text, and sort by any of these. |
| Queue | Runs waiting or running, which lock blocks which, and the runners. |
| Approvals | Runs waiting for approval and whether you may decide each. |
| Inventory | The environments and services Yumdrake read, the active commit, and any rejected commit with its problems. |
