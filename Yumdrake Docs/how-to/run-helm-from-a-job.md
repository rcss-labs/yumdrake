# Run Helm from a job

Use `helm-diff` to see what a Helm release would change, `helm-upgrade` to change it after an approval, and `helm-rollback` and `helm-uninstall` to go back or remove it. The diff and the upgrade run in a task of a run location, with the location's task role, so Helm reaches the cluster with that role's EKS access. Yumdrake runs Helm itself and never gives the cluster credentials, the rendered manifests or the values to the job.

This guide sets up one job: check out a chart repository, upgrade a release after an approval, and show the result. A second, small job checks for drift. The reference is in [yaml-reference.md](../yaml-reference.md#helm-diff).

## What you need

- **A run location whose task role may reach the cluster.** Add it under `run_locations` of the account in `accounts.yaml`. The task runs with the location's task role, so give that role an EKS access entry on the cluster, in the namespaces the release uses (see [Give the task role access to the cluster](#give-the-task-role-access-to-the-cluster)). See [Run locations](../yaml-reference.md#run-locations).
- **Admin, Helm** (the Helm section of Admin, with the manage connections grant):
  - **Image:** an image pinned by digest, `repository@sha256:<64 hex characters>`. Admin refuses a tag. Build it as shown in [Build the runner image](#build-the-runner-image).
  - **Helm version and helm-diff version:** exact versions such as `3.16.2` and `3.9.11`, without a `v`. Both are required once an image is set. The task checks them and refuses any other version.
  - **Clusters:** for each run location the steps may use, the EKS clusters they may name. A step that names another cluster is refused by the plan.
  - **Timeouts:** the diff timeout (the inspect task, default 15 minutes), the approval timeout (default 24 hours) and the helm timeout (default 10 minutes; the act task has ten minutes more).
  - **Private repositories:** for a chart repository that needs a login, its name, its URL (`https://` or `oci://`), its user name and its password. The password is write-only and stored encrypted; it is shown as its last four characters only when it is 8 characters or longer. A public chart or an ECR chart needs no entry here: ECR uses the task role.
- **A git-checkout step** that writes the chart repository into a folder, for example `charts`. The Helm steps read that folder, so the diff and the upgrade see the same commit. A chart can also come from a repository or a registry, and then no checkout is needed.
- **Runner settings for `run-code`.** Helm steps use the same run-code settings and the workspace bucket. See [Configuration](../configuration.md#running-code-run-code).
- **An approver group.** Any group you define for people (see [Manage users, groups and permissions](manage-users-groups-and-permissions.md)). The upgrade names it with `approve`.

## Build the runner image

Helm, the helm-diff plugin and the AWS CLI run in an image that you build and push to a registry the task can pull from. The image needs `helm`, the helm-diff plugin, `aws` (for the EKS login) and `sha256sum`. The Dockerfile below is multi-stage: the download stage holds the tools' archives, and only the installed files reach the final image. Every version is pinned, and no tag is `latest`.

```dockerfile
# Stage 1: download and install the pinned tools and the helm-diff plugin.
FROM debian:12.7-slim AS download
ARG HELM_VERSION=3.16.2
ARG AWS_CLI_VERSION=2.17.0
ARG DIFF_VERSION=3.9.11
ENV HELM_PLUGINS=/opt/helm/plugins
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git unzip \
 && rm -rf /var/lib/apt/lists/*
RUN curl -fsSLo /tmp/helm.tar.gz "https://get.helm.sh/helm-v${HELM_VERSION}-linux-amd64.tar.gz" \
 && tar -xzf /tmp/helm.tar.gz -C /tmp linux-amd64/helm \
 && install -m 0755 /tmp/linux-amd64/helm /usr/local/bin/helm \
 && helm plugin install https://github.com/databus23/helm-diff --version "v${DIFF_VERSION}"
RUN curl -fsSLo /tmp/awscliv2.zip "https://awscli.amazonaws.com/awscli-exe-linux-x86_64-${AWS_CLI_VERSION}.zip" \
 && unzip -q /tmp/awscliv2.zip -d /tmp \
 && /tmp/aws/install -i /usr/local/aws-cli -b /usr/local/bin

# Stage 2: the image Yumdrake runs. It holds only the installed files.
FROM debian:12.7-slim
ENV HELM_PLUGINS=/opt/helm/plugins
COPY --from=download /usr/local/bin/helm /usr/local/bin/helm
COPY --from=download /opt/helm/plugins /opt/helm/plugins
COPY --from=download /usr/local/aws-cli /usr/local/aws-cli
RUN ln -s /usr/local/aws-cli/v2/current/bin/aws /usr/local/bin/aws
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates coreutils gawk grep sed \
 && rm -rf /var/lib/apt/lists/*
```

`HELM_VERSION` and `DIFF_VERSION` must be the versions that you enter in Admin, Helm. The helm-diff plugin is installed in the download stage and copied across with `helm`, so the final image needs no `git`. The image also needs `awk`, `sed`, `grep`, `tr`, `mktemp` and `sha256sum`, which the packages above provide. The Dockerfile does not check the downloads' SHA-256 sums: add a `sha256sum -c` line with the vendors' published sums for your pinned versions before you rely on the image. The image has no `HEALTHCHECK`: a task runs one command and stops, and Yumdrake reads its exit status, so a health check would have nothing to report.

Push the image, then copy its digest (`repository@sha256:...`) into Admin, Helm. Admin refuses an image that is not pinned by digest, and the plan fails when no image is set.

## Admin, Helm

Admin, Helm holds the settings that the plan and the tasks check:

- **Image:** pinned by digest. Admin refuses an image that is not pinned by digest.
- **Versions:** the Helm and helm-diff versions, each an exact `x.y.z` such as `3.16.2`, required once an image is set.
- **kubectl version:** optional, an exact `x.y.z`. Only the k8s steps use it: see [Run Kubernetes steps from a job](run-kubernetes-steps-from-a-job.md).
- **Clusters per run location:** at most 100 in all. A run location is lower-case letters, digits and hyphens. A cluster name follows the EKS rule `^[0-9A-Za-z][A-Za-z0-9_-]{0,99}$`. A run location with no cluster is not allowed.
- **Timeouts:** the diff timeout 1 to 360 minutes, the approval timeout 5 to 10080 minutes, and the helm timeout 0.5 to 360 minutes.
- **Private repositories:** a name of lower-case letters, digits and hyphens, at most 63 characters, fixed after creation. The URL is `https://host[/path]` or `oci://host[:port][/path]`, without user info, query, fragment, tag or digest. The user name is at most 256 characters. The password is write-only and stored encrypted; it is shown as its last four characters only when it is 8 characters or longer. Changing the URL needs the password again.

A step's `timeout` is its usual time limit, at most 6 hours. On `helm-upgrade`, `helm-rollback` and `helm-uninstall` it is also Helm's own `--timeout`, which defaults to the helm timeout above. It does not change the diff timeout, which bounds the inspect task.

The clusters each run location may name and the approval timeout also apply to `eks-nodegroup` and `eks-addon`. Those steps run no task and need no EKS access entry: they call EKS with the deployment role. See [Update EKS node groups and add-ons](update-eks-node-groups-and-add-ons.md).

When a run is planned, a step is matched to a repository by URL: a `repo:` chart by an equal URL, and an `oci://` chart under the repository's URL by the longest match.

## Give the task role access to the cluster

The task role needs three things. Replace the placeholders with your own values.

1. **Describe the cluster**, so the task can build its kubeconfig. Add `eks:DescribeCluster` on the cluster to the task role's policy.
2. **An EKS access entry** for the role on the cluster:

   ```bash
   aws eks create-access-entry \
     --cluster-name <cluster> \
     --principal-arn <task-role-arn> \
     --profile <profile> \
     --region <region>
   ```

3. **An access policy scoped to the namespaces** the release uses:

   ```bash
   aws eks associate-access-policy \
     --cluster-name <cluster> \
     --principal-arn <task-role-arn> \
     --policy-arn arn:aws:eks::aws:cluster-access-policy/AmazonEKSEditPolicy \
     --access-scope type=namespace,namespaces=<namespace> \
     --profile <profile> \
     --region <region>
   ```

   `AmazonEKSEditPolicy` is namespace-scoped, so a chart that creates cluster-wide resources (such as a `ClusterRole` or a CRD) needs more than it gives. For that, bind the role to a narrower RBAC group with `kubernetes_groups` on the access entry, and give that group the rules the chart needs.

If the release's chart is an OCI chart in ECR, the task role also needs to pull it: `ecr:GetAuthorizationToken`, and `ecr:BatchCheckLayerAvailability`, `ecr:BatchGetImage` and `ecr:GetDownloadUrlForLayer` on that repository.

## Write the job

```yaml
apiVersion: yumdrake/v1
kind: Job
job: deploy-web-chart
title: "Deploy the web chart"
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
    repo: acme/charts
    ref: main
    to: charts

  - name: upgrade
    use: helm-upgrade
    group: web
    needs: [checkout]
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    release: web
    from: charts
    chart: web
    values: [web/values.yaml]
    set:
      ingress.host: "web-{label}.example.com"
    approve:
      groups: [platform]
```

What each step does:

- **`checkout`** puts the chart repository in `charts`.
- **`upgrade`** diffs the release `web` in the namespace `web-dev` or `web-prod` (filled in from the run's environment), and shows the change. When the diff changes something, it waits for a person in the `platform` group. Once approved, it upgrades the release with the chart and the values that it showed. The `set` value takes the environment's label too.
- The `cluster` and `run_in` values are written out, because placeholders are not allowed there.

## Check for drift

A drift check is a separate job, for example one that a schedule starts. Its `helm-diff` step has `expect: no-changes`, so it fails when the diff would change anything, and it changes nothing itself. Do not put it in front of the upgrade in the same job: the upgrade already diffs the release, and a gate that fails on any change would stop the upgrade.

```yaml
apiVersion: yumdrake/v1
kind: Job
job: web-drift
title: "Check the web release for drift"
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
    repo: acme/charts
    ref: main
    to: charts

  - name: drift
    use: helm-diff
    group: web
    needs: [checkout]
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    release: web
    from: charts
    chart: web
    values: [web/values.yaml]
    expect: no-changes
```

## Chart forms

`chart` takes one of three forms. Each one needs its own fields:

| Chart | Fields | Example |
| --- | --- | --- |
| A folder in the checkout | `from` (the folder), `chart` (the folder inside it). No `repo`, no `version`. | `from: charts`, `chart: web` |
| An OCI chart | `chart` as an `oci://` reference with no tag and no digest, and `version`. | `chart: oci://registry.example.com/charts/web`, `version: 1.4.2` |
| A chart from a repository | `repo` (an `https://` URL), `chart` (the chart's name), and `version`. | `repo: https://charts.example.com`, `chart: web`, `version: 1.4.2` |

Versions are exact. Write `1.4.2`, not a range such as `^1.4` and not `latest`: a range, a wildcard or `latest` is refused when the job file is read, because the upgrade must run the chart that the diff showed. A repository that needs a login is matched by its URL, and its credentials come from Admin, Helm.

`values` lists up to 20 values files inside `from`, and `set` up to 50 values written on the step. The `values` paths are written out; `set` values take placeholders, so use one for a value that differs per environment, and its keys are written out. The run page shows the names of the `set` keys, never their values.

## Good to know

- **The render must be deterministic.** The diff and the upgrade each render the chart. A chart that generates a value at render time (`randAlphaNum`, `genCA`, `now`) renders differently in each, so the upgrade stops as stale (exit status 16) and nothing changes. Pass such a value in from outside the chart instead.
- **`lookup` renders client-side in the diff.** A template that calls `lookup` can show a different result in the diff from the one the upgrade renders.
- **`set` keeps Helm's typing.** `set` is Helm's `--set`: `1.10` becomes `1.1`, and `null` deletes a key. Quote the value in a values file when a string is needed.
- **The release lock is per account, cluster, namespace and release.** A release in another namespace or cluster is not held by it.

## Namespace and release

`namespace` and `release` take placeholders such as `{label}`, so one job serves `dev` and `prod`. Once filled in, the namespace must be a DNS-1123 label, and it may not be `default`: a release belongs in the namespace it was installed in, so name that one. The release name is lowercase letters, digits and hyphens, at most 53 characters.

## Roll back and uninstall

```yaml
  - name: roll-back
    use: helm-rollback
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    release: web
    revision: 3
    approve:
      groups: [platform]

  - name: remove
    use: helm-uninstall
    group: web
    run_in: ai-use1
    cluster: platform-use1
    namespace: web-{label}
    release: web
    approve:
      groups: [platform]
```

- **`helm-rollback`** rolls the release back to `revision`. Left out, it rolls back to the previous revision. It diffs the rollback first. With `approve` it always asks, even when the rollback changes nothing, because `helm-rollback` has no no-change shortcut; `approve` is optional.
- **`helm-uninstall`** removes the release. `approve` is required, so a person sees what the uninstall removes before it runs. A release that is not installed ends succeeded, with nothing asked.

## What the run page shows

- **The phase.** Where the leg is: inspecting, diffed, awaiting approval, changing, done, or the end it reached.
- **The release.** The cluster, the namespace, the release, the chart and its version, and the short commit of `from`.
- **The change.** Counts of resources added, changed and removed, and a table of them with kind, namespace, name and change. The table lists up to 500 resources; a note says when it is cut short, and the counts stay exact.
- **The approval.** The approvers and the request, which shows the same counts and resources.
- **The revision.** The release's revision after the change.

The run page never shows a value, a rendered manifest, a values file or a credential. Those stay in the task.

## Cancel and outcomes

- **Cancel before the change starts.** The inspect task stops, the approval request is withdrawn, and the leg ends cancelled.
- **Cancel after the change started.** The leg waits for the task to end. The upgrade runs with `--atomic`, so a failed upgrade is rolled back by Helm, and the leg then reports what happened.
- **Restore.** A run of any of the four steps cannot be restored. Restore lists the leg as not undone. To undo an upgrade, plan a new change or run `helm-rollback`.

## Troubleshooting

A failed task ends with an exit status from 10 to 19. The table in [Troubleshooting](../troubleshooting.md#helm-steps) says what each one means. Two messages are worth knowing first: `the release, chart or values changed since the diff; nothing was changed; run the job again` (the release moved between the diff and the upgrade, so nothing was changed), and `the run location's task role could not reach cluster X: check its EKS access entry`.
