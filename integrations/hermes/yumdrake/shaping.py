"""Turn Yumdrake's payloads into compact dicts for a language model: only fields that help, capped lengths."""
from __future__ import annotations

from collections import Counter
from typing import Any, Iterable

MAX_DETAIL_CHARS = 400
MAX_FAILURES = 10
MAX_PROBLEMS = 5
MAX_STEPS = 40
MAX_VERSIONS_PER_GROUP = 5
MAX_ENDED_FREEZES = 10
MAX_LOCKS = 20


def clip(text: Any, limit: int = MAX_DETAIL_CHARS) -> str:
    text = "" if text is None else str(text)
    return text if len(text) <= limit else text[: limit - 1] + "…"


def pick(source: dict[str, Any], *keys: str) -> dict[str, Any]:
    return {key: source.get(key) for key in keys}


def run_url(server: str, run_id: Any) -> str:
    return f"{server}/runs/{run_id}"


def job_url(server: str, job_row_id: Any) -> str:
    return f"{server}/jobs/{job_row_id}"


def user_and_token(me: dict[str, Any]) -> dict[str, Any]:
    token = me.get("token") if isinstance(me.get("token"), dict) else None
    shaped_token = None
    if token is not None:
        shaped_token = {
            "access": token.get("access"),
            "read_only": bool(token.get("read_only")),
            "grants": [pick(g, "action", "label", "environment", "folder_id") for g in token.get("grants") or []],
        }
    return {
        "user": pick(me, "id", "email", "name", "admin", "source"),
        "token": shaped_token,
        "user_grants": [pick(g, "action", "label", "environment", "folder_id") for g in (me.get("grants") or [])[:50]],
    }


def token_summary(token: dict[str, Any] | None) -> str:
    if token is None:
        return "The server does not report what this token may do; try a read first and expect a 403 on anything it may not do."
    if token.get("access") == "full":
        text = "This token has full access: it can do everything its owner can"
    else:
        grants = token.get("grants") or []
        text = f"This token is limited to {len(grants)} grant(s); see token.grants for exactly what it may do"
    if token.get("read_only"):
        text += ", but it is read-only: every change (start, cancel, approve, reject, re-run) will be refused"
    return text + "."


def job_row(server: str, job: dict[str, Any]) -> dict[str, Any]:
    return {
        "id": job.get("id"),
        "job_id": job.get("job_id"),
        "title": job.get("title"),
        "folder": job.get("folder"),
        "labels": job.get("labels") or [],
        "runnable": job.get("runnable"),
        "services": job.get("services"),
        "approval_labels": job.get("approval_labels") or [],
        "problem_count": job.get("problem_count"),
        "sync_error": job.get("sync_error") or "",
        "url": job_url(server, job.get("id")),
    }


def job_detail(server: str, job: dict[str, Any], environments: list[dict[str, Any]] | None) -> dict[str, Any]:
    definition = job.get("definition") or {}
    out = job_row(server, job)
    out["groups"] = [
        {"id": g.get("id"), "services": g.get("services") or [], "needs_version": g.get("needs_version")}
        for g in definition.get("groups") or []
    ]
    out["inputs"] = [
        {k: v for k, v in {
            "name": i.get("name"), "type": i.get("type"), "title": i.get("title"), "required": bool(i.get("required")),
            "default": i.get("default"), "options": i.get("options"),
        }.items() if v not in (None, [], "")}
        for i in definition.get("inputs") or []
    ]
    out["steps"] = [pick(s, "name", "use") for s in (definition.get("steps") or [])[:MAX_STEPS]]
    out["problems"] = [clip(p.get("message") if isinstance(p, dict) else p) for p in (job.get("problems") or [])[:MAX_PROBLEMS]]
    if environments is not None:
        out["environments"] = environments
    if definition.get("approval"):
        out["approval_labels"] = definition["approval"].get("labels") or []
    return out


def environments_for(inventory: dict[str, Any], labels: Iterable[str]) -> list[dict[str, Any]]:
    wanted = set(labels)
    return [pick(e, "name", "label") for e in inventory.get("environments") or [] if e.get("label") in wanted]


def versions_summary(versions: dict[str, Any]) -> dict[str, Any]:
    out: dict[str, Any] = {}
    for group, info in (versions.get("groups") or {}).items():
        entry: dict[str, Any] = {"common": (info.get("common") or [])[:MAX_VERSIONS_PER_GROUP]}
        if info.get("unavailable"):
            entry["unavailable"] = info["unavailable"]
        out[group] = entry
    return out


