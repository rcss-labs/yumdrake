# Run TerraDuckTel from a job

[TerraDuckTel](https://github.com/mormor83/terraducktel) holds the state and the credentials of your Terraform workspaces and runs their plans and applies. Yumdrake can start those runs from a job. A `terraducktel-apply` step plans a workspace, waits for a person in Yumdrake to approve, and then has TerraDuckTel apply the saved plan.

You need the `manage_connections` permission to add a connection, and `manage_jobs` to register the job.

## Add a connection

1. Open **Admin, TerraDuckTel**.
2. Enter a **name**. Jobs refer to the connection by this name, for example `main`.
3. Enter the **URL** of your TerraDuckTel server. It must be `https`. Only `http` is allowed for `localhost`, `127.0.0.0/8` and `::1`, for a server on your own machine.
4. Enter the **API key**. It starts with `tdt_`. The key is stored encrypted and is shown only as `tdt_…` with its last four characters. Use an **apply** key, limited to the workspaces the jobs need, with an expiry.
5. Enter the **allowed labels**, comma separated, for example `dev, prod`. A job may use the connection only in an environment with one of these labels. A connection with no labels cannot be used by any job.
6. Set the three **timeouts**: the plan, the approval and the apply. Leave them blank (or 0) for the defaults: 30 minutes for the plan, 24 hours for the approval and 1 hour for the apply. Each may be at most 7 days.
7. Save, then choose **Test**. It shows the TerraDuckTel version and how many workspaces the key can see. If the count is lower than you expect, check the key's allowlist.

Every change to a connection is in the audit log. The key is never shown again after you save it, and an empty key field on edit keeps the stored key.

## Write the step

```yaml
- name: apply-network
  use: terraducktel-apply
  connection: main
  workspace: net-{env}
  branch: main
  variables: { image_tag: "{version}" }
  secret_variables: { db_password: payments_db_password }
  allow_destroy: false
  approve: { groups: [platform], users: [alice@example.com] }
```

- `connection` is the name of the connection you added.
- `workspace` is the workspace's name. Or give tags instead, and the step uses the one workspace that has them all: `workspace: { tags: { team: payments, env: "{env}" } }`. The lookup must find exactly one workspace that the key can see.
- `variables` are plain Terraform variables. `secret_variables` map a Terraform variable to a secret defined in Yumdrake (**Admin, Secrets**). The value is never shown or logged.
- `allow_destroy` is `false` by default. See [What happens in a run](#what-happens-in-a-run).
- `approve` says who may approve between the plan and the apply: `groups` (Yumdrake group names) and/or `users` (email addresses), at least one entry, no placeholders. It only narrows who may approve: an approver also needs the approve grant for the run's environment. The person who started the run never counts, administrators included. The field is required on `terraducktel-apply`.

The full list of fields is in the [YAML reference](../yaml-reference.md#terraducktel-apply).

Two more steps use the same connection. `terraducktel-plan` only plans, and passes unless you add `expect: no-changes`, which makes it a drift gate. `terraducktel-drift` reads the latest drift report of a workspace and fails on `fail_on: drifted`, when the report is older than `max_age`, or when the workspace has no drift report yet. It starts no run.

## What happens in a run

1. **At plan time** Yumdrake checks the connection, the labels, that the key can see the workspace, and that the workspace resolves to exactly one. The plan shows the workspace, the connection, the drift status and who may approve. If the workspace's state is locked, the plan shows a warning, not a failure, because the lock may clear before the step runs. The step checks again when it runs, and refuses to start a second run while one is active.
2. **Create.** The step creates an apply run in TerraDuckTel. If another run is already active on that workspace, the step refuses before it creates anything.
3. **Plan.** TerraDuckTel plans the workspace. The run page shows the counts of adds, changes and destroys, the changed addresses, the policy and Checkov results, the cost estimate, and a link to the TerraDuckTel run.
4. **Destroy guard.** If the plan would destroy anything and `allow_destroy` is `false`, the step rejects the TerraDuckTel run and the step fails.
5. **No changes.** If the plan changes nothing, the step succeeds. It does not ask for an approval, and it rejects or cancels the TerraDuckTel run.
6. **Approval.** Otherwise the step waits for an approval in Yumdrake, from the people named in `approve`, between the plan and the apply. Approve or reject them from the run page or the **Approvals** page.
7. **Apply.** After an approval the step has TerraDuckTel apply the plan. The step waits until the run is `applied`, or until the apply fails. A failed apply fails the step, and the step's log shows TerraDuckTel's error output.

## Approved in TerraDuckTel instead

Someone may approve the TerraDuckTel run in TerraDuckTel itself. If the run moves on to `applying` without an approval from Yumdrake, the step does not fail. It records "approved in TerraDuckTel by" the reviewer, sends an alert, and waits for the apply to finish.

## Cancel and timeouts

- A cancel before the apply starts cancels the TerraDuckTel run.
- A cancel during the apply cannot stop it, because TerraDuckTel does not cancel an apply. The step waits for the outcome.
- The timeouts come from the connection in **Admin, TerraDuckTel**. They cannot be set on the step, and a `timeout` field on these steps is refused.
- `allow_failure` is refused on `terraducktel-apply`. It is allowed on `terraducktel-plan` and `terraducktel-drift`.

## Locks and restores

A `terraducktel-apply` step locks the connection and the workspace together. Two Yumdrake runs never queue applies on the same workspace. The lock is taken when the run starts, and it is held while the run waits for an approval.

There is no automatic restore. A Terraform apply cannot be undone by Yumdrake. A restore of a run lists the `terraducktel-apply` step as not undone, with a link to the TerraDuckTel run.

## What can go wrong

| Symptom | Cause |
| --- | --- |
| The plan check says `connection main does not allow environment label prod` | The connection's allowed labels do not include the label. Add it under **Admin, TerraDuckTel**. |
| The plan check says there is no workspace with that name that the key can see | The name is wrong, or the key's allowlist does not include the workspace. |
| The plan check says the key cannot see the workspace | Add the workspace to the key's allowlist in TerraDuckTel. |
| The plan check says the key was refused | The key has expired or been revoked. Enter a new key under **Admin, TerraDuckTel**. |
| The step fails before it creates a run, because a run is already active | Another run, in Yumdrake or in TerraDuckTel, holds the workspace. Wait for it or cancel it. |
| The step fails after the plan | The plan destroys something and `allow_destroy` is `false`. Check the changed addresses on the run page; set `allow_destroy: true` only if the destroy is intended. |
| The step ends with an unknown outcome | Yumdrake could not tell whether TerraDuckTel applied the run. Check the run in TerraDuckTel before you act. |

See also [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md) and [Require approvals](require-approvals.md).
