"""The Yumdrake tools: schemas, handlers and the approval hook. Every handler returns a JSON string and never raises."""
from __future__ import annotations

import difflib
import json
import logging
import time
from collections import deque
from typing import Any, Callable, Mapping
from urllib.parse import quote

from . import shaping
from .client import ApiError, YumdrakeClient
from .credentials import CredentialError, as_bool, resolve

log = logging.getLogger(__name__)

TOOLSET = "yumdrake"
DEFAULT_TIMEOUT = 30.0
PLAN_POLL_ATTEMPTS = 60
PLAN_POLL_SECONDS = 1.0
LOG_PAGE_LINES = 1000
MAX_LOG_PAGES = 50
DEFAULT_TAIL_LINES = 200
DEFAULT_LOG_BYTES = 20_000
HOOK_LOOKUP_TIMEOUT = 5.0

WRITE_TOOLS = (
    "yumdrake_start_run",
    "yumdrake_cancel_run",
    "yumdrake_approve_run",
    "yumdrake_reject_run",
    "yumdrake_rerun_failed",
)


def _sleep(seconds: float) -> None:
    time.sleep(seconds)


class ToolError(Exception):
    """A problem with the request that the model can fix or report; the message is shown to it."""


# ---- argument helpers -------------------------------------------------------------------------------------------


def _int(args: Mapping[str, Any], name: str, *, default: int | None = None, minimum: int = 1, maximum: int | None = None,
         clamp: bool = False) -> int | None:
    value = args.get(name)
    if value is None or value == "":
        return default
    if isinstance(value, bool) or not (isinstance(value, int) or (isinstance(value, str) and value.strip().isdigit())):
        raise ToolError(f"{name} must be a whole number.")
    number = int(value)
    if number < minimum:
        raise ToolError(f"{name} must be at least {minimum}.")
    if maximum is not None and number > maximum:
        if not clamp:
            raise ToolError(f"{name} must be at most {maximum}.")
        number = maximum
    return number


def _run_id(args: Mapping[str, Any]) -> int:
    value = _int(args, "run_id")
    if value is None:
        raise ToolError("run_id is required: the run's number, as shown by yumdrake_runs.")
    return value


def _str(args: Mapping[str, Any], name: str, *, required: bool = False) -> str:
    value = args.get(name)
    if value is None or value == "":
        if required:
            raise ToolError(f"{name} is required.")
        return ""
    if not isinstance(value, str):
        raise ToolError(f"{name} must be text.")
    return value.strip()


def _str_list(args: Mapping[str, Any], name: str) -> list[str]:
    value = args.get(name)
    if value is None or value == "":
        return []
    if isinstance(value, str):
        return [part.strip() for part in value.split(",") if part.strip()]
    if isinstance(value, list) and all(isinstance(v, str) for v in value):
        return [v.strip() for item in value for v in item.split(",") if v.strip()]
    raise ToolError(f"{name} must be a list of text values.")


def _str_map(args: Mapping[str, Any], name: str) -> dict[str, str]:
    value = args.get(name)
    if value is None:
        return {}
    if not isinstance(value, dict):
        raise ToolError(f"{name} must be an object of text values.")
    return {str(k): str(v) for k, v in value.items()}


def _bool(args: Mapping[str, Any], name: str) -> bool:
    return as_bool(args.get(name))


def _dumps(value: Any) -> str:
    return json.dumps(value, ensure_ascii=False, default=str)


# ---- job selection ----------------------------------------------------------------------------------------------


