# Run Terragrunt from a job

Use `terragrunt-plan` and `terragrunt-apply` to change infrastructure from a run. The plan runs in a task of a run location, the apply runs the plan that a person approved, and the outputs of the apply can feed later steps. Yumdrake never runs Terraform on the runner, and never gives the state or a credential to the job.

This guide sets up one job: check out the infrastructure repository, plan and approve a VPC, apply it, and read its ID. A second, small job checks for drift. The reference is in [yaml-reference.md](../yaml-reference.md#terragrunt-plan).

## What you need

- **A run location whose task role Terraform may use.** Add it under `run_locations` of the account in `accounts.yaml`. The task runs with the location's task role, which is Terraform's AWS identity, so give that role only what the units may change. See [Run locations](../yaml-reference.md#run-locations).
- **Admin, Terragrunt** (the Terragrunt section of Admin, with the manage connections grant):
  - **Image:** an image pinned by digest, `repository@sha256:<64 hex characters>`. It needs Terragrunt 1.0.0 or later, Terraform or OpenTofu, and `sh`, `tar`, `curl` and `openssl`. Admin refuses a tag.
  - **Other images:** up to 20 more digests. A step may name one of them, and no other.
  - **Run locations:** the names the steps may use. A step that names another one is refused by the plan.
  - **Timeouts:** plan 60 seconds to 6 hours, approval 5 minutes to 7 days, apply 60 seconds to 6 hours.
  - **Max parallelism:** 1 to 64, the units `all: true` runs at once.
  - **Plan file retention:** `run` (default) keeps the encrypted plan files until the run ends; `leg` deletes them at the end of each leg.
- **A git-checkout step** that writes the repository into a folder, for example `infra`. The Terragrunt steps read that folder, so the plan and the apply see the same commit.
- **Runner settings for `run-code`.** Terragrunt steps use the same run-code settings and the workspace bucket. See [Configuration](../configuration.md#running-code-run-code).
- **An approver group.** Any group you define for people (see [Manage users, groups and permissions](manage-users-groups-and-permissions.md)). The apply names it with `approve`.

## Write the job

```yaml
apiVersion: yumdrake/v1
kind: Job
job: deploy-vpc
title: "Deploy the VPC"
folder: Network

environment:
  labels: [dev, prod]

groups:
  network:
    services: [network]

steps:
  - name: checkout
    use: git-checkout
    group: network
    repo: acme/infrastructure
    ref: main
    to: infra

  - name: apply
    use: terragrunt-apply
    group: network
    needs: [checkout]
    from: infra
    path: live/{label}/vpc
    run_in: ai-use1
    outputs: [vpc_id]
    approve:
      groups: [platform]

  - name: show-vpc
    use: run-code
    group: network
    needs: [apply]
    image: curlimages/curl:8.23.0
    env:
      VPC_ID: "{steps.apply.vpc_id}"
    code: |
      echo "The VPC is $VPC_ID"
```

What each step does:

- **`checkout`** puts the repository in `infra`.
- **`apply`** plans the unit `live/{label}/vpc` for the environment of the run, shows the plan, and waits for a person in the `platform` group. Once approved, it applies exactly the plan it showed. It gives the output `vpc_id` to the steps after it.
- **`show-vpc`** reads `{steps.apply.vpc_id}` in `env`. Placeholders are never filled in `code`, so the value goes in as a variable.

`{label}` is filled in with the label of the run's environment, so one job serves `dev` and `prod`. The folder `live/prod/vpc` must exist in the repository for a `prod` run.

## Check for drift

A drift check is a separate job, for example one that a schedule starts. Its `terragrunt-plan` step has `expect: no-changes`, so it fails when the plan would change anything, and it changes nothing itself. Do not put it in front of the apply in the same job: the apply is there to make changes, and a gate that fails on any change would stop it.

```yaml
apiVersion: yumdrake/v1
kind: Job
job: vpc-drift
title: "Check the VPC for drift"
folder: Network

environment:
  labels: [dev, prod]

groups:
  network:
    services: [network]

steps:
  - name: checkout
    use: git-checkout
    group: network
    repo: acme/infrastructure
    ref: main
    to: infra

  - name: drift
    use: terragrunt-plan
    group: network
    needs: [checkout]
    from: infra
    path: live/{label}/vpc
    run_in: ai-use1
    expect: no-changes
```

## Apply every unit of a folder

With `all: true` the steps plan and apply each unit below `path`, in one run:

```yaml
  - name: apply-prod
    use: terragrunt-apply
    group: network
    needs: [checkout]
    from: infra
    path: live/prod
    all: true
    run_in: ai-use1
    approve:
      groups: [platform]
```

With `all`, `outputs` is refused: each unit has its own outputs, and a later step cannot name them. Use one step per unit if a later step needs an output. Set `allow_destroy: true` only on a step that is meant to destroy. Without it, a plan that destroys anything fails the leg before the approval is asked.

## What the run page shows

- **The plan summary.** For each unit: how many resources the plan adds, changes and destroys, and their addresses. A value is never shown.
- **The approval.** The approvers of `approve` get a request titled with the counts, the path and the short commit, for example `Apply 3 to add, 1 to change, 0 to destroy in live/prod/vpc (1a2b3c4)`. The request lists one line for each unit. The approver decides in the run, as for any approval.
- **The phase.** The leg shows where it is: planning, awaiting approval, applying, applied, or the end it reached.
- **The outputs.** The outputs the apply gives are the step's outputs, next to the other outputs of the run.

A `terragrunt-apply` step that finds no change ends succeeded at once, and nobody is asked to approve. If it lists `outputs`, a short task reads them from the state (`terragrunt run -- output -json`), so a later step that uses them works the same when nothing changed.

## What the plan task runs

The plan task runs the repository's own Terragrunt and Terraform code: its HCL, hooks and `run_cmd` included, with the run location's role, before any approval is asked. Review a change to the repository as you review code that runs in your account.

## Cancel and restore

- **Cancel before the approval.** The plan task stops, the approval request is withdrawn, and the leg ends cancelled.
- **Cancel during the apply.** The apply task has started, so the leg waits for it to end and then reports what happened. Yumdrake does not stop an apply half-way.
- **A timed-out apply.** An apply that passes its timeout is stopped. Terraform may then leave its state lock behind: unlock it with `terragrunt force-unlock` before you run the job again.
- **Restore.** A run of either step cannot be restored. Restore lists the leg as not undone. To undo an apply, plan and approve a new change that puts the resources back.

## Troubleshooting

A failed task ends with an exit status from 10 to 17. The table in [Troubleshooting](../troubleshooting.md#terragrunt-steps) says what each one means and what to do. The most common are 12 (no unit at `path`) and 14 (the plan is stale: the state changed after the approval, so run the job again).

## The commands it runs

The task runs these, and nothing else. Each unit is planned or applied on its own, unless `all` is set.

- One unit, in the plan task: `terragrunt run -- plan -out=<file>`, then `terragrunt run -- show -json <file>` for the summary.
- One unit, in the apply task: `terragrunt run -- apply <file>` for the saved plan, and `terragrunt run -- output -json` when `outputs` lists names.
- With `all: true`, in the plan task: `terragrunt run --all --non-interactive --parallelism N plan --out-dir <dir> --json-out-dir <dir>`. In the apply task: `terragrunt run --all --non-interactive --parallelism N --no-auto-approve apply --out-dir <dir>`. `--no-auto-approve` stops `run --all` from adding `-auto-approve`, so a unit that has no saved plan fails instead of being planned and applied unreviewed.
- When a `terragrunt-apply` plan changes nothing and `outputs` is set, in the output task: `terragrunt run -- output -json`.

Yumdrake does not use `run-all`, which Terragrunt has deprecated in favour of `run --all`. The apply task never runs `plan`.
