# Manage secrets

A **secret** in Yumdrake is a reference, not a value. Yumdrake never stores a secret value: an entry holds a name, a label and the ARN of a secret that lives in AWS Secrets Manager.

Job steps refer to a secret by its name. A `run-code` step can use one as an environment variable (see [Use a secret in a run-code step](#use-a-secret-in-a-run-code-step)).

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
- `YUMDRAKE_SECRETS_PREFIX`, default `yumdrake-jobs/`. It must end with `/`, or be `*` (see below).

### Allow any secret name

Set `YUMDRAKE_SECRETS_PREFIX=*` (on the orchestrator and on the runner) to let an entry point at a secret with any name in `YUMDRAKE_SECRETS_ACCOUNT`. The account check stays; only the name check is dropped, and Admin, Secrets says "any secret name".

With `*`, Yumdrake no longer limits which secrets a job can use. A person with `manage_secrets` can reference any secret in the account that the runner and the execution role may read, including the deployment's own secrets, and every job can then name it. IAM is the only limit, so give the roles access by a tag on the secret. For example, tag each job secret `yumdrake_job` = `yes` and allow `secretsmanager:GetSecretValue` on `arn:aws:secretsmanager:<region>:<account>:secret:*` with this condition:

```json
{
  "Effect": "Allow",
  "Action": "secretsmanager:GetSecretValue",
  "Resource": "arn:aws:secretsmanager:<region>:<account>:secret:*",
  "Condition": { "StringEquals": { "secretsmanager:ResourceTag/yumdrake_job": "yes" } }
}
```

Also add an explicit `Deny` for `secretsmanager:GetSecretValue` on Yumdrake's own secrets (the database password and the like), so a wrong tag on one of them cannot expose it. A job whose secret is refused by IAM fails with a message that the runner's AWS identity may not read it.

## Use a secret in a run-code step

Name the secret under `secrets` in the step, as `ENV_NAME: secret_name`:

```yaml
- name: build
  use: run-code
  image: node:20.11-alpine
  code: |
    echo "//registry.npmjs.org/:_authToken=${NPM_TOKEN}" > .npmrc
    npm ci
  secrets:
    NPM_TOKEN: npm_token
```

The environment variable follows the rules of `env` names (`[A-Z_][A-Z0-9_]*`, not starting `YD_` or `AWS_`) and may not also be set in `env`. At most 32 secrets per step. Neither side takes placeholders.

What happens:

1. **Plan.** Each name is looked up. An unknown one fails the plan (`secret "npm_token" is not defined in Admin, Secrets`). The plan pins the ARN in the manifest, so the run uses exactly the secret that was planned, and shows `NPM_TOKEN ← secret npm_token`. The runner also checks that the ARN is in `YUMDRAKE_SECRETS_ACCOUNT` and under `YUMDRAKE_SECRETS_PREFIX`; set both on the runner as well as on the orchestrator.
2. **Start.** The task definition lists the secret as a container secret. ECS reads the value with the task's **execution role** when the task starts and sets the variable. The value does not pass through Yumdrake's database, API, plan, manifest or run log. The cache key of a step that uses secrets contains the names and ARNs, never the values.
3. **Log.** The runner reads the value once, with its own identity, only to mask it (see below). If it cannot, the leg fails before the task starts: the code never runs unmasked.

### What you need in AWS

Allow `secretsmanager:GetSecretValue` on `arn:aws:secretsmanager:<region>:<account>:secret:yumdrake-jobs/*` (with `YUMDRAKE_SECRETS_PREFIX=*`, use the tag condition above) to both:

- the **run-code execution role** (`YUMDRAKE_RUN_CODE_EXECUTION_ROLE_ARN`), so ECS can inject the value; and
- the **runner's role**, so it can read the value to mask it.

If the secret is encrypted with a customer-managed KMS key, both roles also need `kms:Decrypt` on that key. The `deploy/terraform/example` shows both statements. Use plain text secrets: a binary secret is refused. A JSON secret is given whole, as one string.

### How the value is kept out of the log

The value is masked in two layers, both replacing it with `***`:

- **In the task.** The start-up script runs the code with its stdout and stderr piped through an `awk` filter. The filter reads the values from the task's environment when it runs, so the script holds only the names. CloudWatch Logs therefore never receives the value. If the image has no `awk` or `mkfifo`, or the filter does not pass a self-test, the task fails before the code runs. The code's exit status is kept.
- **In the runner.** When the runner copies the task's log into the run log it masks again. This covers lines written before the filter started and anything else that reaches the log. Log events are whole lines, and the filter in the task works on whole lines too, so a value is not split across them. A line longer than 16 KiB is split by the log driver after the filter has run.

Both layers mask the value, its base64 form (with or without padding, at each of the three positions it can have inside a longer encoded string, such as `Authorization: Basic ...`), and each line of a multi-line value separately (lines shorter than 4 characters are left alone).

A value shorter than 4 characters is **refused**: the leg fails with a message naming the secret, because such a value cannot be masked without destroying the log. Use a longer value.

Limits: a job can still deliberately transform the value (reverse it, split it, encode it another way, print one character per line) and nothing recognises the result. The filter works on text; binary output of the code is changed when a secret is used. Fields of a JSON secret are not masked on their own. Masking is a guard against accidents, not against someone who writes the job. See [Security](../security.md#secrets-in-run-code-steps).

## Add, change and delete an entry

Secrets is a screen of its own, in the menu right below **Inventory**. It needs `view_secrets` or `manage_secrets` (a global admin has both); the menu item is not shown to anyone else, and `/admin/secrets` leads to it. With `view_secrets` you see the list of references and nothing more. With `manage_secrets` you can also add, edit and delete them, as described below.

- **Add**: enter the name, the label and the ARN.
- **Edit**: change the label or the ARN. The name is read-only. Point the ARN at a new secret when you rotate to another one; to rotate the value itself, change it in AWS Secrets Manager and nothing changes here.
- **Delete**: removes the entry only. The secret stays in AWS Secrets Manager. Job files that use the name stop working until you add it again.

Every change is written to the audit log as `secret.create`, `secret.update` or `secret.delete`, with the name, label and ARN. An ARN names a secret; it is not the secret's value.

## Who can manage secrets

`view_secrets` and `manage_secrets` are global actions: they cannot be limited to a label, an environment or a folder. `manage_secrets` includes `view_secrets`. A global admin always has both. A holder of `manage_access` who is not an admin cannot grant either; only a global admin can. See [Manage users, groups and permissions](manage-users-groups-and-permissions.md).
