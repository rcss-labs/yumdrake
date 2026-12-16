# Start a run from a trigger

A `webhook` trigger is a request **to** Yumdrake that starts a run. It is not the `notify.webhook` of a job, which is Yumdrake calling **out** to your system about a run: see [Send run events to your own system](send-run-events-to-your-own-system.md). A run a trigger started announces itself through `notify` like any run, and its `requester` is the person who switched the trigger on.

A trigger starts a run for you: when a new version appears, or when your pipeline sends a signed request. The run is an ordinary run, requested by the person who switched the trigger on, and passes every check a run they pressed themselves would.

## Declare it

```yaml
triggers:
  - name: new-backend
    on: new-version
    group: backends
    match: '^1\.\d+\.\d+$'
    environment: dev-02
  - name: from-pipeline
    on: webhook
    environment: dev-02
    secret: pipeline_hook_key
```

All fields are in the [YAML reference](../yaml-reference.md#triggers).

## Switch it on

Nothing happens until a person who may run the job in that environment switches the trigger on: the **Triggers** tab of the job, or `yumdrake triggers enable JOB NAME`. That person becomes its owner and the action is in the audit log. Switching on never starts a run: a `new-version` trigger records the versions that exist now, listing them during the switch-on itself (if they cannot be listed, the switch-on is refused with the reason and the trigger stays off), and reacts only to later ones that are the newest by the source's order. A later version that sorts older than the newest version the source lists now (a `1.2.1` hotfix while `1.3.0` is listed) is recorded as known and starts nothing; the firing history says `not started: 1.2.1 is older than 1.3.0`. Re-publishing an older version never starts a run. If the file changes the trigger, it is switched off again. Resuming a paused `new-version` trigger looks at the versions during the resume itself (and is refused with the reason if they cannot be listed): versions published while it was paused are recorded as known and start nothing, and one published after the resume starts a run.

If the owner loses the right to run the job, is disabled or hits a freeze, a firing is refused and the reason is shown with the trigger's last 20 firings.

Each firing is also checked against the job's `requires` rule, as a run started by hand is. A refused firing is recorded with the reason `the job's requires rule is not met: ...`, followed by the lines that say what is missing. A `new-version` trigger on a job whose rule applies to the trigger's environment will normally be refused, because the new version has not run in the required environment yet. Such a trigger does not fire again for that version.

## Webhook requests

Put a long random value in Secrets Manager, add it as a [secret entry](manage-secrets.md) and give the entry's name as `secret`. Yumdrake holds only the reference: the orchestrator reads the value with its own role, as it does for the secret of a `notify.webhook`. The secret must be in the secrets account under the secrets prefix, and the role needs `secretsmanager:GetSecretValue` there (`enable_webhook_secrets` in the Terraform example). The value is read to check each signature and kept in memory for a minute. Use a secret made only for this trigger: anyone can send requests to the address, so a short or guessable value, or one that a `run-code` step also uses, could be guessed by trying signatures.

The request is `POST <fire_url>` (shown on the trigger once it is on) with two headers:

- `X-Yumdrake-Timestamp`: Unix seconds, within 5 minutes of the server's clock.
- `X-Yumdrake-Signature`: `sha256=` followed by the hex HMAC-SHA256 of the bytes `<timestamp>.<raw body>`, keyed with the secret's value. The body must be signed exactly as sent.

The body is at most 16 KiB: `{"versions": {"backends": "1.4.2"}, "inputs": {"reason": "hotfix"}}`. Both are optional. Given `inputs` replace, name by name, the values stored with the trigger, and are checked like a person's; a group that needs a version and is not named gets its newest matching version. The body cannot set the environment, services or job. A trigger cannot choose an env config branch: it reads the branch named like the version.

```sh
URL='https://yumdrake.example.com/api/v1/triggers/9/fire'
KEY="$(aws secretsmanager get-secret-value --secret-id "$SECRET_ARN" --query SecretString --output text)"  # the entry's ARN
BODY='{"versions":{"backends":"1.4.2"}}'
TS="$(date +%s)"
SIG="$(printf '%s.%s' "$TS" "$BODY" | openssl dgst -sha256 -hmac "$KEY" -hex | sed 's/^.* //')"
curl -sS -X POST "$URL" \
  -H "X-Yumdrake-Timestamp: $TS" \
  -H "X-Yumdrake-Signature: sha256=$SIG" \
  -H 'Content-Type: application/json' \
  --data-binary "$BODY"
```

`202` means a run was created (`{"run": {"id": ..., "url": ...}}`). `401` is any problem with the signature, the timestamp or the trigger id, with no hint which. `413` is a body over 16 KiB, `429` more than 10 signed requests a minute, and `409` a replay, or a firing the owner's rights, a freeze or a plan problem refuses (the message says which): the same timestamp and body is accepted once, so send a fresh timestamp for every request.
