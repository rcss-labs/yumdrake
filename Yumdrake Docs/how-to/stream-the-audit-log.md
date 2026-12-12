# Stream the audit log

Yumdrake keeps its [audit log](../security.md#the-audit-log) in PostgreSQL. This page covers two things. Every event is chained to the one before it, so a change to the database leaves a trace. And each event can be sent to a copy you keep outside Yumdrake: an S3 bucket with Object Lock, a CloudWatch Logs group, or a signed webhook.

This is not the job webhook in [Send run events to your own system](send-run-events-to-your-own-system.md). That one is set per job and sends run events. The audit stream is set on the orchestrator and sends every audit event.

## How it works

1. A new audit event is queued when it is saved.
2. A few seconds later the orchestrator seals it. Sealing gives the event the next `seq` in the chain, the hash of the event before it (`prev_hash`) and its own hash.
3. Sealing does not block or fail the change that wrote the event. An event that is still waiting is not chained yet. [verify-audit](../operations.md#verify-the-audit-chain) and the `yumdrake_audit_chain_lag_seconds` metric show how long events wait.
4. Sealing runs even when no target is set, so the chain is kept either way.
5. Each sealed event is queued once for each configured target and sent in batches.

Each target is off until its variables are set. You can use one, two or all three.

## Delivery rules

- **At least once.** An event can arrive more than once. Dedupe on `seq`.
- **Not in order.** Events in different batches can arrive in any order. Sort by `seq`, and check `prev_hash` against the event before.
- **Retried forever.** A failed batch is tried again after 1, 2, 4, 8 and 15 minutes, then every 15 minutes. Yumdrake never gives up on an event. A target that stays down keeps its events queued.
- **Only new events.** An event is sent only to the targets that were configured when it was sealed. Adding a target later does not send the older events to it. On the upgrade that adds the chain, every older event is sealed at the first start, so targets set in that same deployment receive the whole history. If you remove a target, its queued events stay queued and its `AuditStreamLag` keeps growing; they are sent if you set the target again.
- **CloudWatch times.** A CloudWatch log event is stamped with the time Yumdrake sent it. The time the event happened is in its `at` field.

## The event

Every target gets the same JSON object for each event:

| Field | Meaning |
| --- | --- |
| `seq` | Position in the chain: 1, 2, 3 and so on. Use it to order and to dedupe. |
| `prev_hash` | The `hash` of the event with `seq` one less. For `seq` 1 it is 64 zeros. |
| `id` | The row id of the event in the audit log. |
| `at` | When the event happened, in UTC. |
| `actor_id`, `actor` | Who did it: the user id, or `null`, and the name. |
| `action`, `target_type`, `target_id` | What was done, and to what. |
| `detail` | The details of the event as a JSON object, or `null`. It never holds passwords, tokens, keys or secret values. |
| `hash` | The SHA-256 of the canonical form, below, in lowercase hex. |

## Check the chain

To check one event, rebuild its canonical form and hash it:

1. Take the fields `seq`, `prev_hash`, `id`, `at`, `actor_id`, `actor`, `action`, `target_type`, `target_id` and `detail`, in that order, as one JSON object. Leave out `hash`.
2. Write no whitespace.
3. Write `<`, `>`, `&`, `/` and non-ASCII characters as they are, not escaped.
4. In strings, put a backslash before `"` and `\`. Write `\b`, `\f`, `\n`, `\r` and `\t` as those two-character escapes. Write any other character below U+0020 as `\u00XX`, with lowercase hex. Write U+2028 and U+2029 as the six-character escapes `\u2028` and `\u2029`.
5. `detail` has the keys of every object sorted by their bytes, at every level. Write each number exactly as it appears in the received JSON. Parse numbers as text, never as floats. If `detail` is `null`, write `null`.
6. `hash` is the SHA-256 of those bytes, in lowercase hex.

These rules match Go's JSON encoder with HTML escaping off, which Yumdrake uses to compute `hash`. The reference verifier below implements them. It reads a webhook body from a file or from standard input, prints `OK` or `MISMATCH` for each event, and exits `1` on any mismatch.

```python
#!/usr/bin/env python3
"""Check an audit-stream webhook body: rebuild each event's canonical form and hash it.

Usage: python3 verify_audit_webhook.py [body.json | -]
Reads the file, or standard input when no path or "-" is given.
Exit status: 0 every event OK, 1 at least one MISMATCH, 2 the body cannot be read.
"""
import hashlib
import json
import sys

FIELDS = ["seq", "prev_hash", "id", "at", "actor_id", "actor", "action", "target_type", "target_id", "detail"]
ESCAPES = {'"': '\\"', "\\": "\\\\", "\b": "\\b", "\f": "\\f", "\n": "\\n", "\r": "\\r", "\t": "\\t"}


class Raw(str):
    """A number exactly as it is written in the JSON text."""


class Obj:
    """A JSON object, kept as its list of (key, value) pairs."""

    def __init__(self, pairs):
        self.pairs = pairs


def esc(text):
    out = []
    for ch in text:
        if ch in ESCAPES:
            out.append(ESCAPES[ch])
        elif ord(ch) < 0x20 or ch in "\u2028\u2029":
            out.append("\\u%04x" % ord(ch))
        else:
            out.append(ch)
    return '"' + "".join(out) + '"'


def canon(value):
    if isinstance(value, Raw):
        return str(value)
    if value is None:
        return "null"
    if value is True or value is False:
        return "true" if value else "false"
    if isinstance(value, str):
        return esc(value)
    if isinstance(value, list):
        return "[" + ",".join(canon(item) for item in value) + "]"
    fields = dict(value.pairs)
    keys = sorted(fields, key=lambda key: key.encode("utf-8"))
    return "{" + ",".join(esc(key) + ":" + canon(fields[key]) for key in keys) + "}"


def event_canon(event):
    fields = dict(event.pairs)
    return "{" + ",".join(esc(name) + ":" + canon(fields[name]) for name in FIELDS) + "}"


def main(argv):
    source = argv[1] if len(argv) > 1 else "-"
    raw = sys.stdin.buffer.read() if source == "-" else open(source, "rb").read()
    try:
        body = json.loads(raw.decode("utf-8"), parse_float=Raw, parse_int=Raw, object_pairs_hook=Obj)
        events = dict(body.pairs)["events"]
    except (ValueError, KeyError, AttributeError, TypeError) as err:
        print("cannot read body: %s" % err, file=sys.stderr)
        return 2
    hashes = {}
    for event in events:
        fields = dict(event.pairs)
        hashes[str(fields["seq"])] = fields["hash"]
    status = 0
    for event in events:
        fields = dict(event.pairs)
        seq = str(fields["seq"])
        problems = []
        if hashlib.sha256(event_canon(event).encode("utf-8")).hexdigest() != fields["hash"]:
            problems.append("hash")
        previous = str(int(seq) - 1)
        if previous in hashes and fields["prev_hash"] != hashes[previous]:
            problems.append("prev_hash")
        if problems:
            status = 1
            print("seq %s MISMATCH (%s)" % (seq, ", ".join(problems)))
        else:
            print("seq %s OK" % seq)
    return status


if __name__ == "__main__":
    sys.exit(main(sys.argv))
```

To check the chain, compare each event's `prev_hash` with the `hash` of the event with `seq` one less. The first event has the 64-zero genesis hash.

The exact rule is the comment on `ChainedEvent` in `internal/audit/chain.go`.

## Why keep a copy

Anyone with full access to the database could change an event and then rebuild every hash after it. The chain would still check out, and `verify-audit` would report it intact. A copy outside Yumdrake shows the change. Compare the database with the copy, event by event, by `seq` and `hash`.

Object Lock is the strongest copy, because a locked object cannot be changed or deleted before its retention ends. A CloudWatch log group or a receiver that you run is outside Yumdrake too.

## Set up S3 with Object Lock

1. Create the bucket with Object Lock enabled. Object Lock can be turned on only when the bucket is created. It also turns on versioning. Keep versioning on. Create it in the orchestrator's region (`AWS_REGION`).
2. Set a default retention on the bucket, or set `YUMDRAKE_AUDIT_S3_RETENTION_DAYS` on the orchestrator. With neither, the objects are written without a lock and can be deleted, so the copy proves nothing: always set one of the two.
3. If you set `YUMDRAKE_AUDIT_S3_RETENTION_DAYS`, choose the lock mode in `YUMDRAKE_AUDIT_S3_LOCK_MODE` (setting it without `YUMDRAKE_AUDIT_S3_RETENTION_DAYS` is a configuration error; with the bucket's default retention, the mode is the bucket's):
   - `COMPLIANCE` (the default): nobody can delete or shorten a locked object before its retention ends, not even the account's root user.
   - `GOVERNANCE`: users with `s3:BypassGovernanceRetention` can remove the lock early. Use it only if you need to undo a mistake.
4. Give the orchestrator's AWS identity `s3:PutObject` on the prefix. When `YUMDRAKE_AUDIT_S3_RETENTION_DAYS` is set, also give it `s3:PutObjectRetention`. If the bucket's default encryption uses a customer-managed KMS key, also give `kms:GenerateDataKey` on that key.
5. Set `YUMDRAKE_AUDIT_S3_BUCKET`. Set `YUMDRAKE_AUDIT_S3_PREFIX` if you want a prefix other than `audit/`.

Each event is one object. Its key is the prefix, then `seq` as 20 digits, then `.json`. With the default prefix the first event is `audit/00000000000000000001.json`. The body is the event JSON followed by a newline. Keys sort in chain order.

The AWS targets use the orchestrator's own AWS identity. The variables are listed in [Configuration](../configuration.md#audit-stream).

## Set up CloudWatch Logs

1. Create the log group yourself in the orchestrator's region, with the retention and the KMS key you want. Yumdrake does not create the group.
2. Set `YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP`. The stream is `yumdrake-audit` unless you set `YUMDRAKE_AUDIT_CLOUDWATCH_LOG_STREAM`. Yumdrake creates the stream when it is missing.
3. Give the orchestrator's AWS identity `logs:PutLogEvents` and `logs:CreateLogStream`.

Each audit event is one log event. Its message is the event JSON. CloudWatch takes at most 256 KiB per log event: a larger event is sent without its `detail`, with `"detail_omitted":true` and `"detail_bytes"` (its size) instead. Its `seq`, `prev_hash` and `hash` are kept, so the chain still links, but its own hash can only be checked against the full event from S3, a webhook or `verify-audit`.

## Set up a webhook

1. Run an `https` endpoint that can read a POST body and answer `2xx`. Answer `2xx` only after you have stored the events. Otherwise they are sent again.
2. Generate a secret of at least 32 characters, for example with `openssl rand -base64 32`.
3. Set `YUMDRAKE_AUDIT_WEBHOOK_URL` and `YUMDRAKE_AUDIT_WEBHOOK_SECRET` on the orchestrator. The secret is read from the environment only. It is never printed or logged.

The URL is chosen by the operator, so the private-address rules that apply to job webhooks do not apply here.

Each request is a `POST` with:

- `Content-Type: application/json`
- `User-Agent: yumdrake-audit-stream`
- `X-Yumdrake-Signature: sha256=<hex>`, the HMAC-SHA256 of the exact body bytes, keyed with the secret

The body is `{"version":1,"events":[...]}`, with up to 20 events of the shape above. Parse the body; do not hash parts of the raw text. A `2xx` answer means the batch was delivered. Any other answer, or no answer within 10 seconds, means it is tried again. Redirects are not followed, so a redirect counts as a failure. If your receiver answers `413` to a batch, each of its events is sent again on its own; accept bodies of at least 1 MiB so a single event always fits.

To check the signature, compute it over the raw body before you parse it, and compare in constant time. Use the secret you set in `YUMDRAKE_AUDIT_WEBHOOK_SECRET` in place of the placeholder:

```python
import hashlib
import hmac

SECRET = b"REPLACE_WITH_YOUR_WEBHOOK_SECRET"

def signature_ok(raw_body: bytes, header: str) -> bool:
    expected = "sha256=" + hmac.new(SECRET, raw_body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected, header)
```

## Check the chain in the database

`yumdrake-orchestrator verify-audit` checks the chain stored in the database. It is described in [Operations](../operations.md#verify-the-audit-chain).
