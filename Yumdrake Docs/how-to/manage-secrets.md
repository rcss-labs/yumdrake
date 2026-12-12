# Manage secrets

A **secret** in Yumdrake is a reference, not a value. Yumdrake never stores a secret value: an entry holds a name, a label and the ARN of a secret that lives in AWS Secrets Manager.

Job steps refer to a secret by its name. A `run-code` step can use one as an environment variable (see [Use a secret in a run-code step](#use-a-secret-in-a-run-code-step)), and an `http-request` step can send one as a header (see [Use a secret in an http-request step](#use-a-secret-in-an-http-request-step)).

## What an entry holds

| Field | Meaning |
| --- | --- |
| **Name** | How job files refer to the secret. Starts with a lowercase letter, then lowercase letters, digits and `_`, at most 63 characters (for example `db_password`). It is set when the entry is created and cannot change, because job files depend on it. |
| **Label** | What people see in the list. 1 to 200 characters, no control characters. |
| **ARN** | The Secrets Manager ARN of the secret, such as `arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/db/password-AbC123`. |

## Where the value lives

Put the value in AWS Secrets Manager yourself, under a name that starts with the prefix `yumdrake-jobs/`, in the AWS account Yumdrake runs in or, for a task that runs in an environment's account, in that account. Yumdrake checks the ARN you enter and refuses it unless:

- it is a Secrets Manager ARN (`arn:aws:secretsmanager:<region>:<account>:secret:<name>`);
- `<account>` is the AWS account the orchestrator runs in, or an account of `accounts.yaml` that is not `read_only`; and
- the secret's name starts with `yumdrake-jobs/` (the prefix rule is the same in every account).

An ARN in any other account is refused with `arn must be in AWS account 111111111111, the account Yumdrake runs in, or in an account of the inventory that is not read-only (222222222222)`, naming the accounts that are allowed.

The check reads the text of the ARN only. Yumdrake does not call AWS when you save an entry, so it does not know whether the secret exists.

The account and the prefix are set on the orchestrator (see [Configuration](../configuration.md)):

- `YUMDRAKE_SECRETS_ACCOUNT`, the 12-digit account id. While it is not set, the page says so and no entry can be created.
- `YUMDRAKE_SECRETS_PREFIX`, default `yumdrake-jobs/`. It must end with `/`, or be `*` (see below).

### Allow any secret name

Set `YUMDRAKE_SECRETS_PREFIX=*` (on the orchestrator and on the runner) to let an entry point at a secret with any name, in the accounts it may point into (see above). The account check stays; only the name check is dropped, and Admin, Secrets says "any secret name".

With `*`, Yumdrake no longer limits which secrets a job can use. A person with `manage_secrets` can reference any secret, in any account a reference may point into, that the runner and the execution role may read, including the deployment's own secrets, and every job can then name it. IAM is the only limit, so give the roles access by a tag on the secret. For example, tag each job secret `yumdrake_job` = `yes` and allow `secretsmanager:GetSecretValue` on `arn:aws:secretsmanager:<region>:<account>:secret:*` with this condition:

```json
{
  "Effect": "Allow",
  "Action": "secretsmanager:GetSecretValue",
  "Resource": "arn:aws:secretsmanager:<region>:<account>:secret:*",
  "Condition": { "StringEquals": { "secretsmanager:ResourceTag/yumdrake_job": "yes" } }
}
```

Also add an explicit `Deny` for `secretsmanager:GetSecretValue` on Yumdrake's own secrets (the database password and the like), so a wrong tag on one of them cannot expose it. A job whose secret is refused by IAM fails with a message that the runner's AWS identity may not read it.

## Where a secret may be used

A step may only use a secret that lives in the account its task runs in. A `run-code` step without `run_in` runs in Yumdrake's own account, so its secrets must be there. A step with `run_in` runs in the account of the run's environment, so its secrets must be in that account. The plan refuses anything else: `secret "db_password" is in account 111111111111, but step "dump" runs in account 222222222222` (with `Yumdrake's own account` in place of the account when the task runs there). An `http-request` step is sent by the runner itself, so it always runs in Yumdrake's own account and its secrets must be there: `secret "status_page_token" is in account 111111111111, but step "status-page" runs in Yumdrake's own account`. One secret name therefore cannot serve a job in two accounts: create the secret in each account and use one name per job, as you do for one job per label.

Only job secrets may point into an environment's account. The secrets of webhooks and triggers are read with Yumdrake's own identity and must stay in Yumdrake's own account: any other account is refused with `arn must be in AWS account <account>, the account Yumdrake runs in`.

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

1. **Plan.** Each name is looked up. An unknown one fails the plan (`secret "npm_token" is not defined in Admin, Secrets`). The plan pins the ARN in the manifest, so the run uses exactly the secret that was planned, and shows `NPM_TOKEN ← secret npm_token`. The plan also checks that the secret is in the account the task runs in (see above), and the runner checks that the ARN is under `YUMDRAKE_SECRETS_PREFIX`; set `YUMDRAKE_SECRETS_ACCOUNT` and `YUMDRAKE_SECRETS_PREFIX` on the runner as well as on the orchestrator (a leg with secrets fails without the account).
2. **Start.** The task definition lists the secret as a container secret. ECS reads the value with the task's **execution role** when the task starts and sets the variable. The value does not pass through Yumdrake's database, API, plan, manifest or run log. The cache key of a step that uses secrets contains the names and ARNs, never the values.
3. **Log.** The runner reads the value once only to mask it (see below), with its own identity, or, for a secret in an environment's account, with the deployment role of that account. If it cannot, the leg fails before the task starts: the code never runs unmasked. When the deployment role is refused, the step says so: `the deployment role of account 222222222222 may not read the secret "db_password" to mask it in the log: AccessDeniedException; check its IAM policy (for example a tag the policy requires on the secret)`.

### What you need in AWS

Allow `secretsmanager:GetSecretValue` on `arn:aws:secretsmanager:<region>:<account>:secret:yumdrake-jobs/*` (with `YUMDRAKE_SECRETS_PREFIX=*`, use the tag condition above) to both:

- the **run-code execution role** (`YUMDRAKE_RUN_CODE_EXECUTION_ROLE_ARN`), so ECS can inject the value; and
- the **runner's role**, so it can read the value to mask it.

For a task in an environment's account, the same two permissions go to the **execution role of the run location** (its `execution_role` in `accounts.yaml`) and to the **deployment role of that account**, on the secrets of that account. The `deploy/terraform/example/target-account` directory has both with `enable_run_location`.

If the secret is encrypted with a customer-managed KMS key, both roles also need `kms:Decrypt` on that key. The `deploy/terraform/example` shows both statements. Use plain text secrets: a binary secret is refused. A JSON secret is given whole, as one string.

### How the value is kept out of the log

The value is masked in two layers, both replacing it with `***`:

- **In the task.** The start-up script runs the code with its stdout and stderr piped through an `awk` filter. The filter reads the values from the task's environment when it runs, so the script holds only the names. CloudWatch Logs therefore never receives the value. If the image has no `awk` or `mkfifo`, or the filter does not pass a self-test, the task fails before the code runs. The code's exit status is kept.
- **In the runner.** When the runner copies the task's log into the run log it masks again. This covers lines written before the filter started and anything else that reaches the log. Log events are whole lines, and the filter in the task works on whole lines too, so a value is not split across them. A line longer than 16 KiB is split by the log driver after the filter has run.

Both layers mask the value, its base64 form (with or without padding, at each of the three positions it can have inside a longer encoded string, such as `Authorization: Basic ...`), and each line of a multi-line value separately (lines shorter than 4 characters are left alone).

A value shorter than 4 characters is **refused**: the leg fails with a message naming the secret, because such a value cannot be masked without destroying the log. Use a longer value.

Limits: a job can still deliberately transform the value (reverse it, split it, encode it another way, print one character per line) and nothing recognises the result. The filter works on text; binary output of the code is changed when a secret is used. Fields of a JSON secret are not masked on their own. Masking is a guard against accidents, not against someone who writes the job. See [Security](../security.md#secrets-in-run-code-steps).

## Use a secret in an http-request step

Name the secret under `secrets` in the step, as `Header-Name: secret_name`:

```yaml
- name: status-page
  use: http-request
  group: backends
  method: POST
  url: "https://status.example.com/api/maintenance"
  secrets:
    Authorization: status_page_token
  body: '{"state": "started"}'
```

The secret's whole value becomes the value of the header, exactly as it is stored, so keep `Bearer abc…` in the secret when the other side wants a prefix (Yumdrake adds nothing). At most 5 secrets per step. The header name follows the rules of `headers` and may not also be written there (`"X-Token" is set by both headers and secrets`); neither side takes placeholders. A secret never goes in the address or the body. The address must be `https` when the step has secrets (`url must be an https address when the step sends secrets`), so the value is not sent in clear text.

What happens:

1. **Plan.** Each name is looked up (`secret "status_page_token" is not defined in Admin, Secrets`), the ARN is pinned in the manifest and the plan shows `Authorization ← secret status_page_token`. The plan checks that the secret is in Yumdrake's own account, and that `YUMDRAKE_SECRETS_ACCOUNT` is set on the runner (`the step uses secrets, but YUMDRAKE_SECRETS_ACCOUNT is not set on the runner`). The plan never reads the value.
2. **Start.** The runner reads each secret once, with its own identity, just before it sends. The leg fails, and nothing is sent, when a value is shorter than 4 characters (it could not be masked), holds a line break or a control character (`secret "status_page_token" cannot be sent as a header: its value has a line break or a control character`), or cannot be read; then the message names the secret and the AWS error code, not the value.
3. **Log.** The log says `Authorization ← secret status_page_token (masked in this log)`. The answer of the other system is masked with every secret of the run before it is recorded or shown, so one that echoes a header back reads `***`, also in the `result` output.

The runner's role needs `secretsmanager:GetSecretValue` on the secret, as for the masking of `run-code` (see [What you need in AWS](#what-you-need-in-aws)); the execution role is not involved, because no task is started. No other AWS permission is new. The value is held in memory for the request. Masking is a guard against accidents: whoever writes a job can send a secret to any address the runner may call, so give a secret only to the people who may write jobs, and see [Security](../security.md#the-http-request-step).

## Add, change and delete an entry

Secrets is a screen of its own, in the menu right below **Inventory**. It needs `view_secrets` or `manage_secrets` (a global admin has both); the menu item is not shown to anyone else, and `/admin/secrets` leads to it. With `view_secrets` you see the list of references, with their dates and owners, and nothing more. With `manage_secrets` you can also add, edit and delete them, as described below.

- **Add**: enter the name, the label and the ARN. The **Rotate by** date and the **Owner** are optional and can be entered too.
- **Edit**: change the label, the ARN, the **Rotate by** date or the **Owner**. The name is read-only. Point the ARN at a new secret when you rotate to another one. To rotate the value itself, change it in AWS Secrets Manager, then press **Mark rotated**.
- **Delete**: removes the entry only. The secret stays in AWS Secrets Manager. Job files that use the name stop working until you add it again.

Every change is written to the audit log as `secret.create`, `secret.update` or `secret.delete`, with the name, label and ARN. An ARN names a secret; it is not the secret's value.

## Rotation dates and owners

Each entry also records when its value last changed, and can name a date to rotate by and an owner to remind. All three are optional.

- **Value changed** is when the value last changed, as far as Yumdrake knows. It is set when the reference is added, when its ARN changes and when someone presses **Mark rotated**. References added before this version show **unknown**.
- **Rotate by** is the date the value should be rotated by. It is a day in UTC and cannot be set in the past.
- **Owner** is who gets the reminder: a Slack channel, such as `#team-payments`, or a Slack member ID, such as `U0123ABCD`.

Yumdrake cannot see a rotation done in AWS. After you change the value in Secrets Manager, press **Mark rotated** so that **Value changed** is right. **Mark rotated** also clears a **Rotate by** date that is today or earlier (UTC), since the next date is not known; a later date is kept. Set the next date with **Edit**.

### Reminders

Reminders are Slack messages to the owner. A Slack bot token must be set (see [Set up Slack notifications](set-up-slack-notifications.md)), and the bot must be in the channel.

- Yumdrake sends one reminder 14 days before the **Rotate by** date and one 3 days before it.
- The 3-day reminder is also sent once when the date is today or has already passed.
- Changing the **Rotate by** date re-arms both reminders for the new date.
- Changing the **Owner** does not resend a reminder already sent for the current date.
- A reminder gives the label, the name and the date. It never gives the value or the ARN.

### Overdue secrets

A secret is overdue from the day after its **Rotate by** date. A run whose plan uses an overdue secret shows a warning, `secrets rotated <step>`, on the run page. The warning does not stop the run.

### Who can change them

People with `view_secrets` see the dates and owners. Setting them, and pressing **Mark rotated**, needs `manage_secrets`. Each change is written to the audit log as `secret.update`, with `rotate_by`, `owner` and `rotated` in its detail.

## Who can manage secrets

`view_secrets` and `manage_secrets` are global actions: they cannot be limited to a label, an environment or a folder. `manage_secrets` includes `view_secrets`. A global admin always has both. A holder of `manage_access` who is not an admin cannot grant either; only a global admin can. See [Manage users, groups and permissions](manage-users-groups-and-permissions.md).
