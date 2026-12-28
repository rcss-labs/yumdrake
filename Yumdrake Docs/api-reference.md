# API reference

The orchestrator serves a JSON API under `/api/v1`, plus two SAML endpoints under `/saml`. The web application and the CLI use nothing else. Request and response bodies are JSON, with `snake_case` field names and RFC 3339 times in UTC.

## Conventions

### Signing in

Every route except the ones marked "open" needs a signed-in user, either:

- a **session cookie** (`yumdrake_session`, `Secure`, `HttpOnly`, `SameSite=Lax`) from `POST /api/v1/auth/login`, or from SAML sign-in. A session is idle-limited to 8 hours and lives at most 24 hours; or
- a **token**: `Authorization: Bearer ymd_...`. See [Deploy from the CLI or a pipeline](how-to/deploy-from-the-cli-or-a-pipeline.md).

Without either, the answer is `401`. A request that carries a session cookie and changes state (any method except `GET`, `HEAD` and `OPTIONS`) must come from the public URL: its `Origin` header must equal `YUMDRAKE_PUBLIC_URL` in scheme and host, or, with no `Origin`, `Sec-Fetch-Site` must be `same-origin`. A script that signs in with a password must send that `Origin`. Requests with a bearer token do not need it.

### Permissions

Every route names a permission. `view` is held by everyone signed in. For run routes the table names the action (`run`, `cancel`, `approve` or `restore`), and that permission is checked against the run's label, environment and folder; a failure is `403`. Global admins pass every check. See [Manage users, groups and permissions](how-to/manage-users-groups-and-permissions.md).

### Errors

Every error looks like this:

```json
{"error": {"code": "forbidden", "message": "you do not have permission to do this"}}
```

| Status | `code` | Meaning |
| --- | --- | --- |
| 400 | `invalid` | The request is malformed or a value is not allowed. The message says which. |
| 401 | `unauthorized` | No or bad credentials. For a SAML user's token that is too old: "Sign in again with SSO: yumdrake login". |
| 403 | `forbidden` | Not permitted, or a cross-origin request refused. |
| 404 | `not_found` | Unknown route or resource. |
| 409 | `conflict` | The request clashes with the current state: a duplicate, a run in the wrong state, a changed plan, the last admin. |
| 413 | `invalid` | The body is larger than 1 MB. |
| 422 | `invalid` | The request is understood but cannot be carried out. For a selection that cannot be planned the body also has `error.problems`, a list of `{file, line, message}`. |
| 429 | `too_many_requests` | Too many sign-in attempts or confirmations, too many open event streams, or too many open runs (see below). `Retry-After`, where sent, says how many seconds to wait; the open-runs refusal has none. |
| 500 | `internal` | A failure on the server. The detail is in the orchestrator's log. |
| 503 | `unavailable` | A dependency such as Valkey or AWS is not available. |

Request bodies are limited to 1 MB, must be exactly one JSON object, and unknown fields are rejected. Paths, query strings and text fields that contain control characters are refused with `400`.

No response contains a token, a private key, a password or ciphertext, except the one-time `plaintext` of a new token.

## Sign-in

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/auth/methods` | open | Which sign-in methods are on: `{"password": true, "saml": false}`. |
| `POST /api/v1/auth/login` | open | Password sign-in. |
| `POST /api/v1/auth/logout` | `view` | Ends the session, or revokes the calling token (and only that one). `204`. |
| `GET /api/v1/me` | `view` | The signed-in user. |
| `POST /api/v1/me/password` | `view` | Changes your own password. Session only. `204`. |
| `POST /api/v1/auth/password-reset` | open | Sets a password from a one-time reset link. `204`. |
| `GET /api/v1/auth/saml/start` | open | Starts SAML sign-in and redirects to the identity provider. Optional `next` is a same-site path. |
| `GET /saml/metadata` | open | The service-provider metadata XML. |
| `POST /saml/acs` | open | Receives the identity provider's response. |
| `POST /api/v1/cli/login` | open | Starts a device sign-in for the CLI. |
| `POST /api/v1/cli/login/token` | open | The CLI polls for the token. |
| `GET /api/v1/cli/login/request` | `view` | Shows who started the sign-in behind a code (`?user_code=`). Session only; counts against the confirm limit; does not use the code up. |
| `POST /api/v1/cli/login/confirm` | `view` | A signed-in browser user confirms a code, and chooses what the CLI's token may do. Session only. |

The open routes that need no sign-in should be rate limited at your proxy.

### POST /api/v1/auth/login

Request: `{"email": "admin@example.com", "password": "..."}`. Email is matched ignoring case and spaces. Only `local` and `service` users can use a password.

Response `200`: the user, as for `GET /api/v1/me`, and the cookie. Errors: `401` "invalid email or password" (the same for an unknown email, a wrong password and a disabled user); `429` after 5 failed attempts for one email within 15 minutes, with `Retry-After`; `503` when Valkey is unavailable or too many password checks are running at once.

### GET /api/v1/me

```json
{"id": 1, "email": "admin@example.com", "name": "Admin", "source": "local", "admin": true,
 "grants": [{"action": "run", "label": "dev", "environment": "", "folder_id": 0}]}
```

`source` is `local`, `service` or `saml`. The web application shows the change password form only to `local` users.

Called with a token, the answer also has the token's own permissions:

```json
{"token": {"id": 7, "access": "limited", "read_only": false,
           "grants": [{"action": "run", "label": "dev", "environment": "", "folder_id": 0}]}}
```

`access` is `full` or `limited`; `grants` is empty for a full token. `admin` is `false` for a limited token, even when its owner is an administrator, and `grants` at the top level stays the owner's. With a session there is no `token` field.

### POST /api/v1/me/password

Request: `{"current_password": "...", "new_password": "..."}`. Session only: a token gets `403` "password change needs a browser session". Only `local` users can change a password.

The new password must be at least 12 characters, at most 1024, and different from the current one. Success is `204`. It ends every other session of the user and clears their failed sign-in counters; the session that made the change stays signed in. Tokens are kept. A pending reset link for the user is voided.

Errors, all with code `invalid` unless stated:

- `400` "the current password is wrong". This is never `401`, so the web application does not sign the user out.
- `400` "current_password and new_password are required and at most 1024 characters".
- `400` "the new password must differ from the current one".
- `400` "password must be at least 12 characters" for a weak new password.
- `400` "your password is managed by your identity provider" for a `saml` user, and "password change is for local users only" for a `service` account.
- `429` when the sign-in limits for the wrong password are reached, with `Retry-After`.
- `503` "Sign-in is temporarily unavailable" when Valkey is down (nothing changes) or too many password checks run at once (`Retry-After: 1`).

### POST /api/v1/auth/password-reset

Open: no sign-in needed, but a browser request must pass the same origin check as any other write. Request: `{"token": "...", "new_password": "..."}`. Success is `204`. It does not sign the user in.

The token is single use. A successful redeem ends every session of the user and clears their failed sign-in counters. Redeeming is limited per client address to 20 attempts per 15 minutes. These attempts do not count against sign-in, so guessing a token never locks anyone out of signing in.

Errors:

- `400` "this reset link is invalid, used or expired" for every bad link: malformed, unknown, used, expired, belonging to a user who is now disabled or not `local`, or made by someone who is now disabled or no longer a global admin (a link made on the command line has no such check). A bad link is never told apart from another. Such a link is not used up.
- `400` "new_password is required and at most 1024 characters".
- `400` "password must be at least 12 characters" for a weak password. The link is not used up.
- `403` "cross-origin request refused".
- `429` "too many attempts; try again later", with `Retry-After`.
- `503` "Sign-in is temporarily unavailable" when Valkey is down or no hashing slot is free (`Retry-After: 1`).

### POST /api/v1/admin/users/{id}/password-reset

No body. Needs a global admin and a browser session: a token gets `403` "creating a reset link needs a browser session", and a caller who holds `manage_access` but is not a global admin gets `403` "only an administrator may change administrator access" (audited as `user.password_reset_refused`). Success is `201`, with `Cache-Control: no-store`:

```json
{"link": "https://yumdrake.example.com/reset-password#...", "expires_at": "2026-11-30T09:00:00Z"}
```

The link is `<public URL>/reset-password#<token>`. The token is in the fragment, so it is not sent to the server when the page is opened. It works once, for 24 hours. A new link replaces the one before it. The link is shown once; it is never stored in readable form.

Errors:

- `403` "creating a reset link needs a browser session" for a token.
- `403` "use the change password form on your profile for your own password" for your own account.
- `403` "only an administrator may change administrator access" when a non-admin caller targets a user in an administrator group.
- `403` "you may only manage grants for an action and scope you hold yourself" when the user is in a group wider than the caller's own.
- `404` "user not found".
- `422` "this user signs in through the identity provider; their password is managed there" for a `saml` user.
- `422` "only local users can be given a reset link" for a `service` account.
- `422` "this user is disabled".

Each refusal of a permitted action is audited as `user.password_reset_refused`.

### Device sign-in

`POST /api/v1/cli/login` returns `{"device_code", "user_code", "verify_url", "interval", "expires_in"}`. `verify_url` is `<public URL>/cli/confirm` and carries no code; the terminal prints `user_code`, which is 8 letters and digits. Both codes expire after 600 seconds. The server remembers the address (read as described under trusted proxies), the user agent (at most 200 characters) and the start time of the request.

A signed-in browser user first looks up who is asking with `GET /api/v1/cli/login/request?user_code=ABCD-EFGH`: `{"requested_from": "203.0.113.7", "user_agent": "yumdrake/1.2", "started_seconds_ago": 42}` (`requested_from` and `user_agent` are empty strings when unknown; an unknown code is `404`). It is session only and does not use the code up.

The same user then confirms with `POST /api/v1/cli/login/confirm` and `{"user_code": "ABCD-EFGH"}` (any letter case; spaces and hyphens are ignored). The body may also have `access`, `read_only` and `grants`, which describe the token the CLI will receive; they mean what they mean for `POST /api/v1/tokens` below, with the same defaults (a limited token with no grants, so it can only view). They are kept in the pending sign-in and applied when the token is issued. `204`. The audit entry `cli_login.confirm` records the requester's address and user agent and the permissions chosen. Lookups and confirms together are limited to 10 attempts per 10 minutes per session; more are `429`.

The CLI polls `POST /api/v1/cli/login/token` with `{"device_code": "..."}`, no faster than every `interval` seconds (`429` otherwise). While waiting: `{"status": "pending", "interval": 5}`. When confirmed, once: `{"status": "complete", "token": "ymd_...", "token_id": 7, "expires_at": "..."}`. An unknown or expired code is `400` with `error.code` `expired_token`.

