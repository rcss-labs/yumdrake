# Send run events to your own system

This is Yumdrake calling **out**. The opposite, a caller starting a run with a signed request, is a `webhook` trigger: see [Start a run from a trigger](start-a-run-from-a-trigger.md).

A job can post a JSON message to an address of yours when a run asks for approval, starts, finishes or is refused, and can choose which of these events are sent at all. You need a way to change the job file (a pull request), and a receiver that answers `2xx` over `https`.

## 1. Choose the events

`notify.on` lists the events. It applies to Slack and to the webhook. Leave it out to send every event.

```yaml
notify:
  slack: "#deployments"
  on: [failed, needs_reconciliation]
  webhook:
    url: https://hooks.example.com/yumdrake
    secret: deploy_hook_key
```

The events are `approval_requested`, `approved`, `rejected`, `approval_expired`, `started`, `succeeded`, `partially_succeeded`, `failed`, `cancelled` and `needs_reconciliation`, and `schedule_refused` for a schedule that was refused (Slack only: there is no run to tell about). Approval messages that `approval.slack` sends to a channel of its own are not filtered by `on`.

## 2. Sign the calls (recommended)

Do not put a token in the address: the whole job file, with its path, is visible to everyone who can read the repository or the job, and the web page shows the host only as a courtesy. Use `secret` instead.

1. Store a random value in AWS Secrets Manager under the prefix Yumdrake may read (see [Manage secrets](manage-secrets.md)).
2. Add it in **Admin, Secrets** with a name, for example `deploy_hook_key`.
3. Name it in `notify.webhook.secret`.

The orchestrator needs `secretsmanager:GetSecretValue` on that secret, as the runner does for the secrets of steps. A run is refused when the named secret is not defined.

## 3. What the receiver gets

Yumdrake sends a `POST` with `Content-Type: application/json`. The body, version 1:

```json
{
  "version": 1,
  "event": "failed",
  "job": { "id": "deploy-api", "title": "Deploy the API" },
  "run": { "number": 12, "url": "https://yumdrake.example.com/runs/12" },
  "environment": "prod-01",
  "status": "failed",
  "requester": "Ada",
  "groups": [{ "label": "Backend", "version": "1.2.3", "services": 4 }],
  "at": "2026-12-04T09:30:00Z",
  "reason": "a service failed"
}
```

`reason` is present for `failed`, and for `succeeded` when steps with `allow_failure` failed: the status stays `succeeded` and `reason` then reads `Succeeded with warnings: ...`. `allowed_failures` is present only in that case: a list of `{"step": "warm-cache", "service": "api"}`, one for each leg that failed without failing the run, and it is left out when none did. `restore_run` (the number of the restore run) is present when Yumdrake started a restore for the failed run by itself (`on_failure`). `final: true` is present on the second message of a run that was announced as `needs_reconciliation` first and then reached its final state after failure steps or an automatic restore: it carries the final outcome as the same event names as always (for example `failed`), so check `final` to tell it from the earlier message. It is filtered by `notify.on` by that outcome, exactly like the first one. The body holds no secret and no log line. New fields may be added to version 1; a field is removed or changed only with a new `version`.

With a secret, the header `X-Yumdrake-Signature: sha256=<hex>` carries the HMAC-SHA256 of the exact bytes of the body, keyed with the secret's value. Compute it over the raw body before parsing it, and compare in constant time:

```python
expected = "sha256=" + hmac.new(secret, raw_body, hashlib.sha256).hexdigest()
ok = hmac.compare_digest(expected, request.headers["X-Yumdrake-Signature"])
```

## 4. Delivery

- A call that does not answer `2xx` within 10 seconds is tried again, with waits growing from 1 to 15 minutes, up to 12 tries, and given up after 24 hours at most. Make the receiver safe to call twice with the same `event` and `run.number`.
- A redirect is not followed and counts as a failure. The answer is not stored.
- Webhook calls and Slack messages are delivered separately: a receiver that is down does not hold back Slack, and the other way round.
- When a call is given up, the run page says `Webhook not delivered: HTTP <status>` for an answer, `Webhook not delivered: could not reach the address` for any connection, name, TLS, timeout or refused-address problem, and `could not sign the request` when the secret cannot be read. The cause is in the orchestrator's log only.
- The address is checked again when the call is made. Loopback, link-local, metadata, unspecified and **private** addresses (`10/8`, `172.16/12`, `192.168/16`, `100.64/10`, `fc00::/7`) are refused. A receiver inside your network needs a host name that the operator lists in `YUMDRAKE_WEBHOOK_ALLOW` on the orchestrator; an IP address of a private network is always refused in the job file.
- Calls to different receivers go out a few at a time, so one receiver that hangs does not hold back the others, or Slack.
- Upgrade every orchestrator before a job uses `notify.webhook` (see [Upgrades](../operations.md#upgrading-to-webhooks-notifywebhook-upgrade-every-orchestrator-first)).
