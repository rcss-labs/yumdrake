# Manage secrets

A **secret** in Yumdrake is a reference, not a value. Yumdrake never stores a secret value: an entry holds a name, a label and the ARN of a secret that lives in AWS Secrets Manager.

Job steps refer to a secret by its name.

## What an entry holds

| Field | Meaning |
| --- | --- |
| **Name** | How job files refer to the secret. Starts with a lowercase letter, then lowercase letters, digits and `_`, at most 63 characters (for example `db_password`). It is set when the entry is created and cannot change, because job files depend on it. |
| **Label** | What people see in the list. 1 to 200 characters, no control characters. |
| **ARN** | The Secrets Manager ARN of the secret, such as `arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/db/password-AbC123`. |

## Where the value lives

Put the value in AWS Secrets Manager yourself, in the AWS account Yumdrake runs in, under a name that starts with the prefix `yumdrake-jobs/`. Yumdrake checks the ARN you enter and refuses it unless:

- it is a Secrets Manager ARN (`arn:aws:secretsmanager:<region>:<account>:secret:<name>`);
- `<account>` is the AWS account the orchestrator runs in; and
- the secret's name starts with `yumdrake-jobs/`.

The check reads the text of the ARN only. Yumdrake does not call AWS when you save an entry, so it does not know whether the secret exists.

The account and the prefix are set on the orchestrator (see [Configuration](../configuration.md)):

- `YUMDRAKE_SECRETS_ACCOUNT`, the 12-digit account id. While it is not set, the page says so and no entry can be created.
- `YUMDRAKE_SECRETS_PREFIX`, default `yumdrake-jobs/`. It must end with `/`.

## Add, change and delete an entry

You need the `manage_secrets` permission (a global admin has it). Open **Admin, Secrets**. The tab is not shown to anyone else.

- **Add**: enter the name, the label and the ARN.
- **Edit**: change the label or the ARN. The name is read-only. Point the ARN at a new secret when you rotate to another one; to rotate the value itself, change it in AWS Secrets Manager and nothing changes here.
- **Delete**: removes the entry only. The secret stays in AWS Secrets Manager. Job files that use the name stop working until you add it again.

Every change is written to the audit log as `secret.create`, `secret.update` or `secret.delete`, with the name, label and ARN. An ARN names a secret; it is not the secret's value.

## Who can manage secrets

`manage_secrets` is a global action: it cannot be limited to a label, an environment or a folder. A global admin always has it. A holder of `manage_access` who is not an admin cannot grant it; only a global admin can. See [Manage users, groups and permissions](manage-users-groups-and-permissions.md).
