# Connect GitHub

Yumdrake reads three kinds of things from GitHub: the inventory (`environments.yaml` and `services/`), the job files, and the env files that `copy-config` deploys. Each GitHub **owner** (a user or an organisation) needs one connection.

You need the `manage_connections` permission.

## Add a connection

1. Open **Admin, GitHub**.
2. Under **Connect GitHub**, enter the **owner**, for example `example-org`. It is stored in lower case. Only one connection per owner is allowed.
3. Choose the access method.
   - **Token**: a personal access token or a fine-grained token with read access to the repositories' contents. Paste it.
   - **GitHub App**: enter the **App ID** and the **Installation ID**, and paste the app's private key (the PEM file). The key is checked at once, and a key that is not a valid RSA private key is refused.
4. Save. The secret is stored encrypted and is never shown again.

Yumdrake only reads from GitHub. It never pushes.

## Set the inventory source

1. Open **Admin, Git sources**.
2. Under **Inventory source**, enter the **repository** (`owner/name`), the **branch** and the **path** of the folder that holds `environments.yaml` and `services/` (for example `inventory`, or empty for the repository root).
3. Save. Yumdrake reads it once straight away.

The owner of that repository needs a connection first.

## Register a job

1. Put `folder:` in the job file, for example `folder: Backend` or `folder: Backend/Payments`. See the [YAML reference](../yaml-reference.md).
2. Open **Jobs** and use the add-job form: enter the repository, branch and path of the job file. There is no folder to choose; the file decides, and Yumdrake creates the folder if it does not exist.
3. Yumdrake reads the file once. If it has problems, they are listed on the job, and the job cannot run until they are fixed.

The `manage_jobs` permission is needed to register jobs. To move a job to another folder, change `folder:` in its file; the job moves on the next sync and the change is in the audit log. Only an administrator may register a branch that is not protected on GitHub; anyone else must register a protected branch. Protection is checked when the job is registered, not at later syncs.

## How syncing works

The orchestrator reads the inventory, then each job, every `YUMDRAKE_SYNC_INTERVAL` (60 seconds by default). A failure to reach GitHub is kept as a sync error next to the last good data, which stays in use. Under **Admin, Git sources** and on **System health** you can see when each source was last checked. A person with `manage_connections` can sync the inventory now, and `manage_jobs` can sync one job now.

An inventory commit with problems is **rejected**: the previous good inventory stays active, and the page shows the rejected commit with its problems. Check your files with `yumdrake validate` before you push; see the [YAML reference](../yaml-reference.md).

## GitHub Enterprise Server

Set `YUMDRAKE_GITHUB_API_URL` on the orchestrator and the runners to your server's API address. See [Configuration](../configuration.md).

## Edit a connection

On the connection's row, choose **Edit**. You can change the access method, the App ID, the installation ID, and the secret. The organisation or owner cannot change; for another owner, create a new connection.

The access token or private key shows **Unchanged** and is kept as it is. To replace it, press **Replace** and enter the new one.

If someone else saved a change to this connection after you opened the form, the save fails with a 409 message. Reload the page and make your changes again.

## What can go wrong

| Symptom | Cause |
| --- | --- |
| A sync error is shown next to the source | The owner has no connection, the token expired, or it cannot see that repository. Fix the connection; the last good data stays in use meanwhile. |
| The inventory is "rejected" | A problem in your YAML; the page lists it. |
| The plan check "config source" fails | The runner could not read the env file: wrong path, the branch for the version does not exist (only environments with `config_fallback` on fall back), or the token cannot read it. |
