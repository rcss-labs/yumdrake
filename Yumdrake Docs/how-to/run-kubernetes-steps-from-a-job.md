# Run Kubernetes steps from a job

The `k8s-*` steps run a Job, restart or scale a workload, shut a namespace down and bring it back, wait for workloads, apply manifests and trigger CronJobs on an EKS cluster. Like the Helm steps, each one runs `kubectl` in a task of a run location, with the location's task role, so `kubectl` reaches the cluster with that role's EKS access. Yumdrake runs `kubectl` itself and never gives the cluster credentials, the manifests' contents or any Secret or ConfigMap data to the job. The reference is in [yaml-reference.md](../yaml-reference.md#the-k8s-steps).

There are eight steps:

| Step | What it does |
| --- | --- |
| [`k8s-job`](#k8s-job) | Runs one Job and waits for it. |
| [`k8s-restart`](#k8s-restart) | Restarts a deployment, statefulset or daemonset and waits for the rollout. |
| [`k8s-scale`](#k8s-scale) | Sets the replicas of a deployment or statefulset, or the bounds of an HPA. |
| [`k8s-shutdown`](#k8s-shutdown-and-k8s-resume) | Scales a namespace's workloads to 0 and suspends its CronJobs. |
| [`k8s-resume`](#k8s-shutdown-and-k8s-resume) | Puts back what `k8s-shutdown` changed. |
| [`k8s-wait`](#k8s-wait) | Waits until workloads are ready. Changes nothing. |
| [`k8s-apply`](#k8s-apply) | Applies plain manifests or a kustomization. |
| [`k8s-cronjob`](#k8s-cronjob) | Suspends or resumes a CronJob, or runs it once now. |

## What you need

- **The setup of the Helm steps.** The k8s steps use the same run location, the same image and the same allowed clusters as the Helm steps. If you have set up [Run Helm from a job](run-helm-from-a-job.md), you have most of this already.
- **A run location whose task role may reach the cluster.** Add it under `run_locations` of the account in `accounts.yaml`. See [Run locations](../yaml-reference.md#run-locations).
- **Admin, Helm** (the Helm section of Admin, with the manage connections grant):
  - **Image:** the same image as for Helm, pinned by digest, with `kubectl` added at the version you pin below. Take the Dockerfile shown in [Run Helm from a job](run-helm-from-a-job.md#build-the-runner-image) (it is in that guide, not a file of the repository), add `kubectl` to its download stage and copy it to the final image beside `helm`: download `https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/amd64/kubectl` with `curl`, `install -m 0755` it into `/usr/local/bin`, and add a matching `COPY --from=download` line. `kubectl` carries Kustomize, so `kustomize: true` needs nothing more. The task also needs `aws`, `sha256sum`, `awk`, `sed`, `grep`, `cat`, `tr`, `rm`, `mkdir`, `mktemp`, `sort`, `head`, `tail`, `touch`, `diff`, `date`, `sleep` and `cut`; the packages of that Dockerfile (`coreutils`, `gawk`, `grep`, `sed`) provide them. A task that finds one missing ends with exit status 10.
  - **kubectl version:** the field is optional in Admin, Helm, but a plan with a k8s step fails without it. An exact version such as `1.31.2`, without a `v`. The task checks that its `kubectl` is exactly this version and ends with exit status 11 otherwise. Use one within one minor version of the cluster.
  - **Clusters:** the EKS clusters each run location may use, the same list as Helm's. A step that names another cluster is refused by the plan.
  - **Timeouts:** the diff timeout bounds the inspect task of `k8s-scale`, `k8s-shutdown`, `k8s-resume` and `k8s-apply`; the approval timeout bounds the wait for an approver; the helm timeout is the default `timeout` of the k8s steps (the act task has ten minutes more).
- **A git-checkout step** for `k8s-job` with a `manifest` and for `k8s-apply`: they read their files from the folder it writes.
- **An approver group** for the steps that use `approve`.

## Give the task role access to the cluster

The task role needs `eks:DescribeCluster` on the cluster, an EKS access entry, and Kubernetes permissions in the namespaces the steps work in. The first two are the same as for Helm: see [Give the task role access to the cluster](run-helm-from-a-job.md#give-the-task-role-access-to-the-cluster).

For the third, `AmazonEKSEditPolicy` scoped to the namespace covers every step below. To give less, bind the access entry to a Kubernetes group with `kubernetes_groups` and give the group a Role in each namespace with only the rules of the steps you use:

| Step | Rules the task role needs in the namespace |
| --- | --- |
| Every step | Optional: `get` on the cluster-scoped resource `namespaces`. With it, a misspelled namespace fails at once with status 13. Only a `NotFound` answer stops the task: when the role may not read namespaces (a role scoped to one namespace), the task goes on and a missing namespace shows up as a missing object. |
| `k8s-job` | On `jobs`: `create`, `get`, `list`, `watch`, `delete`. On `pods` and `pods/log`: `get`, `list` (for the log tail). With `from_cronjob`: `get` on `cronjobs`. |
| `k8s-restart` | On the workload's kind (`deployments`, `statefulsets` or `daemonsets`): `get`, `list`, `watch`, `patch`. On `replicasets` and `pods`: `get`, `list`. |
| `k8s-scale` | On `deployments` or `statefulsets`: `get`, `list`, `watch`, `patch`, and `get`, `patch` on their `scale` subresource. On `horizontalpodautoscalers`: `get`, `patch`. |
| `k8s-shutdown`, `k8s-resume` | On `deployments` and `statefulsets`: `get`, `list`, `watch`, `patch`, and `get`, `patch` on their `scale` subresource. On `cronjobs`: `get`, `list`, `patch`. On `horizontalpodautoscalers`: `list`, for the inspection only (the step never changes an HPA); without it the HPAs are left out of the run page and nothing else changes. |
| `k8s-wait` | On the kinds it waits for (`deployments`, `statefulsets`, `daemonsets`, `jobs`, `pods`): `get`, `list`, `watch`. |
| `k8s-apply` | On every kind in the manifests: `get`, `list`, `create`, `patch`. The diff is a server-side dry run, so it needs the same rights as the apply. With `allow_prune: true`, also `list` and `delete` on the kinds it may prune: the prune looks for objects with this step's label among every namespaced kind that supports `list` and `delete`, and skips a kind the role may not list. |
| `k8s-cronjob` | `suspend`, `resume`: `get`, `patch` on `cronjobs`. `trigger`: `get` on `cronjobs`, and on `jobs` `create`, `get`, `list`, `watch`, `delete`; with `wait: true`, also `get`, `list` on `pods` and `pods/log`. |

A step needs only the namespace it names. Give a role no `Secret` rule: no k8s step reads one. A manifest that holds a cluster-wide kind (such as a `ClusterRole`, a CRD or a Namespace) is refused by `k8s-apply` and `k8s-job`, so no cluster-wide write permission is needed.

## Write the job

Every k8s step names `run_in`, `cluster` and `namespace`. `run_in` and `cluster` are written out; `namespace` takes placeholders and may not be `default`, also once the placeholders are filled in. The examples below use one cluster and the namespace `web-{label}`, so one job serves `dev` and `prod`.

```yaml
apiVersion: yumdrake/v1
kind: Job
job: web-release
title: "Release the web app"
folder: Web

environment:
  labels: [dev, prod]

groups:
  web:
    services: [web]

steps:
  - name: checkout
    use: git-checkout
    group: web
    repo: acme/deploy
    ref: main
    to: deploy

  - name: apply
    use: k8s-apply
    group: web
    needs: [checkout]
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    from: deploy
    manifests: web
    approve:
      groups: [platform]

  - name: wait
    use: k8s-wait
    group: web
    needs: [apply]
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    workloads: [deployment/web, deployment/worker]
```

## k8s-job

`k8s-job` runs a Job once and waits for it to end. The Job comes from one of two places:

```yaml
  - name: migrate
    use: k8s-job
    group: web
    needs: [checkout]
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    from: deploy
    manifest: jobs/migrate.yaml
    timeout: 20m
    approve:
      groups: [platform]
```

```yaml
  - name: report
    use: k8s-job
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    from_cronjob: nightly-report
```

- **`manifest`** is a `.yaml` or `.yml` file inside `from`, and holds exactly one `batch/v1` Job. A file with another kind, with more than one object, or whose Job names another namespace is refused (exit status 14); a file that is missing or cannot be read ends with exit status 19. A Job with no namespace in the file gets the step's.
- **`from_cronjob`** runs the Job template of a CronJob of the namespace once, without touching the CronJob's schedule or its suspend setting.
- **Resource requests and limits.** Every container of the Job (and its init containers) must set requests and limits for both `cpu` and `memory`. A manifest that does not is refused with exit status 14, and nothing is created; the log names the containers. The same rule applies to a CronJob's Job template.
- **A run-unique name.** Yumdrake does not use the Job's own name. With `manifest` it names the Job after the step (the step `migrate` makes `migrate-yd<run>-<leg>-<attempt>`); with `from_cronjob` it names it after the CronJob. The name is lower-cased, anything but letters, digits and `-` becomes `-`, and it is cut so the whole fits 63 characters. Two runs never collide, and a takeover of the same attempt finds the same Job and adopts it; a Job of that name that this run did not create is refused (exit status 14). The Job carries the labels `yumdrake.io/run` and `yumdrake.io/step`, so you can find the Jobs of a run with `kubectl get jobs -l yumdrake.io/run=<run id>`.
- **It cleans itself up.** Yumdrake sets `ttlSecondsAfterFinished` to 3600 on every Job it creates: Kubernetes deletes the Job, and its pods, an hour after it ends.
- **The wait.** The step waits for the Job up to `timeout` (default the helm timeout in Admin, Helm). Yumdrake sets `spec.activeDeadlineSeconds` to the `timeout` unless the manifest asks for a smaller one, so a timeout may show as the Job failing (exit status 18). A Job that fails ends the step with exit status 18 and is left in place until its time to live ends; a Job still running at the timeout ends the step with exit status 17, and the Job is deleted.
- **The log tail on failure only.** When the Job fails or times out, the last 50 lines of its log are printed to the step's log, as `ecs-run-task` does. Control characters are removed and each line is cut to 500 bytes. A Job that succeeds prints and keeps no log. Do not let a Job print a secret: a failure copies it into the step's log.
- **Cancel deletes the Job.** Cancelling the run stops the wait, and a cleanup task deletes the Job the step created, and only a Job that carries `yumdrake.io/run=<this run>`. A timeout runs the same cleanup. A cleanup that cannot delete the Job says so in the failure: Kubernetes deletes it an hour after it ends anyway.
- **Outputs:** `job` (the Job's name), `status` (`Complete`) and `exit_code` (the exit code of the first container of the Job's newest pod, empty when Kubernetes did not report one).

## k8s-restart

`k8s-restart` runs `kubectl rollout restart` on a workload and waits for the rollout to finish. It is what you use to pick up a changed ConfigMap or Secret.

```yaml
  - name: restart-api
    use: k8s-restart
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    workload: deployment/api
    timeout: 10m
```

`workload` is `<kind>/<name>` with the kind in lower case: `deployment`, `statefulset` or `daemonset`. A StatefulSet whose `updateStrategy` is `OnDelete` is refused (exit status 14, nothing changed): a restart would change nothing, so delete its pods one by one instead. The step fails with exit status 13 when the workload does not exist and with exit status 17 when the rollout does not finish within `timeout`. It has no inspect task: with `approve`, the request is asked before the task starts. It has no outputs.

## k8s-scale

`k8s-scale` sets the replicas of a deployment or statefulset, or the bounds of an HorizontalPodAutoscaler, and waits until the workload is ready.

```yaml
  - name: scale-api
    use: k8s-scale
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    workload: deployment/api
    replicas: 6
    approve:
      groups: [platform]

  - name: widen-hpa
    use: k8s-scale
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    workload: hpa/api
    min: 4
    max: 20
```

- `deployment/` and `statefulset/` take `replicas`, 0 to 1000, and refuse `min` and `max`. `hpa/` takes `min`, `max` or both, 1 to 1000 (and `min` at most `max`), and refuses `replicas`.
- An inspect task reads the current values first. When they already are what you ask for, the step ends succeeded with nothing asked and nothing changed. Otherwise it waits for `approve` when the step has one, and then changes exactly what the inspect task found: when the workload changed in between, the step stops with exit status 15 and nothing is changed.
- On a deployment or statefulset the step then waits for the rollout to be ready, up to `timeout` (exit status 17 when it is not); a StatefulSet whose `updateStrategy` is `OnDelete` has no rollout, so the step waits until `readyReplicas` equals `replicas` instead. On an HPA it ends once the bounds are patched: an HPA has nothing to wait for. A bound you leave out keeps the HPA's value.
- **Outputs:** `previous_replicas` (deployment and statefulset) or `previous_min` and `previous_max` (HPA), the values before the change, so a later step can put them back. The ones that do not apply are empty.

Scaling a workload that an HPA manages is overridden by the HPA, except `replicas: 0`, which switches the HPA off until `replicas` is raised: scale the HPA's `min` and `max` instead.

## k8s-shutdown and k8s-resume

`k8s-shutdown` stops a namespace without deleting anything: it scales every deployment and statefulset to 0 replicas and suspends every CronJob. `k8s-resume` puts each one back exactly as it was.

```yaml
  - name: night-off
    use: k8s-shutdown
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    selector: "tier=app,env!=prod"
    approve:
      groups: [platform]
```

```yaml
  - name: morning-on
    use: k8s-resume
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    selector: "tier=app,env!=prod"
```

- **The scope.** Without `selector`, the whole namespace. `selector` is equality-based only: 1 to 10 comma-separated `key=value`, `key==value` or `key!=value` items. Use the same `selector` on both steps.
- **What is remembered.** Before it lowers anything, `k8s-shutdown` writes what each object was to the annotation `yumdrake.io/resume` on that deployment, statefulset or CronJob: `replicas=<n>/run=<id>` for a deployment or statefulset, `suspend=<true|false>/run=<id>` for a CronJob, where `<id>` is the run that wrote it. Nothing else is stored, and nothing is deleted. Every record is written before the first object is lowered, so a failure while writing them leaves everything running.
- **What it changes.** A deployment or statefulset with more than 0 replicas is scaled to 0, and a CronJob that is not suspended is suspended; an object already off is left alone. The step then waits until the workloads report no replicas, up to `timeout` (exit status 17, records kept).
- **A second shutdown keeps the first record.** If an object already carries the annotation, `k8s-shutdown` leaves it as it is, so running it twice never replaces the real replica count with 0.
- **Resume.** `k8s-resume` reads the annotation of each object, restores the replicas or the suspend setting, waits until the restored workloads are ready (up to `timeout`), and only then removes the annotations. An object with no annotation is left alone; an annotation that cannot be read ends the step with exit status 14 and nothing changed. Like the other changing steps, both steps inspect first and ask for `approve` only when there is something to change, and then act on exactly what they inspected; a namespace that moved in between ends with exit status 15 and nothing changed.
- **A failure part way keeps the records.** When a step stops after changing some objects, it ends with exit status 20 and the log says how far it got; the records stay, so run the same step again.
- **Lock.** The two steps take the namespace-wide lock (see [Locks](#locks)), so a shutdown and a resume of one namespace never overlap.
- **At most 500 objects.** More than 500 deployments, statefulsets and CronJobs in scope are refused (exit status 14, nothing changed): narrow it with `selector`.
- **OnDelete StatefulSets.** `k8s-resume` waits for a StatefulSet whose `updateStrategy` is `OnDelete` until `readyReplicas` equals `replicas`, as it has no rollout to follow.
- **Outputs:** `workloads` and `cronjobs`. On `k8s-shutdown` they count the deployments and statefulsets, and the CronJobs, the selector matched; on `k8s-resume`, those that carry a record. Both are `0` when there is nothing to change.

### Workloads that an HPA manages

`k8s-shutdown` scales a deployment or statefulset that an HorizontalPodAutoscaler manages to 0 like any other, and never changes the HPA. An HPA does not scale a target whose replicas are 0 (its `ScalingActive` condition turns `False`), and takes over again once `k8s-resume` restores the recorded replicas. The inspection lists the HPAs of the selected workloads, with their `min` and `max`, for information only; nothing is patched and nothing is deleted.

An HPA may change the replica count between the inspection and the shutdown. The record then holds the count from a moment earlier, and the HPA corrects it after the resume.

## k8s-wait

`k8s-wait` waits until workloads are ready, or until a condition holds. It reads and changes nothing, and refuses `approve`.

```yaml
  - name: wait-ready
    use: k8s-wait
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    workloads: [deployment/api, statefulset/db]
    timeout: 15m

  - name: wait-for-job
    use: k8s-wait
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    workloads: [job/seed]
    condition: Complete
```

`workloads` lists 1 to 20 items of `<kind>/<name>`, waited for in the order written, all within one `timeout`. Without `condition`, a deployment, statefulset or daemonset is waited for until its rollout is complete and its replicas are ready. With `condition`, each is waited for with `kubectl wait --for=condition=<condition>`, and `job` and `pod` workloads are allowed too (they need a `condition`). A workload that does not exist ends with exit status 13, and one that is not ready by `timeout` with exit status 17. The step has no outputs.

## k8s-apply

`k8s-apply` applies manifests from a git-checkout folder: plain `.yaml` files, or a kustomization.

```yaml
  - name: apply
    use: k8s-apply
    group: web
    needs: [checkout]
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    from: deploy
    manifests: overlays/web
    kustomize: true
    approve:
      groups: [platform]
```

What it does:

1. **Render and diff.** The inspect task reads `manifests` (a file or folder inside `from`, default `.`). A folder holding a `kustomization.yaml`, `kustomization.yml` or `Kustomization` file is rendered with Kustomize; any other folder is read as the `.yaml` and `.yml` files directly in it (not in subfolders), in the order of their names. `kustomize: true` on a folder without a kustomization file, or on a file, ends with exit status 19. The render is then diffed against the cluster with a server-side dry run. The task keeps the kind and name of each object that would be added, changed or removed, the counts, and the SHA-256 of the render and of the diff body. The objects are rendered labelled as JSON and every one is kept. The rendered manifests and the diff themselves are never printed or kept.
2. **No change.** When nothing changes, the step ends succeeded with nothing asked, with `changed: false`.
3. **Approval.** With `approve`, the approvers see the counts and the objects.
4. **Apply exactly what was diffed.** The act task renders again and compares its SHA-256 with the inspect task's, and diffs again and compares the live diff too (the SHA-256 of the `kubectl diff` body, the report key `render_diff`, without its headers, the body of an added object and the `uid`, `creationTimestamp`, `resourceVersion` and `generation` lines, which a server-side dry run fills afresh). When either differs, or the cluster moved, it stops with exit status 15 as stale, and nothing is changed; run the job again. A render that is not deterministic (a generator that adds a random value) therefore always ends stale. Otherwise it runs a server-side apply of those objects, as the field manager `yumdrake`; a field that another manager owns is a conflict and fails the step with exit status 16. `k8s-apply` does not wait for a rollout: follow it with `k8s-wait`.
5. **A label on everything it applies.** Each object gets the label `yumdrake.io/apply-set`, with a value of this step (`yd-` and 16 characters taken from the account, cluster, namespace, job and step name). The value stays the same on every run of the step, so a later run finds what an earlier one applied.
6. **Pruning is off by default.** With `allow_prune: true`, objects that carry this step's `yumdrake.io/apply-set` label but are no longer in the manifests are deleted. Only objects this step created and labelled can be deleted: an object without the label is never touched, whatever the manifests say. Without `allow_prune`, nothing is deleted. Each prune delete is scoped by the label and the name (`-l yumdrake.io/apply-set=<set> --field-selector metadata.name=<name>`), so it can never reach an object without the label. An object that has an owner (a ReplicaSet that a Deployment made) is never pruned, and a prune of more than 500 objects is refused. A prune delete that fails after the apply ends with exit status 20.

Every object must be in the step's namespace: a manifest that names another namespace, holds a cluster-wide kind, a `List` kind or an object without a name, is refused with exit status 14. `expect: no-changes` makes the step a drift check: it fails, applying nothing, when the diff finds anything to add, change or remove.

**Outputs:** `add`, `change`, `remove` and `changed`.

## k8s-cronjob

`k8s-cronjob` changes a CronJob, or runs it once.

```yaml
  - name: pause-reports
    use: k8s-cronjob
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    cronjob: nightly-report
    do: suspend

  - name: run-report
    use: k8s-cronjob
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    cronjob: nightly-report
    do: trigger
    wait: true
    timeout: 30m
```

- `do: suspend` and `do: resume` set the CronJob's `spec.suspend`.
- `do: suspend` and `do: resume` end succeeded with nothing changed when the CronJob already is as asked. They have no inspect task: with `approve`, the request is asked before the task starts.
- `do: trigger` creates a Job from the CronJob's template, named after the CronJob, labelled and given a one-hour time to live as `k8s-job` does, and with the same rules for resource requests and limits. With `wait: true` the step waits for the Job like `k8s-job` (including the log tail on failure and the deletion of the Job on a timeout or when the run is cancelled). Without it, the step ends once the Job is created, and cancelling still deletes the Job.
- **Outputs:** only with `do: trigger`: `job` (the Job's name) and `status` (`Complete` with `wait: true`, `Created` without it). `suspend` and `resume` have none.

## Approvals

`approve` is optional on every k8s step but `k8s-wait`, which refuses it. It has the same shape as on the Helm steps: `groups` and/or `users`. See [Ask for approval in the middle of a run](ask-for-approval-in-the-middle-of-a-run.md).

- On `k8s-scale`, `k8s-shutdown`, `k8s-resume` and `k8s-apply`, an inspect task runs first and the request is asked only when it found something to change. The approvers see kinds, names, counts and replica numbers.
- On `k8s-job`, `k8s-restart` and `k8s-cronjob` there is nothing to inspect, so the approval is asked before the task starts.

## Locks

A step that changes the cluster takes a lock `k8s:<account>:<cluster>:<namespace>/<object>`, so two runs never change one object at once. The second run waits for the first. The object is:

| Step | Locked object |
| --- | --- |
| `k8s-job` | `cronjob/<from_cronjob>`, or `manifest/<manifest>` |
| `k8s-restart`, `k8s-scale` | the workload as written, such as `deployment/api` |
| `k8s-shutdown`, `k8s-resume` | the whole namespace: the lock `k8s:<account>:<cluster>:<namespace>/` is a prefix that conflicts with every k8s lock of that namespace, in both directions, across runs. In one job, a step that changes something in that namespace must need the shutdown or resume (or be needed by it), or the plan is refused |
| `k8s-apply` | `apply/<step name>`: two jobs with the same step name serialise |
| `k8s-cronjob` | `cronjob/<cronjob>` |

`k8s-wait` takes no lock. A different namespace or cluster is not held, and the run location is not part of the lock.

## What never leaves the task

The task keeps and prints kinds, names, counts, statuses and replica numbers, and nothing else. Secret and ConfigMap data are never printed or kept. (`k8s-apply` reads the rendered manifests, and `kubectl diff` fetches the live objects, but only the SHA-256 of the render and of the diff body leave the task.) Environment values, rendered manifests and diffs are never printed or kept. `kubectl`'s own error lines are printed with every "…", '…' and `…` span redacted (an unterminated quote hides the rest of the line). The one exception is the log tail of a failed or timed-out Job, which is the Job's own output. See [Kubernetes steps](../security.md#kubernetes-steps).

## What the run page shows

- **The phase.** Inspecting, awaiting approval, changing, waiting, cleaning up, done, or the end it reached (no changes, rejected, expired, failed, cancelled).
- **The target.** The cluster, the namespace, what the step works on (a workload, a CronJob, a manifest path or the selector), the Job it created, and the short commit of `from`.
- **The objects.** A table of kind, name, change, replicas and status, up to 500 objects; a note says when it is cut short, and the counts stay exact. For `k8s-apply`, the counts of objects added, changed and removed.
- **The approval.** The approvers and the request.

## Cancel and outcomes

- **Cancel before the change starts.** The inspect task stops, the request is withdrawn and the leg ends cancelled.
- **Cancel during `k8s-job` or a `trigger`.** The wait stops and a cleanup task deletes the Job. `k8s-restart` and `k8s-wait` are stopped too.
- **Cancel during `k8s-scale`, `k8s-shutdown`, `k8s-resume`, `k8s-apply`, `suspend` or `resume`.** Once the task that changes the cluster has started, the leg waits for it to end, so a change is never left half made by a cancel.
- **Restore.** A run of a k8s step cannot be restored. To undo a change, run the inverse: `k8s-resume` after `k8s-shutdown`, `k8s-scale` with the previous values, or a new `k8s-apply`.

## Not doing

- **`kubectl set image`.** It fights Helm and GitOps for ownership of the workload. Change an image with `helm-upgrade` (its `set`) or with `k8s-apply`.
- **`kubectl exec`.** There is no step that opens a shell in a pod. Run code as a Job with `k8s-job`.

## Troubleshooting

A failed task ends with an exit status from 10 to 20. The table in [Troubleshooting](../troubleshooting.md#kubernetes-steps) says what each one means. Two to know first: exit status 12 (`the run location's task role could not reach cluster X: check its EKS access entry`) and exit status 15 (the cluster moved since the inspect task, and nothing was changed: run the job again).
