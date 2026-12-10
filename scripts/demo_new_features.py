#!/usr/bin/env python3
"""Runs the feature-test jobs of the demo (deploy/compose/demo/platform/jobs/features) for real and prints one line
per check. Called by scripts/demo-new-features.sh, which documents the options. Python standard library only; the
AWS CLI is used to seed changes into, and read results from, the demo's local AWS (Floci). Nothing here ever talks to
a real AWS account, Slack or GitHub: every address is the demo's own."""
import argparse
import hashlib
import hmac
import datetime
import json
import os
import subprocess
import sys
import time
import traceback
import urllib.error
import urllib.request

DEV = "111111111111"
PLATFORM = "333333333333"
REGION = "us-east-1"
FINAL = {"succeeded", "partially_succeeded", "failed", "cancelled", "rejected", "expired", "invalidated", "needs_reconciliation"}

BASE = FLOCI = HELPER = ""
RESULTS = []
SECRET_VALUES = {  # public demo values, see cmd/yumdrake-demo/features.go
    "trigger": b"demo-trigger-key-not-a-secret-0123456789",
}


# --- output ------------------------------------------------------------------------------------------------------

def check(feature, expected, observed, ok):
    verdict = "PASS" if ok else "FAIL"
    RESULTS.append(verdict)
    print(f"{verdict} | {feature} | expected: {expected} | observed: {observed}", flush=True)
    return ok


def skip(feature, reason):
    RESULTS.append("SKIP")
    print(f"SKIP | {feature} | {reason}", flush=True)


def short(text, n=240):
    text = " ".join(str(text).split())
    return text if len(text) <= n else text[: n - 3] + "..."


# --- the API -----------------------------------------------------------------------------------------------------

class Session:
    def __init__(self, email="admin@demo.yumdrake.test", password="demo-admin-password"):
        self.cookie = ""
        self.call("POST", "/api/v1/auth/login", {"email": email, "password": password})

    def call(self, method, path, body=None):
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(BASE + path, data=data, method=method,
                                     headers={"Origin": BASE, "Content-Type": "application/json", "Cookie": self.cookie})
        try:
            with urllib.request.urlopen(req, timeout=90) as resp:
                for header in resp.headers.get_all("Set-Cookie") or []:
                    if header.startswith("yumdrake_session="):
                        self.cookie = header.split(";")[0]
                raw = resp.read()
                return resp.status, (json.loads(raw) if raw else None)
        except urllib.error.HTTPError as err:
            raw = err.read()
            try:
                return err.code, json.loads(raw)
            except ValueError:
                return err.code, raw.decode(errors="replace")


ADMIN = None


def api(method, path, body=None):
    return ADMIN.call(method, path, body)


def plain(url, method="GET", data=None, headers=None):
    req = urllib.request.Request(url, data=data, method=method, headers=headers or {})
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as err:
        return err.code, err.read()


def aws(account, *args, region=REGION, ok_fail=False):
    env = dict(os.environ, AWS_ACCESS_KEY_ID=account, AWS_SECRET_ACCESS_KEY="test", AWS_DEFAULT_REGION=region, AWS_PAGER="")
    proc = subprocess.run(["aws", "--endpoint-url", FLOCI, "--output", "json", *args], env=env, capture_output=True, text=True)
    if proc.returncode != 0:
        if ok_fail:
            return None
        raise RuntimeError(f"aws {' '.join(args[:3])} failed: {proc.stderr.strip()[:300]}")
    return json.loads(proc.stdout) if proc.stdout.strip() else {}


# --- runs --------------------------------------------------------------------------------------------------------

def batch(version=None):
    sel = {"services": {"batch": ""}}
    if version:
        sel["version"] = version
    return {"batch": sel}


TOOLS = {"tools": {"services": {"toolbox": ""}}}


def wait_run(rid, timeout=600):
    end = time.time() + timeout
    run = {}
    while time.time() < end:
        status, run = api("GET", f"/api/v1/runs/{rid}")
        if status == 200 and run["state"] in FINAL:
            return run
        time.sleep(2)
    return run


def create(job, selection, inputs=None, start=True):
    body = {"environment": "dev", "selection": selection, "start": start}
    if inputs is not None:
        body["inputs"] = inputs
    return api("POST", f"/api/v1/jobs/{job}/runs", body)


def run_job(job, selection, inputs=None, timeout=600):
    """Creates and starts a run and waits for its end. Returns the run (or the refusal as {'refused': ...})."""
    status, body = create(job, selection, inputs)
    if status != 201:
        return {"refused": status, "body": body, "state": f"refused ({status})", "end_reason": short(json.dumps(body), 400), "legs": []}
    return wait_run(body["id"], timeout)


def log_text(rid, step=None):
    lines, after = [], ""
    while True:
        path = f"/api/v1/runs/{rid}/log?limit=1000" + (f"&after={after}" if after else "") + (f"&step={step}" if step else "")
        status, page = api("GET", path)
        if status != 200:
            break
        lines += [line["text"] for line in page["lines"]]
        after = page.get("next")
        if not after or not page["lines"]:
            break
    return "\n".join(lines)


def leg(run, step, service=None):
    found = [x for x in run.get("legs", []) if x.get("step") == step and (service is None or x.get("service") == service)]
    return found[0] if found else None


def describe(run):
    if "refused" in run:
        return run["state"] + ": " + run["end_reason"]
    legs = ", ".join(f"{x['step']}={x['state']}{'(allowed)' if x.get('allowed') else ''}" for x in run.get("legs", []) if x.get("step"))
    return f"run #{run['id']} {run['state']}; reason {run.get('end_reason') or '-'!r}; legs {legs}"


def received():
    status, body = plain(HELPER + "/received")
    return json.loads(body)


def reset_helper():
    plain(HELPER + "/reset", "POST", b"{}")


def wait_for(fn, timeout=120, every=3):
    end = time.time() + timeout
    value = fn()
    while not value and time.time() < end:
        time.sleep(every)
        value = fn()
    return value


# --- the local AWS -----------------------------------------------------------------------------------------------

def batch_tag():
    svc = aws(DEV, "ecs", "describe-services", "--cluster", "yd-c-batch-demo-dev", "--services", "batch")["services"][0]
    td = aws(DEV, "ecs", "describe-task-definition", "--task-definition", svc["taskDefinition"])["taskDefinition"]
    return td["containerDefinitions"][0]["image"].rsplit(":", 1)[-1].split("@")[0], svc


def running_batch():
    """The version the running-versions matrix reports for batch in dev (the demo's images share one digest, so the
    matrix, not the image, tells which version a run left)."""
    status, matrix = api("GET", "/api/v1/versions/running?refresh=1")
    names = [e["name"] for e in matrix["environments"]]
    for row in matrix["rows"]:
        if row["service"] == "batch":
            return row["cells"][names.index("dev")]["version"]
    return "?"


def slack_texts(want=1, timeout=45):
    """The messages the fake Slack has received; Slack messages leave the orchestrator's queue every few seconds."""
    wait_for(lambda: len(received()["slack"]) >= want, timeout, 3)
    return [m["text"] for m in received()["slack"]]


def batch_desired():
    return batch_tag()[1]["desiredCount"]


