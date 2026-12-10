# Manage users, groups and permissions

Access in Yumdrake is: **users** belong to **groups**, and **grants** give a group an **action**, optionally limited to a label, an environment or a folder.

You need `manage_access`. Some changes need a global admin, as explained below.

## Actions

| Action | Allows |
| --- | --- |
| `view` | Look at everything. Every signed-in user has it. |
| `view_logs` | Read run logs. |
| `run` | Plan and start runs, and re-run failed services. |
| `cancel` | Cancel and discard runs. |
| `approve` | Approve or reject a plan that waits for approval. |
| `restore` | Restore a finished run, and check again or reconcile an unknown leg. |
| `freeze` | Create a freeze on an environment. |
| `lift_freeze` | Lift a freeze early. |
| `manage_schedules` | Create, edit, pause, resume and delete schedules. Creating or editing also needs `run` for the same target. |
| `manage_jobs` | Register and sync jobs, change where a job is read from, and delete a job with its runs. Registering an unprotected branch is for administrators only. |
| `view_inventory` | See the **Inventory** screen and the full inventory: services, their variables and YAML, versions and the state of the last sync. Without it the menu has no Inventory item and `/inventory` shows "You do not have access". |
| `manage_inventory` | Sync the inventory now (**Sync from git** on the Inventory screen). Includes `view_inventory`. |
| `manage_connections` | AWS accounts, GitHub, inventory source, Slack, System health. |
| `manage_access` | Users, groups, grants, mappings, releasing locks. |
| `view_secrets` | See the **Secrets** screen: the list of secret references. Read only. See [Manage secrets](manage-secrets.md). |
| `manage_secrets` | Add, edit and delete secret references. Includes `view_secrets`. |
| `view_audit` | Read the audit log. |

`run`, `cancel`, `approve`, `restore`, `manage_schedules` and `view_logs` can be limited by label, environment and folder. `freeze` and `lift_freeze` can be limited by label or environment but not by folder, because a freeze belongs to an environment; a freeze grant scoped to a folder is refused. A grant can name **one label** (any valid label, such as `dev`, `preprod` or `prod`; a label no environment uses yet is allowed) or **one environment**, not both, and optionally one **folder**. A scope that is left empty matches everything. A folder scope covers the folder and every folder inside it, not the folder above it or a sibling: a `run` grant on `Backend` lets a person run jobs in `Backend/Payments`, a grant on `Backend/Payments` does not cover jobs in `Backend`. `manage_jobs`, `manage_connections`, `manage_access`, `view_inventory`, `manage_inventory`, `view_secrets`, `manage_secrets` and `view_audit` cannot be limited.

A person who holds the stronger action of a pair also has the weaker one: `manage_inventory` includes `view_inventory`, and `manage_secrets` includes `view_secrets`. The reverse is not true. If you do not hold a grant you do not see what it opens: a person without `view_inventory` has no Inventory in the menu, and a person without `view_secrets` has no Secrets. Pages that only need a list of environments, such as the run form or the freezes page, still work for everyone; they get a reduced inventory with the environments, their labels and AWS accounts, and nothing else.

A group marked **admin** has every action.

## Users

Open **Admin, Users**.

- **Add a user**: name, email (a plain address), password (at least 12 characters), and the sign-in kind:
  - `local`: a person who signs in with an email and a password.
  - `service`: a machine account for pipelines. It has no browser, so an admin mints its token (see below).
- **Disable** a user: all of their sessions end and all of their CLI tokens are revoked. Enabling the user again does not bring the tokens back.
- **Delete** a user: removes the account for good, together with its sessions, tokens, group memberships and any pending reset link. Only a user with no history can be deleted. If the user ever requested or cancelled a run, requested or decided an approval, created or lifted a freeze, owns a schedule, or appears as the actor in the audit log, Yumdrake refuses (409) and says the user can only be disabled. Those records name the person who did something, so the user row has to stay. You cannot delete your own account. The delete is recorded in the audit log as `user.delete` with the email. A deleted user's email can be used again: a person signing in with SSO is created fresh, and an admin can add a local user with the same address.
- **Disable vs delete**: disable when someone leaves or a user has history (it keeps the record and can be undone with Enable). Delete only to clean up an account that was never used, such as one created by mistake.
- The users list hides disabled users by default. Tick **Show disabled users** to see them and to enable them again. The choice is not remembered between visits.
- **Groups** of a user: add or remove manual memberships. Memberships that come from SSO are shown separately and are replaced at every SSO sign-in.

