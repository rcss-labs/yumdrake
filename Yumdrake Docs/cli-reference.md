# CLI reference

`yumdrake` is the command line tool. It talks to the Yumdrake server and needs you to be signed in. Checking YAML offline is a separate tool, `yumdrake-validate`, described [at the end](#yumdrake-validate).

The CLI is its own Go module in `cli/`. Build it alone with `cd cli && go build -o ../bin/yumdrake ./cmd/yumdrake`, or with `make build`, which also builds the server and `yumdrake-validate` (and needs `make web-install` once). `make cli-dist` builds archives for Linux and macOS (amd64 and arm64) into `dist/`, with `checksums.txt`.

Every command takes `-h` for its help and an example.

## Configuration

The CLI keeps the server address and the token in a JSON file:

- `$XDG_CONFIG_HOME/yumdrake/config.json`, or `~/.config/yumdrake/config.json` when `XDG_CONFIG_HOME` is not set.
- It is written with mode 0600 in a directory with mode 0700. The CLI refuses to read a file that other users can read (on Windows this check does not apply). Fix it with `chmod 600`.

Environment variables win over the file:

| Variable | Meaning |
| --- | --- |
| `YUMDRAKE_SERVER` | The server address, for example `https://yumdrake.example.com`. |
| `YUMDRAKE_TOKEN` | A token. When it is set, `yumdrake logout` does not remove it. |
| `YUMDRAKE_INSECURE_HTTP` | `1` allows plain `http://` to a host other than `localhost`. The token would be sent unencrypted. |
| `NO_COLOR` | Any value turns colour off. Colour is used only on a terminal. |
| `XDG_CONFIG_HOME` | Where the config directory is. |

`--server URL` on a command wins over both.

## Options of the commands that talk to the server

| Option | Meaning |
| --- | --- |
| `--server URL` | The Yumdrake server. |
| `-o text`, `-o json` (also `--output`) | Output format. With `json`, standard output holds exactly one JSON document and progress text goes to standard error. |
| `--insecure-http` | Same as `YUMDRAKE_INSECURE_HTTP=1` for this command. |
| `-h` | Help. |

`logout` and `whoami` read the server from the saved configuration and have no `--server`. `logout` has no `-o`.

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success. For a run: it succeeded. |
| `1` | A run failed, or a check of a plan failed, or `yumdrake-validate` found problems. |
| `2` | Usage or configuration error. |
| `3` | The run partially succeeded. |
| `4` | The run was cancelled, rejected, expired or invalidated. |
| `5` | The run needs a person: approval, reconciliation, or planned and not started. |
| `6` | Not signed in, or not permitted. |
| `7` | The server was unreachable or failing. |
| `130` | Interrupted with Ctrl-C while the command was asking or waiting. |

A run that is `resolving`, `queued`, `running` or `cancelling` when a command returns counts as `0`: nothing is wrong yet.

## Signing in

### yumdrake login

```
yumdrake login [--server URL] [--no-browser] [--with-token] [--insecure-http] [-o json]
```

Signs in with a code you confirm in the browser, and saves the token. The command prints a URL (without the code) and an 8-character code on a line of its own, tries to open the browser, and waits for you to confirm. In the browser you type the code, check the address and client the page shows for the request, choose what the token may do (full access, or limited to the permissions you pick; and whether it is read-only), and then confirm. Without a choice the token is limited and can only view. Only confirm a code your own terminal is showing. Codes expire after 10 minutes.

| Option | Meaning |
| --- | --- |
| `--server URL` | The server (else `YUMDRAKE_SERVER`, else the config file). |
| `--no-browser` | Do not try to open the browser. |
| `--with-token` | Read a token from standard input instead. A token is never accepted as an argument. |

```sh
yumdrake login --server https://yumdrake.example.com
echo "$TOKEN" | yumdrake login --with-token --server https://yumdrake.example.com
```

### yumdrake logout

```
yumdrake logout
```

Revokes this machine's token on the server and removes it from the config file. If the server cannot be reached, the token is kept in the file so you can try again.

### yumdrake whoami

```
yumdrake whoami [-o json]
```

Shows who you are signed in as and what you may do. For a token it also prints a `Token:` line: `full access (acts as you)` or `limited to the permissions below, and only where you may do them too`, with `read-only` added for a read-only token. For a limited token the permissions listed are the token's own, not yours. With `-o json` the output has a `token` object with `id`, `access` (`full` or `limited`), `read_only` and `grants`; a request made with a browser session has none.

## Looking around

### yumdrake jobs list

```
yumdrake jobs list [--folder NAME] [-o json]
```

Lists the jobs: id, title, folder, number of services, which environment labels need approval, and the last run.

### yumdrake jobs show

```
yumdrake jobs show JOB [-o json]
```

Shows a job's groups and services, its steps with what they wait for (and, for a step that came from an include, the steps file it came from), and any problems in its YAML. `JOB` is the job id from the YAML (`job:`).

### yumdrake versions

```
yumdrake versions JOB --env ENV [--group GROUP | --service SERVICE] [-o json]
```

Without `--group` or `--service`: the tags every service of each group has in common, newest first. With `--service`: that service's tags with digest and push time.

```sh
yumdrake versions deploy-backend --env dev-02
```

A version that the job's [requires](yaml-reference.md#requires) rule does not allow in this environment is marked ` (not allowed: <reason>)`, with the reason of the refusal without the service name, such as `(not allowed: no run of deploy-backends in staging has deployed it)`.

### yumdrake versions running

```
yumdrake versions running [--service NAME] [--env ENV] [-o json]
```

What is deployed now: one row per service, one column per environment.

## Planning and running

The options that choose what a run deploys are the same for `plan` and `run`:

| Option | Meaning |
| --- | --- |
| `--env ENV` | The environment. Required. |
| `--set GROUP=VERSION` | Deploy the whole group at `VERSION`. Repeatable. Not allowed for a group that takes no version (the error is `group "x" takes no version: none of its steps deploys a version`). |
| `--set GROUP.SERVICE=VERSION` | Give one service of the group its own version. |
| `--only NAME[,NAME]...` | Narrow the selection to these groups or services. |
| `--input NAME=VALUE` | Answer one of the job's [inputs](yaml-reference.md#inputs). Repeatable. The first `=` splits the name from the value. A missing `=` or an input given twice is a usage error (exit `2`); an unknown name or a bad value is refused by the server, naming the input. |
| `--latest` | A group with no `--set` takes its newest common version. A group that takes no version is skipped. |

A group needs a version when one of its steps uses `copy-config` or `ecs-deploy`, or writes `{version}` in one of its fields (as the file actions of a frontend job do). A group whose steps only use `ecs-restart`, `verify`, `ecs-shutdown` or `ecs-resume`, or file actions that do not write `{version}`, is selected without `--set`, and its services show in the plan with no version change. For a service listed from S3 the version is the name of a folder of the build bucket, such as `--set site=2.1.0`.

Every name is checked against the job before anything is created, and all the problems are reported together with the valid names.

### yumdrake plan

```
yumdrake plan JOB --env ENV [--set ...] [--only ...] [--latest] [-o json]
```

Creates a planned run and prints its plan: the version changes, the config changes (key names only, never values), one line `step <name>: ...` for each file step of each service (what it copies, runs, publishes, invalidates or checks, with the accounts it uses and what the plan pinned), the AWS accounts the run changes besides its own (`Changes AWS account N (step x); it follows the environments ...`, and the reason it needs an approval), the checks, any fallback warnings and the run number. The run is **not started**; start it within an hour. Exit `0` when every check passed, `1` when one failed. With `-o json` it prints `{"run": ..., "plan": ...}`.

```sh
yumdrake plan deploy-backend --env dev-02 --set backends=1.4.2
```

### yumdrake run

```
yumdrake run JOB --env ENV [--set ...] [--only ...] [--latest]
             [--yes] [--watch] [--logs] [--wait-for-approval] [-o json]
```

Plans, prints the plan, asks "Start this run? [y/N]" (unless `--yes`), starts the run and, with `--watch`, follows it until it ends.

| Option | Meaning |
| --- | --- |
| `--yes` | Do not ask. |
| `--watch` | Follow the run. The exit code is that of its final state. |
| `--logs` | With `--watch`, print every log line. |
| `--wait-for-approval` | With `--watch`, wait for an approval instead of exiting `5`. |

A run that failed a check is not started. Without a terminal and without `--yes` the run is left planned and the exit code is `5`. If the run needs approval, the command explains who may approve it and how.

A run that the job's [requires](yaml-reference.md#requires) rule does not allow is not created, and the command prints the refusal lines as it prints selection problems: one line for each unmet entry, then one line for each service, such as `This run needs deploy-backends to have succeeded in staging first (requires):` followed by `api 1.4.2: no run of deploy-backends in staging has deployed it`. Nothing overrides the rule.

```sh
yumdrake run deploy-backend --env dev-02 --set backends=1.4.2 --yes --watch
```

### yumdrake restore

```
yumdrake restore RUN [--service NAME]... [--yes] [--watch] [--logs] [--wait-for-approval] [-o json]
```

Creates a restore run that puts the services `RUN` changed back to what they were before it, prints its plan with warnings for config that cannot be restored, asks, and starts it. Without `--service`, every service `RUN` changed is restored.

```sh
yumdrake restore 12 --service billing --yes --watch
```

## Runs

### yumdrake runs list

```
yumdrake runs list [--job JOB] [--env ENV] [--state STATE]... [--limit N] [-o json]
```

Lists runs, newest first. `--state` may be repeated and takes the states listed in [Concepts](concepts.md#runs-and-their-states). `--limit` defaults to 20.

### yumdrake runs show

```
yumdrake runs show RUN [-o json]
```

Shows a run: its state and why, its steps and services, and every failure with its full reason. A succeeded run that had failures allowed by `allow_failure` reads `succeeded (with warnings)`, shows those legs as `failed (allowed)` and lists them under `Allowed to fail:` (`runs list` says `with warnings` too). The text output does not print leg ids; `-o json` does. To get the ids of the legs that need attention:

```sh
yumdrake runs show 14 -o json | jq '.summary.failures[] | {leg_id, service, state}'
```

### yumdrake runs log

```
yumdrake runs log RUN [--step S] [--service S] [--level L] [--grep TEXT] [-o json]
```

Prints the stored log of a run, through all pages. `--level` is `info`, `ok`, `warn` or `error`. Lines the server lost are reported on standard error. Needs `view_logs`.

### yumdrake runs start

```
yumdrake runs start RUN [--watch] [--logs] [--wait-for-approval] [-o json]
```

Starts a planned run. With `--watch`, follows it as `runs watch` does.

### yumdrake runs watch

```
yumdrake runs watch RUN [--logs] [--wait-for-approval] [-o json]
```

Follows a run: one line for every change of the run and of each service, and with `--logs` every log line. It ends when the run is final and exits with the code of its state. It exits `5` when the run needs a person, unless `--wait-for-approval` keeps it waiting for an approval. If the connection drops it reconnects and carries on; after 2 minutes without a connection it exits `7`. Ctrl-C stops watching and never cancels the run.

### yumdrake runs cancel

```
yumdrake runs cancel RUN [--yes] [-o json]
```

Asks the server to cancel a run. It asks first unless `--yes`; without a terminal `--yes` is required.

### yumdrake runs rerun-failed

```
yumdrake runs rerun-failed RUN [--yes] [--watch] [--logs] [--wait-for-approval] [-o json]
```

Creates a run for the services of `RUN` that failed, were skipped or were cancelled, at the versions they had, prints its plan, asks, and starts it.

### yumdrake runs reconcile

```
yumdrake runs reconcile RUN --leg ID --outcome succeeded|failed [--yes] [-o json]
```

Tells the server what really happened to a service whose outcome was not known (a leg in state `unknown` in a run that needs reconciliation). Look at the service first, or use `check-again`. It asks unless `--yes`. Needs `restore`.

### yumdrake runs check-again

```
yumdrake runs check-again RUN --leg ID [-o json]
```

Asks the server to look again at a service whose outcome was not known. Needs `restore`.

## Triggers

### yumdrake triggers list

```
yumdrake triggers list JOB [-o json]
```

Lists the triggers the job's file declares: kind, environment, whether each is on, its owner and its last result.

### yumdrake triggers enable

```
yumdrake triggers enable JOB TRIGGER [-o json]
```

Switches a trigger on. You must be allowed to run the job in its environment and you become its owner: its runs are started as you. For a webhook trigger the address that takes requests is printed.

### yumdrake triggers disable

```
yumdrake triggers disable JOB TRIGGER [-o json]
```

Switches a trigger off. You must own it or have `manage_schedules` for it.

## Approvals

### yumdrake approvals list

```
yumdrake approvals list [-o json]
```

Lists the runs that wait for approval, who asked, when the request expires, and whether you may approve each one.

### yumdrake approvals approve

```
yumdrake approvals approve RUN [--comment TEXT] [--yes] [-o json]
```

Shows the plan of a run that waits for approval, asks, and approves exactly that plan. The server refuses with "The plan changed" if the run was planned again since you looked. Without a terminal `--yes` is required.

### yumdrake approvals reject

```
yumdrake approvals reject RUN [--comment TEXT] [-o json]
```

Rejects a run that waits for approval.

## yumdrake version

```
yumdrake version
```

Prints the version of the tool.

## Server commands

The two services have their own small command sets. They are described in [Operations](operations.md#orchestrator-and-runner-commands).

## yumdrake-validate

```
yumdrake-validate <inventory-dir> [--job <file>]...
```

A separate program, built from the Yumdrake repository with `make build` (it writes `bin/yumdrake-validate`). It uses the server's own schema code, so it is not part of the `yumdrake` CLI: `yumdrake validate` only prints a pointer here and exits `2`.

Checks `accounts.yaml`, every `.yaml` file under `services/` (in folders at any depth) and any job files, with no network and no sign-in.

- Each problem goes to standard error as `file:line: message`, sorted by file and line.
- Standard output shows `OK: 5 environments, 2 services, 1 jobs` or `FAILED: N problems`.
- Exit `0` if valid, `1` if problems were found or the directory is missing, `2` on a usage error.
- The directory may come before or after `--job`. `--job` may be repeated.
- A job that includes a steps file is read with it: the file is looked for from the folder of the job file, and a path that leaves that folder is a problem. See [Share steps between jobs](how-to/share-steps-between-jobs.md).

```sh
bin/yumdrake-validate internal/spec/testdata/valid --job internal/spec/testdata/valid/jobs/deploy-backend.yaml
```