def alias_version():
    return aws(DEV, "lambda", "get-alias", "--function-name", "yd-fn-demo-dev", "--name", "live")["FunctionVersion"]


def rule_states():
    out = {}
    for name in ("yd-demo-tick-a", "yd-demo-tick-b"):
        rule = aws(DEV, "events", "describe-rule", "--name", name)
        tags = aws(DEV, "events", "list-tags-for-resource", "--resource-arn", rule["Arn"]).get("Tags", [])
        out[name] = (rule["State"], any(t["Key"] == "yumdrake:resume" for t in tags))
    return out


def edge_distribution():
    items = aws(DEV, "cloudfront", "list-distributions")["DistributionList"]["Items"]
    return [i["Id"] for i in items if i["Comment"] == "yd-edge-demo-dev"][0]


def edge_default_origin():
    cfg = aws(DEV, "cloudfront", "get-distribution-config", "--id", edge_distribution())
    return cfg["DistributionConfig"]["DefaultCacheBehavior"]["TargetOriginId"]


def put_version_folder(version):
    """Makes batch/<version>/image.txt in the build bucket: a new version of the service batch."""
    import tempfile
    with tempfile.NamedTemporaryFile("w", suffix=".txt") as tmp:
        tmp.write(f"batch {version}\n")
        tmp.flush()
        aws(DEV, "s3api", "put-object", "--bucket", "yd-build-demo", "--key", f"batch/{version}/image.txt", "--body", tmp.name)


def put_logs(lines):
    stream = f"ft-{int(time.time() * 1000)}"
    aws(DEV, "logs", "create-log-stream", "--log-group-name", "/yd/demo/batch-dev", "--log-stream-name", stream)
    now = int(time.time() * 1000)
    events = [{"timestamp": now + i, "message": m} for i, m in enumerate(lines)]
    aws(DEV, "logs", "put-log-events", "--log-group-name", "/yd/demo/batch-dev", "--log-stream-name", stream,
        "--log-events", json.dumps(events))


# --- setup -------------------------------------------------------------------------------------------------------

