# Yumdrake for Hermes Agent

A [Hermes Agent](https://github.com/NousResearch/hermes-agent) plugin that lets an agent use [Yumdrake](../../../README.md) through a personal API token: look at jobs, runs, logs, approvals, the queue, schedules and freezes, and, if you allow it, start, cancel, approve, reject and re-run runs.

It uses only the Python standard library, so there is nothing to install besides the plugin itself. It needs Python 3.10 or newer, which Hermes already has.

## Install

From Hermes:

```sh
hermes plugins install rcss-labs/yumdrake/integrations/hermes/yumdrake --enable
```

Or copy the folder by hand: put `integrations/hermes/yumdrake` at `~/.hermes/plugins/yumdrake`, then add `yumdrake` to `plugins.enabled` in `~/.hermes/config.yaml`. Restart Hermes (or start a new session) afterwards.

## Give the agent its own token

Do not hand the agent your own login. Create a token just for it:

1. In Yumdrake, sign in with a browser and open the **CLI** page (the tokens page). Create a token named for the agent, for example `hermes`, with a short lifetime.
2. Leave its access **Limited** (the default) and choose:
   - **Read-only**, to let the agent look and report but never change anything. Start here. A read-only token is refused every change whatever grants it has; add `view_logs` grants if it should read logs.
   - Or, to let it act, leave **Read-only** unticked and tick a few grants: for example `view_logs` on the labels it should read logs for, `run` on one environment label such as `dev` to let it start runs, and `cancel` or `approve` only if you want it to do those.
3. Copy the token (it is shown once).

A limited token can do something only when its owner may do it **and** one of its own grants covers it. A token with no grants can only view. A full-access token acts as its owner with all of their power: do not use one for an agent unless you mean to. Do not reuse the token that `yumdrake configure` or `yumdrake login` saved on your machine unless you mean the agent to act as you; the plugin will pick that file up if nothing else is configured (see below).

Tokens expire (90 days by default). When the agent reports that the token is invalid or expired, create a new one.

## Configure

The plugin finds the server and the token in this order and uses the first it finds for each:

| | Server | Token |
| --- | --- | --- |
| 1 | the `server_url` setting | the `YUMDRAKE_TOKEN` secret (Hermes stores it in `.env`, never in `config.yaml`) |
| 2 | the `YUMDRAKE_SERVER` environment variable | the `YUMDRAKE_TOKEN` environment variable |
| 3 | the CLI's file, written by `yumdrake configure` and `yumdrake login`: `$XDG_CONFIG_HOME/yumdrake/config.json`, else `~/.config/yumdrake/config.json` | the same file |

The CLI file holds named profiles, one server and sign-in each. The plugin uses the profile named by the `profile` setting, else the `YUMDRAKE_PROFILE` environment variable, else the CLI's current profile, else the one called `default`. A profile you name that is not in the file is an error. The old single-server file (from before profiles) is still read, as one profile. A file with a version newer than the plugin knows is refused.

A token from the CLI file is used only for the server that same profile names, so it is never sent to a different server than the one you signed in to. A profile's `insecure_http` is not honoured: for plain `http://` to a remote host use `allow_insecure_http` here. The file must not be readable by other users (`chmod 600`), as the CLI also requires. With nothing found, the tools are hidden from the agent.

Settings (in `plugins.yumdrake` of the Hermes config, or through `hermes plugins config`):

| Setting | Default | Meaning |
| --- | --- | --- |
| `server_url` | empty | Address of your Yumdrake, such as `https://yumdrake.example.com`. |
| `profile` | empty | Which profile of the CLI's file to use when the server or token are not set above. Empty means `YUMDRAKE_PROFILE`, else the CLI's current profile, else `default`. |
| `token` (secret, env `YUMDRAKE_TOKEN`) | empty | The API token. |
| `allow_insecure_http` | `false` | Plain `http://` to anything but localhost is refused, because the token would travel unencrypted. Turn on only for a network you trust. `YUMDRAKE_INSECURE_HTTP=1` does the same, as for the CLI. |
| `timeout_seconds` | `30` | Time limit for each request. |
| `confirm_changes` | `true` | Send every changing tool through Hermes' human-approval prompt. If this Hermes cannot register the approval hook, the changing tools refuse to run and say so; set this to `false` to allow unconfirmed changes (the token's own limits still apply). Read tools are unaffected. |