## Tokens

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/tokens` | `view` | Your own tokens: `{"tokens": [{"id", "name", "created_at", "last_used_at", "expires_at", "access", "read_only", "grants"}]}`. Revoked tokens are not listed. |
| `POST /api/v1/tokens` | `view`, session only | Creates a token. |
| `PATCH /api/v1/tokens/{id}` | `view`, session only | Replaces what one of your tokens may do. `200` with the token. |
| `DELETE /api/v1/tokens/{id}` | `view` | Revokes one of your tokens. `204`. |
| `POST /api/v1/admin/users/{id}/tokens` | Global admin, session only | Mints a token for a `service` user. |
| `PATCH /api/v1/admin/tokens/{id}` | Global admin, session only | Replaces what the token of a `service` user may do. |
| `GET /api/v1/admin/tokens` | `manage_access`, session only | Every token of every user that is not revoked, newest first: `{"tokens": [{"id", "name", "created_at", "last_used_at", "expires_at", "access", "read_only", "grants", "expired", "owner": {"id", "name", "email", "source"}}]}`. `source` is `local`, `service` or `saml`; `expired` is true for a token past its expiry that nobody revoked. `[]` when there are none. |
| `DELETE /api/v1/admin/tokens/{id}` | `manage_access`, session only | Revokes any user's token. `204`; `404` for an unknown or already revoked token; `403` for a caller who is not a global admin when the owner is in an admin group or in a group holding more than the caller does. Audited as `token.revoke` with `{"owner_id", "by_admin": true}`. |

`POST /api/v1/tokens` takes `{"name": "ci", "ttl_days": 90}`. The name is required and at most 100 characters. `ttl_days` is 0 (the default, 90 days) to 365. `201`, with the token fields and `"plaintext": "ymd_..."`, which is shown only here. A request made with a token answers `403` "Sign in with your browser to manage tokens". A token may revoke only itself.

Every token in an answer has `access`, `read_only` and `grants`:

- `access` is `full` (the token acts as its owner) or `limited` (it may do something only when its owner may too and one of its `grants` covers it).
- `read_only` is true when the token is refused every request that is not `GET` or `HEAD` (`403` "This token is read-only"), except the token revoking itself: `POST /api/v1/auth/logout` and `DELETE /api/v1/tokens/{its own id}`.
- `grants` is always an array, empty for a full token. Each is `{"action", "label", "environment", "folder_id"}`, as in `GET /api/v1/admin/grants`: an empty `label` or `environment` and a `folder_id` of 0 mean "any", and a grant on a folder covers the folders inside it.

`POST /api/v1/tokens` and `POST /api/v1/admin/users/{id}/tokens` also take `access` (`"full"` or `"limited"`, default `"limited"`), `read_only` (default false) and `grants` (default `[]`). `grants` with `"access": "full"` is `400`. The same rules apply as for a group's grants: the action must be a known action other than `view` (everyone has it), a grant has a label or an environment (not both), `manage_jobs`, `manage_connections`, `manage_access`, `manage_secrets`, `view_audit`, `view_inventory`, `manage_inventory` and `view_secrets` cannot be limited to a label, environment or folder, `freeze` and `lift_freeze` cannot be limited to a folder, and the folder must exist. Repeated grants are stored once, and there are at most 100. A violation is `400`. The owner is not asked to hold the grants now: a grant the owner lacks does nothing until the owner holds it. Existing tokens made before this was introduced are `full`.

`PATCH /api/v1/tokens/{id}` takes `{"access", "read_only", "grants"}`, all three required, and replaces the token's permissions. It answers `404` for a token that is not yours, unknown or revoked, and `403` to a request made with a token. The very next request made with the token is judged by the new permissions. It is audited as `token.update` with the permissions before and after.

`PATCH /api/v1/admin/tokens/{id}` has the same body and answer, for the token of any `service` user; it needs a global admin and a browser session, and answers `422` for a token whose owner is not a service account.

`POST /api/v1/admin/users/{id}/tokens` has the same body and answer. It needs a global admin (`manage_access` alone is not enough) and a browser session. It answers `422` unless the user is an enabled `service` user. It is audited with the token's id and name, never its value.

The two `/api/v1/admin/tokens` routes answer `403` "Sign in with your browser to manage tokens" to a request made with a token, so a token can never list or revoke other people's tokens.

## Inventory, folders and jobs

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/inventory` | `view` | The active inventory and the state of its sync. With `view_inventory` (or `manage_inventory`) the full answer. Without it a reduced answer, so the pages that offer environments and accounts keep working: only `commit`, `environments` and `accounts` are filled. Dropped, and sent empty so the shape does not change: `services` (`[]`, so no service blocks, variables, file names or YAML), `source` (`""`, the text of `accounts.yaml`), `activated_at`, `checked_at` and `sync_error_at` (`null`), `sync_error` (`""`) and `rejected` (`null`). |
| `GET /api/v1/inventory/services/{name}` | `view_inventory` | One parsed service, with the commit it came from. |
| `POST /api/v1/inventory/sync` | `manage_inventory` | Reads the inventory now. Answers like `GET /api/v1/inventory`. |
| `GET /api/v1/admin/inventory-source` | `manage_connections` | `{"repo", "branch", "path"}`; empty strings when unset. |
| `PUT /api/v1/admin/inventory-source` | `manage_connections` | Sets the source and reads it once. Body as above; `repo` is `owner/name`, `branch` is required. |
| `GET /api/v1/folders` | `view` | `{"folders": [{"id", "name", "parent_id", "path", "job_count_total"}]}`. `parent_id` is null for a top-level folder; `path` is the names from the top-level folder down to this one, for example `["Backend", "Payments"]`; `job_count_total` counts the jobs in the folder and in every folder below it (0 for an empty folder). Folders are made from the `folder:` of job files (when a job is registered, or when a move is accepted, see `POST /api/v1/jobs/{id}/sync`), so there is no route to create, move or delete one. |
| `GET /api/v1/jobs` | `view` | `{"jobs": [...]}`, one summary per registered job source. |
| `POST /api/v1/jobs` | `manage_jobs` | Registers a job file and reads it once. `201` with the job detail. `422` with the file's problems when the file has no valid job id. Each refusal (`400`, `403`, `409` or `422`) is audited as `job.register_refused` once the request body has been read; a body that cannot be read is not audited. The entry holds the repository, branch, path, the status, the message the caller got and, when the file was read, the job id. |
| `GET /api/v1/jobs/{id}` | `view` | The job detail. `{id}` is the job's own id (the `job:` line of its file); a number is also accepted, see below. |
| `PUT /api/v1/jobs/{id}` | `manage_jobs` on the job's folder | Points the job at another file. Body as for `POST /api/v1/jobs`. Answers like `sync`. See below. |
| `DELETE /api/v1/jobs/{id}` | `manage_jobs` on the job's folder | Deletes the job with its schedules, its triggers and every run of it. `204`. `409` while a run of the job has not ended. See below. |
| `POST /api/v1/jobs/{id}/sync` | `manage_jobs` | Reads that job now and answers like the job detail. It is also how a folder move is accepted, see below. |
| `GET /api/v1/jobs/{id}/versions` | `view` | The image versions each service can be deployed at. |
| `GET /api/v1/jobs/{id}/config-branches` | `run` on the target | For each group with env files, the branches of the config repositories they are read from. See below. |
| `GET /api/v1/services/{name}` | `view` | A service page: what runs where, recent deployments and config changes. Without `view_inventory` the `service` part keeps its name, file and version rule but has no `environments` blocks and an empty `source`. Each entry of `environments` that has a restore source (`restore_from_run_id`) also has `restore_refusal`: the text of the 403 a restore of this service from that run would meet for you because of the cross-account rule, `""` when the rule lets you. |
| `GET /api/v1/services/{name}/live/health` | `view` | Reads AWS now (nothing cached). Query `environment` (required; `400` without it, `404` for an unknown service or one that has no block in that environment). Answers `service`, `environment`, `label`, `ecs` (status, desired, running, pending, `deployments` with `rollout_state` and `rollout_state_reason`, `circuit_breaker`, `rolled_back`, the last 20 `events`) and `lambda` (one entry per function: state, last update status and reason, runtime, version, `aliases`, and the last hour's `metrics`). A part that could not be read has an AWS error code in its `error` field (for example `AccessDeniedException`, `NotConnected`) and the rest is still returned. `503` when live checks are not available. |
| `GET /api/v1/services/{name}/live/stopped-tasks` | `view` | The last 10 stopped tasks of the service's ECS service: stop code and reason, and each container's exit code. Query `environment` (required). |
| `GET /api/v1/services/{name}/live/logs` | `view` and `view_logs` on the environment | The newest log lines of the service in one environment, oldest first. Query `environment` (required), `minutes` (1 to 60, default 15), `limit` (1 to 100, default 50), `errors_only` (`true` or `false`) and `q` (text the line must contain, at most 200 characters); anything else is `400`. The groups are the `logs` block of the service's inventory entry, else the `awslogs` groups of the service's current task definition, else `/aws/lambda/<function>`. Lines are cut to 500 characters and the answer to 24,000 bytes; `truncated` says lines were left out, and `window_not_reached` that the page limit ended the read before the end of the window (narrow `minutes` or add `q`). |
| `GET /api/v1/versions/running` | `view` | The version of every service in every environment. |

`GET /api/v1/inventory`:

```json
{"commit": "9f2c...", "activated_at": "2026-11-28T10:00:00Z", "checked_at": "2026-11-28T10:05:00Z",
 "sync_error": "", "sync_error_at": null,
 "rejected": {"commit": "a1b2...", "problems": [{"file": "services/orders.yaml", "line": 7, "message": "..."}]},
 "environments": [{"name": "dev-02", "label": "dev", "aws_account": "222222222222", "config_fallback": true},
  {"name": "prod-01", "label": "prod", "aws_account": "333333333333", "config_fallback": false}],
 "accounts": [{"aws_account": "222222222222", "name": "dev-account", "environments": ["dev-02"]},
  {"aws_account": "333333333333", "name": null, "environments": ["prod-01"]}],
 "services": [{"name": "orders", "environments": ["dev-02", "prod-01"], "file": "services/orders.yaml",
  "blocks": {"dev-02": {"ecs_service": "cluster/orders", "ecr_repository": "222222222222.dkr.ecr.eu-central-1.amazonaws.com/orders", "env_files": [], "tomls": [], "line": 10},
   "prod-01": {"ecs_service": "cluster/orders", "ecr_repository": "333333333333.dkr.ecr.eu-central-1.amazonaws.com/orders", "env_files": [], "tomls": [], "line": 16}},
  "source": "apiVersion: yumdrake/v1\n..."}],
 "source": "accounts:\n  - aws_account: ..."}
```

`rejected` is null unless a newer commit was refused. `environments` is the flat list of every environment; `accounts` groups the same environments by the AWS account that owns them in `accounts.yaml`, accounts in order of first appearance and environments in file order. `name` is the name the account is connected under in Admin, and null when it is not connected. `accounts` is `[]` while no inventory is active. `source` is the text of `accounts.yaml` at the active commit, and `""` when no inventory is active or the snapshot holds no text for it. Each entry of `services` lists the service's `environments` (in the order of `environments` above), its `file`, a `blocks` map from each of those environments to its block (`ecs_service`, `ecr_repository`, `env_files`, `tomls`, `line`; lists are `[]`, never null), and `source`, the text of the service file at the active commit (`""` when the snapshot holds none).

`POST /api/v1/jobs` takes `{"repo": "example-org/deploy-config", "branch": "main", "path": "jobs/deploy-backend.yaml"}`; `path` is required. A `folder_id` is refused (`400`): the job's folder is read from `folder:` in its file when the job is registered, created if it does not exist (audit entry `folder.create`, with the registering person as the actor), and pinned from then on: the automatic sync never moves the job. Registering needs `manage_jobs` on the folder the file names (on the deepest existing folder above it when it does not exist yet), else `403`; a file with no usable folder is registered without a folder, and the automatic sync never places it: it only records the folder the file later names as `pending_folder`, and a person with an unscoped `manage_jobs` grant who also may manage jobs in that folder places it by pressing Re-read (`POST /api/v1/jobs/{id}/sync`). `409` if that file is already registered, or if another registered file already declares the same job id. A job needs an id of its own, so the file is read before anything is stored: when it cannot be read to a valid `job:` id (the file or branch is not found, the YAML does not parse, `job:` is missing or invalid, or is made of digits only) the answer is `422` with `error.problems`, the file's problems as `{"file", "line", "message"}`, and nothing is stored. When the file does not declare `apiVersion: yumdrake/v1` and `kind: Job` the one problem only says that it is not a Yumdrake job file, because the connection may read files that are not job files; problem messages never quote more than 60 characters of a file. A file with a valid id but other problems (a bad step, an unknown service) is still registered; its problems are shown on the job. `503` if GitHub cannot be reached to read the file. For a caller who is not an administrator, `400` if the branch is not protected on GitHub or does not exist, and `503` if GitHub cannot be reached to check; nothing is stored in those cases.

In every route under `/api/v1/jobs/{id}` (the detail, `sync`, `versions` and `runs`), `{id}` is the job's own id, such as `deploy-backend`. For existing clients and pipelines a row number (the `id` of a job summary) is also accepted: the segment is looked up as a job id first, and only when no job has that id and it is all digits is it taken as a row number, so a job literally called `7` would win over row 7. The number fallback is safe because a job id must contain at least one letter: a new or changed `job:` line made of digits only is refused (`422` at registration, a problem on the job at sync), so no new job can take over a number that clients already use. Only a job registered by an older release can still have an all-digit id. The web app addresses a job by its id only: `/jobs/deploy-backend` opens it, and `/jobs/3` is not found. A folder is addressed by its path of names from the top, joined with `/`, such as `/jobs?folder=Backend/Payments`; names are matched ignoring case. Run addresses stay numeric, such as `/runs/1042`. When a file changes its `job:` line, the job's id and so its web address change with it.

`PUT /api/v1/jobs/{id}` takes `{"repo", "branch", "path"}` and is for a file that moved, another branch or another repository. The checks are those of registering: the file is read first and must have a valid job id (`422` with its problems otherwise), a person who is not an administrator needs a protected branch, and the place and the job id may not belong to another job (`409`). Nothing changes when a check fails. The job keeps its runs, schedules and triggers. When the file at the new place declares another job id, the job takes it: its address changes, its runs carry the new id, and a `run-job` step of another job that names the old id no longer finds it. The file is then read like a manual sync, with the same `folder_move` answer. Audited as `job.source_change` with the old and the new place.

`DELETE /api/v1/jobs/{id}` removes the job and everything of it: its schedules, its triggers and every run with its steps, logs (also the archived ones), approvals and notifications. The deployment history and the restore points those runs gave are gone with them, and it cannot be undone. The YAML file in GitHub is not touched, and the same file can be registered again as a new job with no history. A run of the job that has not ended refuses the delete with `409`: wait for it or cancel it. A run of another job that was started from one of the removed runs stays and loses the link. Only the audit log keeps a record: `job.delete` with the job's id, its place and how many runs and which schedules and triggers went with it.

A folder follows the spelling of the `folder:` lines in its job files. At the end of each sync round, and after a sync of one job, a folder whose name differs only in capitals from the spelling that every job file in it uses is renamed (audit `folder.rename`, actor `system`, detail `from`, `to` and `path`, the path with the new name). Only the name changes: the id, the jobs and the grants stay. A job counts only for the folders it is in, and only when its file names that folder; a file that names another folder (a pending move) is ignored. When the files of a folder disagree, nothing is renamed and `GET /api/v1/jobs/{id}` lists, in `problems`, a warning (`"warning": true`) for each job concerned that names the folder, the spellings and the files. The warning is worked out when the job is read, it is not counted in `problem_count`, and the job stays runnable.

`POST /api/v1/jobs/{id}/sync` also decides a pending folder move. When the file names another folder than the one the job is in, the automatic sync applies everything else in the file and only records `pending_folder`. A manual sync moves the job (audit `job.folder_change`, with the caller as the actor, plus `folder.create` for any level that is new) only if the caller holds `manage_jobs` on both the job's current folder and the folder the file names (on the deepest existing folder above it when that does not exist yet); a grant that is not limited to a folder, and an administrator, satisfy both. The sync answer then has `"folder_move": {"status": "moved", "folder": "Sandbox"}`. Otherwise the job stays, and the answer has `"folder_move": {"status": "pending", "folder": "Sandbox", "reason": "..."}` saying why. Without a different folder in the file the answer has no `folder_move`. The route answers `403` to a caller who lacks `manage_jobs` on the job's current folder.

A job registered before ids were required may have an empty `job_id`. It stays in the list with its problems, and the API still reaches it by its row number (for example to sync it), but the web app gives it no page: its row is not a link until a sync reads a valid, unused `job:` id from its file.

In a job's `definition`, each group has `needs_version` (true when a step of the group uses `copy-config` or `ecs-deploy`, or writes `{version}` in one of its fields), and each step has `name`, `use` (one of `copy-config`, `ecs-deploy`, `ecs-restart`, `verify`, `ecs-shutdown`, `ecs-resume`, `s3-action`, `run-code`, `s3-publish`, `cf-invalidation`), `group`, `max_parallel`, `timeout`, `needs`, and, only when set, `when` (the condition as written), `batch` (`size` and `wait`, the wait in nanoseconds) and the fields of its action under the names used in the YAML: `stable_for` and `url`, `expect_status`, `expect_text` (`verify`), `count` (`ecs-resume`), `do`, `from`, `from_account`, `to`, `to_account`, `target`, `account`, `max_objects` (`s3-action`), `image`, `code`, `path`, `keep`, `env`, `cpu`, `memory`, `retries_on_interruption`, `cache` (`run-code`), `delete`, `last`, `cache_control`, `allow_shrink` (`s3-publish`), `distribution`, `distributions` (when the step wrote the list) and `paths` (`cf-invalidation`). Durations are in nanoseconds. A service's block in the inventory also has `vars`, and a `tomls` item `source_account` when set; the service's `versions` has `from` and `account` when set.

A job summary has `id`, `job_id`, `title`, `folder_id` (0 only for a job registered from a file with no usable folder, until someone who may manage jobs everywhere accepts the folder its file names), `folder` (the path, such as `Backend/Payments`), `pending_folder` (the folder the file names when it differs from `folder`, `""` otherwise), `repo`, `branch`, `path`, `runnable`, `commit`, `synced_at`, `checked_at`, `problem_count`, `sync_error`, `sync_error_at`, `services`, `approval_labels` and `labels` (the environment labels the last good definition may run in; `[]` when there is none). The detail adds `definition` (the last good parsed job, or null), `source` (its YAML), `problems` and `problems_commit`.

`GET /api/v1/jobs/{id}/versions?environment=dev-02` (the parameter is required) answers:

```json
{"groups": {"backends": {"common": ["1.4.2", "1.4.1"],
  "services": {"backend-api": [{"tag": "1.4.2", "digest": "sha256:...", "pushed_at": "..."}]},
  "unavailable": {"orders": "not in this environment"}}}}
```

Errors: `400` for a missing or unknown environment, `409` when the job or the inventory has no valid definition yet, `503` when version lists are not available.

`GET /api/v1/jobs/{id}/config-branches?environment=dev-02` (the parameter is required) lists, for each group that takes a version and whose services have env files in that environment, the repositories those files come from and their branches, which a run can choose as its config branch (see `config_branch` under [Runs](#runs)):

```json
{"groups": [{"group": "backends", "repos": [
  {"repo": "example-org/env-config-repo", "branches": ["v1.4.2", "v1.4.1", "dev", "main"], "unavailable": ""}]}]}
```

Branches that read as versions come first, newest first, then the others by name; at most 500 are listed, and a longer list drops only the oldest versions: the other names always stay. A repository that cannot be listed has `branches: []` and a short reason in `unavailable`, such as `GitHub rate limit reached`; the reason never carries an error message. Groups with no env files are not listed. The list exists for people starting a run, so it needs `run` on the job's folder, the environment and its label, as `POST /api/v1/jobs/{id}/runs` does: someone who can only view gets `403`. The assistant cannot read it. The other errors are those of `versions`.

`requires_notes` is always present: the sentences that describe the job's [requires](yaml-reference.md#requires) rule for this environment, such as `Only versions that deploy-backends finished in staging can run here.`, and `[]` when no entry with `same_version: true` applies. When such an entry applies, every version of every service gets `requires: {"ok": true|false, "reason": ...}`. `reason` is the per-service text of the refusal without the service name (such as `no run of deploy-backends in staging has deployed it`), and is `""` when `ok` is true. Without an applying entry, no version has a `requires` field.

`GET /api/v1/versions/running` answers `{"environments": [...], "rows": [{"service", "cells": [{"state", "version", "task_definition", "by_yumdrake", "run_id", "last_deploy_failed"}]}]}`, where `state` is `ok`, `absent`, `error` or `not_applicable` (the service has no ECS service in that environment, such as a static site, so there is nothing running to read; `version` is empty). `?refresh=1` reads AWS again instead of the cache and needs `manage_connections`.

## Runs

| Method and path | Permission | Does |
| --- | --- | --- |
| `POST /api/v1/jobs/{id}/runs` | `run` on the target | Plans a run. `201` with the run. |
| `GET /api/v1/runs` | `view` | Lists runs. |
| `GET /api/v1/runs/filters` | `view` | The environments, labels, jobs and people that occur in runs, to filter the list by. |
| `GET /api/v1/runs/{id}` | `view` | The run detail. |
| `GET /api/v1/runs/{id}/plan` | `view` | The plan. `404` until the run has one. |
| `GET /api/v1/runs/{id}/changes` | `view` | What differs from the last successful run. |
| `GET /api/v1/runs/{id}/log` | `view_logs` on the target | The stored log, paged. |
| `GET /api/v1/runs/{id}/blockers` | `view` | What a run that has not finished is waiting for. |
| `GET /api/v1/runs/{id}/events` | `view` | A live stream (Server-Sent Events). Log events need `view_logs`. |
| `POST /api/v1/runs/{id}/start` | `run` (`restore` for a restore run) | Starts a planned run. Only its requester may; anyone else gets 403. |
| `POST /api/v1/runs/{id}/cancel` | `cancel` | Cancels a run that is not final. |
| `POST /api/v1/runs/{id}/restore` | `restore` | Plans a restore of the run; with `"start": true` it starts as soon as its plan is ready. `201`. |
| `POST /api/v1/runs/{id}/rerun-failed` | `run` | Plans a run of what failed; with `"start": true` it starts as soon as its plan is ready. `201`. |
| `GET /api/v1/approvals` | `view` | Runs waiting for approval. |
| `POST /api/v1/runs/{id}/approve` | `approve` | Approves the plan. |
| `POST /api/v1/runs/{id}/reject` | `approve` | Rejects it. |
| `POST /api/v1/runs/{id}/legs/{leg}/reconcile` | `restore` | Records the real outcome of an unknown leg. |
| `POST /api/v1/runs/{id}/legs/{leg}/check-again` | `restore` | Asks a runner to look again at an unknown leg. |
| `POST /api/v1/admin/runs/{id}/release-locks` | `manage_access`, and global admin | Frees the locks of a run in `needs_reconciliation`; the run fails. |
| `GET /api/v1/queue` | `view` | The queue and the runners. |
| `GET /api/v1/analytics/overview` | `view` | The overview page's numbers. |
| `GET /api/v1/analytics/step-health` | `view` | The step health report. |
| `GET /api/v1/analytics/step-health/failures` | `view` | The recent failing runs of one step type and service. |
| `GET /api/v1/analytics/step-health/types` | `view` | One row per step type, with failed attempts per day. |
| `GET /api/v1/analytics/step-health/breakdown` | `view` | One step type split by service or by job. |
| `GET /api/v1/analytics/step-health/runs` | `view` | Every run of one step type on one service or job. |

### POST /api/v1/jobs/{id}/runs

```json
{"environment": "dev-02",
 "selection": {"backends": {"version": "1.4.2", "services": {"backend-api": ""}}},
 "inputs": {"workers": 8, "clear_cdn": true, "reason": "peak load"},
 "start": false}
```

`inputs` answers the job's [inputs](yaml-reference.md#inputs) by name; each value is a text, a number or true or false. Leave it out for a job that asks nothing. An unknown name, a missing required answer or a value out of range is a `422` with one problem per input, such as `input "workers" is 21, must be between 0 and 20`. The run detail and each item of `GET /api/v1/approvals` carry `inputs`: a list of `{"name", "title", "type", "value"}` with `value` as text, in the job's order. The job definition lists its `inputs` in file order.

`selection` maps a group id to `{"version": ..., "config_branch": ..., "services": {...}}`. `config_branch` is optional: the branch of the config repository the group's env files are read from. Left out, it is the branch named like the version. A chosen branch that does not exist fails the plan (it never falls back to `dev`), it must be a valid git branch name, and it is refused for a group that takes no version (`group "x" takes no version: its config branch cannot be chosen`) and for a group none of whose selected services has env files in the environment (`group "x" reads no env files in environment "y", so config_branch has nothing to choose`). It is not part of a trigger or of a job started by a `run-job` step. `services` lists the selected services; each value is a version override, and `""` means the group's `version`. A service that is not listed is not deployed. For a group that takes no version (`needs_version` is `false` in the job definition: none of its steps uses `copy-config` or `ecs-deploy` or writes `{version}`), leave `version` out and give every override as `""`; a version for such a group is a `422` with the problem `group "x" takes no version: none of its steps deploys a version`. With `"start": true` the run starts as soon as its plan is ready.

Errors: `403` without `run` for that environment's label, environment and folder; `404` for an unknown job; `409` when the job has problems or was never read, no inventory is active, or an account is not connected; `422` with `error.problems` when the selection names an unknown group, service or environment, or one the job's labels do not allow; `429` `too_many_requests` when the person already has 20 runs, or the environment 100, that are still resolving, planned, waiting for approval or queued (the message gives the count; start, finish or cancel some first). The same `429` can answer a restore or a re-run. It carries no `Retry-After`: the limit lifts when runs leave those states, not with time.

A run that the job's [requires](yaml-reference.md#requires) rule does not allow is refused with `409`, code `conflict` and message `the run is not allowed by requires`. `error.problems` holds one problem per line of the refusal, each `{"file": "", "line": 0, "message": ...}`:

```json
{"error": {"code": "conflict", "message": "the run is not allowed by requires",
 "problems": [{"file": "", "line": 0, "message": "This run needs deploy-backends to have succeeded in staging first (requires):"},
              {"file": "", "line": 0, "message": "api 1.4.2: no run of deploy-backends in staging has deployed it"},
              {"file": "", "line": 0, "message": "worker 1.4.2: run #812 in stg-01 did not succeed for it (partially succeeded)"}]}}
```

Each service has its own reason. A refusal names only run numbers, environments, services, versions, states and ages; it never shows log text or step names. Nothing overrides the rule, administrators included.

### The run

Every run action answers with the run detail, and `GET /api/v1/runs/{id}` returns the same. The detail has `selection`, the selection the run was made with, in the shape of the `POST` body (an empty object for a restore):

```json
{"id": 14, "kind": "deploy", "job_source_id": 3, "job_id": "deploy-backend", "job_name": "Backend and microservices",
 "environment": "dev-02", "label": "dev", "state": "running", "wait_reason": "", "end_reason": "",
 "manifest_id": "...", "requested_by": 2, "requested_by_name": "Dana", "via": "web", "restore_of": null,
 "created_at": "...", "state_changed_at": "...", "started_at": "...", "finished_at": null,
 "aws_account": "222222222222", "folder_id": 1, "inventory_commit": "...", "job_commit": "...",
 "approval_required": false, "auto_start": false, "approval": null,
 "foreign_changes": [], "skipped_steps": [],
 "steps": [{"id": 1, "name": "roll-backends", "use": "ecs-deploy", "group": "backends", "position": 1, "max_parallel": 2, "batch_size": 0, "batch_wait": 0, "batches": 0, "next_batch_at": null}],
 "cancel_requested": false,
 "legs": [{"id": 101, "step_id": 1, "step": "roll-backends", "kind": "step", "service": "backend-api", "version": "1.4.2",
           "state": "running", "attempt": 1, "batch": 1, "cancel_requested": false, "failure_short": "", "failure_detail": "",
           "queued_at": "...", "started_at": "...", "finished_at": null}],
 "locks": ["arn:aws:ecs:eu-central-1:222222222222:service/dev-02/backend-api"],
 "summary": {"counts": {"pending": 0, "queued": 0, "claimed": 0, "running": 1, "succeeded": 1, "failed": 0, "skipped": 0, "cancelled": 0, "unknown": 0},
             "failures": []}}
```

Each entry of `summary.failures` (legs that are `failed` or `unknown`) is `{"leg_id", "service", "step", "kind", "state", "short", "detail"}`.

The detail has `waits`, a list of the waits the run has had, oldest first: `{kind, reason, step_id, batch, started_at, ended_at}`. `kind` is `approval`, `lock`, `freeze`, `capacity` or `wave`. `step_id` and `batch` are set only for `wave` (the step, and the wave number that waited); they are `null` and `0` for the other kinds. `ended_at` is `null` while the run still waits. The waits of a run made before this version are not recorded, so its list has no approval, lock, freeze or capacity waits; batch waves are worked out from the legs and are there for older runs too. The `state` event of the [events stream](#get-apiv1runsidevents) has the same `waits` list.

A step has `batch_size` (the wave size, 0 for a step without `batch`), `batch_wait` (the pause after a wave, in whole seconds), `batches` (the number of waves: 0 without `batch`, 1 when the step fits one wave) and `next_batch_at` (an RFC 3339 time while the step waits for its `wait` to pass before the next wave, otherwise `null`). A leg has `batch`, its wave number counted from 1, or 0 when its step has no `batch`.

A step with `allow_failure` has `"allow_failure": true` in `steps`. A leg of it that failed has `"allowed": true`; it is listed in `summary.allowed_failures` (the same shape as `failures`) instead of in `failures`, so a run whose only failures are allowed has `state` `succeeded` and an empty `failures`. `summary.counts` still counts the leg as `failed`. The row of a run in the list has the same `summary.allowed_failures`; a succeeded run with entries there is shown as "with warnings". Runs made before `allow_failure` have none.

`foreign_refusals` says what the cross-account rule answers you for each action the run page offers, as `{"start", "rerun", "run_again", "restore"}`: each is the text of the 403 that action would meet (the same text), or `""` when the rule lets you take it or the run's state does not offer the action (`start` for a planned run, `rerun` for a finished deploy that did not succeed, `run_again` for an invalidated, rejected or expired deploy, `restore` for a finished run). It is worked out for the person asking and writes nothing. `foreign_changes` lists the AWS accounts other than the run's own that the selected steps change, each as `{"account", "steps", "environments", "approval_environments", "approval_reason"}`: `steps` are the step names, `environments` (`{name, label}`) are the environments of that account the job's labels allow (the person who starts the run needs `run` in each), `approval_environments` are those whose labels need an approval, and `approval_reason` says why the run needs one (empty when it does not). It is `[]` for most runs. `skipped_steps` lists the steps the plan leaves out for some services because their `when` is false there, each as `{"step", "services", "reason"}`; `reason` is the text after "when" in the line the run page shows. It is `[]` for a run that skipped nothing and for runs made before `when` existed. `locks` also lists the S3 locations the run writes.

`kind` is `deploy` or `restore`. `via` is `web` for a session, `cli` for a token and `schedule` for a run a [schedule](#schedules) started and `trigger` for a run a [trigger](#triggers) started, and `assistant` for a run that a person started by confirming a card of the [assistant](#the-assistant); schedule and trigger runs also have `schedule_id` and `schedule_name`, or `trigger_id` and `trigger_name` (null or empty when it has none, or it was deleted); the person it ran as is `requested_by_name`, who may differ from the schedule's current owner. `state` and `wait_reason` are described in [Concepts](concepts.md#runs-and-their-states). A final run has `end_reason`, a waiting run has `wait_reason`, never both. `approval` is the open or latest approval, or null. `change_window` says how the run's [change windows](#change-windows) stand now: `{"governed", "open", "open_by_emergency_start", "next_opens_at", "windows": [{"id", "name", "description"}]}`. `governed` is true when an enabled window applies to the run's environment or label, or to an environment of another AWS account the run or the jobs it starts change; `open` is true when the run may start as far as windows go (not governed, a window is open, or a confirmed emergency start), `open_by_emergency_start` is true when only a confirmed emergency start lets it through, `next_opens_at` is the earliest the windows can let the run start: when several of its environments are closed, the latest of their next openings (`null` when open, or when one of them has no opening within eight days), and `windows` are the windows that apply. `change_window` is `null` for a restore; a run started by a run-job step is never held, so its `governed` is false. `emergency_start` is the run's [emergency start](#emergency-start) request, `{"reason", "requested_by_name", "requested_at", "confirmed_by_name", "confirmed_at"}` (`confirmed_by_name` is `""` and `confirmed_at` is `null` until a second person confirms), or `null` when there is none.

A run a `run-job` step started has `via` `run-job` and `started_by_run` (the run whose step started it; null for any other run). The run detail lists the runs its own `run-job` steps started in `started_runs`: `{"step", "visible", "run", "job_id", "job_name", "state"}`. Someone who may not look into the started job (they lack `view_logs` on its folder and the environment's label) gets only `{"step", "visible": false}`. In `GET /runs/{id}/plan`, `children` lists the plans of the started jobs the same way: `{"step", "visible", "job", "plan"}`, with no `job` and `plan` when `visible` is false. A child has `run_note` when its plan has `{run}`: the plan shows it as written, because the number of the run the step starts does not exist until that run is created. The `failure_detail` and `outputs` of the run-job leg, which hold that number, are left out for someone who may not look into the started job.

The actions answer `409` when the run is in the wrong state ("it is planned"), `403` when you lack the permission, and `404` for an unknown run or leg.

`requires_met` (on the run and on the plan) is always present: the runs that satisfied the job's [requires](yaml-reference.md#requires) entries, `[]` when the job has none. Each item is `{"entry", "job", "service", "version", "run_id", "environment", "finished_at"}`, where `entry` is the entry's position in the job's `requires` list counted from 0. `service` and `version` are left out for an entry with `same_version: false`. The list is written when the run is created and again when a queued run leaves the queue.

### GET /api/v1/runs

Query parameters, all optional: `job` (a job source id), `environment`, `state` (any state of the run), `q` (text), `before` (a run id, for paging), `limit` (default 50, at most 100). Three more filters, all optional: `label` (the run's label, exactly), `service` (a run with a leg of that service, at most 200 characters) and `since` (runs created at or after a time: an RFC 3339 time, or a span back from now written `<n>m`, `<n>h` or `<n>d` with n from 1 to 10000, such as `7d`). A `label` that is not a valid label, a `service` longer than 200 characters and a `since` in neither form are `400`.

`environment`, `label`, `job`, `state` and the new `by` may each be repeated; several values mean any of them, and the filters together mean all of them. `by` is the user id of who asked for the run (`requested_by`), the person the list shows as "Started by": a run a schedule or a trigger started has the user it ran as. At most 200 values per parameter; `job` and `by` take positive integers.

`sort` is `started` (the default: newest first by id), `run` (by id), `status`, `job` (by the name the list shows), `environment`, `duration` or `by` (by the name the list shows), and `dir` is `asc` or `desc`. Without `dir`, `started`, `run` and `duration` go `desc` and the others `asc`. `status` ascending puts problems first: failed, partially succeeded and needing reconciliation, then resolving, planned, waiting for approval and queued, then running, then cancelling, cancelled, rejected, expired and invalidated, then succeeded. A run with no value for the key, such as a duration (a run that has not started or finished), comes last in both directions. Equal values are ordered by id, newest first. An unknown `sort` or `dir` is `400`.

The default order (`started`, newest first) pages with `before` and `next_before`. Any other order, `sort=started&dir=asc` included, pages with `offset` (an integer from 0 to 100000, otherwise `400`) and `next_offset`; `before` with another order is `400`. Rows can shift between offset pages when runs start meanwhile, so a client that joins pages should drop a run it already has. `total` (the number of runs matching the filters, whatever the page) is only in the answer when the request has `total=1`: it costs a count query, so a caller that does not show a count leaves it out. `total=0` is the same as leaving it out; any other value is `400`.

```json
{"runs": [{"id": 14, "kind": "deploy", "state": "succeeded", "...": "...",
           "services": [{"service": "backend-api", "version": "1.4.2", "state": "succeeded"}],
           "summary": {"counts": {}, "failures": []}}],
 "next_before": 9, "next_offset": 50, "total": 212}
```

`next_before` is the id to pass as `before` for the next page of the default order, or null; it is always null in another order. `next_offset` is the `offset` of the next page, or null on the last page; it is null too after a `before` page, where an offset means nothing.

### GET /api/v1/runs/filters

The values a person can choose to filter the run list by, each list sorted: `environments`, `labels`, `jobs` (`{"id", "name"}`: the job source id to pass as `job`, and the name the list shows) and `people` (`{"value", "label"}`: the user id to pass as `by`, as text, and the name, else the e-mail address, the list shows). Only values that occur in runs are listed. The permission is that of the run list.

### GET /api/v1/runs/{id}/plan

```json
{"id": "...", "run_id": 14, "environment": "dev-02", "label": "dev", "aws_account": "222222222222",
 "inventory_commit": "...", "job_commit": "...", "restore_of": null,
 "services": [{"name": "backend-api", "group": "backends", "version": "1.4.2", "image_digest": "sha256:...",
   "ecs_service": "arn:...", "ecr_repository": "...", "previous_task_definition": "backend-api:41", "previous_version": "1.4.1",
   "config": [{"kind": "env", "name": "backend-api.env", "source": "...", "destination": "s3://...",
     "branch": "v1.4.2", "commit": "...", "fallback": false, "branch_chosen": false, "sha256": "...", "size": 412,
     "previous_exists": true, "previous_sha256": "...", "change": "changed",
     "keys": {"added": ["NEW_FLAG"], "removed": [], "changed": ["LOG_LEVEL"]}}]}],
 "checks": [{"name": "image exists", "service": "backend-api", "status": "passed", "detail": ""}]}
```

A service of the plan also has `steps`: for each step of its group that uses `s3-action`, `run-code`, `s3-publish`, `cf-invalidation` or a `verify` with a `url`, one item with `name`, `use` and the step filled in for that service: `do`, `from`, `from_account`, `to`, `to_account`, `target`, `account`, `max_objects`, `image`, `code_sha256` (the code itself is in the job), `path`, `keep`, `env`, `cpu`, `memory`, `cache`, `delete`, `last`, `cache_control`, `allow_shrink`, `distribution`, `distributions` (when the step wrote the list), `paths`, `url`, `expect_status`, `expect_text`. An account field holds the account that will be used, the environment's own when the step names none. A `get` also has `source` (`{prefix, count, total_size, list_hash, objects: [{key, etag, size}]}`, what the plan found), a `delete` has `matched` (the same, for the objects it would remove) and a step the plan could not read has `unreadable: true`. The checks of these steps are named after the step: `version exists`, `workspace configured`, `run-code is configured`, `placeholders <step>`, `source readable <step>`, `target listed <step>`, `destination reachable <step>` and `distribution exists <step>` (`distribution exists <step> <distribution id>` for each one when the step has `distributions`). A `run-code` check fails when a runner setting is missing and names the missing settings.

A restore's plan also has `restore_of`, each service's `target_task_definition`, and `not_restored` on a config item it leaves alone. Env file values never appear.

Every other plan has `change_window`, in the same shape as the run detail's, saying when the run may start under its [change windows](#change-windows). It is `null` for a restore.

A service of a group that takes no version has `version: ""`. A service covered by an `ecs-shutdown` or `ecs-resume` step also has `desired_count` and `running_count` (what the plan read from ECS), `scaling` (`{"exists", "min", "max", "suspended"}`, the service's auto scaling) and, when an earlier shutdown left a record, `saved_state` (`{"count", "run_id", "scaling"}`: the task count recorded by that run and the auto scaling settings to put back). These fields are left out for every other service. Such a plan also has the checks `scaling readable` (auto scaling could be read), `saved state readable` and, for `ecs-resume`, `resume count known` (a count is recorded, the step has a `count`, the service already runs, or the same job shuts the service down first).

### GET /api/v1/runs/{id}/changes

What differs between the run and an earlier one, to see what changed since the job last worked. Query: `since` (a run id; default is the newest earlier deploy run of the same job and environment that `succeeded`). The assistant's token needs `use_assistant` and the data policy to allow both runs.

```json
{"run_id": 4812, "label": "prod", "base_run_id": 4790, "base_found": true,
 "runs_between": {"count": 2, "failed": 1},
 "job": {"commit_from": "d4e5f0", "commit_to": "d4e5f6", "repo": "acme/jobs", "path": "billing/deploy.yaml",
   "compare_url": "https://github.com/acme/jobs/compare/d4e5f0...d4e5f6",
   "fields": [{"path": "steps[1].retry", "from": "1", "to": "3"}],
   "commits": [{"sha": "d4e5f6", "author": "Ada", "date": "2026-12-09T15:00:00Z", "message": "Raise retries"}]},
 "inventory": {"commit_from": "...", "commit_to": "...", "fields": []},
 "services": [{"service": "billing", "version_from": "2.30.0", "version_to": "2.31.0", "image_digest_from": "sha256:...", "image_digest_to": "sha256:..."}],
 "config": [{"service": "billing", "kind": "env", "name": "billing.env", "sha_from": "...", "sha_to": "...", "branch_from": "main", "branch_to": "hotfix", "commit_from": "...", "commit_to": "..."}],
 "inputs": [{"name": "release_note", "from": "Fix", "to": "Fix retries"}], "selection_changed": true,
 "people": {"base": {"requested_by": "Dana", "via": "web", "approved_by": "Lee"}, "run": {"requested_by": "Sam", "via": "schedule", "approved_by": ""}},
 "runners": {"base": ["runner-a"], "run": ["runner-b"]}}
```

Without an earlier successful run the answer is `{"run_id", "label", "base_found": false, "base_note"}`. A section is left out when nothing differs in it. `fields` compare the job file and the inventory as stored for each run, by path, and `fields_omitted` counts what the 100 shown leave out; values are cut at 200 characters. `commits` are the commits that touched the job file since the earlier run (at most 20); when GitHub cannot be asked, `commits_error` says why and the rest still stands. `people` and the other sections never carry secret values.

### GET /api/v1/runs/{id}/log

Query: `step` (a step name of the run), `service`, `level` (`info`, `ok`, `warn`, `error`), `q` (text), `after` (the `next` of the last page), `limit` (default 200, at most 1000). Needs `view_logs`.

```json
{"lines": [{"leg_id": 101, "seq": 3, "at": "...", "level": "info", "text": "..."}],
 "next": "cursor", "gaps": [{"leg_id": 101, "from_seq": 10, "to_seq": 14}]}
```

`gaps` lists lines that were lost. `400` for an unknown level or step, or a cursor this log did not produce.

### GET /api/v1/runs/{id}/handoff

What "Investigate in Claude Code" and `yumdrake investigate run` give: the run's facts for a person to take to Claude Code. Needs `view`; the log tail needs `view_logs` on the target (else it is left out and the bundle says so), and the job definition and services need `view_inventory`. The data policy of the run's label applies: `send: none` gives states only (no errors, logs, plan, job or services), `redact` masks hosts, addresses, accounts and emails and removes credentials. The assistant's token may not read it.

```json
{"headline": "Run 4812 of job roll-backends in prod is failed",
 "prompt": "# Investigate: ...",
 "files": [{"name": "run.md", "content": "..."}],
 "truncated": false}
```

`prompt` is one self-contained Markdown text of at most 60,000 characters (the logs are cut first, then services, job and plan). `files` hold the same facts by topic for the CLI (`run.md`, `steps.md`, `failed-step-log.txt`, `plan.txt`, `job.yaml`, `services.md`; a file with nothing to say is left out). `truncated` is true when something was cut to fit. A log tail is the last 200 lines of each of up to 5 failed, running or unreconciled steps.

### GET /api/v1/runs/{id}/events

A `text/event-stream`. The first event is `state`. Then `log` events (the SSE `id` is the cursor after the batch; a reconnect with `Last-Event-ID`, or `?after=`, continues with no repeated or lost line), further `state` events as the run changes, and a final `end` event once the run is final and its last lines were sent. Idle streams send a `ping` event every 15 seconds. A client without `view_logs` gets `state` events only. The `state` body has the run's state, reasons, times, `legs`, `locks`, `summary`, `waits` and `cancel_requested`. `waits` is the same list as in the run detail (see [The run](#the-run)).

The stream checks the caller again every 30 seconds. If the session has ended, the token was revoked or expired, or the user was disabled, the server sends an `unauthorized` event and closes the stream; the client treats that as signed out and does not reconnect. If the caller loses `view_logs`, the stream goes on without `log` events. If the check itself cannot run (a Valkey or database error), the stream is closed and the client reconnects. An open stream does not keep an idle session alive. A stream is closed after 24 hours, the longest a session lives; reconnect with `Last-Event-ID`.

One user may hold 8 streams and one orchestrator process 200 (`YUMDRAKE_MAX_EVENT_STREAMS_PER_USER`, `YUMDRAKE_MAX_EVENT_STREAMS`). Over a limit the answer is `429` with `Retry-After: 5`, before any event is sent.

### Approvals

`GET /api/v1/approvals` answers `{"approvals": [{"run_id", "job_id", "job_name", "job_source_id", "environment", "label", "versions", "manifest_id", "requested_by", "requested_by_name", "requested_at", "expires_at", "can_approve", "reason"}]}`, oldest request first. `reason` says why you cannot decide ("You started this run.").

`POST .../approve` takes `{"manifest_id": "...", "comment": "..."}`. `manifest_id` is required: it names the plan the approver saw. `POST .../reject` takes `{"comment": "..."}`. Errors: `409` "The plan changed. Reload and review it again."; `409` "This run was already decided."; `409` "The approval expired before the decision. The run has been expired."; `403` if you lack `approve` or you started the run and are not an admin. An item of the list also has `foreign_reasons`: one sentence for each other AWS account the run changes whose approval rule applies, and `reason` says when the changed accounts cannot be worked out.

### Emergency start

Two people start a queued run outside its [change windows](#change-windows). See [Limit changes to change windows](how-to/limit-changes-to-change-windows.md#start-a-run-outside-its-windows).

| Method and path | Permission | Does |
| --- | --- | --- |
| `POST /api/v1/runs/{id}/emergency-start` | what starting the run needs: `run` on the run's environment, and in every environment of each other AWS account the run or the jobs it starts change | Asks for the emergency start. Takes `{"reason": "..."}`, 1 to 300 characters. Answers the run detail. |
| `POST /api/v1/runs/{id}/emergency-start/confirm` | what approving the run needs: `approve` on the run's environment, on the jobs it starts, and wherever another AWS account it changes needs approval | Confirms the request. No body. Answers the run detail. |

The second person must be someone other than the one who asked, administrators included. Both steps are audited as `run.emergency_start_request` and `run.emergency_start_confirm`. A confirmed emergency start does not lift a freeze.

Errors, in the usual form: `400` for a reason that is empty or longer than 300 characters; `403` for a person without the permission (for another account, the message names it: "this run changes AWS accounts that need approval in ..."), and for a confirmation by the same person who asked (the message says a second person is needed); `409` when the run already has a request ("an emergency start was already asked for this run"), when no enabled window applies to the run ("no change window applies to this run", which includes restores), when there is no request to confirm ("no emergency start waits for a second person on this run"), and when the run is in a state that cannot take one (only `planned`, `waiting_approval` and `queued` runs can); `404` for an unknown run.

### Restore, re-run and legs

`POST .../restore` takes an optional body `{"services": ["billing"], "start": true}`; no services means every service the run changed. `POST .../rerun-failed` takes an optional `{"start": true}`. With `start` the run goes on by itself once its plan is ready, as the person who created it, with the checks of a manual start (approval, freezes, the creator's permission at that moment, and failed plan checks end the run `failed`); without it the run waits as `planned`. `POST .../reconcile` takes `{"outcome": "succeeded"}` or `{"outcome": "failed"}`; anything else is `400`. `check-again` and `release-locks` take no body.

### GET /api/v1/queue

```json
{"runs": [{"id": 15, "job_id": "...", "job_name": "...", "environment": "...", "label": "...", "state": "queued",
           "wait_reason": "...", "blocked_by_run_id": 14, "waiting_since": "...", "waited_seconds": 42,
           "legs_running": 0, "legs_queued": 0}],
 "locks": [{"resource": "arn:...", "run_id": 14, "acquired_at": "..."}],
 "runners": [{"id": "runner-1", "version": "v1.0.0", "concurrency": 8, "busy": 2, "started_at": "...", "last_seen_at": "..."}],
 "free_slots": 14, "queued_legs": 3, "oldest_queued_at": "...", "runner_gone_after_seconds": 120}
```

### GET /api/v1/runs/{id}/blockers

What the run is waiting for now, from what is stored. A finished run has an empty `blockers` list. `404` for an unknown run.

```json
{"run_id": 15, "state": "queued", "wait_reason": "waiting for run #14", "state_changed_at": "...", "in_state_seconds": 900,
 "legs_ahead": 2,
 "blockers": [{"kind": "lock", "summary": "waiting for run #14", "since": "...", "blocking_run_id": 14, "resources": ["arn:..."]}],
 "runners": [{"id": "runner-1", "version": "v1.0.0", "concurrency": 8, "busy": 2, "started_at": "...", "last_seen_at": "..."}],
 "free_slots": 14, "queued_legs": 3, "oldest_queued_at": "...", "runner_gone_after_seconds": 120}
```

Each blocker has a `kind`, a one-sentence `summary` and `since`, plus the fields of its kind: `lock` (`blocking_run_id`, `resources`), `approval` (`rule`, `approvers` as `{"groups", "users"}` when the job names them, `requested_at`, `expires_at`), `step_approval` (`step`, `approvers`, `required`, `expires_at`), `freeze` (`expires_at`), `change_window` (`next_opens_at`, `windows`), `capacity`, `no_runner`, `silent_step` (`leg_id`, `step`, `service`, `runner_id`, `runner_last_seen_at`, `last_log_at`, `silent_seconds`, `lease_until`, `lease_expiries`), `retry_wait` and `wave_wait` (`step`, `resumes_at`), `child_run` (`child_run_id`, only for someone who may look into the started job), `cancelling`, `needs_reconciliation` and `planned_not_started`. `silent_step` lists the longest-silent legs, at most five; Yumdrake has no limit for how long a step may run, so the answer gives the silence and leaves the judgement to the reader. `legs_ahead` counts queued legs of other runs that were queued before this run's oldest queued leg.

### GET /api/v1/analytics/overview

Query: `days` (7, 14 or 30; default 14) and `label` (a label that exists in the inventory). `label` may be repeated, and `environment`, `job` (a job source id), `by` (a user id, as in [the run list](#get-apiv1runs)) and `state` may each be given once or several times (any of the values); together they narrow every figure: the counts, the previous period, the days, `top_failing`, `waiting_approval`, `attention` and `environments`. An unknown label or state, or a `job` or `by` that is not a positive integer, is `400`. Answers `from`, `to`, `runs`, `success_rate`, `median_duration_seconds` and their `prev_` values, `waiting_approval`, `oldest_waiting`, `days` (per-day counts), `top_failing`, `attention` and `environments`.

### GET /api/v1/analytics/step-health

Query: `days` (7, 14 or 30; default 14), `label` and `environment`. Each must exist in the inventory; an environment outside the given label is a `400`. Answers `from`, `to` and `steps`: one row per step type and service, sorted by `time_lost_seconds`, most first, at most 200 rows. Each row has `use`, `service`, `attempts`, `failed_attempts`, `failure_rate`, `retried`, `passed_on_retry`, `pass_on_retry_rate` (`null` when nothing was retried), `median_seconds`, `p90_seconds` (`null` without timings), `time_lost_seconds` and `flaky`.

```json
{"use": "verify", "service": "billing", "attempts": 12, "failed_attempts": 3,
 "failure_rate": 0.25, "retried": 3, "passed_on_retry": 2, "pass_on_retry_rate": 0.67,
 "median_seconds": 48, "p90_seconds": 130, "time_lost_seconds": 610, "flaky": true}
```

The definitions of a retry, of flaky and of time lost are in [Find flaky steps](how-to/find-flaky-steps.md).

### GET /api/v1/analytics/step-health/failures

Query: the same filters as the report (`days`, `label`, `environment`), plus `use` (the step type), `service` (`""` for a step not run per service) and `limit` (1 to 50, default 20). Answers `{"runs": [...]}`, newest first. Each run has `run_id`, `job`, `environment`, `label`, `step`, `try`, `state`, `failure`, `at`, `retry` and `retry_run_id`. `retry` is one of `""`, `passed_in_run`, `passed`, `failed_again` or `changed`; `retry_run_id` is the run of the next attempt for `changed`, `passed` and `failed_again`, and `null` otherwise.

The definitions of each `retry` value are in [Find flaky steps](how-to/find-flaky-steps.md#see-the-runs-behind-a-row).

### GET /api/v1/analytics/step-health/types

Query: `days`, `label` and `environment`, as for the report above. Answers `from`, `to`, `types` and `daily`. `types` has one row per step type, sorted by `time_lost_seconds`, most first. Each row has `use`, `services` (the distinct services; `0` for a step not run per service), `jobs`, `daily`, and the figures of a report row: `attempts`, `failed_attempts`, `failure_rate`, `retried`, `passed_on_retry`, `pass_on_retry_rate`, `median_seconds`, `p90_seconds`, `time_lost_seconds` and `flaky`. The median and p90 are taken over all the step type's runs, not combined from its services. At most 1000 step types are returned.

`daily` has one entry for each UTC day of the period, oldest first, with the failed attempts of that day: `{"date": "2026-11-28", "failed": 2, "passed_on_retry": 1}`. `passed_on_retry` counts the failed attempts of a step that then passed on a retry (in the same run, or in the next run with nothing changed); `failed` counts the rest. The top-level `daily` sums the rows.

### GET /api/v1/analytics/step-health/breakdown

Query: the filters above, plus `use` (the step type; required) and `by` (`service` or `job`; required). Answers `from`, `to`, `use`, `by`, `summary` and `groups`. `summary` is the step type as a whole, in the form of a `types` row. `groups` has one row per service (`name` is `""` for a step not run per service) or per job, sorted by `time_lost_seconds`, most first, at most 500. Each has `name`, the figures of a report row, and `last_failure_at`: when the newest run with a failed attempt finished, or `null`.

### GET /api/v1/analytics/step-health/runs

Query: the filters above, plus `use` (required), exactly one of `service` (`""` for a step not run per service) and `job`, and `limit` (1 to 500, default 100). Answers `summary` and `runs`. `runs` are the runs of that step type on that service or job, passing ones too, newest first. Each has `run_id`, `job`, `environment`, `label`, `step`, `service`, `try`, `state`, `outcome`, `failure`, `at`, `duration_seconds` (the last try; `null` without timings), `retry` and `retry_run_id`. `outcome` is `passed` (the first try passed), `passed_on_retry` (a later try of the same run passed) or `failed`. `retry` and `retry_run_id` are as in `failures`. `summary` counts all the runs of the period, not only the `limit` listed: `runs`, `failed`, `passed_on_retry`, `flaky` (as on the other levels, including a failure that a re-run with nothing changed passed), `median_seconds` and `p90_seconds`.

## Administration

### Connections

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/admin/github-connections` | `manage_connections` | `{"connections": [{"id", "owner", "method", "app_id", "installation_id", "created_at", "version"}]}`. |
| `POST /api/v1/admin/github-connections` | `manage_connections` | Creates a connection. `201`. |
| `PUT /api/v1/admin/github-connections/{id}` | `manage_connections` | Edits a connection. Body `{"version", "method", "token"?, "app_id"?, "installation_id"?, "private_key"?}`; `version` is the one you read. An empty `token` or `private_key` keeps the stored secret (only while the method is unchanged; a changed `app_id` needs a new `private_key`). The owner cannot change: a different owner is refused with `400`. A stale `version` answers `409`. Returns the connection. |
| `GET /api/v1/admin/aws-accounts` | `manage_connections` | `{"accounts": [...]}`, each account with `version`. |
| `POST /api/v1/admin/aws-accounts` | `manage_connections` | Connects an account. `201`. |
| `PUT /api/v1/admin/aws-accounts/{id}` | `manage_connections` | Edits an account. Body `{"version", "name", "discovery", "deploy"}` with the credential shape of create; `version` is the one you read. An empty `access_key_id` keeps the stored key ID, and an empty `secret_access_key` keeps the stored secret. A new key ID needs its new secret. The account ID cannot change: a different one is refused with `400`, and so is a missing `version`. A role in another account answers `422`. A stale `version` or a duplicate name answers `409`. Returns the account. |
| `POST /api/v1/admin/aws-accounts/{id}/test` | `manage_connections` | Tests the credentials. |
| `GET /api/v1/settings/general` | any signed-in user | `{"week_start", "default_timezone", "default_job_repo", "default_job_branch"}`: `sunday` or `monday`, an IANA zone name, and the repository (`owner/name`) and branch the Add job form starts with. Defaults to `sunday`, `UTC` and two empty texts until stored. |
| `PUT /api/v1/settings/general` | `manage_connections` | Body `{"week_start": "sunday"|"monday", "default_timezone": "Asia/Jerusalem", "default_job_repo": "example-org/deploy-jobs", "default_job_branch": "dev"}`. The two job fields are optional and may be empty. `400` for another week start, a zone name that is empty or unknown, a repository that is not `owner/name` or a branch with a space in it. Writes a `settings.general.update` audit entry. Returns the settings. |
| `GET /api/v1/admin/secrets` | `view_secrets` | `{"secrets": [{"id", "name", "label", "arn", "created_by", "created_by_name", "created_at", "updated_by", "updated_by_name", "updated_at", "value_changed_at", "rotate_by", "owner", "overdue"}], "account", "prefix"}`, ordered by name. `account` is `""` while `YUMDRAKE_SECRETS_ACCOUNT` is not set. `value_changed_at` is an RFC 3339 timestamp when the value last changed as far as Yumdrake knows, or `null` for a reference added before this version (unknown). `rotate_by` is `YYYY-MM-DD` (UTC) or `null`. `owner` is a Slack channel or member ID, or `""`. `overdue` is `true` from the day after `rotate_by`. |
| `POST /api/v1/admin/secrets` | `manage_secrets` | Body `{"name", "label", "arn", "rotate_by"?, "owner"?}`. `rotate_by` is `YYYY-MM-DD` (UTC); `owner` is a Slack channel such as `#team-payments` or a Slack member ID such as `U0123ABCD`, or `""` for none. `201`. `400` for a name, label or ARN that breaks the rules (the ARN must be a Secrets Manager ARN in the orchestrator's account or in an account of `accounts.yaml` that is not `read_only`, with a secret name that starts with the prefix), for a `rotate_by` that is malformed or in the past, or for an `owner` that is neither form; `422` while `YUMDRAKE_SECRETS_ACCOUNT` is not set; `409` when the name exists. |
| `PATCH /api/v1/admin/secrets/{id}` | `manage_secrets` | Body `{"label"?, "arn"?, "rotate_by"?, "owner"?, "rotated"?}`, at least one. `rotate_by` sets the date as `YYYY-MM-DD` and `""` clears it; `owner` sets the owner and `""` clears it. `rotated: true` records now as the time the value last changed. A changed `rotate_by` that is malformed or in the past, and a malformed `owner`, are `400`; an unchanged past date sent back is accepted. The name cannot change: a body with `name` is refused with `400`. Returns the secret. |
| `DELETE /api/v1/admin/secrets/{id}` | `manage_secrets` | Removes the reference only. `204`. |
| `GET /api/v1/admin/slack` | `manage_connections` | `{"token_set", "set_at", "set_by_name", "token_invalid", "token_invalid_since"}`. |
| `PUT /api/v1/admin/slack` | `manage_connections` | Stores the bot token: `{"token": "xoxb-..."}`. |
| `POST /api/v1/admin/slack/test` | `manage_connections` | `{"channel": "#deployments"}` posts a test message. Answers `{"ok": true, "code": ""}` or `{"ok": false, "code": "not_in_channel"}`. `409` when no token is stored. |
| `GET /api/v1/admin/digests` | `manage_connections` | `{"teams": [TeamDigest...], "assistant_available": bool}`. A team is a Slack channel that a job names in `notify.slack`. Each `TeamDigest` has `channel`, `configured`, `enabled`, `weekday` (0 = Sunday), `local_time`, `timezone`, `use_assistant`, `webhook_url`, `webhook_secret`, `updated_by_name`, `updated_at`, `next_at` and `last_send`: `null`, or `{"due_at", "state": "building"\|"queued"\|"failed", "summary_by": ""\|"assistant"\|"template", "fallback_reason", "finished_at"}`. |
| `PUT /api/v1/admin/digests/{name}` | `manage_connections` | `{name}` is the channel without `#`. Body `{"enabled", "weekday", "local_time", "timezone", "use_assistant", "webhook_url", "webhook_secret"}`. Answers the `TeamDigest`. `400` for a `{name}` that is not a Slack channel name (`name is not a Slack channel name`), a weekday outside `0`..`6`, a time that is not `HH:MM`, an unknown time zone, a webhook URL that is not `https` or points at `localhost`, a private address or has user info, a secret name without a URL, a secret name that is not lower-case letters, digits and underscores starting with a letter (at most 63 characters), or a channel that no job names. Audited as `digest.set`. |
| `DELETE /api/v1/admin/digests/{name}` | `manage_connections` | Removes the team's digest setting. `204`; `400` for a `{name}` that is not a Slack channel name; `404` when it is not set. Audited as `digest.delete`. |
| `GET /api/v1/system/health` | `manage_connections` | The System health data. |

A GitHub connection takes `{"owner": "example-org", "method": "token", "token": "..."}` or `{"owner": ..., "method": "app", "app_id": 1, "installation_id": 2, "private_key": "-----BEGIN ..."}`. The owner is stored in lower case (letters, digits and `-`, at most 39). `400` for fields that do not fit the method; `409` if the owner already has a connection.

An AWS account takes:

```json
{"name": "staging", "account_id": "444444444444",
 "discovery": {"method": "role", "role_arn": "arn:aws:iam::444444444444:role/yumdrake-discovery", "external_id": "..."},
 "deploy": {"method": "key", "access_key_id": "AKIA...", "secret_access_key": "..."}}
```

`method` is `role` (`role_arn`, optional `external_id`) or `key` (`access_key_id`, `secret_access_key`). Mixing the fields is `400`. A role in another account than `account_id` is `422` with `error.problems`. `409` for a name or account that exists. Responses show `role_arn`, `external_id` and only the last 4 characters of an access key id (`access_key_id_last4`), plus `environments` (the environments that use the account) and `created_at`.

The test answers `{"ok": true, "error_code": "", "message": "...", "discovery": {"ok", "error_code", "message"}, "deploy": {...}}`.

### Single sign-on

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/admin/sso` | `manage_access` | The settings. |
| `PUT /api/v1/admin/sso` | `manage_access` and global admin | Changes them. |
| `POST /api/v1/admin/sso/test` | `manage_access` | Checks the stored metadata: `{"ok": true, "message": "identity provider ... signs in at ..."}`. |

The settings are `{"enabled", "idp_metadata_xml", "entity_id", "entity_id_default", "groups_attribute", "email_attribute", "name_attribute", "metadata_url", "acs_url"}`. `PUT` takes the editable ones; an empty `idp_metadata_xml` keeps the stored metadata, and the read-only fields are accepted and ignored so a view can be sent back as it was read. Text fields are at most the allowed length; with `enabled` true the metadata must have a signing certificate and a sign-on endpoint. A non-admin gets `403`.

### Users, groups, grants and mappings

The routes in this section need `manage_access`, except `GET /api/v1/admin/audit`, which needs `view_audit`, and the [freeze routes](#freezes), which need `freeze` and `lift_freeze`.

| Method and path | Does |
| --- | --- |
| `GET /api/v1/admin/users` | `{"users": [{"id", "email", "name", "source", "disabled", "last_sign_in_at", "created_at", "groups": [{"id", "name", "source"}]}]}`. `source` is `local`, `service` or `saml`; a group's `source` is `manual` or `idp`. |
| `POST /api/v1/admin/users` | Creates a user: `{"email", "name", "source": "local"\|"service", "password"}`. The password is at least 12 characters. `201`. |
| `PATCH /api/v1/admin/users/{id}` | `{"disabled": true}` and/or `{"group_ids": [1, 2]}` (the manual memberships). Disabling ends the sessions and revokes the tokens. Setting `disabled` to `false` on a disabled user needs a global admin; others get `403`. |
| `POST /api/v1/admin/users/{id}/password-reset` | Global admin. Makes a one-time reset link for a local user. Session only. `201`. See [Sign-in](#sign-in). |
| `GET /api/v1/admin/groups` | `{"groups": [{"id", "name", "admin", "member_count"}]}`. |
| `POST /api/v1/admin/groups` | `{"name": "Deployers", "admin": false}`. `201`. |
| `PATCH /api/v1/admin/groups/{id}` | `{"admin": true}`. |
| `GET /api/v1/admin/idp-mappings` | `{"mappings": [{"idp_group", "group_id"}]}`. |
| `GET /api/v1/admin/idp-mappings/{idpGroup}` | One mapping, or `404`. |
| `PUT /api/v1/admin/idp-mappings/{idpGroup}` | `{"group_id": 3}`. The identity-provider group name is at most 255 characters. |
| `DELETE /api/v1/admin/idp-mappings/{idpGroup}` | Removes it. `204`. |
| `GET /api/v1/admin/grants` | `{"grants": [{"id", "group_id", "action", "label", "environment", "folder_id"}]}`. |
| `POST /api/v1/admin/grants` | A grant in that shape, without `id`. `201`. |
| `DELETE /api/v1/admin/grants/{id}` | `204`. |
| `GET /api/v1/admin/audit` | The audit log. |
| `GET /api/v1/admin/audit/filters` | The actors and target types in the audit log (`view_audit`). |

A grant's `action` is one of `view_logs`, `run`, `cancel`, `approve`, `restore`, `freeze`, `lift_freeze`, `manage_schedules`, `manage_jobs`, `manage_connections`, `manage_access`, `view_inventory`, `manage_inventory`, `view_secrets`, `manage_secrets`, `view_audit`. `label` is any valid label (lowercase letters, digits and hyphens, starting with a letter, at most 32 characters), which need not be used by an environment yet; give a label or an environment, not both; `manage_jobs`, `manage_connections`, `manage_access`, `view_inventory`, `manage_inventory`, `view_secrets`, `manage_secrets` and `view_audit` cannot be limited at all, and `freeze` and `lift_freeze` cannot be limited to a folder (`400`); `manage_schedules` is limited like `run`. `folder_id` 0 means any folder; a folder grant also covers the folders inside that folder.

Errors for these routes: `403` when a non-admin touches administrator power, or a grant wider than their own, or a grant of `manage_access`, `manage_connections`, `manage_jobs`, `view_secrets`, `manage_secrets` or `view_audit`, or creating an account, or disabling or enabling a user who is in a group holding more than the caller does; `409` "at least one enabled user must stay in an admin group", or when the thing already exists; `400` "the request names a group or folder that does not exist".

`GET /api/v1/admin/audit` (needs `view_audit`) takes `before` (an entry id) and `limit` (default 50, at most 200), newest first, and these filters, all optional: `actor` (the actor's e-mail address, exact; repeatable, any of the values), `action` (an exact action name, or a prefix ending in a dot: `assistant.` matches `assistant.ask` and `assistant.read`), `target_type` (exact; repeatable) and `target_id` (exact), `q` (text, at most 200 characters: entries holding it, ignoring case, in the actor, action, target type or target id), and `since` (the same forms as [the run list](#get-apiv1runs)). An `action` with anything but lowercase letters, digits, `_` and `.` (at most 100 characters), an `actor` longer than 320 characters and a bad `since` are `400`. The answer:

```json
{"entries": [{"id": 90, "at": "...", "actor_id": 1, "actor": "admin@example.com", "action": "run.create",
              "target_type": "run", "target_id": "14", "detail": {"environment": "dev-02"}}],
 "next_before": 41, "next_after": null, "total": 90}
```

`dir=asc` lists oldest first and pages with `after` (an entry id) in place of `before`; the answer then has `next_after` and a null `next_before`. `before` with `dir=asc`, or `after` without it, is `400`. `total` is the number of entries matching the filters, whatever the page. `GET /api/v1/admin/audit/filters` answers `{"actors": [...], "target_types": [...]}`, the values in the log (an empty target type is left out), sorted without regard to case.

### Freezes

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/freezes` | `view` | `{"active": [...], "ended": [...]}`. Ended freezes are those from the last 30 days, at most 50. |
| `POST /api/v1/admin/freezes` | `freeze` | Creates a freeze. `201`. The permission is checked against the environment and its label in the active inventory; a failure is `403`. |
| `DELETE /api/v1/admin/freezes/{id}` | `lift_freeze` | Lifts it. `204`. Checked against the freeze's environment; for an environment that left the inventory only a grant with no label (unscoped, or naming that environment) counts. |

Create takes `{"environment": "prod-01", "jobs": ["deploy-backend"], "reason": "Release week", "expires_at": "2026-12-05T09:00:00Z"}`. `environment` must be in the active inventory. `jobs` lists job ids that must be registered jobs; leave it out or empty to freeze every job in the environment. An unknown environment or job id is a `400` and nothing is stored, and so is a job whose last good definition does not allow the environment's label (or that has none): `job "<id>" cannot run in environment "<env>" (label "<label>")`. `reason` is required and at most 300 characters; `expires_at` must be in the future and at most 30 days away. A freeze is `{"id", "environment", "jobs", "reason", "created_by", "created_by_name", "created_at", "expires_at", "ended_at", "ended_by_name", "active"}`.

### GET /api/v1/calendar

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/calendar` | `view` | The freezes, change windows, scheduled firings and runs of one time range. `200`. |

Query parameters: `from` and `to` are required RFC 3339 times, with `to` after `from` and at most 62 days later. `environment` (optional, at most 200 characters) keeps one environment; `label` (optional) keeps one label and must be a valid label name (an unknown one returns empty lists). Everyone with `view` gets the same items. The calendar has no run failure detail and no fields that depend on the viewer. A missing or invalid parameter is a `400` with one of these messages: `from and to must be RFC 3339 times`, `to must be after from`, `the range may span at most 62 days`, `environment must be at most 200 characters`, `unknown label "<label>"`.

The response is `{"from", "to", "freezes", "change_windows", "change_windows_truncated", "occurrences", "runs", "runs_truncated", "occurrences_truncated"}`. `from` and `to` are the range in UTC.

- `freezes` are the freezes that overlap the range, oldest start first, at most 500. A freeze is `{"id", "environment", "label", "jobs", "reason", "created_by_name", "starts_at", "ends_at", "active"}`. `starts_at` is when it was made; `ends_at` is when it stopped applying: its lift time if it was lifted before it expired, otherwise its expiry. `jobs` is empty when the freeze covers every job, and `label` is `""` when the environment has left the inventory's label. `active` is true when it is not lifted and has not expired.
- `occurrences` are the next firings of active schedules in the range, from now on, soonest first. Paused and done schedules have none. An occurrence is `{"schedule_id", "name", "job_id", "job_title", "environment", "label", "at", "when"}`, with `when` the timing in words, as `GET /api/v1/schedules` gives it. At most 1000 in all; past that limit `occurrences_truncated` is `true`.
- `runs` are the runs created in the range, oldest first. The newest 500 are kept; past that `runs_truncated` is `true`. A run is `{"id", "kind", "job_id", "job_title", "environment", "label", "state", "via", "schedule_id", "created_at", "started_at", "finished_at"}`, where `started_at` and `finished_at` are `null` until they happen.
- `change_windows` are the bands of the enabled [change windows](#change-windows): one for each open span of a window that falls in the range, clipped to it, oldest start first. They are filtered like the freezes, by `environment` and by `label`. A band is `{"window_id", "name", "environment", "label", "description", "starts_at", "ends_at"}`, with `description` the window's timing in words. At most 1000 bands; past that limit `change_windows_truncated` is `true`.

See [Plan a release with the calendar](how-to/plan-a-release-with-the-calendar.md).

### Calendar feed

A calendar feed is a private link that Google Calendar, Outlook or Apple Calendar fetches for freezes and scheduled runs. See [Subscribe to the calendar](how-to/subscribe-to-the-calendar.md). Each person has one link. The management routes need a signed-in user, as the calendar does.

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/calendar/feed` | `view` | `{"exists", "created_at", "last_used_at"}`. The link itself is never returned here. |
| `POST /api/v1/calendar/feed` | `view`, with a browser session | Makes a new link and replaces the old one, which stops working at once. `201` with `{"url", "created_at"}`, where `url` is the full feed address. The only time the link is returned. A token gets `403` ("Sign in with your browser to make a calendar link"). Audited as `calendar_feed.create` with `replaced`. |
| `DELETE /api/v1/calendar/feed` | `view` | Turns the link off. `204`, or `404` when there is none. Audited as `calendar_feed.revoke`. |

Yumdrake keeps only a hash of the link, so a link cannot be shown again after it is made.

`GET /api/v1/ical/{token}.ics` is the address the calendar app fetches. It is registered outside the session and token checks: **no `Authorization` header is needed, and the link is the credential**. Put the filters in the query string: `environment` (one environment) and `label` (one label), both optional. Without them the feed holds every environment.

- Range: from 30 days ago to 60 days ahead. Runs that already happened are not in the feed, and paused or done schedules have no firings in it. The feed shows at most 100 firings per schedule and 1000 in all, soonest first, so a very frequent schedule shows only its next firings.
- The feed is `text/calendar; charset=utf-8`, with `Cache-Control: private, max-age=300`, `Referrer-Policy: no-referrer` and `X-Robots-Tag: noindex`.
- Every fetch checks the person again. A disabled or deleted person, or a SAML person whose last SSO sign-in is older than `YUMDRAKE_TOKEN_SSO_MAX_AGE`, gets `404`.

| Status | Meaning |
| --- | --- |
| `200` | `text/calendar`: the events, each with a stable `UID` (`freeze-<id>@yumdrake`, and `schedule-<schedule id>-<unix seconds>@yumdrake` for a firing). A freeze is a timed event over its exact period (all-day only when it starts and ends exactly at midnight UTC). A scheduled run is 15 minutes long. |
| `400` | `invalid`: a malformed `label`, an `environment` over 200 characters, or a control character in the request. An unknown environment is not an error: the feed is empty. |
| `404` | `not_found`: an unknown token, a token of the wrong format, a missing `.ics`, a disabled or deleted person, or a stale SSO sign-in. All give the same `404` body. |
| `429` | `too_many_requests`: more than 10 fetches of one person's feed in 10 minutes. `Retry-After` says how many seconds to wait. It can come before the person is checked. |
| `503` | `unavailable`: the rate limit could not be checked (Valkey is down); the message is "The calendar feed is temporarily unavailable". It can come before the person is checked. |

## Change windows

A change window is a recurring span of the week in which runs of one environment, or of every environment with one label, may start. See [Limit changes to change windows](how-to/limit-changes-to-change-windows.md).

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/change-windows` | `view` | `{"windows": [...]}`, every window, `200`. |
| `POST /api/v1/admin/change-windows` | `manage_connections`, and administrator | Creates a window. `201`, answers the window. |
| `PUT /api/v1/admin/change-windows/{id}` | `manage_connections`, and administrator | Changes a window. Takes the same body as create. `200`, answers the window. |
| `DELETE /api/v1/admin/change-windows/{id}` | `manage_connections`, and administrator | Deletes it. `204`. |

A person who is not a global administrator gets `403` on the three admin routes, whatever their grants. An unknown id is `404`.

Create and update take `{"name": "Prod hours", "environment": "prod-01", "label": "", "weekdays": [2, 3, 4], "start": "09:00", "end": "16:00", "timezone": "Europe/Berlin", "enabled": true}`. Exactly one of `environment` and `label` is set. `weekdays` are `0` (Sunday) to `6` (Saturday), one to seven of them, each once. `start` is `HH:MM` from `00:00` to `23:59`; `end` is `HH:MM` from `00:01` to `24:00`, and after `start`, so a window never crosses midnight (make two). `timezone` is an IANA name such as `Europe/Berlin`. `enabled` is `true` when left out. `name` is 1 to 100 characters.

A value that breaks these rules is `400`, with one of these messages: `name must be 1 to 100 characters`, `a change window names either an environment or a label`, `pick at least one weekday`, `<n> is not a weekday (0 is Sunday, 6 is Saturday)`, `<day> is listed twice`, `start "<value>" must be HH:MM, 00:00 to 23:59`, `end "<value>" must be HH:MM, 00:01 to 24:00`, `end must be after start; for a window past midnight make two windows`, or `"<zone>" is not a known time zone; use a name such as Europe/Berlin`. An environment that is not in the active inventory, or a label that is not a valid label name, is also `400`.

A window is `{"id", "name", "environment", "label", "weekdays", "start", "end", "timezone", "enabled", "description", "open_now", "next_opens_at", "created_by_name", "created_at", "updated_at"}`. `environment` is `""` for a label window and `label` is `""` for an environment window. `description` is the timing in words, for example `Tue-Thu 09:00-16:00 Europe/Berlin`. `open_now` is whether the window is open at the time of the answer (`false` when disabled). `next_opens_at` is the start of its next open span, or `null` when it is open now or disabled.

Each create, change and delete is written to the audit log as `change_window.create`, `change_window.update` and `change_window.delete`.

## Schedules

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/schedules` | `view` | `{"schedules": [...]}`. Optional filters: `job` (a job id), `environment`, `owner` (a user id), `state` (`active`, `paused` or `done`). |
| `GET /api/v1/schedules/{id}` | `view` | One schedule with `firings`: its last 50, newest first. |
| `POST /api/v1/schedules` | `manage_schedules` and `run` | Creates one, owned by the caller. `201`. |
| `PUT /api/v1/schedules/{id}` | `manage_schedules` and `run` | Replaces its settings and makes the caller the owner. |
| `POST /api/v1/schedules/{id}/pause` | `manage_schedules` | Pauses it. |
| `POST /api/v1/schedules/{id}/resume` | `manage_schedules` | Resumes it; `409` for a done schedule, and for one whose owner is disabled. |
| `DELETE /api/v1/schedules/{id}` | `manage_schedules` | Deletes it. `204`. |

Permissions are checked against the schedule's environment, its label and the job's folder; the route needs the action somewhere, and a failure for the actual target is `403`. Create and update take `{"name", "job", "environment", "selection", "inputs", "kind", "weekdays", "time", "once_at", "timezone"}`: `job` is the job id; `selection` and `inputs` have the same shape as in `POST /api/v1/jobs/{id}/runs` (a schedule returns `inputs` as an object of texts, `{}` when none): the inputs are checked on saving and the schedule keeps the final values, defaults filled in, and a refusal lists its `problems` as the run does; `kind` is `once` or `weekly`; a weekly schedule takes `weekdays` (0 is Sunday to 6 is Saturday) and `time` (`HH:MM`), a one-off takes `once_at` (an instant in the future, at most 365 days ahead); `timezone` is an IANA name such as `Europe/Berlin`. An empty or over-long name (at most 100 characters) is a `400`. A schedule that is refused for any other reason answers `422` with the reason: a job that needs approval in the environment (`This job needs approval in <environment>, so it cannot be scheduled.`), an invalid selection, a time in the past, no weekday, an unknown time zone, or 50 schedules already owned.

The `selection` of a schedule may carry `config_branch` per group, as a run's does; a firing plans its run with that branch. The check above is made again at each firing, against the inventory of that moment: if the group's services no longer have env files in the environment, the firing is `refused` with that reason and creates no run. A schedule is `{"id", "name", "job_id", "job_title", "environment", "label", "selection", "inputs", "kind", "weekdays", "time", "once_at", "timezone", "when", "state", "pause_reason", "owner_id", "owner_name", "next_fire_at", "last_firing", "can_manage"}`. `when` is the timing in words, `state` is `active`, `paused` or `done`, and `can_manage` says whether the caller may pause, resume, edit and delete it. A firing is `{"outcome", "reason", "fired_at", "run_id"}` with `outcome` one of `created`, `missed`, `skipped` and `refused`. See [Schedule a run](how-to/schedule-a-run.md).

## Triggers

A job file's `triggers` block is shown with whether a person has switched each trigger on. `{id}` is the job's id.

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/jobs/{id}/triggers` | `view` | `{"triggers": [...]}`: each declared trigger with `state` (`off`, `active`, `paused`), `off_reason`, `owner_name`, `fire_url` (a webhook, once on), `poll_error`, `last_firing`, `can_enable` and `can_manage`. |
| `GET /api/v1/jobs/{id}/triggers/{name}` | `view` | One trigger with `firings`: its last 20, newest first. |
| `POST /api/v1/jobs/{id}/triggers/{name}/enable` | `run` for the trigger's environment | Switches it on and makes the caller its owner. Audited as `trigger.enable`. A `new-version` trigger lists and records the versions that exist during the call and starts nothing; if they cannot be listed it answers `503` with the reason and the trigger stays as it was. |
| `POST /api/v1/jobs/{id}/triggers/{name}/disable` | owner, or `manage_schedules` | Switches it off (`trigger.disable`). |
| `POST /api/v1/jobs/{id}/triggers/{name}/pause` and `/resume` | owner, or `manage_schedules` | Pauses or resumes it. |

### Webhook requests

`POST /api/v1/triggers/{id}/fire` is the only write in the API that needs no session and no token: the signature is the credential.

- `X-Yumdrake-Timestamp`: the time of the request in Unix seconds, at most 5 minutes from the server's clock.
- `X-Yumdrake-Signature`: `sha256=` and the lowercase hex of the HMAC-SHA256, with the secret's value as key, of the bytes `<timestamp>.<raw body>` (the timestamp as written in the header, a dot, then the body exactly as sent). The timestamp is therefore signed.
- Body: at most 16 KiB of JSON, `{"versions": {"<group>": "<version>"}, "inputs": {"<name>": "<value>"}}`, both optional. Any other field is refused. The versions must exist and the inputs follow the job's declarations; the body cannot choose the environment, the services or the job. Given `inputs` replace, name by name, the ones stored with the trigger, and are checked against the job's declarations like a person's.

Answers: `202` with `{"run": {"id", "url"}}` when a run was created; `401` for anything wrong with the signature, the timestamp, an unknown or not-webhook trigger id, or a secret that cannot be read (the answer is identical, with no hint which); `413` for a body over 16 KiB; `429` over 10 signed requests a minute per trigger; `409` for a replay (the same signed timestamp and body is accepted once) and when the owner may no longer run the job, a freeze applies or the values are refused, with the reason in the message. A firing that the job's requires rule refuses answers `409` with the same body as a run creation: code `conflict`, message `the run is not allowed by requires`, and the refusal lines in `error.problems`.

## The assistant

The assistant answers questions about runs, jobs, approvals and failures for a person who holds the `use_assistant` grant. It reads with that person's own permissions and is read-only: it proposes a [card](#cards-from-the-assistant) for an action, and the action runs only when the person confirms it. The routes below exist only when the orchestrator has the assistant's URL and shared key; without them they answer `404`. While an administrator has the assistant switched off, the chat and the conversation routes answer `404` too.

| Method and path | Permission | Does |
| --- | --- | --- |
| `GET /api/v1/assistant/status` | `view` | Always `200`: what the web may show. `available` is false when the assistant is not configured; `may_use` is true for a browser session that holds `use_assistant` somewhere. |
| `POST /api/v1/assistant/chat` | `view`, and `use_assistant` on the target | Starts one turn and answers an event stream. Browser sessions only; a token gets `403`. |
| `GET /api/v1/assistant/conversations` | `view` | The caller's own conversations, newest first. |
| `GET /api/v1/assistant/conversations/{id}` | `view` | One of the caller's conversations, with its messages. `404` for another person's or an unknown one. |
| `DELETE /api/v1/assistant/conversations/{id}` | `view` | Deletes one of the caller's conversations. `204`; `404` as above. |
| `POST /api/v1/assistant/palette` | `view`, and `use_assistant` for the person | Turns plain words from the command palette into a run form to fill in. Browser sessions only; a token gets `403`. Nothing runs. |
| `GET /api/v1/admin/assistant` | `manage_connections`, administrators only | The settings, the month's spend, the names of the environment's keys, the secret prefix, the labels and the looked-up `prices`. |
| `PUT /api/v1/admin/assistant` | the same | Saves the settings. Audited as `assistant.settings.update`. |
| `POST /api/v1/admin/assistant/test` | the same | Asks the chosen provider and model for a one-line reply. |
| `POST /api/v1/admin/assistant/prices/refresh` | the same | Looks the prices of the current models up now and answers the `prices` block. |

### GET /api/v1/assistant/status

```json
{"available": true, "enabled": true, "may_use": true, "level": "explain", "provider": "bedrock",
 "models": {"fast": "anthropic.<model-id>", "deep": "anthropic.<model-id>"},
 "day_used": 12000, "day_cap": 400000, "month_exhausted": false}
```

`level` is `explain` (answers only) or `suggest` (answers and cards). `day_used` and `day_cap` are the person's units used today, in the installation's time zone. When `enabled` is false, `provider` and `models` are empty strings.

### POST /api/v1/assistant/chat

```json
{"task": "explain_failure", "message": "Explain this failure",
 "context": {"page": "run", "run_id": 4812}, "conversation_id": null}
```

- `task` is one of `explain_failure`, `plan_summary`, `ask`, `explain_job`, `explain_sync`, `what_changed` or `check_deploy`.
- `context.page` is one of `run`, `approval`, `job`, `inventory`, `service`, `overview`, `queue` or `other`. `run_id` is required for `explain_failure`, `plan_summary` and `what_changed`, and `job_id` for `explain_job`. `check_deploy` needs `run_id`, or `service` (at most 200 characters) together with `environment`; a `service` context is checked with `use_assistant` on that environment and its label's data policy.
- `message` is 1 to 4000 characters. `conversation_id` is empty, or the id of one of the caller's conversations (a UUID).

The answer is `200` with a `text/event-stream` body. Each event has an `event:` name and a JSON `data:` line:

| Event | Data | Meaning |
| --- | --- | --- |
| `meta` | `conversation_id`, `provider`, `model` | Always first. |
| `tool` | `name`, `args`, `status` | A read the assistant made. `status` is `ok`, `denied` or `policy` (the read was refused by permission or by the data policy) or `error`. |
| `text` | `delta` | A piece of the answer text. |
| `cite` | `citation` | A citation: `n`, `handle`, `kind` (`log`, `config`, `doc`, `run`, `audit` or `job`), `quote`, and where it points, such as `run_id`, `leg_id` or `seq`. |
| `card` | `card` | A proposed action: `id`, `kind` (`run`, `rerun_failed` or `cancel`), `run_id` or `job_id`, `params`, `reason`. Only at level `suggest`. |
| `risk` | `level` (`low`, `medium` or `high`), `note` | The risk note of a plan summary. |
| `usage` | `in`, `out` | The tokens of one model call. |
| `error` | `code`, `message`, `provider` | The turn failed. It names the provider and never shows a stack trace. |
| `done` | `reason` | Always last, for example `complete` or `error`. |

Errors, before any part of the answer is sent:

| Status | `code` | When |
| --- | --- | --- |
| 400 | `invalid` | The body breaks one of the rules above. |
| 403 | `forbidden` | A token, or the person may not use the assistant on the target. |
| 403 | `data_policy` | The run's label may not be sent to the active provider. The message says so. The assistant shows it and does not retry. |
| 404 | `not_found` | The run or job in the context does not exist. |
| 429 | `assistant_budget` | The person's allowance for the day, or the month's spend cap, is used up. The message says which and when it resets. |
| 429 | `too_many_requests` | The person already has two answers in progress, or the server has 50 (`Retry-After: 5`). |
| 503 | `assistant_unavailable` | The assistant failed before it sent any part of the answer. |

For the assistant's own reads of a run, its log and its plan, `data_policy` is also the `403` answer when the run's label may not be sent to the active provider.

### Cards from the assistant

A card is a proposal. Nothing runs until the person confirms it in the web, which then sends the card's `id` in the header `X-Yumdrake-Assistant-Card` on the request the card stands for:

- `run`: `POST /api/v1/jobs/{id}/runs`
- `rerun_failed`: `POST /api/v1/runs/{id}/rerun-failed`
- `cancel`: `POST /api/v1/runs/{id}/cancel`

The server accepts the card only when it belongs to the caller, has not been used, is of that kind and target, and was made within the last 24 hours. Then the new run's `via` is `assistant` (for `run` and `rerun_failed`; a cancel has no `via`, and its audit entry names the card instead). A missing, wrong, used or expired id never blocks the action: it goes ahead as the person's own action, with `via` `web`. The header never grants anything; the permission, the plan, approval and freezes apply as for any request. A bearer token that sends the header is recorded as `cli`.

### POST /api/v1/assistant/palette

```json
{"text": "deploy web 1.4.2 to qa"}
```

`text` is 1 to 300 characters. The assistant uses the fast model, in one call, and it may only fill the run form: it reads the words into a job, an environment, input values and versions. Nothing runs. The answer is `200` with `{"outcome", "message", "matches"}`:

- `outcome` is `fill` (one match to open filled in), `choose` (one or two matches for the person to pick from, when the assistant is unsure) or `none` (`message` says why).
- Each match has `job_id`, `job_title`, `environment`, `inputs` (input values by name, accepted by the job's rules), `selection` (`{"group", "version", "services"}`, where `services` is empty for all of the group's services), `unresolved` (`{"field", "value", "reason"}`, what was not filled in, with `field` as `input <name>`, `group <id>` or `service <group>/<name>`) and `confidence`.

The server drops any job or environment the person may not start or the data policy does not allow, and never fills a value the job's rules refuse. It counts against the same budget and per-person limits as the chat, is shown as task `palette_ask` in the usage screens, and is audited as `assistant.palette` without the text.

Errors, before any answer. The checks run in this order, and the first that fails answers: `404` (not set up or switched off), `403` (no browser session), `400` (the text), `403` (no assistant access), `429` (budget, then answers in progress).

| Status | When |
| --- | --- |
| 404 | The assistant is not set up or is switched off. Checked first. |
| 403 | No browser session, or the person has no assistant access. |
| 400 | `text` is empty, longer than 300 characters or not a string. |
| 429 | The monthly budget or the person's daily allowance is used up, or answers are already in progress: two for the person, or the installation-wide cap. |
| 503 | The assistant service cannot be reached. |

### GET /api/v1/assistant/conversations

Answers the caller's conversations as summaries of `id`, `task`, `title` and `updated_at`, newest first. `GET /api/v1/assistant/conversations/{id}` adds `context` and `messages`; each message has `role` (`user` or `assistant`), `text`, `tools`, `citations`, `cards` and, for a plan summary, `risk`.

### GET /api/v1/admin/assistant

```json
{"settings": {"enabled": false, "level": "explain", "provider": "bedrock"}, "month_used_usd": 0.0296,
 "env_keys": ["..."], "secrets_prefix": "...", "labels": ["dev", "prod"],
 "prices": {"checked_at": "...", "fast": {"model": "...", "in": 1.1, "out": 5.5, "source": "aws_price_list", "rate": "regional", "state": "live", "fetched_at": "...", "error": ""}, "deep": {"...": "..."}}}
```

`settings` has `enabled`; `level` (`explain` or `suggest`); `provider` (`bedrock`, `anthropic`, `openai` or `gemini`); `providers` (`bedrock` with `region`, and each key provider with `key_secret`, the name of a secret); `models` (`fast` and `deep`); `prices` (legacy: prices an older version let an administrator type; the field is accepted and kept but no longer used, see `prices` below); `policy` (`default` and `labels`, each `{"send", "redact"}`, where `send` is `bedrock_only`, `any` or `none`); and `budget` (`monthly_usd`, `daily_units` and `turn_units`). A label with no row gets `bedrock_only` with redaction on. Defaults: disabled, level `explain`, provider `bedrock`, budget 150 dollars a month (0 to 1000), 200 000 units a person a day (1000 to 1 000 000), 60 000 units an answer (1000 to 200 000). One unit is one token, input plus output.

`env_keys` is `[]` and `secrets_prefix` is empty when the assistant cannot be asked for them.

`prices` (outside `settings`) is what the models cost, looked up and never typed: `checked_at` is the last lookup (`null` if none), and `fast` and `deep` each have the `model`, `in` and `out` in US dollars per million tokens, the `source` (`aws_price_list`, `openrouter`, `manual` for a price typed in an older version, or `none`), the Bedrock `rate` (`global` or `regional`), the `state` (`live`, `stale` after 48 hours, `missing` or `free`), when it was `fetched_at` and, if the last lookup failed, why (`error`). A `stale` price is still used. With a `missing` price, answers run and their cost is filled in when a price arrives.

### PUT /api/v1/admin/assistant

Takes the settings object and answers the saved settings. `400` with `invalid` for a Bedrock model id that starts with neither `anthropic.` nor `global.anthropic.` (other inference profiles such as `us.` or `eu.` and ARNs are refused), or a secret name without the assistant's prefix (`secrets_prefix`). A monthly cap needs no prices. When the provider, the Bedrock region or a model changes, the prices are looked up before the answer; a failed lookup does not fail the save. `503` `assistant_unavailable` when the assistant cannot be asked for its keys. Nothing is saved on a refusal and no audit entry is written.

### POST /api/v1/admin/assistant/test

Takes `{"provider", "model", "config"}`, checked by the same rules as the settings. Answers `200` with `{"ok", "reply", "error"}`; `503` `assistant_unavailable` when the assistant cannot be reached.

### Usage and activity

These five routes feed the administrator's usage screens (see [The assistant's usage screens](operations.md#usage-and-activity) in the operations guide). They are for administrators only, with `manage_connections`: anyone else gets `403`, and so does a bearer token. When the assistant is not configured they answer `404`.

| Method and path | Does |
| --- | --- |
| `GET /api/v1/admin/assistant/usage` | The period's totals, days, tasks, cards, reads, people, groups and alerts. |
| `GET /api/v1/admin/assistant/usage/people/{id}` | One person's days and tasks in the period. |
| `GET /api/v1/admin/assistant/usage/groups/{id}` | One group's days and tasks, and its members' spend (`member_costs`). Counts only the group's members. |
| `GET /api/v1/admin/assistant/activity` | One page of answers, newest first. |
| `GET /api/v1/admin/assistant/activity.csv` | Every answer in the period, as CSV. |

Query parameters:

- `period`: `this_month` (the default), `last_month`, `7d` (the last seven days, today included) or `30d` (the last thirty days, today included). Any other value is `400` with `invalid`. The usage routes and the activity routes take it.
- `outcome` (activity and activity CSV): how the answer ended: `open`, `done`, `error`, `cancelled`, `budget` or `timeout`. Any other value is `400`.
- `user` (activity and activity CSV): a user id. Only that person's answers are listed.
- `before` (activity only): the `next` value of the previous page. Leave it out for the first page.
- `limit` (activity only): the number of answers on a page. The default is 50 and the maximum is 500.

`GET .../usage/groups/{id}` answers `404` for an unknown group, and `GET .../usage/people/{id}` for an unknown person. `{id}` must be a positive integer on both detail routes; anything else is `400`.

The usage answer has these fields. Money is US dollars. `days` are `YYYY-MM-DD` in the installation's time zone.

- `period`: `key`, `from` and `to`, both inclusive.
- `monthly_cap_usd` and `daily_limit_units`: the current limits.
- `projected_usd`: the projected month's spend. Set for `this_month` only; `null` otherwise.
- `totals`: `answers`, `finished`, `cost_usd`, `units_in`, `units_out`, `active_people`, `granted_people`, `cost_per_answer_usd`, `units_per_answer`, `median_seconds` and `p90_seconds`.
- `outcomes`: the count of each outcome.
- `days`, one per day of the period: `day`, `answers`, `units` and `cost_usd`.
- `tasks`: `task`, `answers` and `cost_usd`.
- `models`: one row per model slot and model, most cost first: `slot` (`fast` or `deep`; the digest and the palette count as fast), `model`, `answers`, `cost_usd`, `units_in` and `units_out`.
- `cards`: one row per kind (`run`, `rerun_failed`, `cancel`): `kind`, `suggested`, `opened` (cards a person opened to review) and `used`.
- `reads`: `total`, `logs`, `runs`, `definitions` and `other`.
- `people`: `user_id`, `name`, `email`, `groups`, `answers`, `cost_usd`, `units_today`, `limit_hits` and `last_at`.
- `groups`: `group_id`, `name`, `members`, `active`, `answers`, `cost_usd`, `limit_hits` and `top_task`.
- `alerts`: `kind` (`over_pace`, `error_burst` or `limit_reached`), `severity` (`warning` or `error`), and the fields that kind sets: `projected_usd`; `day` and `count`; or `user_id`, `name` and `count`.

A person's or a group's answer has `period`, `days` and `tasks`. A group's answer also has `member_costs`, with the same fields as `people`.

In an activity item, `run_id` and `job_id` are left out when the answer was not about a run or a job. In a group's answer, `member_costs` is left out when it is empty.

The activity answer has `items` and `next`. Each item has `request_id`, `user_id`, `name`, `started_at`, `ended_at` (`null` while open), `task`, `provider`, `model`, `run_id`, `job_id`, `reads`, `units`, `cost_usd`, `outcome` and `card_used` (the kind of the card that was used, or `""`). `next` is the cursor for `before=`, and `""` on the last page. The cursor is opaque: pass it back as it came.

The CSV has a header row, then one row per answer in the period, newest first. Its columns are:

`started_at, person, email, task, run_id, job_id, reads, units_in, units_out, cost_usd, seconds, outcome, card_used, model, feedback`

`feedback` is `helpful`, `not_helpful`, or empty when the person did not rate the answer.

The file is named `assistant-activity-<from>-<to>.csv`. It never holds the text of a question or an answer.

## Health and system endpoints

The orchestrator also serves, on its HTTP port, `GET /healthz` (always `200` `{"status":"ok"}`) and `GET /readyz`. See [Operations](operations.md#health-endpoints).