def run_row(server: str, run: dict[str, Any]) -> dict[str, Any]:
    return {
        "id": run.get("id"),
        "job_id": run.get("job_id"),
        "environment": run.get("environment"),
        "state": run.get("state"),
        "kind": run.get("kind"),
        "wait_reason": run.get("wait_reason") or "",
        "end_reason": run.get("end_reason") or "",
        "requested_by": run.get("requested_by_name"),
        "via": run.get("via"),
        "created_at": run.get("created_at"),
        "url": run_url(server, run.get("id")),
    }


def run_detail(server: str, run: dict[str, Any]) -> dict[str, Any]:
    out = run_row(server, run)
    out["job_name"] = run.get("job_name")
    out["started_at"] = run.get("started_at")
    out["finished_at"] = run.get("finished_at")
    out["approval_required"] = run.get("approval_required")
    if run.get("approval"):
        out["approval"] = pick(run["approval"], "decision", "comment", "requested_at", "expires_at")
    out["inputs"] = [pick(i, "name", "value") for i in run.get("inputs") or []]
    per_step: dict[str, Counter[str]] = {}
    for leg in run.get("legs") or []:
        per_step.setdefault(str(leg.get("step") or leg.get("kind") or ""), Counter())[str(leg.get("state"))] += 1
    out["steps"] = [
        {"name": s.get("name"), "use": s.get("use"), "legs": dict(per_step.get(str(s.get("name")), {}))}
        for s in (run.get("steps") or [])[:MAX_STEPS]
    ]
    failures = (run.get("summary") or {}).get("failures") or []
    out["failures"] = [
        {"service": f.get("service"), "step": f.get("step"), "short": f.get("short"), "detail": clip(f.get("detail"))}
        for f in failures[:MAX_FAILURES]
    ]
    out["leg_counts"] = (run.get("summary") or {}).get("counts") or {}
    if run.get("restore_note"):
        out["restore_note"] = run["restore_note"]
    return out


def plan_summary(plan: dict[str, Any]) -> dict[str, Any]:
    checks = plan.get("checks") or []
    counts = {"passed": 0, "failed": 0, "not_verified": 0, "warning": 0}
    for check in checks:
        status = check.get("status")
        if status in ("passed", "failed", "warning"):
            counts[status] += 1
        else:
            counts["not_verified"] += 1
    return {
        "id": plan.get("id"),
        "services": [pick(s, "name", "group", "version", "previous_version") for s in plan.get("services") or []],
        "checks": counts,
        "problems": [
            {"name": str(c.get("name")) + (f" ({c['service']})" if c.get("service") else ""), "status": c.get("status"), "detail": clip(c.get("detail"))}
            for c in checks if c.get("status") != "passed"
        ],
    }


def approval_item(server: str, item: dict[str, Any]) -> dict[str, Any]:
    out = pick(item, "run_id", "job_id", "environment", "versions", "requested_by_name", "requested_at", "expires_at",
               "can_approve", "reason", "foreign_reasons")
    out["inputs"] = [pick(i, "name", "value") for i in item.get("inputs") or []]
    out["url"] = run_url(server, item.get("run_id"))
    return out


def queue_summary(server: str, queue: dict[str, Any]) -> dict[str, Any]:
    return {
        "runs": [
            {**pick(r, "id", "job_id", "environment", "state", "wait_reason", "blocked_by_run_id", "waited_seconds"),
             "url": run_url(server, r.get("id"))}
            for r in queue.get("runs") or []
        ],
        "locks": [pick(lock, "resource", "run_id") for lock in (queue.get("locks") or [])[:MAX_LOCKS]],
        "runners": len(queue.get("runners") or []),
        "free_slots": queue.get("free_slots"),
        "queued_legs": queue.get("queued_legs"),
    }


def schedule_row(server: str, schedule: dict[str, Any]) -> dict[str, Any]:
    last = schedule.get("last_firing") or {}
    return {
        **pick(schedule, "id", "name", "job_id", "environment", "when", "state", "pause_reason", "next_fire_at", "owner_name"),
        "last_outcome": last.get("outcome"),
        "last_fired_at": last.get("fired_at"),
        "last_run_id": last.get("run_id"),
        "url": f"{server}/schedules/{schedule.get('id')}",
    }


def freeze_row(freeze: dict[str, Any]) -> dict[str, Any]:
    return pick(freeze, "id", "environment", "jobs", "reason", "created_by_name", "expires_at", "ended_at", "active")


def freezes_summary(data: dict[str, Any]) -> dict[str, Any]:
    ended = data.get("ended") or []
    return {
        "active": [freeze_row(f) for f in data.get("active") or []],
        "ended": [freeze_row(f) for f in ended[:MAX_ENDED_FREEZES]],
        "ended_truncated": len(ended) > MAX_ENDED_FREEZES,
    }
