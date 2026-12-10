# Share steps between jobs

This page shows how to write a few steps once and use them in several jobs. The same pair or trio of steps (copy config, deploy, verify) often appears in job after job; a **steps file** holds them and each job includes it. The fields are in the [YAML reference](../yaml-reference.md#steps-files-and-include); the rules are in [Write the YAML files](write-the-yaml-files.md#sharing-steps-between-jobs-include).

## What you need

- Job files that already work, in a repository Yumdrake reads.
- Write access to that repository: the steps file lives next to the jobs, in the same repository and branch.

## 1. Write the steps file

Put the steps in a file of kind `Steps`, in the folder of the jobs or below it, for example `jobs/shared/deploy-and-verify.yaml`:

```yaml
apiVersion: yumdrake/v1
kind: Steps
params: [group, health_path]
steps:
  - name: deploy
    use: ecs-deploy
    group: "{param.group}"
  - name: verify
    use: verify
    group: "{param.group}"
    url: "https://{service}.{env}.example.com{param.health_path}"
    needs: [deploy]
```

Anything that differs from job to job is a **param**: list its name under `params` and write `{param.<name>}` where the value goes. Here the group and the health path differ. `{service}` and `{env}` are the usual placeholders, filled in when a run is planned.

## 2. Include it in a job

In the job, add an item with `include`, `as` and `with` to `steps`:

```yaml
steps:
  - name: config
    use: copy-config
    group: backends
  - include: shared/deploy-and-verify.yaml
    as: backend
    with: { group: backends, health_path: /health }
    needs: [config]
```

- `include` is relative to the folder of the job file, so a job in `jobs/` includes `shared/deploy-and-verify.yaml` for the file above.
- `as` is the prefix: the job gets the steps `backend-deploy` and `backend-verify`. Include the same file twice under two names to do the same thing for two groups.
- `with` gives each param a text value.
- `needs` on the include makes the steps of the file that need nothing inside the file wait for `config`.
- `when` on the include (quoted, as on a step) goes onto every step of the file that has no `when`. A step that has its own gets both, joined with `and`. If either one is joined with `or`, the job is refused, because `and` and `or` cannot be mixed in one condition.

## 3. Wait for the included steps

A later step waits for the whole include by naming its `as`:

```yaml
  - name: announce
    use: ecs-restart
    group: backends
    needs: [backend]
```

`announce` waits for the last steps of the include, here `backend-verify`. To wait for one step, name it: `needs: [backend-verify]`.

## 4. Check it

```sh
yumdrake-validate yumdrake-config --job yumdrake-config/jobs/deploy-shop.yaml
```

`validate` reads the steps file from the folder of the job file. A problem in an included step is reported at the include's line in the job, as `include "shared/deploy-and-verify.yaml", step "verify": ...`.

After you push, open the job's **Definition** tab: every included step says which file and which `as` it came from. `yumdrake jobs show <job>` prints the same.

## When the steps file changes

Yumdrake reads every job again whenever the branch moves, and a job reads its steps files at the same commit as itself. So a change to only the steps file is picked up by every job that includes it at the next sync, or when you press **Re-read from GitHub**. If the changed file is broken, or has been deleted, each job that includes it shows the problem and keeps its last good version, so runs keep using the version that worked. Fix the file and push.

## Limits

- Only files of the same repository, in the job file's folder or below. No `..`, no leading `/`, no addresses, no `%`. Paths are case-sensitive as on GitHub, so `yumdrake-validate` on a case-insensitive disk can accept a path that the server will not find.
- A steps file cannot include another file.
- At most 20 includes in a job, 20 params in a file, and the usual 200 steps in the expanded job.
- `with` values are text; a param cannot be a list or a mapping. `{param.x}` works only in a steps file.
- An include cannot go into `groups`, `approval` or other blocks, only into `steps`.
