# Update EKS node groups and add-ons

Use `eks-nodegroup` to move an EKS managed node group to a new Kubernetes or AMI release version, or to change its sizes, and `eks-addon` to update an add-on such as `vpc-cni` to an exact version. Yumdrake calls EKS itself, waits until the EKS update is `Successful`, and gives the update's id to later steps. Neither step starts a task or touches the cluster's own API: they work through the EKS service.

The field reference is in [yaml-reference.md](../yaml-reference.md#eks-nodegroup).

## When to use it

- Upgrade the workers of a cluster after the control plane, with an approval in front.
- Scale a node group up before a launch and down after it.
- Move an add-on to the version EKS offers for the cluster's Kubernetes version.

Both steps can also be written in a job that has no version: nothing in them deploys a version of a service.

## What you need

- **`enable_eks_actions = true` in the target-account Terraform** of the account, applied. It lets the deployment role make the calls listed under [IAM actions](#iam-actions). The default is `false`.
- **The cluster allowed for the run location in Admin, Helm.** Under the clusters of the run location named by `run_in`. A step that names another cluster is refused by the plan with `cluster is allowed`. Admin, Helm needs no image for these two steps.
- **A run location** in `accounts.yaml` for the account (see [Run locations](../yaml-reference.md#run-locations)). Its region is the region of the calls.
- **No EKS access entry.** The deployment role of the run's account makes the calls, not the run location's task role, and the calls go to the EKS service, not to the Kubernetes API. The two steps need no access entry on the cluster.

## Update a node group's version

```yaml
steps:
  - name: upgrade-workers
    use: eks-nodegroup
    group: platform
    run_in: prod-eu
    cluster: prod-1
    nodegroup: workers
    do: update-version
    kubernetes_version: "1.30"
    approve: {groups: [platform]}
    timeout: 90m
```

- `run_in` and `cluster` are written out, never placeholders. `nodegroup` may use placeholders.
- `do: update-version` needs at least one of `kubernetes_version` and `release_version` (for example `1.30.4-20241109`).
- Write `kubernetes_version` in quotes. YAML reads an unquoted `1.30` as the number 1.3, and the file is refused with a hint to quote it.
- The version may not be above the cluster's version nor below the node group's current one.
- `update-version` with only `kubernetes_version` equal to the node group's version is already in place and changes nothing; to move to a newer AMI on the same Kubernetes version, give `release_version`.
- `approve` is optional. `timeout` defaults to 1 hour and bounds the wait for the update, counted from when the update is started; the approval wait does not count (Admin, Helm's approval timeout bounds it).

## Scale a node group

```yaml
steps:
  - name: size-workers
    use: eks-nodegroup
    group: platform
    run_in: prod-eu
    cluster: prod-1
    nodegroup: workers
    do: scale
    min: 2
    max: 10
    desired: 4
```

At least one of `min`, `max` and `desired` is needed. They are whole numbers from 0 to 10000, or placeholders that fill in to one. Among the sizes given and the node group's current ones, `min` <= `desired` <= `max` must hold, and `max` is at least 1.

## Update an add-on

```yaml
steps:
  - name: cni
    use: eks-addon
    group: platform
    run_in: prod-eu
    cluster: prod-1
    addon: vpc-cni
    version: v1.18.3-eksbuild.1
    resolve_conflicts: preserve
    approve: {users: [alice@example.com]}
    timeout: 30m
```

`version` is exact; `latest` is refused. `resolve_conflicts` says what EKS does with settings of the add-on that were changed outside the add-on's own configuration:

- `none` (the default) lets the update fail on a conflict.
- `preserve` keeps the changed settings.
- `overwrite` replaces them with the add-on's defaults. It needs `allow_overwrite: true` in the step, and the file is refused without it:

```yaml
    resolve_conflicts: overwrite
    allow_overwrite: true
```

`allow_overwrite` is refused with any other value of `resolve_conflicts`. `timeout` defaults to 20 minutes and bounds the wait for the update, counted from when the update is started; the approval wait does not count (Admin, Helm's approval timeout bounds it). Both steps allow at most `6h`.

## What the plan checks

Each check name is followed by the step's name on the run page. A failed check makes the plan unreadable and the run is not started.

| Check | What it means |
| --- | --- |
| `run location is allowed` | `run_in` has a cluster in Admin, Helm and is in the run's inventory. |
| `cluster is allowed` | The cluster is allowed for `run_in` in Admin, Helm. |
| `eks cluster is active` | EKS describes the cluster, in the location's region, with the deployment role; its status is `ACTIVE`. The plan pins its Kubernetes version. |
| `node group is ready` | `eks-nodegroup`: the node group exists and is `ACTIVE` or `DEGRADED`. Any other status is refused, for example `is UPDATING, not ACTIVE`. The plan pins its current state. |
| `node group version is valid` | `update-version`: the target is not above the cluster's version and not below the node group's. It passes with `already at ...` when the targets are in place. |
| `node group sizes are valid` | `scale`: with the sizes applied over the current ones, `min` <= `desired` <= `max` and `max` >= 1. It passes whenever the sizes are valid; when all given sizes equal the current ones the detail says `already at …`. |
| `add-on is installed` | `eks-addon`: the add-on exists and is `ACTIVE`, `DEGRADED` or `UPDATE_FAILED`. The plan pins its current version. |
| `add-on version is offered` | EKS lists `version` for the cluster's Kubernetes version. It passes with `already at …` when the add-on is at `version` and that version is offered for the cluster's Kubernetes version. |

When EKS refuses a call with a permission error, the check names the IAM action that was denied. A step with `approve` takes the approval timeout of Admin, Helm as the lifetime of its request.

## What the leg does

1. It reads the node group or add-on again, with the deployment role of the run's account.
2. If the node group is not `ACTIVE` or `DEGRADED`, or the add-on is not `ACTIVE`, `DEGRADED` or `UPDATE_FAILED`, and no change from an earlier attempt of this leg is pending, the leg fails with `nothing was changed`.
3. If the targets are **already in place**, the leg ends succeeded with `changed: false`, and nothing is asked.
4. If the run was cancelled before any change, the leg ends cancelled.
5. With `approve`, the leg asks for an approval. The request has a title such as `Update node group workers of cluster prod-1 to Kubernetes 1.30`, `Scale node group workers of cluster prod-1 to min 2, max 10, desired 4` or `Update add-on vpc-cni of cluster prod-1 to v1.18.3-eksbuild.1`, and lines that show the live value and the new one. After the approval the leg reads the node group or add-on again: if it is already at the targets it succeeds with `changed: false`; if it is no longer `ACTIVE` (or `DEGRADED`; add-ons also `UPDATE_FAILED`) it fails with nothing changed.
6. It makes the change with one call to EKS. A refusal fails the leg with the error code. A call that got no answer ends the leg **unknown**, and the call is not repeated.
7. It waits for the EKS update to be `Successful` (for an add-on, then for the add-on to be `ACTIVE` at the version). An update that ends `Failed` or `Cancelled` fails the leg, and the detail lists the update's error codes. `timeout` bounds this wait and counts from when the update is started; the approval wait does not count, as Admin, Helm's approval timeout bounds it. If the update is still `InProgress` when `timeout` has run out, the leg fails with `the update <id> was still InProgress after 1h0m0s`. If reading the update fails for 2 minutes, the leg ends unknown.

**Cancel cannot stop an EKS update.** A cancel after the call is only noted, and the leg keeps waiting so that the outcome is known.

**Crash recovery.** If Yumdrake stopped between the call and the answer, the next attempt lists the cluster's updates for that node group or add-on and adopts an update of the right type that was created when the earlier attempt made its call, instead of starting another one.

The log and the outcomes name AWS failures by error code and request id; AWS error messages are not copied.

## Outputs

| Step | Outputs |
| --- | --- |
| `eks-nodegroup` | `update_id`, `status`, `changed` |
| `eks-addon` | `update_id`, `version`, `changed` |

`changed` is `true` when the leg changed something and `false` when nothing was needed; then `update_id` is empty, and `status` is `Successful` (`eks-nodegroup`) or `version` is the add-on's version (`eks-addon`). A later step reads them as `{steps.<step>.<output>}` in the fields that take it, for the same service. See [Outputs](../yaml-reference.md#outputs) and [Outputs of other actions](../yaml-reference.md#outputs-of-other-actions).

## One change at a time

The engine takes a lock per node group (or per add-on) of the step. Two services of one step that fill in to the same node group are refused when the run is planned:

```text
services "a" and "b" change the same node group in step "x": one node group takes one change at a time
```

The message says "the same add-on" and "one add-on" for `eks-addon`. Give each service its own `nodegroup` or `addon` value.

## When it fails

| What you see | What to check |
| --- | --- |
| An `AccessDenied` that names an `eks:` action | `enable_eks_actions = true` in the target-account Terraform, applied, for this account. |
| `cluster is allowed` fails | The cluster is listed for `run_in` under Admin, Helm. |
| `node group is ready` or `add-on is installed` fails | The name, the cluster and the region; and the status in the EKS console (an `UPDATING` node group is refused until it settles). |
| `add-on version is offered` fails | The versions the add-on offers for the cluster's Kubernetes version. |
| The update `Failed` | The update's error codes in the run page, then the node group's or add-on's health issues in the EKS console. |
| The leg ended unknown | The node group's or add-on's version, sizes and updates in the EKS console. An update cannot be cancelled. See [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md). |

## Restore

Restore does not undo either step. To go back, run a job with the earlier version or sizes. See [Restore a previous version](restore-a-previous-version.md).

## IAM actions

With `enable_eks_actions = true` the deployment role may call, on the account's cluster, node group and add-on ARNs: `eks:DescribeCluster`, `eks:DescribeNodegroup`, `eks:DescribeAddon`, `eks:ListUpdates`, `eks:DescribeUpdate`, `eks:UpdateNodegroupVersion`, `eks:UpdateNodegroupConfig` and `eks:UpdateAddon`. It may also call `eks:DescribeAddonVersions` on `*`. See [Connect an AWS account](connect-an-aws-account.md) and [Configuration](../configuration.md).