def build_selection(definition: Mapping[str, Any], versions: Mapping[str, str], only: list[str], use_latest: bool,
                    latest_for: Callable[[str], str]) -> dict[str, Any]:
    """The body's `selection`, checked against the job as the CLI does; every problem is reported at once."""
    groups = definition.get("groups") or []
    group_ids = [g["id"] for g in groups]
    services = sorted({s for g in groups for s in g.get("services") or []})
    by_id = {g["id"]: g for g in groups}
    problems: list[str] = []
    group_version: dict[str, str] = {}
    service_version: dict[str, dict[str, str]] = {}

    for key, version in versions.items():
        if not version:
            problems.append(f"versions[{key!r}] needs a version.")
            continue
        group_id, _, service = key.partition(".")
        if key in by_id:
            if not by_id[key].get("needs_version", True):
                problems.append(f"group {key!r} takes no version: none of its steps deploys a version.")
            else:
                group_version[key] = version
        elif group_id in by_id and service in (by_id[group_id].get("services") or []):
            service_version.setdefault(group_id, {})[service] = version
        elif group_id not in by_id:
            problems.append(f"unknown group {group_id!r} in versions. Groups: {', '.join(group_ids)}")
        else:
            problems.append(f"service {service!r} is not in group {group_id!r}. Services: {', '.join(by_id[group_id].get('services') or [])}")

    only_names = set()
    for name in only:
        if name in by_id or name in services:
            only_names.add(name)
        else:
            problems.append(f"unknown name {name!r} in only. Groups: {', '.join(group_ids)}. Services: {', '.join(services)}")

    selection: dict[str, Any] = {}
    for group in groups:
        chosen = [s for s in group.get("services") or [] if not only_names or group["id"] in only_names or s in only_names]
        if not chosen:
            continue
        gid = group["id"]
        if not group.get("needs_version", True):
            selection[gid] = {"version": "", "services": {s: "" for s in chosen}}
            continue
        overrides = {s: service_version.get(gid, {}).get(s, "") for s in chosen}
        version = group_version.get(gid, "")
        missing = [s for s, v in overrides.items() if not v and not version]
        if missing and use_latest and not problems:
            try:
                version, missing = latest_for(gid), []
            except ToolError as err:
                problems.append(f"group {gid!r}: {err}")
        if missing and not use_latest:
            problems.append(f"group {gid!r} has no version for {', '.join(missing)}: pass versions={{{gid!r}: VERSION}} (or latest=true for the newest common version).")
        selection[gid] = {"version": version, "services": overrides}
    if not problems and not selection:
        problems.append(f"nothing is selected. Groups: {', '.join(group_ids)}. Services: {', '.join(services)}")
    if problems:
        raise ToolError("\n".join(problems))
    return selection


# ---- the toolbox ------------------------------------------------------------------------------------------------


