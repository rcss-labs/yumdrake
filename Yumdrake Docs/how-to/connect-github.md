# Connect GitHub

Yumdrake reads four kinds of things from GitHub: the inventory (`accounts.yaml` and `services/`), the job files, the env files that `copy-config` deploys, and, for a `git-checkout` step, the files of a repository (its archive at one commit) and, for a service with `versions.from: github://`, the list of its branches. Each GitHub **owner** (a user or an organisation) needs one connection.

You need the `manage_connections` permission.

## Add a connection

1. Open **Admin, GitHub**.
2. Under **Connect GitHub**, enter the **owner**, for example `example-org`. It is stored in lower case. Only one connection per owner is allowed.
3. Choose the access method.
   - **Token**: a personal access token or a fine-grained token with read access to the repositories' contents. Paste it.
   - **GitHub App**: enter the **App ID** and the **Installation ID**, and paste the app's private key (the PEM file). The key is checked at once, and a key that is not a valid RSA private key is refused.
4. Save. The secret is stored encrypted and is never shown again.

Yumdrake never pushes to a repository. Apart from the `github-workflow` step (see [below](#let-a-step-start-workflows)), it only reads from GitHub. Reading repository archives for `git-checkout` is done by the runner with the same connection, still read-only: the token needs read access to the contents of the repositories a job checks out, and a GitHub App needs **Contents: read** (and **Metadata: read**, which every app has) on them. See [Deploy a frontend](deploy-a-frontend.md#build-from-a-git-branch).

## Let a step start workflows

A `github-workflow` step starts a GitHub Actions workflow and follows its run, with the connection of the repository's owner. The connection needs **Actions: read and write** on the repository: a fine-grained token with the Actions permission set to read and write, a classic token with the `repo` scope, or a GitHub App with **Actions: read and write** (and **Contents: read** to read the workflow file). For a GitHub App the plan reads the permission from the installation; for a token it asks GitHub to start the workflow on a branch that cannot exist, which starts nothing. The plan checks it: when the connection lacks it, the plan of the run says `the GitHub connection cannot start workflows in example-org/e2e: give it Actions read and write`. The workflow must also have the `workflow_dispatch` trigger. The same connection reads the run's jobs and the logs of its steps, which needs **Actions: read** and nothing more, and the step copies those logs into the run's log in Yumdrake. See the [YAML reference](../yaml-reference.md#github-workflow).

## Set the inventory source

1. Open **Admin, Git sources**.
2. Under **Inventory source**, enter the **repository** (`owner/name`), the **branch** and the **path** of the folder that holds `accounts.yaml` and `services/` (for example `inventory`, or empty for the repository root).
3. Save. Yumdrake reads it once straight away.

The owner of that repository needs a connection first.

## Register a job

1. Put `folder:` in the job file, for example `folder: Backend` or `folder: Backend/Payments`. See the [YAML reference](../yaml-reference.md).
2. Open **Jobs** and use the add-job form: enter the repository, branch and path of the job file. There is no folder to choose; the file decides, and Yumdrake creates the folder if it does not exist.
3. Yumdrake reads the file before it stores anything. The file must be readable and declare a valid `job:` id (lower-case letters, digits and hyphens): the id is the job's name and its web address, for example `/jobs/deploy-backend`, and the name the CLI takes in `yumdrake run`. If the file cannot be read, does not parse, or has no valid `job:`, the form lists the problems and the job is not registered. Two files cannot declare the same id; the second one is refused with the id and the file that already uses it. If the id is valid but the file has other problems, the job is registered, the problems are listed on it, and it cannot run until they are fixed.

A job's folder is addressed by its path of names, for example `/jobs?folder=Backend/Payments`. If you change `job:` in the file, the job's id and web address change on the next sync.

The `manage_jobs` permission is needed to register jobs. To move a job to another folder, change `folder:` in its file; the job moves on the next sync and the change is in the audit log. Only an administrator may register a branch that is not protected on GitHub; anyone else must register a protected branch. Protection is checked when the job is registered, not at later syncs.

## How syncing works

The orchestrator reads the inventory, then each job, every `YUMDRAKE_SYNC_INTERVAL` (60 seconds by default). A failure to reach GitHub is kept as a sync error next to the last good data, which stays in use. Under **Admin, Git sources** and on **System health** you can see when each source was last checked. A person with `manage_inventory` can sync the inventory now, and `manage_jobs` can sync one job now.

An inventory commit with problems is **rejected**: the previous good inventory stays active, and the page shows the rejected commit with its problems. Check your files with `yumdrake-validate` before you push; see the [YAML reference](../yaml-reference.md).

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
| The plan check "source readable" of a `github-workflow` step fails with `cannot start workflows` | The connection has no Actions write permission on the repository. Give it **Actions: read and write**. |
| The plan check "source readable" of a `git-checkout` step fails with `no GitHub connection for owner` or `cannot read it` | The owner has no connection, or the connection cannot read that repository. Add the connection, or give the token or the App read access to the repository. |
| A service with `versions.from: github://` shows no versions | The same: the version list says `no GitHub connection is configured for owner ...` or `repository not found, or the GitHub connection cannot read it`. |
| The plan check "config source" fails | The runner could not read the env file: wrong path, the branch for the version does not exist (only environments with `config_fallback` on fall back), or the token cannot read it. |