Users who sign in with SSO appear on their first sign-in.

At least one enabled user must stay in an admin group. A change that would break this is refused.

### Unlock an account

After 5 wrong passwords for one email within 15 minutes, sign-in is blocked for that email. This includes the break-glass admin. An operator clears the counter on the host:

```sh
docker compose exec -T orchestrator /yumdrake-orchestrator unlock --email admin@example.com
```

It prints `unlocked` and writes an `auth.unlock` entry to the audit log. See [Operations](../operations.md).

### Reset a user's password

Open **Admin, Users**, find the user and choose **Create reset link**. The link is shown once, with its expiry and a **Copy link** button. Send it to the person; it works once, for 24 hours. You cannot make a link for your own account, or for an SSO or service user. See [Change or reset a password](change-or-reset-a-password.md).

### A token for a service account

A global admin signs in to the browser and, from the user's row, mints a token for a `service` user. The token is shown once. Pipelines use it as `YUMDRAKE_TOKEN`; see [Deploy from the CLI or a pipeline](deploy-from-the-cli-or-a-pipeline.md).

A new token is **limited**: it has permissions of its own and can do something only when its service user may do it too. Choose them when you mint it (the same actions and scopes as a group's grants), or choose **full access**, which acts as the service user. You can also make it **read-only**, so it can only read. A global admin can change these later under **Admin, CLI tokens** for tokens of service accounts; the change applies to the token's next request. See [Token rules](../security.md#token-rules).

### What a person's token may do

Every person has the permissions of their groups. A token they make for themselves on the **CLI** page, or by confirming `yumdrake login`, is limited to the permissions they choose for it and never exceeds their own. A limited token of an administrator is not an administrator: it has only the permissions listed on it. Tokens that existed before this was introduced are full access until their owner edits them.

## Groups and grants

Open **Admin, Groups and permissions**.

1. Create a group with a name (up to 100 characters). Only a global admin can create or change an admin group.
2. Add grants to it: choose an action, then the scope: **Any environment**, **Specific labels** or **Specific environments**, and optionally a folder. With specific labels or environments, tick as many as you need (for labels you can also type one that no environment uses yet). Yumdrake creates one grant per ticked value, with the same action and folder. If some cannot be added (for example you may not grant that scope), the form names them and keeps them ticked; the ones that worked are not retried. The grants list shows grants of the same action and folder as one row, such as "Run jobs, Labels dev, staging"; each value has its own **Remove** button and removing it deletes only that grant.

   To change a grant, press **Edit** on its row. The form opens with the row's action, scope, values and folder filled in (the add form is hidden while you edit; only one row is edited at a time). Change what you need and choose **Save changes**, or **Cancel** to leave the grant as it was. Yumdrake works out the difference: if the action and folder are the same, it creates grants only for newly ticked values and deletes only those you unticked. If the action, folder or scope kind changes, it **creates all the new grants first and only then deletes the old ones**, so the group never loses access in between. If any new grant cannot be created, nothing is deleted: the form names the failed values and stays open. If the new grants were created but some old ones could not be deleted, the form lists the old grants that are still there. Saving with no change closes the form without any request.
3. Add users to the group, or map an identity-provider group to it ([Set up SSO](set-up-sso.md)).

Example: a "Deployers" group with `run` and `view_logs` on label `dev`, and `run`, `view_logs` and `cancel` on label `preprod`. A separate "Approvers" group with `approve` on label `prod`.

## What `manage_access` does not allow

`manage_access` is not admin. Someone who holds it but is not a global admin:

- cannot touch admin groups, their members or their mappings, or the SSO settings;
- can create or delete a grant, add a user to a group, or map an identity-provider group only for an action and scope they hold themselves. A grant wider than their own is refused;
- cannot create or delete grants of `manage_access`, `manage_connections`, `manage_jobs`, `view_secrets`, `manage_secrets` or `view_audit`. A grant of `approve`, `view_inventory` or `manage_inventory` is allowed within their own power (holding `manage_inventory` covers granting `view_inventory`);
- cannot create accounts (local or service). Only a global admin can;
- cannot create reset links for other users, or enable a disabled user. Both give a second identity that could approve their own runs, so they are for a global admin only;
- can disable a user, or revoke a user's token, only when every group the user is in, added by hand or mapped from the identity provider, holds no more than they do.

## The audit log

Every change is written to an append-only audit log that never holds passwords, tokens or keys. Read it under **Admin, Audit log** with `view_audit`.
