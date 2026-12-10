# Use Yumdrake from Hermes

[Hermes Agent](https://github.com/NousResearch/hermes-agent) can read your jobs and runs, and, if you let it, start, approve or cancel runs, through a plugin that ships in this repository. It talks to the same API as the `yumdrake` command line tool, with a token you create for it.

The plugin, its settings and its full tool list are in [the plugin's README](https://github.com/rcss-labs/yumdrake/tree/main/integrations/hermes/yumdrake#readme). This page is the part that happens in Yumdrake.

## Give the agent its own token

1. Open the **CLI** page and create a token named for the agent, with a short lifetime. Tokens are made in the browser; a token cannot make another.
2. Keep its access **Limited**. Tick **Read-only** to start: a read-only token is refused on every change, whatever permissions it has. With nothing else ticked it can read only what every signed-in user can (the basic lists of jobs, runs, approvals, the queue, schedules and freezes); to read run logs, tick `view_logs`.
3. To let the agent act, clear **Read-only** and tick only the permissions it needs: for example `run` on the `dev` label to start development runs, and `view_logs` to read their logs. Add `cancel` or `approve` only on purpose. A token can do something only when its owner may do it too, and a token with no permissions can only view.
4. Copy the token and give it to Hermes as `YUMDRAKE_TOKEN`, with the server address as the plugin's `server_url`. If you rely on the CLI's config file instead, the plugin reads the profile named by its `profile` setting, else `YUMDRAKE_PROFILE`, else the CLI's current profile, else `default`; see [Profiles](../cli-reference.md#profiles).

Do not give the agent a full-access token or the one `yumdrake configure` or `yumdrake login` saved for you unless you mean it to act with all your power. See [Rotate secrets and tokens](rotate-secrets-and-tokens.md) and [Deploy from the CLI or a pipeline](deploy-from-the-cli-or-a-pipeline.md) for how tokens work.

## What the agent can and cannot do

It can list jobs, read runs and logs, see approvals, the queue, schedules and freezes, and start, cancel, approve, reject and re-run runs. A run it starts is planned first, and the plugin does not start it when a plan check failed. A run that needs [approval](require-approvals.md) waits for a person like any other, and a [freeze](freeze-an-environment.md) keeps it queued.

It cannot reach the admin API, secrets, tokens, users, groups, job registration or restore. When the token lacks a permission, Yumdrake answers 403 with a reason, and the agent is told not to retry.

By default Hermes asks a person before every change. The token's permissions are the real limit; the prompt is not.