class Toolbox:
    """Handlers for every tool, built from the plugin settings. Credentials are looked up on each call."""

    def __init__(self, settings: Mapping[str, Any]) -> None:
        self.settings = dict(settings)
        try:
            self.timeout = min(max(float(settings.get("timeout_seconds") or DEFAULT_TIMEOUT), 0.1), 300.0)
        except (TypeError, ValueError):
            self.timeout = DEFAULT_TIMEOUT
        self.confirm_changes = as_bool(settings.get("confirm_changes"), default=True)
        # register() clears this when the approval hook could not be installed.
        self.can_ask_for_confirmation = True

    # -- plumbing

    def available(self) -> bool:
        try:
            resolve(self.settings)
        except CredentialError:
            return False
        return True

    def client(self, timeout: float | None = None) -> YumdrakeClient:
        return YumdrakeClient(resolve(self.settings), timeout or self.timeout)

    def _safe(self, fn: Callable[[Mapping[str, Any]], Any], *, changes_state: bool = False) -> Callable[..., str]:
        def handler(args: Any = None, **kwargs: Any) -> str:
            try:
                if changes_state and self.confirm_changes and not self.can_ask_for_confirmation:
                    raise ToolError("This Hermes cannot ask for confirmation, so this tool will not change anything. The operator may "
                                    "set confirm_changes to false to allow unconfirmed changes (the token's own limits still apply).")
                if not isinstance(args, dict):
                    raise ToolError("The arguments must be an object.")
                return self._scrub(_dumps(fn(args)))
            except (ToolError, CredentialError) as err:
                return self._error(str(err))
            except ApiError as err:
                return self._error(err.message)
            except Exception as err:  # a handler must never raise into Hermes
                log.exception("yumdrake: unexpected error in a tool")
                return self._error(f"Unexpected error in the Yumdrake plugin: {err}")

        return handler

    def _error(self, message: str) -> str:
        return _dumps({"error": self._scrub(message)})

    def _scrub(self, text: str) -> str:
        try:
            token = resolve(self.settings).token
        except CredentialError:
            return text
        return text.replace(token, "[redacted]")

    def _resolve_job(self, client: YumdrakeClient, name: str) -> dict[str, Any]:
        jobs = (client.request("GET", "/api/v1/jobs") or {}).get("jobs") or []
        exact = [j for j in jobs if j.get("path") == name]
        partial = [j for j in jobs if j.get("job_id") == name or str(j.get("id")) == name
                   or (j.get("path") or "").endswith("/" + name)]
        matched = exact or partial
        if len(matched) == 1:
            return matched[0]
        ids = [str(j.get("job_id")) for j in jobs]
        if matched:
            raise ToolError(f"{name!r} matches several jobs: {', '.join(str(j.get('path')) for j in matched)}. Use a longer path.")
        close = difflib.get_close_matches(name, ids, n=5, cutoff=0.5)
        hint = f"Closest: {', '.join(close)}." if close else f"Jobs: {', '.join(ids[:10])}{'…' if len(ids) > 10 else ''}."
        raise ToolError(f"unknown job {name!r}. {hint} Use yumdrake_jobs to list them.")

    @staticmethod
    def _job_ref(job: Mapping[str, Any]) -> str:
        return quote(str(job["job_id"]), safe="") if job.get("job_id") else str(job.get("id"))

    # -- read tools

    def whoami(self, args: Mapping[str, Any]) -> Any:
        client = self.client()
        me = client.request("GET", "/api/v1/me") or {}
        shaped = shaping.user_and_token(me)
        shaped["summary"] = shaping.token_summary(shaped["token"])
        shaped["server"] = client.server
        return shaped

    def jobs(self, args: Mapping[str, Any]) -> Any:
        name, folder = _str(args, "name").lower(), _str(args, "folder").lower()
        limit = _int(args, "limit", default=50, maximum=200, clamp=True)
        client = self.client()
        rows = (client.request("GET", "/api/v1/jobs") or {}).get("jobs") or []
        rows = [j for j in rows
                if (not name or name in f"{j.get('job_id')} {j.get('title')} {j.get('path')}".lower())
                and (not folder or folder in str(j.get("folder") or "").lower())]
        return {"jobs": [shaping.job_row(client.server, j) for j in rows[:limit]], "total": len(rows), "truncated": len(rows) > limit}

    def job(self, args: Mapping[str, Any]) -> Any:
        name, environment = _str(args, "job", required=True), _str(args, "environment")
        client = self.client()
        found = self._resolve_job(client, name)
        ref = self._job_ref(found)
        detail = client.request("GET", f"/api/v1/jobs/{ref}") or {}
        environments = None
        try:
            inventory = client.request("GET", "/api/v1/inventory") or {}
            environments = shaping.environments_for(inventory, (detail.get("definition") or {}).get("labels") or found.get("labels") or [])
        except ApiError:
            pass  # the job is still useful without the environment names
        out = shaping.job_detail(client.server, {**found, **detail}, environments)
        if environment:
            try:
                out["versions"] = shaping.versions_summary(client.request("GET", f"/api/v1/jobs/{ref}/versions", query={"environment": environment}) or {})
            except ApiError as err:
                out["versions_error"] = err.message
        return out

    def runs(self, args: Mapping[str, Any]) -> Any:
        job, environment = _str(args, "job"), _str(args, "environment")
        states = _str_list(args, "state")
        limit = _int(args, "limit", default=20, maximum=100, clamp=True)
        before = _int(args, "before")
        client = self.client()
        query: dict[str, Any] = {"limit": limit}
        if job:
            query["job"] = self._resolve_job(client, job)["id"]
        if environment:
            query["environment"] = environment
        if states:
            query["state"] = states
        if before:
            query["before"] = before
        data = client.request("GET", "/api/v1/runs", query=query) or {}
        next_before = data.get("next_before")
        return {"runs": [shaping.run_row(client.server, r) for r in data.get("runs") or []],
                "truncated": next_before is not None, "next_before": next_before}

    def run(self, args: Mapping[str, Any]) -> Any:
        run_id, include_plan = _run_id(args), _bool(args, "include_plan")
        client = self.client()
        out = shaping.run_detail(client.server, client.request("GET", f"/api/v1/runs/{run_id}") or {})
        if include_plan:
            try:
                out["plan"] = shaping.plan_summary(client.request("GET", f"/api/v1/runs/{run_id}/plan") or {})
            except ApiError as err:
                out["plan_error"] = err.message
        return out

    def run_log(self, args: Mapping[str, Any]) -> Any:
        run_id = _run_id(args)
        tail = _int(args, "tail_lines", default=DEFAULT_TAIL_LINES, maximum=2000, clamp=True)
        max_bytes = _int(args, "max_bytes", default=DEFAULT_LOG_BYTES, minimum=500, maximum=200_000, clamp=True)
        filters = {"step": _str(args, "step"), "service": _str(args, "service"), "level": _str(args, "level"), "q": _str(args, "contains")}
        client = self.client()
        run = client.request("GET", f"/api/v1/runs/{run_id}") or {}
        names = {leg.get("id"): (leg.get("step") or "plan", leg.get("service") or "") for leg in run.get("legs") or []}
        label = lambda leg_id: "/".join(p for p in names.get(leg_id, (f"leg {leg_id}", "")) if p)  # noqa: E731

        kept: deque[str] = deque(maxlen=tail)
        total, gaps, after, complete = 0, [], "", False
        for _ in range(MAX_LOG_PAGES):
            query: dict[str, Any] = {"limit": LOG_PAGE_LINES, **{k: v for k, v in filters.items() if v}}
            if after:
                query["after"] = after
            page = client.request("GET", f"/api/v1/runs/{run_id}/log", query=query) or {}
            for line in page.get("lines") or []:
                total += 1
                stamp = str(line.get("at") or "")[11:19]
                kept.append(f"{stamp} {label(line.get('leg_id'))} {line.get('level')} {line.get('text')}".replace("\r", ""))
            for gap in page.get("gaps") or []:
                step, service = names.get(gap.get("leg_id"), ("", ""))
                gaps.append({"step": step, "service": service, "from_seq": gap.get("from_seq"), "to_seq": gap.get("to_seq"),
                             "note": gap.get("note") or ""})
            nxt = page.get("next") or ""
            if not nxt or nxt == after or not page.get("lines"):
                complete = True
                break
            after = nxt
        shown: list[str] = []
        size = 0
        for text in reversed(kept):
            cost = len(text.encode()) + 1
            if size + cost > max_bytes:
                if not shown:  # one very long line: keep its end
                    shown.append(text.encode()[-(max_bytes - 1):].decode(errors="ignore"))
                break
            shown.append(text)
            size += cost
        shown.reverse()
        truncated = len(shown) < total or not complete
        out: dict[str, Any] = {"run_id": run_id, "text": "\n".join(shown), "lines_shown": len(shown), "lines_total": total,
                               "truncated": truncated, "gaps": gaps, "url": shaping.run_url(client.server, run_id)}
        if truncated:
            out["note"] = ("Only the newest lines are shown." if complete else
                           f"The log is longer than {MAX_LOG_PAGES * LOG_PAGE_LINES} lines; lines_total is only what was read.") + \
                " Narrow it with step, service, level or contains, or raise tail_lines."
        return out

    def approvals(self, args: Mapping[str, Any]) -> Any:
        client = self.client()
        items = (client.request("GET", "/api/v1/approvals") or {}).get("approvals") or []
        return {"approvals": [shaping.approval_item(client.server, i) for i in items], "count": len(items)}

    def queue(self, args: Mapping[str, Any]) -> Any:
        client = self.client()
        return shaping.queue_summary(client.server, client.request("GET", "/api/v1/queue") or {})

    def schedules(self, args: Mapping[str, Any]) -> Any:
        limit = _int(args, "limit", default=50, maximum=200, clamp=True)
        client = self.client()
        rows = (client.request("GET", "/api/v1/schedules") or {}).get("schedules") or []
        return {"schedules": [shaping.schedule_row(client.server, s) for s in rows[:limit]], "total": len(rows), "truncated": len(rows) > limit}

    def freezes(self, args: Mapping[str, Any]) -> Any:
        return shaping.freezes_summary(self.client().request("GET", "/api/v1/freezes") or {})

    # -- write tools

    def _wait_for_plan(self, client: YumdrakeClient, run_id: int) -> dict[str, Any]:
        for _ in range(PLAN_POLL_ATTEMPTS):
            run = client.request("GET", f"/api/v1/runs/{run_id}") or {}
            if run.get("state") != "resolving":
                return run
            _sleep(PLAN_POLL_SECONDS)
        raise ToolError(f"Run {run_id} is still being planned after {int(PLAN_POLL_ATTEMPTS * PLAN_POLL_SECONDS)} seconds. "
                        f"It was created but not started; check it with yumdrake_run (run_id {run_id}).")

    def _plan_and_start(self, client: YumdrakeClient, run_id: int, start: bool) -> dict[str, Any]:
        """What the CLI does after creating a run: wait for the plan, look at it, then start unless a check failed."""
        url = shaping.run_url(client.server, run_id)
        run = self._wait_for_plan(client, run_id)
        result: dict[str, Any] = {"run_id": run_id, "state": run.get("state"), "started": False, "url": url}
        if run.get("state") != "planned":
            result["message"] = f"The run is {run.get('state')} and was not started: {run.get('end_reason') or 'it cannot be started'}"
            return result
        try:
            result["plan"] = shaping.plan_summary(client.request("GET", f"/api/v1/runs/{run_id}/plan") or {})
        except ApiError as err:
            if err.status != 404:
                raise
        failed = (result.get("plan") or {}).get("checks", {}).get("failed", 0)
        if failed:
            result["message"] = (f"The plan has {failed} failed check(s), so run {run_id} was NOT started. Tell the user what failed "
                                 f"(see plan.problems); they can fix it or start the run themselves at {url}.")
        elif not start:
            result["message"] = f"Run {run_id} is planned and was not started, as requested. It stays planned for an hour; start it at {url}."
        else:
            started = client.request("POST", f"/api/v1/runs/{run_id}/start", {}) or {}
            result.update(state=started.get("state"), started=True)
            result["message"] = (f"Run {run_id} is {started.get('state')}."
                                 + (" It is waiting for approval: someone with approve permission (not the person who started it) "
                                    "must approve it; see yumdrake_approvals." if started.get("state") == "waiting_approval" else
                                    " Follow it with yumdrake_run."))
        return result

    def start_run(self, args: Mapping[str, Any]) -> Any:
        job, environment = _str(args, "job", required=True), _str(args, "environment", required=True)
        versions, only, inputs = _str_map(args, "versions"), _str_list(args, "only"), args.get("inputs")
        if inputs is not None and not isinstance(inputs, dict):
            raise ToolError("inputs must be an object of input name to value.")
        use_latest, plan_only = _bool(args, "latest"), _bool(args, "plan_only")
        client = self.client()
        found = self._resolve_job(client, job)
        ref = self._job_ref(found)
        detail = client.request("GET", f"/api/v1/jobs/{ref}") or {}
        definition = detail.get("definition")
        if not definition:
            raise ToolError(f"Job {found.get('job_id')!r} has no readable definition yet, so it cannot be run. Check yumdrake_job for its problems.")

        def newest_common(group: str) -> str:
            data = client.request("GET", f"/api/v1/jobs/{ref}/versions", query={"environment": environment}) or {}
            common = ((data.get("groups") or {}).get(group) or {}).get("common") or []
            if not common:
                raise ToolError("no tag exists that every service of the group has; choose one with versions.")
            return common[0]

        selection = build_selection(definition, versions, only, use_latest, newest_common)
        body: dict[str, Any] = {"environment": environment, "selection": selection, "start": False}
        if inputs:
            body["inputs"] = inputs
        created = client.request("POST", f"/api/v1/jobs/{ref}/runs", body) or {}
        return self._plan_and_start(client, int(created["id"]), start=not plan_only)

    def _simple_action(self, run_id: int, action: str, body: dict[str, Any], client: YumdrakeClient | None = None) -> dict[str, Any]:
        client = client or self.client()
        run = client.request("POST", f"/api/v1/runs/{run_id}/{action}", body) or {}
        return {"run_id": run_id, "state": run.get("state"), "url": shaping.run_url(client.server, run_id),
                "message": f"Run {run_id} is now {run.get('state')}."}

    def cancel_run(self, args: Mapping[str, Any]) -> Any:
        return self._simple_action(_run_id(args), "cancel", {})

    def approve_run(self, args: Mapping[str, Any]) -> Any:
        run_id, comment = _run_id(args), _str(args, "comment")
        client = self.client()
        plan = client.request("GET", f"/api/v1/runs/{run_id}/plan") or {}
        if not plan.get("id"):
            raise ToolError(f"Run {run_id} has no plan to approve.")
        body = {"manifest_id": plan["id"], **({"comment": comment} if comment else {})}
        return self._simple_action(run_id, "approve", body, client)

    def reject_run(self, args: Mapping[str, Any]) -> Any:
        run_id, comment = _run_id(args), _str(args, "comment")
        return self._simple_action(run_id, "reject", {"comment": comment} if comment else {})

    def rerun_failed(self, args: Mapping[str, Any]) -> Any:
        run_id, plan_only = _run_id(args), _bool(args, "plan_only")
        client = self.client()
        created = client.request("POST", f"/api/v1/runs/{run_id}/rerun-failed", {}) or {}
        return self._plan_and_start(client, int(created["id"]), start=not plan_only)

    # -- the approval hook

    def pre_tool_call(self, tool_name: Any = None, args: Any = None, task_id: Any = None, **kwargs: Any) -> dict[str, str] | None:
        """Send a write tool to Hermes' human-approval gate with a one-line description of what will happen."""
        if not self.confirm_changes or tool_name not in WRITE_TOOLS:
            return None
        args = args if isinstance(args, dict) else {}
        run_id = args.get("run_id")
        if tool_name == "yumdrake_start_run":
            versions = args.get("versions") if isinstance(args.get("versions"), dict) else {}
            what = f"{'Plan (without starting)' if _bool(args, 'plan_only') else 'Start'} job {args.get('job', '?')} in {args.get('environment', '?')}"
            if versions:
                what += " with " + ", ".join(f"{k}={v}" for k, v in versions.items())
            elif args.get("latest"):
                what += " at the newest versions"
        else:
            verb = {"yumdrake_cancel_run": "Cancel run", "yumdrake_approve_run": "Approve run", "yumdrake_reject_run": "Reject run",
                    "yumdrake_rerun_failed": "Re-run the failed parts of run"}[tool_name]
            what = f"{verb} {run_id}"
            what += self._run_context(run_id)
        return {"action": "approve", "message": shaping.clip(" ".join(what.split()), 240)}

    def _run_context(self, run_id: Any) -> str:
        """' (job in environment)' for the run, when it can be looked up quickly; '' otherwise."""
        try:
            run = self.client(HOOK_LOOKUP_TIMEOUT).request("GET", f"/api/v1/runs/{int(run_id)}") or {}
            if run.get("job_id") and run.get("environment"):
                return f" ({run['job_id']} in {run['environment']})"
        except Exception:  # the message is still useful without it
            pass
        return ""