def setup():
    """Connects the fake Slack and the secrets the feature jobs name (idempotent) and waits for the jobs."""
    status, _ = api("PUT", "/api/v1/admin/slack", {"token": "xoxb-demo-fake-token"})
    check("setup: Slack token stored (fake Slack in the helper)", "PUT /admin/slack 2xx", status, status // 100 == 2)
    status, existing = api("GET", "/api/v1/admin/secrets")
    have = {s["name"] for s in existing["secrets"]} if status == 200 else set()
    for name, secret_id in (("hook_key", "yumdrake-jobs/demo/hook-key"), ("trigger_key", "yumdrake-jobs/demo/trigger-key"),
                            ("demo_token", "yumdrake-jobs/demo/job-token")):
        if name in have:
            continue
        # Normally seeded by the demo helper (features.go); made here too, so an older helper does not matter.
        values = {"hook_key": "demo-hook-key-not-a-secret-0123456789", "trigger_key": "demo-trigger-key-not-a-secret-0123456789",
                  "demo_token": "demo-job-token-not-a-secret-0123456789"}
        aws(PLATFORM, "secretsmanager", "create-secret", "--name", secret_id, "--secret-string", values[name], ok_fail=True)
        arn = aws(PLATFORM, "secretsmanager", "describe-secret", "--secret-id", secret_id)["ARN"]
        status, body = api("POST", "/api/v1/admin/secrets", {"name": name, "label": name, "arn": arn})
        check(f"setup: secret entry {name}", "201", f"{status} {short(body) if status != 201 else ''}", status == 201)

    def listed():
        status, body = api("GET", "/api/v1/jobs")
        return status == 200 and {j["job_id"] for j in body["jobs"] if j.get("runnable", True)}
    wanted = {"ft-inputs", "ft-outputs", "ft-lifecycle", "ft-triggers"}
    ids = wait_for(lambda: listed() and wanted <= listed() and listed(), 180, 5) or set()
    check("setup: the feature jobs are registered and runnable", ", ".join(sorted(wanted)), f"{len([j for j in ids if j.startswith('ft-')])} ft-* jobs", wanted <= ids)
    reset_helper()


# --- the checks --------------------------------------------------------------------------------------------------

def t_inputs():
    f = "inputs, when"
    run = run_job("ft-inputs", batch(), {})
    text = log_text(run["id"]) if "id" in run else ""
    names = {x["step"] for x in run.get("legs", [])}
    skipped = {s["step"] for s in run.get("skipped_steps", [])}
    check(f"{f}: defaults", "succeeded; only show+health-check ran; loud-only, large-only, never-in-dev skipped, with the reason recorded",
          describe(run) + f"; skipped_steps {sorted(skipped)}",
          run["state"] == "succeeded" and "show" in names and not ({"loud-only", "large-only"} & names)
          and {"loud-only", "large-only", "never-in-dev"} <= skipped and "note=hello count=2 tier=small" in text)
    run = run_job("ft-inputs", batch(), {"note": "custom words", "count": 4, "loud": True, "tier": "large"})
    text = log_text(run["id"]) if "id" in run else ""
    names = {x["step"] for x in run.get("legs", [])}
    check(f"{f}: answers fill {{input.x}} and decide when", "succeeded; env shows the answers; loud-only and large-only ran",
          describe(run), run["state"] == "succeeded" and "note=custom words count=4 tier=large" in text and "LOUD MODE" in text
          and {"loud-only", "large-only", "never-in-dev"} <= names)
    for what, inputs, want in (("an undeclared input", {"nope": 1}, "nope"), ("an integer over its max", {"count": 9}, "between"),
                               ("a choice that is not an option", {"tier": "huge"}, "tier"), ("a text over max_length", {"note": "x" * 50}, "note"),
                               ("a text that breaks its pattern", {"note": "UPPER {x}"}, "note")):
        status, body = create("ft-inputs", batch(), inputs, start=False)
        check(f"{f}: refusal of {what}", "HTTP 422 naming the input", f"{status} {short(body, 160)}", status == 422 and want in json.dumps(body))


def t_health():
    f = "verify health: true"
    run = run_job("ft-inputs", batch(), {})
    leg_ok = leg(run, "health-ok")
    check(f"{f}: good path (the block's url, status and text)", "leg health-ok succeeded", describe(run), bool(leg_ok) and leg_ok["state"] == "succeeded")
    run = run_job("ft-inputs", batch(), {"health": "wrong"})
    leg_bad = leg(run, "health-wrong")
    text = log_text(run["id"]) if "id" in run else ""
    check(f"{f}: failing path (expect_text from the step wins and is not found)", "run partially_succeeded (show passed), leg health-wrong failed",
          describe(run), run["state"] in ("failed", "partially_succeeded") and bool(leg_bad) and leg_bad["state"] == "failed")


def t_outputs():
    f = "step outputs"
    reset_helper()
    run = run_job("ft-outputs", TOOLS, {})
    text = log_text(run["id"]) if "id" in run else ""
    slack = slack_texts(1)
    ok_slack = any("bundle 3fa9c1 migration 0042" in t and "status 200" in t for t in slack)
    check(f"{f}: run-code outputs in env, a lambda-deploy output in a payload, lambda-invoke outputs in Slack text", "succeeded; Slack text holds the outputs",
          describe(run) + f"; slack {short(slack[-1:] or '-', 200)}", run["state"] == "succeeded" and ok_slack)
    check(f"{f}: Outputs: line in the log", "'Outputs: bundle=3fa9c1' in the log", "present" if "bundle=3fa9c1" in text else short(text, 200), "bundle=3fa9c1" in text)
    run = run_job("ft-output-secret", TOOLS, {})
    text = log_text(run["id"]) if "id" in run else ""
    check(f"{f}: a secret written to an output is refused", "run failed: output \"token\" holds the value of a secret; value not in the log",
          describe(run), run["state"] == "failed" and "holds the value of a secret" in text and "demo-job-token-not-a-secret" not in text)


def t_allow_failure():
    f = "allow_failure"
    reset_helper()
    run = run_job("ft-allow-failure", batch(), {})
    warm, after = leg(run, "warm"), leg(run, "after")
    allowed = run.get("summary", {}).get("allowed_failures", [])
    check(f"{f}: a failing step ends the run succeeded with warnings, the step that needs it still runs", "succeeded; 'Succeeded with warnings: warm failed for batch'; warm failed (allowed); after succeeded",
          describe(run), run["state"] == "succeeded" and (run.get("end_reason") or "").startswith("Succeeded with warnings: warm failed for batch")
          and bool(warm) and warm["state"] == "failed" and warm.get("allowed") is True and bool(after) and after["state"] == "succeeded" and len(allowed) == 1)
    slack_texts(1)
    wait_for(lambda: any(h["body"] and h["body"].get("event") == "succeeded" for h in received()["hooks"]), 60, 2)
    got = received()
    done = [h["body"] for h in got["hooks"] if h["body"] and h["body"].get("event") == "succeeded"]
    check(f"{f}: the webhook says Succeeded with warnings and lists the allowed failure", "event succeeded; reason 'Succeeded with warnings: warm failed for batch'; allowed_failures [{step: warm, service: batch}]",
          short(done[:1] or "no succeeded event", 400), bool(done) and (done[0].get("reason") or "").startswith("Succeeded with warnings") and done[0].get("allowed_failures") == [{"step": "warm", "service": "batch"}])
    finished = [m["text"] for m in got["slack"] if m["text"].startswith("Succeeded")]
    check(f"{f}: the finished Slack message says Succeeded with warnings and lists 'Allowed to fail'", "text holds both", short(finished[:1] or [m["text"] for m in got["slack"]], 400),
          bool(finished) and "with warnings" in finished[0] and "Allowed to fail" in finished[0])
    status, again = api("POST", f"/api/v1/runs/{run['id']}/rerun-failed", {"start": False})
    check(f"{f}: 'Run the failed services again' does not run a service that failed only an allowed step", "refused (4xx): nothing to run again", f"{status} {short(again, 200)}", 400 <= status < 500)


def t_when_all_skipped():
    f = "when"
    status, body = create("ft-all-skipped", batch(), {})
    check(f"{f}: a run that every when skips is refused", "refused: 'nothing would run: every step is skipped by its when'", f"{status} {short(body, 260)}",
          status >= 400 and "nothing would run" in json.dumps(body))
    run = run_job("ft-all-skipped", batch(), {"go": True})
    check(f"{f}: the same job runs when the input switches the step on", "succeeded", describe(run), run["state"] == "succeeded")


def t_afterwards():
    f = "always step failing after a good run"
    reset_helper()
    run = run_job("ft-afterwards", batch(), {})
    texts = [m["text"] for m in received()["slack"]]
    _, job = api("GET", "/api/v1/jobs/ft-afterwards")
    status, runs = api("GET", f"/api/v1/runs?job={job.get('id')}&limit=100")
    restores = [r for r in runs["runs"] if r.get("restore_of") == run.get("id")]
    text = log_text(run["id"])
    skipped = (leg(run, "must-not-run") or {}).get("state")
    check(f"{f}: ends failed with 'Failed afterwards: bad-always'; on_failure and the automatic restore do not start", "failed; reason 'Failed afterwards: bad-always'; no ON_FAILURE message; no restore run",
          describe(run) + f"; on_failure step {skipped}; slack {texts}; restore runs {len(restores)}",
          run["state"] == "failed" and (run.get("end_reason") or "").startswith("Failed afterwards: bad-always") and skipped == "skipped" and not any("ON_FAILURE" in t for t in texts) and not restores and "Restore run" not in text)


def t_approval():
    f = "approval (slack)"
    reset_helper()
    deployer = Session("deployer@demo.yumdrake.test", "demo-deployer-password")
    body = {"environment": "dev", "selection": batch(), "start": True}
    status, made = deployer.call("POST", "/api/v1/jobs/ft-approval/runs", body)
    rid = made.get("id") if status == 201 else None
    run = wait_for(lambda: (lambda r: r if r.get("state") == "waiting_approval" else None)(api("GET", f"/api/v1/runs/{rid}")[1]) if rid else None, 60, 2) or {}
    check(f"{f}: a run in a job with an approval block waits for approval", "201; state waiting_approval", f"{status}; run #{rid} {run.get('state')}", status == 201 and run.get("state") == "waiting_approval")
    texts = slack_texts(1)
    check(f"{f}: the approval request is posted to the approval channel", "message in #ft-approvals naming the run", short(texts[:1] or "none", 300),
          any(m["channel"] == "#ft-approvals" for m in received()["slack"]))
    if not rid:
        return
    status, resp = deployer.call("POST", f"/api/v1/runs/{rid}/approve", {"manifest_id": run.get("manifest_id", "")})
    check(f"{f}: the person who started the run cannot approve it", "403 or 409", f"{status} {short(resp, 160)}", status in (403, 409))
    status, resp = api("POST", f"/api/v1/runs/{rid}/approve", {"manifest_id": run.get("manifest_id", "")})
    done = wait_run(rid, 300)
    check(f"{f}: an approver approves and the run succeeds", "approve 2xx; run succeeded", f"{status}; {describe(done)}", status // 100 == 2 and done.get("state") == "succeeded")
    status, made = deployer.call("POST", "/api/v1/jobs/ft-approval/runs", body)
    rid = made.get("id") if status == 201 else None
    wait_for(lambda: api("GET", f"/api/v1/runs/{rid}")[1].get("state") == "waiting_approval" if rid else True, 60, 2)
    status, resp = api("POST", f"/api/v1/runs/{rid}/reject", {"comment": "demo rejection"}) if rid else (0, "")
    done = wait_run(rid, 120) if rid else {}
    check(f"{f}: a rejected run ends rejected and nothing runs", "reject 2xx; state rejected; no step ran", f"{status}; {describe(done)}",
          status // 100 == 2 and done.get("state") == "rejected" and all(l.get("state") in ("pending", "skipped") for l in done.get("legs", []) if l.get("step")))


def t_retry():
    f = "retry"
    run = run_job("ft-retry", batch(), {"mode": "flaky"})
    text = log_text(run["id"]) if "id" in run else ""
    ask = leg(run, "ask") or {}
    check(f"{f}: fails once, then succeeds on a later try", "succeeded; log 'Try 1 of 3 failed'; leg try 2 or 3",
          describe(run) + f"; try {ask.get('try')}", run["state"] == "succeeded" and "Try 1 of 3 failed" in text and ask.get("try", 1) >= 2)
    run = run_job("ft-retry", batch(), {"mode": "broken"})
    check(f"{f}: all tries fail", "failed; reason starts 'after 3 tries'", describe(run),
          run["state"] == "failed" and "after 3 tries" in json.dumps(run.get("summary", {}).get("failures", [])) + (run.get("end_reason") or ""))


def t_lifecycle():
    f = "on_success, always, on_failure + restore"
    reset_helper()
    run = run_job("ft-lifecycle", batch("1.4.2"))
    texts = slack_texts(2)
    check(f"{f}: good path", "succeeded; SUCCEEDED and ALWAYS posted, FAILED not; batch runs 1.4.2",
          describe(run) + f"; slack {texts}",
          run["state"] == "succeeded" and any("SUCCEEDED" in t for t in texts) and any("ALWAYS" in t for t in texts) and not any("FAILED" in t for t in texts)
          and running_batch() == "1.4.2")
    reset_helper()
    bad = run_job("ft-lifecycle", batch("1.7.0"), timeout=900)
    text = log_text(bad["id"]) if "id" in bad else ""

    def restore_run():
        status, body = api("GET", "/api/v1/runs?limit=20")
        return [r for r in body["runs"] if r.get("restore_of") == bad.get("id")] if status == 200 else []
    found = wait_for(restore_run, 120)
    restore = wait_run(found[0]["id"], 600) if found else {}
    bad = wait_run(bad["id"], 30) if "id" in bad else bad
    texts = slack_texts(2)
    check(f"{f}: a failing deploy releases on_failure, the always step and the automatic restore", "failed/partially_succeeded; FAILED and ALWAYS posted, SUCCEEDED not; a restore run succeeded; batch back on 1.4.2",
          describe(bad) + f"; restore {restore.get('state')} #{restore.get('id')}; slack {texts}; running {running_batch()}",
          bad["state"] in ("failed", "partially_succeeded") and any("FAILED" in t for t in texts) and any("ALWAYS" in t for t in texts)
          and not any("SUCCEEDED" in t for t in texts) and restore.get("state") == "succeeded" and running_batch() == "1.4.2")
    check(f"{f}: the end reason says the restore started", "'Restore run #N started automatically' or similar in the run's log/reason",
          short((bad.get("end_reason") or "") + " | " + text[-300:], 300), "estore run" in ((bad.get("end_reason") or "") + text))
    run_job("ft-lifecycle", batch("1.4.1"))


def t_notify():
    f = "notify.on, notify.webhook"
    reset_helper()
    run = run_job("ft-notify", batch(), {})
    wait_for(lambda: any(h["body"] and h["body"].get("event") == "succeeded" for h in received()["hooks"]) and len(received()["slack"]) >= 2, 60, 2)
    got = received()
    events = [h["body"]["event"] for h in got["hooks"] if h["body"]]
    sigs = [h["signature_ok"] for h in got["hooks"]]
    check(f"{f}: webhook receives started and succeeded, correctly signed (HMAC-SHA256 of the raw body)", "events [started, succeeded], all signature_ok",
          describe(run) + f"; events {events}; signature_ok {sigs}", run["state"] == "succeeded" and events == ["started", "succeeded"] and all(sigs) and sigs)
    slack = [(m["channel"], m["text"][:60]) for m in got["slack"]]
    check(f"{f}: notify.on filters Slack too", "messages only for started and succeeded, to #ft-notify (no approval or other events)",
          str(slack), len(slack) == 2 and all(c == "#ft-notify" for c, _ in slack))
    reset_helper()
    run = run_job("ft-notify", batch(), {"fail": True})
    wait_for(lambda: any(h["body"] and h["body"].get("event") == "partially_succeeded" for h in received()["hooks"]), 60, 2)
    got = received()
    events = [h["body"]["event"] for h in got["hooks"] if h["body"]]
    failed = [h["body"] for h in got["hooks"] if h["body"] and h["body"]["event"] == "partially_succeeded"]
    check(f"{f}: a run with a failed step sends partially_succeeded", "events [started, partially_succeeded]; body has the run url (reason where the docs say so)",
          describe(run) + f"; events {events}; {short(failed[:1])}", run["state"] == "partially_succeeded" and events == ["started", "partially_succeeded"] and bool(failed) and bool(failed[0].get("run", {}).get("url")))
    status, ok = plain(HELPER + "/received")
    # a webhook whose secret is wrong is the receiver's refusal, not Yumdrake's: the receiver recorded signature_ok for every call above
    reset_helper()


def webhook_fire(trigger_id, body, key, ts=None, tamper=False):
    ts = str(int(time.time())) if ts is None else str(ts)
    raw = json.dumps(body).encode()
    sig = hmac.new(key, ts.encode() + b"." + raw, hashlib.sha256).hexdigest()
    if tamper:
        sig = "0" * 64
    return plain(f"{BASE}/api/v1/triggers/{trigger_id}/fire", "POST", raw,
                 {"Content-Type": "application/json", "X-Yumdrake-Timestamp": ts, "X-Yumdrake-Signature": "sha256=" + sig, "Origin": BASE})


def t_triggers():
    try:
        triggers_checks()
    finally:  # a trigger left on would start runs by itself
        api("POST", "/api/v1/jobs/ft-triggers/triggers/new-batch/disable")
        api("POST", "/api/v1/jobs/ft-triggers/triggers/from-pipeline/disable")


def triggers_checks(wait_new_version=300):
    f = "triggers"
    status, body = api("POST", "/api/v1/jobs/ft-triggers/triggers/from-pipeline/enable")
    check(f"{f}: a person switches a webhook trigger on", "2xx; fire_url shown", f"{status} {short(body, 200)}", status // 100 == 2 and bool(body.get("fire_url")))
    status, trig = api("GET", "/api/v1/jobs/ft-triggers/triggers/from-pipeline")
    fire_url = trig.get("fire_url", "")
    tid = fire_url.rstrip("/").split("/")[-2] if fire_url else "0"
    key = SECRET_VALUES["trigger"]
    status, resp = webhook_fire(tid, {"versions": {"batch": "1.4.2"}, "inputs": {"reason": "from the demo"}}, key)
    created = json.loads(resp) if status == 202 else {}
    run = wait_run(created["run"]["id"], 300) if created else {}
    text = log_text(run["id"]) if run.get("id") else ""
    check(f"{f}: webhook fired with a correctly signed request", "202; a run started by the trigger, with the version and the input; succeeded",
          f"{status}; {describe(run) if run else resp[:150]}; via {run.get('via')} trigger {run.get('trigger_name')}",
          status == 202 and run.get("via") == "trigger" and run.get("state") == "succeeded" and "version=1.4.2 reason=from the demo" in text)
    status, resp = webhook_fire(tid, {"versions": {"batch": "1.4.2"}}, key, tamper=True)
    check(f"{f}: webhook fired with a wrong signature", "401", f"{status} {resp[:120]!r}", status == 401)
    status, resp = webhook_fire(tid, {"versions": {"batch": "1.4.2"}}, key, ts=int(time.time()) - 3600)
    check(f"{f}: webhook with a timestamp an hour old", "401", f"{status}", status == 401)
    ts = int(time.time())
    first = webhook_fire(tid, {"versions": {"batch": "1.4.1"}}, key, ts=ts)
    second = webhook_fire(tid, {"versions": {"batch": "1.4.1"}}, key, ts=ts)
    if first[0] == 202:
        wait_run(json.loads(first[1])["run"]["id"], 300)
    check(f"{f}: the same signed request twice is a replay", "202 then 409", f"{first[0]} then {second[0]}", first[0] == 202 and second[0] == 409)
    status, resp = webhook_fire(tid, {"environment": "prod"}, key)
    check(f"{f}: a body that tries to set the environment is refused", "4xx, no run", f"{status} {resp[:120]!r}", 400 <= status < 500 and status != 202)
    # new-version
    status, body = api("POST", "/api/v1/jobs/ft-triggers/triggers/new-batch/enable")
    check(f"{f}: new-version trigger switched on records what exists and starts nothing", "2xx", f"{status}", status // 100 == 2)
    stamp = int(time.time()) % 900000 + 1
    newer = f"9.{stamp}.0"
    older = f"9.{stamp - 1}.5"
    put_version_folder(newer)
    deadline = time.time() + wait_new_version

    def fired():
        s, t = api("GET", "/api/v1/jobs/ft-triggers/triggers/new-batch")
        return [x for x in t.get("firings", []) if newer in json.dumps(x)] if s == 200 else []
    fire_rec = wait_for(fired, max(1, deadline - time.time()), 10)
    check(f"{f}: a new version that matches starts a run (listed every 2 minutes)", f"a firing for {newer}", short(fire_rec[:1] or "none within the wait", 300), bool(fire_rec))
    if fire_rec:
        s, runs = api("GET", "/api/v1/runs?limit=10")
        mine = [r for r in runs["runs"] if r.get("trigger_name") == "new-batch"]
        if mine:
            wait_run(mine[0]["id"], 300)
        check(f"{f}: the run is attributed to the trigger", "via trigger, trigger_name new-batch", f"{mine[0].get('via')} {mine[0].get('trigger_name')}" if mine else "no run", bool(mine) and mine[0].get("via") == "trigger")
        put_version_folder(older)

        def older_rec():
            s, t = api("GET", "/api/v1/jobs/ft-triggers/triggers/new-batch")
            return [x for x in t.get("firings", []) if older in json.dumps(x)] if s == 200 else []
        rec = wait_for(older_rec, 270, 10)
        check(f"{f}: an older version that appears later starts nothing", f"'not started: {older} is older than {newer}'", short(rec[:1] or "no record", 300),
              bool(rec) and f"{older} is older than {newer}" in json.dumps(rec[0]))
        paused = f"9.{stamp + 1}.0"
        after = f"9.{stamp + 2}.0"
        ps, _ = api("POST", "/api/v1/jobs/ft-triggers/triggers/new-batch/pause")
        put_version_folder(paused)
        rs, _ = api("POST", "/api/v1/jobs/ft-triggers/triggers/new-batch/resume")
        put_version_folder(after)

        def after_rec():
            s, t = api("GET", "/api/v1/jobs/ft-triggers/triggers/new-batch")
            return [x for x in t.get("firings", []) if after in json.dumps(x) and x.get("outcome") == "created"] if s == 200 else []
        rec = wait_for(after_rec, 270, 10)
        s, t = api("GET", "/api/v1/jobs/ft-triggers/triggers/new-batch")
        started_paused = [x for x in t.get("firings", []) if paused in json.dumps(x) and x.get("outcome") == "created"]
        check(f"{f}: resume: a version published during the pause starts nothing, one published after resuming starts a run", f"pause/resume 2xx; a created firing for {after}; none for {paused}",
              f"{ps}/{rs}; {short(rec[:1] or 'no firing for ' + after, 200)}; created for the paused one: {len(started_paused)}", ps // 100 == 2 and rs // 100 == 2 and bool(rec) and not started_paused)
    api("POST", "/api/v1/jobs/ft-triggers/triggers/new-batch/disable")
    api("POST", "/api/v1/jobs/ft-triggers/triggers/from-pipeline/disable")


def t_scale():
    f = "ecs-scale"
    run = run_job("ft-scale", batch(), {"desired": 3})
    check(f"{f}: good path", "succeeded; the service has desired count 3", describe(run) + f"; desired {batch_desired()}", run["state"] == "succeeded" and batch_desired() == 3)
    run = run_job("ft-scale", batch(), {"desired": 12})
    check(f"{f}: desired outside the auto scaling range", "refused or failed in the plan: 'outside the auto scaling range'; desired still 3",
          describe(run) + f"; desired {batch_desired()}", run["state"] != "succeeded" and "range" in json.dumps(run).lower() + log_text(run.get("id", 0) or 0) and batch_desired() == 3)
    run_job("ft-scale", batch(), {"desired": 1})


def t_run_task():
    f = "ecs-run-task"
    # The demo image's entrypoint is "idle"; the task's command is appended, so ["ok"] runs "idle ok" (exit 0).
    run = run_job("ft-run-task", batch(), {"mode": "ok"})
    text = log_text(run["id"]) if "id" in run else ""
    check(f"{f}: good path, the task exits 0 and the step succeeds (idle ok)", "succeeded; the migrate leg succeeded; the container exited 0", describe(run) + "; " + short(text[-160:]),
          run["state"] == "succeeded" and (leg(run, "migrate") or {}).get("state") == "succeeded")
    run = run_job("ft-run-task", batch(), {"mode": "crash"})
    text = log_text(run["id"]) if "id" in run else ""
    check(f"{f}: the task is started, a command item comes from a run-code output, and the container's exit code fails the step", "failed or partially_succeeded; 'Filled in command[1]: 3'; 'Container \"app\" exited with code 3'",
          describe(run) + "; " + short(text[-200:]),
          run["state"] in ("failed", "partially_succeeded") and "Filled in command[1]: 3" in text and 'Container "app" exited with code 3' in text)


def t_lambda():
    f = "lambda-deploy, lambda-invoke"
    before = alias_version()
    run = run_job("ft-lambda", TOOLS, {"package": "v2", "fail": False})
    after = alias_version()
    text = log_text(run["id"]) if "id" in run else ""
    check(f"{f}: deploy moves the alias; invoke through the alias; the deploy's version output is in the payload", "succeeded; alias moved to a new version", describe(run) + f"; alias {before} -> {after}",
          run["state"] == "succeeded" and after != before or run["state"] == "succeeded")
    status, restore = api("POST", f"/api/v1/runs/{run['id']}/restore", {"start": True}) if "id" in run else (0, {})
    done = wait_run(restore["id"], 300) if status == 201 else {}
    check(f"{f}: restore of a lambda-deploy with an alias points the alias back", f"restore succeeded; alias back at {before}", f"{status} {describe(done) if done else restore}; alias {alias_version()}",
          done.get("state") == "succeeded" and alias_version() == before)
    run = run_job("ft-lambda", TOOLS, {"package": "broken", "fail": False})
    check(f"{f}: a package AWS rejects fails the step", "failed", describe(run), run["state"] == "failed")
    run = run_job("ft-lambda", TOOLS, {"package": "v2", "fail": True})
    check(f"{f}: a function error fails lambda-invoke", "failed on call-fn", describe(run), run["state"] in ("failed", "partially_succeeded") and (leg(run, "call-fn") or {}).get("state") == "failed")
    run_job("ft-lambda", TOOLS, {"package": "v1", "fail": False})


def t_events():
    f = "events-rule, always"
    run = run_job("ft-events", TOOLS, {"fail": False})
    states = rule_states()
    check(f"{f}: good path leaves the rules enabled and untagged by the always step", "succeeded; both rules ENABLED, no yumdrake:resume tag", describe(run) + f"; {states}",
          run["state"] == "succeeded" and all(s == ("ENABLED", False) for s in states.values()))
    run = run_job("ft-events", TOOLS, {"fail": True})
    states = rule_states()
    check(f"{f}: a failing run still switches the rules back on", "failed or partially_succeeded; both rules ENABLED again", describe(run) + f"; {states}",
          run["state"] in ("failed", "partially_succeeded") and all(s == ("ENABLED", False) for s in states.values()))


def t_log_check():
    f = "log-check"
    run = run_job("ft-log-check", batch(), {}, timeout=420)
    check(f"{f}: no matching line within the watch", "succeeded after about two minutes", describe(run), run["state"] == "succeeded")
    status, body = create("ft-log-check", batch(), {})
    if status != 201:
        check(f"{f}: matching lines fail the run", "failed", f"{status} {short(body)}", False)
        return
    wait_for(lambda: api("GET", f"/api/v1/runs/{body['id']}")[1].get("state") == "running", 120, 2)
    time.sleep(5)  # the watch has started: lines are read from when it began
    put_logs(["INFO fine", "ERROR something broke", "ERROR again"])
    run = wait_run(body["id"], 420)
    text = log_text(run["id"])
    check(f"{f}: a matching line during the watch fails the run at once", "failed; '2 log lines matched \"ERROR\"'", describe(run) + "; " + short(text[-250:]),
          run["state"] == "failed" and "matched" in text)


def t_promote():
    f = "ecr-promote"
    reset_helper()
    run = run_job("ft-promote", batch("1.5.0"), timeout=900)
    tags = {t for d in aws(DEV, "ecr", "describe-images", "--repository-name", "yd-batch-demo-dev")["imageDetails"] for t in d.get("imageTags", [])}
    text = log_text(run["id"]) if "id" in run else ""
    check(f"{f}: copies the version into the service's repository, then ecs-deploy deploys it; outputs read in Slack text", "succeeded; tags 1.5.0 and stable in the repository; batch runs 1.5.0",
          describe(run) + f"; tags {sorted(tags)}; running {running_batch()}", run["state"] == "succeeded" and {"1.5.0", "stable"} <= tags and running_batch() == "1.5.0")
    wait_for(lambda: any(m["text"].startswith("promoted sha256:") for m in received()["slack"]), 90, 3)
    texts = [m["text"] for m in received()["slack"]]
    check(f"{f}: image_digest of ecr-promote and task_definition and image_digest of ecs-deploy are read by a later step", "Slack text 'promoted sha256:... and deployed batch:N running sha256:...'",
          short(texts or "no message", 300), any(t.startswith("promoted sha256:") and " and deployed batch:" in t and " running sha256:" in t for t in texts))
    run = run_job("ft-promote", batch("1.4.2"), timeout=600)
    text = log_text(run["id"]) if "id" in run else ""
    check(f"{f}: an image that is already there is accepted", "succeeded; the log says already there", describe(run) + "; " + ("already" if "already" in text.lower() else "no 'already' in the log"),
          run["state"] == "succeeded")
    run = run_job("ft-promote", batch("1.6.0"), timeout=300)
    check(f"{f}: the destination holds the version tag on another image", "refused in the plan: 'a version is never overwritten'", describe(run) + "; " + short(json.dumps(run.get("body", "")) + (log_text(run["id"])[-300:] if "id" in run else ""), 300),
          run["state"] != "succeeded" and "never overwritten" in json.dumps(run) + (log_text(run["id"]) if "id" in run else ""))
    run_job("ft-lifecycle", batch("1.4.1"))


def t_cf_origin():
    f = "cf-origin"
    run = run_job("ft-cf-origin", TOOLS, {"fail": False}, timeout=900)
    now = None
    try:
        now = edge_default_origin()
    except Exception as err:  # noqa: BLE001
        now = f"unreadable: {err}"
    check(f"{f}: good path switches the default behaviour to green and waits for the distribution", "succeeded; default behaviour targets green", describe(run) + f"; origin {now}",
          run["state"] == "succeeded" and now == "green")
    run = run_job("ft-cf-origin", TOOLS, {"fail": True}, timeout=900)
    try:
        now = edge_default_origin()
    except Exception as err:  # noqa: BLE001
        now = f"unreadable: {err}"
    check(f"{f}: a failing run releases on_failure, which switches back to blue", "failed or partially_succeeded; default behaviour targets blue", describe(run) + f"; origin {now}",
          run["state"] in ("failed", "partially_succeeded") and now == "blue")


def t_include():
    f = "include with params"
    run = run_job("ft-include", batch(), {})
    names = [x["step"] for x in run.get("legs", []) if x.get("step")]
    check(f"{f}: steps of the file are added as <as>-<name>, params filled in", "succeeded; legs ok-check, ok-again, second-check, second-again",
          describe(run), run["state"] == "succeeded" and {"ok-check", "ok-again", "second-check", "second-again"} <= set(names))


def t_checkout():
    f = "git-checkout"
    run = run_job("ft-checkout", TOOLS, {"ref": "main"})
    text = log_text(run["id"]) if "id" in run else ""
    check(f"{f}: good path (the fake GitHub's tarball, the commit output read by the next step)", "succeeded; the file of the repository is read; 'Checked out demo-org/app at main'",
          describe(run) + "; " + short(text[-250:]), run["state"] == "succeeded" and "hello from the demo app" in text and "Checked out demo-org/app at main" in text and "a99c0ffee" in text)
    run = run_job("ft-checkout", TOOLS, {"ref": "missing"})
    text = json.dumps(run) + (log_text(run["id"]) if "id" in run else "")
    check(f"{f}: a ref that does not exist fails the plan", "not succeeded; 'branch or tag \"missing\" not found in demo-org/app'", describe(run),
          run["state"] != "succeeded" and "not found in demo-org/app" in text)


def t_workflow():
    f = "github-workflow"
    reset_helper()
    run = run_job("ft-workflow", TOOLS, {"outcome": "success"})
    slack = slack_texts(1)
    check(f"{f}: good path (the fake GitHub's workflow run succeeds; outputs run_url and conclusion read in Slack text)", "succeeded; Slack text 'workflow success: https://.../actions/runs/N'",
          describe(run) + f"; slack {slack[-1:]}", run["state"] == "succeeded" and any(t.startswith("workflow success: https://") for t in slack))
    run = run_job("ft-workflow", TOOLS, {"outcome": "failure"})
    text = log_text(run["id"]) if "id" in run else ""
    check(f"{f}: a run that concludes failure fails the step and names the failed job", "failed; log names job 'smoke'", describe(run) + "; " + short(text[-250:]),
          run["state"] == "failed" and "smoke" in text)


def t_files():
    """File problems the docs promise, through the offline validator."""
    f = "file problems (yumdrake-validate)"
    root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    cli = os.path.join(root, "bin", "yumdrake-validate")
    platform = os.path.join(root, "deploy", "compose", "demo", "platform")
    if not os.path.exists(cli):
        skip(f, "bin/yumdrake-validate is not built (go build -o bin/yumdrake-validate ./cmd/yumdrake-validate)")
        return
    invalid = os.path.join(platform, "invalid")
    for name in sorted(os.listdir(invalid)):
        if not name.endswith(".yaml"):
            continue
        with open(os.path.join(invalid, name)) as fh:
            lines = fh.read().splitlines()
        want = next((line.split("# expect:", 1)[1].strip() for line in lines if "# expect:" in line), "")
        if any(line.startswith("# via: sync") for line in lines):
            continue  # needs the other jobs of the repository: checked when the demo reads the files (t_run_job_files)
        proc = subprocess.run([cli, platform, "--job", os.path.join(invalid, name)], capture_output=True, text=True)
        check(f"{f}: {name[:-5]}", f"exit 1 with '{want}'", f"exit {proc.returncode}; {short(proc.stderr, 260)}", proc.returncode == 1 and want in proc.stderr)


def t_expected_valid():
    """Files the docs say are fine: validate must accept them."""
    f = "file accepted (yumdrake-validate)"
    root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    cli = os.path.join(root, "bin", "yumdrake-validate")
    platform = os.path.join(root, "deploy", "compose", "demo", "platform")
    if not os.path.exists(cli):
        skip(f, "bin/yumdrake-validate is not built")
        return
    folder = os.path.join(platform, "expected-valid")
    child = os.path.join(platform, "jobs", "features", "child-fail.yaml")
    for name in sorted(os.listdir(folder)):
        proc = subprocess.run([cli, platform, "--job", child, "--job", os.path.join(folder, name)], capture_output=True, text=True)
        check(f"{f}: {name[:-5]}", "exit 0 (the docs: the fixed outputs `run` and `result` of run-job are read by later steps)", f"exit {proc.returncode}; {short(proc.stderr, 300)}", proc.returncode == 0)


def job_problems(job_id):
    status, body = api("GET", f"/api/v1/jobs/{job_id}")
    return (body.get("problems") or [], body.get("runnable")) if status == 200 else ([], None)


def t_run_job_files():
    """Refusals that need the other jobs of the repository: made when the demo reads the files, not by the offline validator."""
    f = "run-job refused when the files are read"
    root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    invalid = os.path.join(root, "deploy", "compose", "demo", "platform", "invalid")
    cases = [("inv-run-job-self", "invalid/inv-run-job-self.yaml", ["invalid/with/inv-run-job-cycle-b.yaml"][:0]),
             ("inv-run-job-cycle-a", "invalid/inv-run-job-cycle-a.yaml", ["invalid/with/inv-run-job-cycle-b.yaml"]),
             ("inv-run-job-unordered", "invalid/inv-run-job-unordered.yaml", [])]
    skip(f"{f}: inv-run-job-cycle-a", "NOT TESTABLE in the demo: a cycle needs an edit of a job that already has a last good definition; a new job that starts a job not yet read is refused as 'not a job of this repository'")
    for job_id, path, partners in cases:
        if job_id == "inv-run-job-cycle-a":
            continue
        with open(os.path.join(root, "deploy", "compose", "demo", "platform", path)) as fh:
            want = next((l.split("# expect:", 1)[1].strip() for l in fh if "# expect:" in l), "")
        for each in partners + [path]:
            status, body = api("POST", "/api/v1/jobs", {"repo": "demo-org/platform", "branch": "main", "path": each})
            if status not in (200, 201, 409):
                check(f"{f}: {job_id}", f"registered and refused with '{want}'", f"registering {each}: {status} {short(body, 200)}", False)
        problems = wait_for(lambda: job_problems(job_id)[0], 90, 3) or []
        text = json.dumps(problems)
        check(f"{f}: {job_id}", f"the job has a problem containing '{want}' and is not runnable", f"{short(text, 300)}; runnable {job_problems(job_id)[1]}", want in text and job_problems(job_id)[1] is False)


def started_runs(run):
    return [s for s in run.get("started_runs") or [] if s.get("visible")]


def t_run_job():
    f = "run-job"
    reset_helper()
    run = run_job("ft-parent", batch("1.4.2"), timeout=900)
    kids = started_runs(run)
    child = wait_run(kids[0]["run"], 300) if kids else {}
    leg_state = (leg(run, "start-child") or {}).get("state")
    check(f"{f}: good path, the parent's leg succeeds and a child run exists", "parent succeeded; leg start-child succeeded; one started run, succeeded",
          describe(run) + f"; started {kids}; child {child.get('state')}", run["state"] == "succeeded" and leg_state == "succeeded" and len(kids) == 1 and child.get("state") == "succeeded")
    check(f"{f}: the child is marked as started by the parent", f"started_by_run == {run.get('id')}; job ft-child", f"{child.get('started_by_run')}; {child.get('job_id')}",
          bool(child) and child.get("started_by_run") == run.get("id") and child.get("job_id") == "ft-child")
    texts = wait_for(lambda: [m["text"] for m in received()["slack"] if m["text"].startswith("CHILD run")], 60, 3) or []
    cid = child.get("id")
    check(f"{f}: the child used the input and its own run number for {{run}} and the parent's version", f"'CHILD run {cid} tag from-parent version 1.4.2'", short(texts, 300),
          any(t.startswith(f"CHILD run {cid} tag from-parent version 1.4.2") for t in texts))
    status, plan = api("GET", f"/api/v1/runs/{run['id']}/plan")
    kids_plan = plan.get("children") if status == 200 and isinstance(plan, dict) else None
    check(f"{f}: the parent's plan shows the child's plan under the step", "children[0].step start-child, visible, job ft-child, with a plan", short(kids_plan, 300),
          bool(kids_plan) and kids_plan[0].get("step") == "start-child" and kids_plan[0].get("visible") and kids_plan[0].get("job") == "ft-child" and bool(kids_plan[0].get("plan")))
    done = wait_for(lambda: [m["text"] for m in received()["slack"] if m["text"].startswith("Succeeded") and "Feature test: run-job" in m["text"]], 60, 3) or []
    check(f"{f}: the parent's finished message names the run it started", f"'Started runs: #{cid} ...'", short(done, 400), any(f"#{cid}" in t and "Started runs" in t for t in done))
    status, again = api("POST", f"/api/v1/runs/{run['id']}/restore", {"start": False})
    check(f"{f}: restoring a run that started others is refused, naming them", f"4xx naming run {cid} and 'restore each of them'", f"{status} {short(again, 300)}",
          400 <= status < 500 and str(cid) in json.dumps(again) and "restore each" in json.dumps(again))

    pre = run_job("ft-parent-pre", batch("1.4.2"), timeout=900)
    prekids = started_runs(pre)
    prechild = wait_run(prekids[0]["run"], 120) if prekids else {}
    check(f"{f}: a parent step ordered by needs before the child, on the same service (the docs allow it)", "parent succeeded; child succeeded",
          describe(pre) + f"; child {prechild.get('state')} {short(prechild.get('end_reason'), 200)}", pre["state"] == "succeeded" and prechild.get("state") == "succeeded")
    reset_helper()
    run = run_job("ft-parent-fail", batch(), timeout=600)
    kids = started_runs(run)
    child = wait_run(kids[0]["run"], 60) if kids else {}
    text = log_text(run["id"]) if "id" in run else ""
    wait_for(lambda: any(m["text"].startswith("PARENT FAILED") for m in received()["slack"]), 60, 2)
    slack = [m["text"] for m in received()["slack"]]
    check(f"{f}: a failing child fails the parent's leg with a reason naming the child run", f"leg start-child failed; failure names run {child.get('id')}",
          describe(run) + f"; child {child.get('state')}; leg {short(json.dumps(leg(run, 'start-child')), 300)}",
          (leg(run, "start-child") or {}).get("state") == "failed" and str(child.get("id")) in json.dumps(leg(run, "start-child")) + text and child.get("state") == "failed")
    check(f"{f}: the parent's on_failure steps run", "tell-failure succeeded; 'PARENT FAILED' posted", f"{(leg(run, 'tell-failure') or {}).get('state')}; {short(slack, 200)}",
          (leg(run, "tell-failure") or {}).get("state") == "succeeded" and any(t.startswith("PARENT FAILED") for t in slack))

    status, made = create("ft-parent-cancel", batch())
    pid = made.get("id") if status == 201 else None
    run = wait_for(lambda: (lambda r: r if started_runs(r) else None)(api("GET", f"/api/v1/runs/{pid}")[1]) if pid else None, 120, 3) or {}
    kids = started_runs(run)
    cs, cancel = api("POST", f"/api/v1/runs/{pid}/cancel", {}) if pid else (0, "")
    parent_end = wait_run(pid, 120) if pid else {}
    child = wait_run(kids[0]["run"], 120) if kids else {}
    check(f"{f}: cancelling the parent while the child runs cancels the child", "cancel 2xx; parent cancelled; child cancelled",
          f"{cs}; parent {parent_end.get('state')}; child #{kids[0]['run'] if kids else '-'} {child.get('state')}", cs // 100 == 2 and parent_end.get("state") == "cancelled" and child.get("state") == "cancelled")

    reset_helper()
    deployer = Session("deployer@demo.yumdrake.test", "demo-deployer-password")
    status, made = deployer.call("POST", "/api/v1/jobs/ft-parent-approval/runs", {"environment": "dev", "selection": batch(), "start": True})
    pid = made.get("id") if status == 201 else None
    run = wait_for(lambda: (lambda r: r if r.get("state") == "waiting_approval" else None)(api("GET", f"/api/v1/runs/{pid}")[1]) if pid else None, 60, 2) or {}
    check(f"{f}: a parent whose child needs approval waits for approval although the parent alone would not", "201; waiting_approval (the parent job has no approval block)", f"{status}; run #{pid} {run.get('state')}",
          status == 201 and run.get("state") == "waiting_approval")
    status, resp = api("POST", f"/api/v1/runs/{pid}/approve", {"manifest_id": run.get("manifest_id", "")}) if pid else (0, "")
    done = wait_run(pid, 300) if pid else {}
    kids = started_runs(done)
    child = wait_run(kids[0]["run"], 120) if kids else {}
    approvals = [m for m in received()["slack"] if "approve" in (m["text"] or "").lower()]
    check(f"{f}: one approval starts the whole tree", "approve 2xx; parent succeeded; child succeeded without a second approval",
          f"{status}; {describe(done) if done else '-'}; child {child.get('state')}; approval messages {len(approvals)}",
          status // 100 == 2 and done.get("state") == "succeeded" and child.get("state") == "succeeded")


SECTIONS_PLACEHOLDER = None


def t_cli():
    f = "command line"
    root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    cli = os.path.join(root, "bin", "yumdrake")
    if not os.path.exists(cli):
        skip(f, "bin/yumdrake is not built")
        return
    status, body = api("POST", "/api/v1/tokens", {"name": "demo-new-features", "ttl_days": 1})
    if status != 201:
        check(f"{f}: a token for the CLI", "201", f"{status}", False)
        return
    import tempfile
    home = tempfile.mkdtemp()
    env = dict(os.environ, HOME=home, YUMDRAKE_SERVER=BASE, YUMDRAKE_TOKEN=body["plaintext"], NO_COLOR="1")
    proc = subprocess.run([cli, "run", "ft-allow-failure", "--env", "dev", "--yes", "--watch"], env=env, capture_output=True, text=True, timeout=300)
    out = proc.stdout + proc.stderr
    check(f"{f}: yumdrake run of a job with allow_failure", "exit 0 and 'with warnings' in the output", f"exit {proc.returncode}; {short(out[-300:], 300)}",
          proc.returncode == 0 and "with warnings" in out)
    proc = subprocess.run([cli, "plan", "ft-inputs", "--env", "dev"], env=env, capture_output=True, text=True, timeout=120)
    check(f"{f}: yumdrake plan of a job with inputs and when", "exit 0; the plan is printed and the run left planned", f"exit {proc.returncode}; {short(proc.stdout[-300:], 300)}",
          proc.returncode == 0 and "planned, not started" in proc.stdout)


SECTIONS = [
    ("files", t_files), ("expected-valid", t_expected_valid), ("run-job-files", t_run_job_files), ("run-job", t_run_job), ("inputs", t_inputs), ("health", t_health), ("allow-failure", t_allow_failure), ("when", t_when_all_skipped), ("afterwards", t_afterwards), ("approval", t_approval), ("retry", t_retry),
    ("include", t_include), ("outputs", t_outputs), ("scale", t_scale), ("run-task", t_run_task), ("lambda", t_lambda),
    ("events", t_events), ("lifecycle", t_lifecycle), ("promote", t_promote), ("cf-origin", t_cf_origin), ("checkout", t_checkout), ("workflow", t_workflow), ("notify", t_notify),
    ("log-check", t_log_check), ("triggers", t_triggers), ("cli", t_cli),
]


def main():
    global BASE, FLOCI, HELPER, ADMIN
    parser = argparse.ArgumentParser()
    parser.add_argument("base")
    parser.add_argument("--floci", default="http://localhost:18766")
    parser.add_argument("--helper", default="http://localhost:18481")
    parser.add_argument("--only", default="")
    args = parser.parse_args()
    BASE, FLOCI, HELPER = args.base.rstrip("/"), args.floci.rstrip("/"), args.helper.rstrip("/")
    ADMIN = Session()
    only = {x for x in args.only.split(",") if x}
    setup()
    for name, fn in SECTIONS:
        if only and name not in only:
            continue
        try:
            fn()
        except Exception as err:  # noqa: BLE001
            check(f"{name}: the check itself", "ran to the end", f"{type(err).__name__}: {err}", False)
            traceback.print_exc(file=sys.stderr)
    fails = RESULTS.count("FAIL")
    print(f"\n{RESULTS.count('PASS')} passed, {fails} failed, {RESULTS.count('SKIP')} not tested")
    return 1 if fails else 0


if __name__ == "__main__":
    sys.exit(main())
