# Troubleshooting

Start with **Admin, System health** (it lists problems in words) and the run's log. For service logs, `docker compose logs <service>` or CloudWatch Logs. See [Read logs and the System health page](how-to/read-logs-and-system-health.md).

## Installation and start-up

| Symptom | Likely cause and fix |
| --- | --- |
| `required variable ... is missing a value` | A variable in `.env` is unset. Compare with `.env.example`. |
| `docker compose` rejects `!reset` | Compose is older than v2.24. Upgrade Docker. |
| A service exits with `config: YUMDRAKE_...: ...` | The message names the variable and why. All problems are listed at once. The value is never echoed. See [Configuration](configuration.md). |
| `is still the <placeholder> from .env.example` | A password in `.env` was not replaced. |
| `is a public key from the repository; it is allowed only with YUMDRAKE_ENV=dev` | You used the demo's or the development stack's encryption key. Generate your own with `openssl rand -base64 32`. |
| The orchestrator refuses `YUMDRAKE_ENV=dev` | `dev` is allowed only when `YUMDRAKE_PUBLIC_URL` is on `localhost` or `127.0.0.1`. |
| `orchestrator` stays `starting` or unhealthy | `docker compose logs orchestrator`. A wrong database or Valkey password shows there. |
| Runners wait for the schema | The orchestrator has not finished its migrations. Wait, or read its log. |
| A service is `unhealthy` | `docker compose logs <service>`; most often a wrong password in `.env`. |
| No certificate, Caddy ACME errors | The DNS name does not point at this host, or ports 80 and 443 are not reachable. `docker compose logs caddy`. |
| `YUMDRAKE_ARTIFACT_BUCKET or YUMDRAKE_ARTIFACT_DIR is required` | The runner needs exactly one of them. |
| `YUMDRAKE_LOG_BUCKET cannot be combined with YUMDRAKE_LOG_ARCHIVE_DIR` | Set only one archive. |
| `YUMDRAKE_HEARTBEAT must be shorter than YUMDRAKE_LEASE` | Lower the heartbeat or raise the lease. |

## Signing in