## Tools

Read (they never change anything):

| Tool | Calls | Use it to |
| --- | --- | --- |
| `yumdrake_whoami` | `GET /api/v1/me` | See the user and whether the token is full, limited or read-only, with its grants. Call first. |
| `yumdrake_jobs` | `GET /api/v1/jobs` | List jobs; filter by name or folder. |
| `yumdrake_job` | `GET /api/v1/jobs/{id}`, `GET /api/v1/inventory`, with `environment` also `GET /api/v1/jobs/{id}/versions` | Groups, inputs, environments, steps, problems and newest versions of one job. |
| `yumdrake_runs` | `GET /api/v1/runs` | List runs by job, environment, state. |
| `yumdrake_run` | `GET /api/v1/runs/{id}`, with `include_plan` also `GET /api/v1/runs/{id}/plan` | State, steps, failures, approval; optional compact plan. |
| `yumdrake_run_log` | `GET /api/v1/runs/{id}` and `GET /api/v1/runs/{id}/log` | The newest log lines (default 200 lines, 20 KB), saying when it was cut. |
| `yumdrake_approvals` | `GET /api/v1/approvals` | Runs waiting for approval. |
| `yumdrake_queue` | `GET /api/v1/queue` | What waits to run and why. |
| `yumdrake_schedules` | `GET /api/v1/schedules` | Scheduled runs. |
| `yumdrake_freezes` | `GET /api/v1/freezes` | Active and recent freezes. |

Write (each goes through the approval prompt while `confirm_changes` is on; if Hermes cannot show that prompt, they are refused instead):

| Tool | Calls |
| --- | --- |
| `yumdrake_start_run` | The same sequence as `yumdrake run`: `GET /api/v1/jobs`, `GET /api/v1/jobs/{id}`, `POST /api/v1/jobs/{id}/runs` (planned, not started), wait with `GET /api/v1/runs/{id}`, `GET /api/v1/runs/{id}/plan`, then `POST /api/v1/runs/{id}/start`. If a plan check failed it stops and returns the plan instead of starting. `plan_only` stops before the start. |
| `yumdrake_cancel_run` | `POST /api/v1/runs/{id}/cancel` |
| `yumdrake_approve_run` | `GET /api/v1/runs/{id}/plan`, then `POST /api/v1/runs/{id}/approve` with that plan's id |
| `yumdrake_reject_run` | `POST /api/v1/runs/{id}/reject` |
| `yumdrake_rerun_failed` | `POST /api/v1/runs/{id}/rerun-failed`, then plan and start as above |

A bundled skill (`skills/yumdrake/SKILL.md`) tells the agent how to use them: check `yumdrake_whoami` first, read before writing, follow a run to its end and read the log on failure, and never retry a refused call.

### Not exposed on purpose

Nothing under `/api/v1/admin`, no secrets, no tokens, no users or groups, no job registration or changes, no restore, no schedule or freeze changes, no inventory sync. An agent that needs those should not get them through a plugin.

## Safety

- **The token is the real boundary.** Hermes' approval prompt (`confirm_changes`) is a convenience for a human in the loop; it can be switched off, and a prompt can be approved by mistake. What the agent can actually do is decided by the server from the token's grants and read-only flag. Give it the least that does the job.
- The token is read from the secret store or environment on each call and is never written to a tool result, log line or error message; any echo of it from the server is replaced with `[redacted]`.
- Requests have a timeout. Redirects are followed only on the same scheme, host and port, and only for reads, so the token is never sent to another address.
- Plain `http://` to a non-local host is refused unless you allow it.
- A refused call (403) is reported with the server's message and is not retried.

## Development

```sh
python3 -m venv /tmp/ymd-hermes && /tmp/ymd-hermes/bin/pip install pytest
/tmp/ymd-hermes/bin/python -m pytest integrations/hermes/yumdrake
```

Run it from the repository root. The tests start a fake Yumdrake server in a thread and a fake Hermes context; Hermes itself is not needed.
