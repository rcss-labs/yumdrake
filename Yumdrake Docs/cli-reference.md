# CLI reference

`yumdrake` is the command line tool. It talks to the Yumdrake server and needs you to be signed in. Checking YAML offline is a separate tool, `yumdrake-validate`, described [at the end](#yumdrake-validate).

The CLI is its own Go module in `cli/`. Build it alone with `cd cli && go build -o ../bin/yumdrake ./cmd/yumdrake`, or with `make build`, which also builds the server and `yumdrake-validate` (and needs `make web-install` once). `make cli-dist` builds archives for Linux and macOS (amd64 and arm64) into `dist/`, with `checksums.txt`.

Every command takes `-h` for its help and an example. `yumdrake --profile NAME COMMAND` runs a command with one of your [profiles](#profiles).

## Configuration

The CLI keeps its settings in a JSON file:

- `$XDG_CONFIG_HOME/yumdrake/config.json`, or `~/.config/yumdrake/config.json` when `XDG_CONFIG_HOME` is not set.
- It is written with mode 0600 in a directory with mode 0700. The CLI refuses to read a file that other users can read (on Windows this check does not apply). Fix it with `chmod 600`.

### Profiles

A profile is one Yumdrake server with its own sign-in. Use profiles when you work with more than one Yumdrake, for example `dev` and `prod`. A profile name has lowercase letters, digits, `-` and `_`, starts with a letter or digit, and has at most 32 characters.

The profile a command uses is, in order:

1. `--profile NAME`, before the command word (`yumdrake --profile prod runs list`) or among the command's own flags (`yumdrake runs list --profile prod`). Every command that has flags takes it in both places.
2. The environment variable `YUMDRAKE_PROFILE`.
3. The current profile, which `yumdrake configure use NAME` sets.
4. The profile named `default`.

Naming a profile that does not exist is a usage error (exit `2`) that lists the profiles there are. `configure` and `login --server` create the profile instead. With no profile at all, commands that need a server say to run `yumdrake configure`.

### The file

```json
{
  "version": 2,
  "current_profile": "default",
  "profiles": {
    "default": {
      "server": "https://yumdrake.example.com",
      "token": "ymd_...",
      "token_id": 12,
      "insecure_http": false
    }
  }
}
```

`token_id` is the server's number for the token, known when the token came from the browser sign-in; `logout` and `configure remove` use the token itself to revoke it, so a pasted token works too. `insecure_http` is set by `configure --insecure-http`.

Before profiles the file held one `server`, one `token` and one `token_id` at the top level. The CLI still reads such a file, as a single profile named `default`, and rewrites it as version 2 the next time it saves anything. A file with a version this CLI does not know is refused with a message; update the CLI.

### Environment

Environment variables win over the selected profile:

| Variable | Meaning |
| --- | --- |
| `YUMDRAKE_PROFILE` | The profile to use, unless `--profile` is given. |
| `YUMDRAKE_SERVER` | The server address, for example `https://yumdrake.example.com`. |
| `YUMDRAKE_TOKEN` | A token. When it is set, `yumdrake logout` does not remove it. |
| `YUMDRAKE_INSECURE_HTTP` | `1` allows plain `http://` to a host other than `localhost`. The token would be sent unencrypted. |
| `NO_COLOR` | Any value turns colour off. Colour is used only on a terminal. |
| `XDG_CONFIG_HOME` | Where the config directory is. |

`--server URL` on a command wins over both. So for one request the server is `--server`, else `YUMDRAKE_SERVER`, else the profile's; the token is `YUMDRAKE_TOKEN`, else the profile's. A pipeline can therefore set `YUMDRAKE_SERVER` and `YUMDRAKE_TOKEN` and need no file at all.

## Options of the commands that talk to the server

| Option | Meaning |
| --- | --- |
| `--server URL` | The Yumdrake server. |
| `--profile NAME` | The profile to use (see [Profiles](#profiles)). It may also come before the command word. |
| `-o text`, `-o json` (also `--output`) | Output format. With `json`, standard output holds exactly one JSON document and progress text goes to standard error. |
| `--insecure-http` | Same as `YUMDRAKE_INSECURE_HTTP=1` for this command. |
| `-h` | Help. |

`logout` and `whoami` read the server from the selected profile and have no `--server`. `logout` has no `-o`.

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

### yumdrake configure

```
yumdrake configure [--profile NAME] [--server URL] [--with-token] [--use] [--insecure-http]
yumdrake configure list [-o json]
yumdrake configure use NAME
yumdrake configure remove NAME [--yes]
```

Sets up a profile, creating it if it does not exist. Without `--profile` it works on the profile a command would use now (`default` on a new machine).

**In a terminal** it asks questions:

1. The server URL, with the profile's current one as the default. It must be `https://`, or `http://` to localhost (see `--insecure-http`); a URL that breaks a rule is asked for again.
2. How to sign in: `1) in the browser now` (the same sign-in as `yumdrake login`), `2) paste a CLI token`, or `3) later`, which saves only the URL. A pasted token is checked with the server (`GET /api/v1/me`) before it is saved; a token the server refuses is not saved. The token is read without echo where `stty` is available (Linux, macOS); where it is not, such as on Windows, you are told that the token will be visible as you type.
3. When there is more than one profile and this one is not current: "Make NAME the current profile?". The first profile becomes current without asking.

It ends with one line saying what was saved and what to run next.

**With flags** it asks nothing. `--server`, `--with-token` or `--use` turns the questions off; with none of them and no terminal on standard input it is a usage error that names the flags to pass.

| Option | Meaning |
| --- | --- |
| `--profile NAME` | The profile to set up. |
| `--server URL` | The server. Without it the profile's own server is kept; a profile with none is a usage error. |
| `--with-token` | Read a token from standard input (never from an argument), check it with the server and save it. Without it only the URL is saved, and you sign in with `yumdrake login`. |
| `--use` | Make this profile the current one. |
| `--insecure-http` | Allow plain `http://` to a host other than `localhost`, and remember that in the profile. |

If a profile's server changes, its saved token is removed: it belongs to the old server and is never sent to the new one (it is not revoked there; do that on the CLI page).

```sh
yumdrake configure
echo "$TOKEN" | yumdrake configure --profile prod --server https://yumdrake.example.com --with-token --use
```

`yumdrake configure list` prints the profiles: a `*` marks the current one, then the name, the server and whether you are signed in (`yes` or `no`). It never shows a token. With `-o json` it prints an array of `{"name", "server", "signed_in", "current"}`.

`yumdrake configure use NAME` makes `NAME` the current profile. (If `YUMDRAKE_PROFILE` is set it still wins, and the command says so.)

`yumdrake configure remove NAME` asks to confirm, revokes the profile's token on the server and deletes the profile. If the revoke fails it prints a warning and the profile is removed anyway; revoke the token on the CLI page. `--yes` skips the question and is required without a terminal. If the profile was current, `default` becomes current if there is one, else the first profile by name.

### yumdrake login

```
yumdrake login [--server URL] [--no-browser] [--with-token] [--insecure-http] [-o json]
```

Signs in the selected profile with a code you confirm in the browser, and saves the token in it. The command prints a URL (without the code) and an 8-character code on a line of its own, tries to open the browser, and waits for you to confirm. In the browser you type the code, check the address and client the page shows for the request, choose what the token may do (full access, or limited to the permissions you pick; and whether it is read-only), and then confirm. Without a choice the token is limited and can only view. Only confirm a code your own terminal is showing. Codes expire after 10 minutes.

| Option | Meaning |
| --- | --- |
| `--server URL` | The server (else `YUMDRAKE_SERVER`, else the profile's). With a profile that does not exist yet, this creates it. |
| `--no-browser` | Do not try to open the browser. |
| `--with-token` | Read a token from standard input instead. A token is never accepted as an argument. |

```sh
yumdrake login --server https://yumdrake.example.com
yumdrake login --profile prod --server https://prod.example.com
echo "$TOKEN" | yumdrake login --with-token --server https://yumdrake.example.com
```

### yumdrake logout

```
yumdrake logout
```

Revokes the selected profile's token on the server and removes it from the config file. The profile and its server stay. If the server cannot be reached, the token is kept in the file so you can try again.

### yumdrake whoami

```
yumdrake whoami [-o json]
```

Shows the profile and its server, who you are signed in as and what you may do. For a token it also prints a `Token:` line: `full access (acts as you)` or `limited to the permissions below, and only where you may do them too`, with `read-only` added for a read-only token. For a limited token the permissions listed are the token's own, not yours. With `-o json` the output has `profile` and `server` fields, and a `token` object with `id`, `access` (`full` or `limited`), `read_only` and `grants`; a request made with a browser session has none.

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
| `--config-branch BRANCH` | Read the env files from `BRANCH` of the config repository, in every selected group that takes a version. Without it the branch is named like the version. |
| `--config-branch GROUP=BRANCH` | The same for one group. Repeatable. Any value with an `=` is read as `GROUP=BRANCH`, and a group the job does not have is refused with the list of its groups (a branch with an `=` in it is given as `GROUP=BRANCH`). Two different bare branches are refused. The branch is checked locally against git's branch-name rules before anything is sent. A chosen branch that does not exist fails the plan; it never falls back to `dev`. |

A group needs a version when one of its steps uses `copy-config` or `ecs-deploy`, or writes `{version}` in one of its fields (as the file actions of a frontend job do). A group whose steps only use `ecs-restart`, `verify`, `ecs-shutdown` or `ecs-resume`, or file actions that do not write `{version}`, is selected without `--set`, and its services show in the plan with no version change. For a service listed from S3 the version is the name of a folder of the build bucket, such as `--set site=2.1.0`.

Every name is checked against the job before anything is created, and all the problems are reported together with the valid names.

### yumdrake plan

```
yumdrake plan JOB --env ENV [--set ...] [--only ...] [--latest] [--config-branch ...] [-o json]
```

Creates a planned run and prints its plan: the version changes, the config changes (key names only, never values), one line `step <name>: ...` for each file step of each service (what it copies, runs, publishes, invalidates or checks, with the accounts it uses and what the plan pinned), the AWS accounts the run changes besides its own (`Changes AWS account N (step x); it follows the environments ...`, and the reason it needs an approval), the checks, any fallback warnings and the run number. Each env file shows its branch and the start of its commit, and `(chosen)` when you chose the branch with `--config-branch`. The run is **not started**; start it within an hour. Exit `0` when every check passed, `1` when one failed. With `-o json` it prints `{"run": ..., "plan": ...}`.

```sh
yumdrake plan deploy-backend --env dev-02 --set backends=1.4.2
```

### yumdrake run

```
yumdrake run JOB --env ENV [--set ...] [--only ...] [--latest] [--config-branch ...]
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

The CLI has no assistant command; the [assistant](api-reference.md#the-assistant) is used in the web only. A run that a person started by confirming an assistant card is shown with `via assistant`: in the `VIA` column of `runs list`, and on the `Started by` line of `runs show`.

## Investigating a run

### yumdrake investigate run

```
yumdrake investigate run RUN [--print] [--dir DIR] [-o json]
```

Hands a run to [Claude Code](https://claude.com/claude-code). `RUN` is a run number or the address of a run page (`https://yumdrake.example.com/runs/4812`; the server used is still the one of your profile). The server's account of the run (summary, steps with their errors, the last 200 lines of each failed step's log, the plan, the job definition and the services involved) is written as files (`run.md`, `steps.md`, `failed-step-log.txt`, `plan.txt`, `job.yaml`, `services.md`, plus `prompt.md`) into a new private folder, and `claude` is started in the current directory, so your repository is in reach, with a prompt that lists the files by their full path and asks for the root cause and a fix. The prompt tells Claude Code not to change infrastructure.

You see what you may see in the web application: logs need `view_logs`, the job definition and services need `view_inventory`, and the data policy of the environment's label applies (`send: none` gives states only; `redact` masks hosts, addresses, accounts and emails and removes credentials). The exit code is that of `claude`.

- `--print` writes the files and prints the prompt; it does not start Claude Code.
- `--dir DIR` makes the folder inside `DIR` instead of the system's temp folder.
- If `claude` is not on `PATH`, the prompt, the folder and the command that starts it (`claude "$(cat FOLDER/prompt.md)"`) are printed.

The files stay in the folder; delete it when you are done. Without the CLI, the run page's **Investigate in Claude Code** button copies the same facts as one prompt to paste.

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