| Symptom | Likely cause and fix |
| --- | --- |
| Sign-in fails with an origin error ("cross-origin request refused") | `YUMDRAKE_PUBLIC_URL` does not match the address in the browser, including the port. A script must send `Origin: <public URL>`. |
| "invalid email or password" for a right password | The user is disabled, or is a `saml` user (SSO users cannot use a password). |
| `429` "too many failed sign-ins" | 5 attempts for that email from your client address, 20 sign-in requests from it, or 100 for the email from all addresses, in 15 minutes. Behind a proxy, check `YUMDRAKE_TRUSTED_PROXIES`. Wait, or run `unlock` on the host; see [Operations](operations.md#orchestrator-and-runner-commands). |
| `503` "Sign-in is temporarily unavailable" | Valkey is down, or too many sign-ins are being checked. CLI tokens keep working. |
| After SSO, no permissions | The identity provider's groups are not mapped; see [Set up SSO](how-to/set-up-sso.md). |
| SSO fails at the identity provider | Not signed with SHA-256 or better, an encrypted assertion, or an IdP-initiated sign-in. |
| The CLI says "Sign in again with SSO: yumdrake login" | Your last SSO sign-in is older than `YUMDRAKE_TOKEN_SSO_MAX_AGE`. Run `yumdrake login`. |
| The CLI says the config file can be read by other users | `chmod 600` the file it names. |
| The CLI refuses a plain `http://` server | Use HTTPS, or `--insecure-http` for a test host. |

## Syncing and jobs

| Symptom | Likely cause and fix |
| --- | --- |
| The inventory is "rejected" | A problem in your YAML. The page lists each with file and line. Run `yumdrake validate`. The last good inventory stays active. |
| A job cannot run, "has problems or was never read" | The job file has problems, or the inventory is missing. Open the job to see them. |
| A sync error next to a source | GitHub could not be reached or refused the token. Check **Admin, GitHub**. |
| `service "x" must equal the file name` | The file `services/x.yaml` has a different `name`. |
| `aws_account ... must be written as a quoted string` | Quote the account ID. |
| A new commit does not show up | Syncing runs every `YUMDRAKE_SYNC_INTERVAL` (60 seconds). Use a sync button, or wait. |

## Plans and runs

| Symptom | Likely cause and fix |
| --- | --- |
| The run cannot be created: an account is not connected | Connect the environment's AWS account, and the account of each ECR repository. See [Connect an AWS account](how-to/connect-an-aws-account.md). |
| `422` "the selection cannot be planned" | The selection names an unknown group, service or environment, or one the job's labels do not allow. The response lists each problem. |
| Plan check "image exists" fails | The tag is not in ECR, or the discovery role cannot read the repository. |
| Plan check "service exists" fails | The ECS service ARN is wrong, or the role cannot see it. |
| Plan check "config source" fails | The env file path or the branch for the version does not exist. Only environments with `config_fallback` on (the default for label `dev`) fall back to the `dev` branch. |
| Plan check "destination readable" or "write permission" fails | The deployment role cannot read or write the S3 destination, or the bucket's KMS key is not allowed. |
| The run is `resolving` for a long time | No runner is running, or none can reach Valkey or the database. See System health. |
| The run is `queued` with "frozen: ..." | A [freeze](how-to/freeze-an-environment.md) applies. |
| The run is `queued` and another run is named | Another run holds the same ECS service or config destination. It will go on when that run finishes. |
| "waiting for capacity in <env>" | The per-environment or per-account limit is reached. |
| "The plan changed. Reload and review it again." | The run was planned again after you opened it. Reload and approve the new plan. |
| The run ends `invalidated` | The environment changed between the plan and the start. Plan again. |
| The run ends `expired` | Nobody started it within an hour, or nobody approved it in time. |
| The run is `needs_reconciliation` | A leg ended `unknown`. See [Handle a failed or unknown run](how-to/handle-a-failed-or-unknown-run.md). |
| A run was in flight during an upgrade or restart | It is resumed by another runner or ends `unknown`; check the run page. |
| "the person who started the run no longer has permission" | The requester was disabled or lost `run` while the run waited. |

## Data and encryption

| Symptom | Likely cause and fix |
| --- | --- |
| After a restore, connections cannot be decrypted | One of the local secret keys (`YUMDRAKE_LOCAL_SECRET_KEY`, `YUMDRAKE_LOCAL_SHARED_SECRET_KEY`, `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY`) is not the one used when the data was written. |
| Old logs are not readable | The archive was written with another key, or the archive volume was not restored. |
| A restore run says "config copy expired" | Config copies are kept 30 days. Only the task definition is restored. |
| In `kms` mode: `AccessDenied` on decrypt | The role is not allowed for that purpose, or the key policy blocks it. See [Security](security.md#encryption-and-kms-purposes). |

## Notifications

| Symptom | Likely cause and fix |
| --- | --- |
| No Slack messages | The job has no `notify.slack`, no token is stored, the bot is not in the channel, or Slack revoked the token. See System health, Connections. |
| Messages are late | They are sent every `YUMDRAKE_NOTIFY_INTERVAL` (5 seconds) and retried; look at Notifications on System health. |

## Behind a proxy

| Symptom | Likely cause and fix |
| --- | --- |
| The run page does not update live | The proxy buffers or closes the event stream. Disable buffering for `/api/v1/runs/*/events` and raise the idle timeout (the Terraform example uses 300 seconds). |
| Everyone appears to sign in from the same address, or everyone gets `429` at once | `YUMDRAKE_TRUSTED_PROXIES` does not list your proxy, so every client looks like the proxy and shares one set of sign-in limits. See [Behind a proxy](operations.md#behind-a-proxy). The other sign-in routes have no limit of their own; rate limit them at the proxy. |

If none of this helps, collect the orchestrator and runner logs around the time of the problem (without secrets) and open an issue. For a security problem, see [Security](security.md#reporting-a-vulnerability).
