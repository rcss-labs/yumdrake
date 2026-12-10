# Deploy from the CLI or a pipeline

The `yumdrake` command line tool does what the web application does: plan, approve, start, follow and restore. This page is about using it in a pipeline. Every command is in the [CLI reference](../cli-reference.md).

## Get the tool

Build it from a checkout: the CLI is its own Go module in `cli/`, so `cd cli && go build -o ../bin/yumdrake ./cmd/yumdrake` builds it alone, and `make build` (after `make web-install` once) builds it together with the server and `yumdrake-validate`. `make cli-dist` builds archives for Linux and macOS (amd64 and arm64) in `dist/`, with a `checksums.txt`.

## A token for a person

On a workstation, set up a profile and sign in with the browser:

```sh
yumdrake configure
```

It asks for the server address, then how to sign in: in the browser now, with a token you paste, or later. For a script, `yumdrake login --server https://yumdrake.example.com` does the browser sign-in directly. A **profile** is one server with its own sign-in; if you work with several Yumdrake servers, make one profile for each and choose with `--profile NAME` or `YUMDRAKE_PROFILE`, or switch with `yumdrake configure use NAME` (see [Profiles](../cli-reference.md#profiles)):

```sh
yumdrake configure --profile prod --server https://prod.example.com
yumdrake --profile prod login
yumdrake configure list
```

The browser sign-in prints a code, opens the browser, and waits until you confirm the code there. On the confirm page you choose what the token may do: **full access** (it acts as you) or **limited** to the permissions you pick, and whether it is **read-only**. Without a choice the token is limited and can only view, so choose at least `run` and `view_logs` for a token that deploys. The token is saved in the selected profile in `~/.config/yumdrake/config.json` (or under `XDG_CONFIG_HOME`) with mode 0600. A config file from before profiles is read as the profile `default`. `yumdrake whoami` shows the profile and its server, who you are, what you may do, and what the token may do.

You can also create a token in the web application, on the **CLI** page, with a name, a lifetime (default 90 days, at most 365) and the same choice of permissions. The token is shown once. You can change a token's permissions there later; the change applies to its next request. Creating, editing and revoking tokens needs a browser session: a token cannot create or widen another token. Tokens made before token permissions existed are full access until you edit them.

## A token for a pipeline

Use a **service account** rather than a person:

1. A global admin adds a user with sign-in kind `service` ([Manage users, groups and permissions](manage-users-groups-and-permissions.md)) and gives its group only the grants the pipeline needs, for example `run` and `view_logs` on label `dev`.
2. The admin mints a token for that user from the browser and puts it in the pipeline's secret store. A new token is limited: give it the same permissions (a token can do only what both the service user and the token's own permissions allow), or choose full access. A pipeline that only reads, such as one that waits for a deploy or lists versions, can get a read-only token.
3. The pipeline sets two environment variables:

```sh
export YUMDRAKE_SERVER=https://yumdrake.example.com
export YUMDRAKE_TOKEN=...   # from the secret store, never in the repository
```

`YUMDRAKE_TOKEN` wins over the config file. The token is sent only over HTTPS: plain `http://` to a host other than `localhost` is refused unless you set `YUMDRAKE_INSECURE_HTTP=1` or pass `--insecure-http`.

Tokens look like `ymd_...`, are stored on the server only as a hash, and do only what both their owner and their own permissions allow (a full-access token acts as its owner). A read-only token is refused every request that is not a read, with `403` "This token is read-only". Disabling the user revokes them. See [Rotate secrets and tokens](rotate-secrets-and-tokens.md).

## Deploy

```sh
yumdrake run deploy-backend --env dev-02 --set backends=1.4.2 --yes --watch
```

- `--set GROUP=VERSION` deploys a whole group; `--set GROUP.SERVICE=VERSION` overrides one service.
- `--only NAME,...` narrows the selection to groups or services.
- `--latest` lets a group with no `--set` take its newest common version.
- A group that deploys no version (its steps only restart, check, stop or start services) needs no `--set`; `--set` for it is an error, `--latest` skips it, and `--only` works as usual. For example `yumdrake run stop-services --env qa --only worker --yes --watch`.
- `--yes` skips the question, `--watch` follows the run, `--logs` prints every log line.

Without a terminal and without `--yes` the run is planned, not started, and the exit code is 5.

For environments that need approval, the pipeline starts the run and someone else approves it:

```sh
yumdrake run deploy-backend --env prod-01 --set backends=1.4.2 --yes --watch --wait-for-approval
```

With `--wait-for-approval` the command keeps waiting while the run waits for an approver. Without it the command exits 5 as soon as the run needs a person.

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | The run succeeded. |
| `1` | The run failed, or a check of the plan failed. |
| `2` | Usage or configuration error. |
| `3` | The run partially succeeded. |
| `4` | The run was cancelled, rejected, expired or invalidated. |
| `5` | The run needs a person: approval, reconciliation, or it is planned and not started. |
| `6` | Not signed in, or not permitted. |
| `7` | The server was unreachable or failing. |
| `130` | You pressed Ctrl-C. |

A pipeline can treat `0` as success and everything else as a failure, and branch on the others.

## JSON output

Every command takes `-o json` (or `--output json`). Standard output then holds exactly one JSON document, and the progress text goes to standard error, so you can parse it:

```sh
yumdrake plan deploy-backend --env dev-02 --set backends=1.4.2 -o json | jq '.plan.checks'
RUN=$(yumdrake plan deploy-backend --env dev-02 --set backends=1.4.2 -o json | jq -r '.run.id')
yumdrake runs start "$RUN" --watch -o json | jq -r '.state'
```

`plan` and `run` print `{"run": ..., "plan": ...}`. A run that was planned and left alone also has `"started": false`.

## A GitHub Actions example

```yaml
- name: Deploy to dev
  env:
    YUMDRAKE_SERVER: https://yumdrake.example.com
    YUMDRAKE_TOKEN: ${{ secrets.YUMDRAKE_TOKEN }}
  run: |
    yumdrake run deploy-backend --env dev-02 \
      --set "backends=${GITHUB_REF_NAME}" --yes --watch
```

The step fails when the exit code is not 0.

## Check your YAML in CI

`yumdrake-validate` works offline with no token. It is a separate program from `yumdrake`, built with `make build` into `bin/yumdrake-validate`:

```sh
yumdrake-validate ./inventory --job ./jobs/deploy-backend.yaml
```