# ---- schemas ----------------------------------------------------------------------------------------------------


def _schema(name: str, description: str, properties: dict[str, Any] | None = None, required: list[str] | None = None) -> dict[str, Any]:
    parameters: dict[str, Any] = {"type": "object", "properties": properties or {}, "additionalProperties": False}
    if required:
        parameters["required"] = required
    return {"name": name, "description": description, "parameters": parameters}


RUN_ID = {"type": "integer", "description": "The run's number, as shown by yumdrake_runs."}
LIMIT = {"type": "integer", "description": "How many items to return at most."}

SCHEMAS: dict[str, dict[str, Any]] = {
    "yumdrake_whoami": _schema(
        "yumdrake_whoami",
        "Show who this Yumdrake token acts as and what it may do: the user, whether the token has full access, is limited to "
        "specific grants, or is read-only, and the list of grants. Call this first in a session, before trying anything that "
        "changes state, so you know what to expect. Returns user, token {access, read_only, grants}, and a one-sentence summary."),
    "yumdrake_jobs": _schema(
        "yumdrake_jobs",
        "List the deploy jobs Yumdrake knows (id, title, folder, environment labels, whether it can run now, problems, link). "
        "Use it to find a job's exact job_id before reading or starting it. Optional filters narrow the list; the result says "
        "when it was truncated.",
        {"name": {"type": "string", "description": "Only jobs whose id, title or path contains this text (case-insensitive)."},
         "folder": {"type": "string", "description": "Only jobs in a folder whose name contains this text."},
         "limit": {**LIMIT, "description": "How many jobs to return at most (default 50, max 200)."}}),
    "yumdrake_job": _schema(
        "yumdrake_job",
        "Describe one job: its groups and services (and whether each group needs a version), its inputs, the environments it "
        "can run in, approval labels, its steps and any definition problems. Give `environment` to also get the newest image "
        "versions available there. Use before yumdrake_start_run to learn the group names, inputs and valid versions.",
        {"job": {"type": "string", "description": "The job's id (job_id) as shown by yumdrake_jobs, or its file path."},
         "environment": {"type": "string", "description": "An environment name such as dev-01: also return the newest versions per group there."}},
        ["job"]),
    "yumdrake_runs": _schema(
        "yumdrake_runs",
        "List recent runs, newest first, with state, environment, who started them and a link. Filter by job, environment or "
        "state (queued, running, waiting_approval, succeeded, failed, cancelled, ...). Returns `truncated` and `next_before`: "
        "pass next_before as `before` for the next page.",
        {"job": {"type": "string", "description": "Only runs of this job (job_id)."},
         "environment": {"type": "string", "description": "Only runs in this environment."},
         "state": {"type": "array", "items": {"type": "string"}, "description": "Only runs in one of these states."},
         "limit": {**LIMIT, "description": "How many runs (default 20, max 100)."},
         "before": {"type": "integer", "description": "Only runs older than this run number (paging)."}}),
    "yumdrake_run": _schema(
        "yumdrake_run",
        "Show one run: its state, wait reason or end reason, inputs, each step with counts of its legs by state, the failures "
        "(service, step, reason) and the approval status. Poll this to follow a run until its state is final (succeeded, failed, "
        "partially_succeeded, cancelled, rejected, expired, invalidated). Set include_plan to also get the planned version "
        "changes and failed checks.",
        {"run_id": RUN_ID, "include_plan": {"type": "boolean", "description": "Also fetch the compact plan (versions and checks)."}},
        ["run_id"]),
    "yumdrake_run_log": _schema(
        "yumdrake_run_log",
        "Read a run's log as text, newest lines last. By default only the last 200 lines and about 20 KB are returned and the "
        "result says when it was truncated; narrow with step, service, level or contains instead of asking for everything. "
        "Read this when a run failed to see why.",
        {"run_id": RUN_ID,
         "tail_lines": {"type": "integer", "description": "How many of the newest lines to keep (default 200, max 2000)."},
         "max_bytes": {"type": "integer", "description": "Upper bound for the text size in bytes (default 20000)."},
         "step": {"type": "string", "description": "Only lines of this step."},
         "service": {"type": "string", "description": "Only lines of this service."},
         "level": {"type": "string", "description": "Only lines of this level, for example error."},
         "contains": {"type": "string", "description": "Only lines containing this text."}},
        ["run_id"]),
    "yumdrake_approvals": _schema(
        "yumdrake_approvals",
        "List the runs waiting for approval: which job and environment, the versions, who asked, when the request expires, and "
        "whether this token's user may approve it (can_approve and the reason if not). Use it to find a run to approve or reject."),
    "yumdrake_queue": _schema(
        "yumdrake_queue",
        "Show what is waiting to run: queued runs with their wait reason (for example a freeze, or another run holding the "
        "environment), the locks held, the number of runners and free slots. Use it to explain why a run has not started."),
    "yumdrake_schedules": _schema(
        "yumdrake_schedules",
        "List scheduled runs: name, job, environment, when it fires, whether it is active or paused (and why), the next "
        "firing and the outcome of the last one.",
        {"limit": {**LIMIT, "description": "How many schedules (default 50, max 200)."}}),
    "yumdrake_freezes": _schema(
        "yumdrake_freezes",
        "List freezes: the active ones (environment, which jobs or all, reason, when they end) and a few recently ended. A "
        "freeze keeps new runs in that environment waiting in the queue until it ends; check it before starting a deploy."),
    "yumdrake_start_run": _schema(
        "yumdrake_start_run",
        "CHANGES THINGS: plan a run of a job in an environment and start it, like `yumdrake run --yes`. It checks the selection "
        "against the job, creates the run, waits for the plan and starts it unless a plan check failed (then it returns the plan and "
        "does NOT start; tell the user). A run for an environment that needs approval ends up waiting_approval. Choose versions "
        "with `versions` ({group: version} or {'group.service': version}) or latest=true; learn group names and inputs from "
        "yumdrake_job first. Returns run_id, state, started, a link, and the compact plan.",
        {"job": {"type": "string", "description": "The job's id (job_id)."},
         "environment": {"type": "string", "description": "The environment to run in, for example dev-01."},
         "versions": {"type": "object", "additionalProperties": {"type": "string"},
                      "description": "Version per group, e.g. {\"backends\": \"1.4.2\"}; use \"group.service\" as key for one service."},
         "only": {"type": "array", "items": {"type": "string"}, "description": "Narrow to these groups or services."},
         "latest": {"type": "boolean", "description": "A group without a version takes its newest common version."},
         "inputs": {"type": "object", "description": "Answers to the job's inputs by name; an input left out takes its default."},
         "plan_only": {"type": "boolean", "description": "Create and plan the run but do not start it."}},
        ["job", "environment"]),
    "yumdrake_cancel_run": _schema(
        "yumdrake_cancel_run",
        "CHANGES THINGS: ask Yumdrake to cancel a run. Running work is stopped as soon as it safely can be; the run may pass "
        "through `cancelling` first. Returns the run's new state.",
        {"run_id": RUN_ID}, ["run_id"]),
    "yumdrake_approve_run": _schema(
        "yumdrake_approve_run",
        "CHANGES THINGS: approve a run that is waiting_approval. It fetches the run's current plan and approves exactly that "
        "plan. The person who started a run usually may not approve their own run; the server decides. Never approve a run "
        "you were not explicitly asked to approve.",
        {"run_id": RUN_ID, "comment": {"type": "string", "description": "A note recorded with the decision."}}, ["run_id"]),
    "yumdrake_reject_run": _schema(
        "yumdrake_reject_run",
        "CHANGES THINGS: reject a run that is waiting_approval; it will not run.",
        {"run_id": RUN_ID, "comment": {"type": "string", "description": "Why it was rejected."}}, ["run_id"]),
    "yumdrake_rerun_failed": _schema(
        "yumdrake_rerun_failed",
        "CHANGES THINGS: create a new run that repeats only the failed parts of a failed run, plan it and start it (unless a "
        "check failed), like `yumdrake runs rerun-failed`. Read the failure with yumdrake_run and yumdrake_run_log first.",
        {"run_id": RUN_ID, "plan_only": {"type": "boolean", "description": "Create and plan the new run but do not start it."}}, ["run_id"]),
}

HANDLERS: dict[str, str] = {
    "yumdrake_whoami": "whoami", "yumdrake_jobs": "jobs", "yumdrake_job": "job", "yumdrake_runs": "runs", "yumdrake_run": "run",
    "yumdrake_run_log": "run_log", "yumdrake_approvals": "approvals", "yumdrake_queue": "queue", "yumdrake_schedules": "schedules",
    "yumdrake_freezes": "freezes", "yumdrake_start_run": "start_run", "yumdrake_cancel_run": "cancel_run",
    "yumdrake_approve_run": "approve_run", "yumdrake_reject_run": "reject_run", "yumdrake_rerun_failed": "rerun_failed",
}
