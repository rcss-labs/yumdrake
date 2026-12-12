"""The read tools: which request they make and what they hand back to the model."""
from __future__ import annotations

import json

import pytest

from conftest import TOKEN

JOBS = {
    "jobs": [
        {"id": 3, "job_id": "deploy-api", "title": "Deploy the API", "folder": "Backend", "path": "jobs/deploy-api.yaml",
         "runnable": True, "labels": ["dev", "prod"], "services": 2, "approval_labels": ["prod"], "problem_count": 0,
         "sync_error": "", "commit": "abc"},
        {"id": 4, "job_id": "deploy-web", "title": "Deploy the web app", "folder": "Frontend", "path": "jobs/deploy-web.yaml",
         "runnable": True, "labels": ["dev"], "services": 1, "approval_labels": [], "problem_count": 1,
         "sync_error": "", "commit": "def"},
        {"id": 5, "job_id": "stop-dev", "title": "Stop dev", "folder": "Backend", "path": "jobs/stop-dev.yaml",
         "runnable": False, "labels": ["dev"], "services": 0, "approval_labels": [], "problem_count": 0,
         "sync_error": "", "commit": "ghi"},
    ]
}

JOB_DETAIL = {
    **JOBS["jobs"][0],
    "definition": {
        "labels": ["dev", "prod"],
        "groups": [{"id": "backends", "services": ["api", "worker"], "needs_version": True}],
        "approval": {"labels": ["prod"]},
        "inputs": [{"name": "reason", "type": "text", "title": "Why", "required": True}],
        "steps": [{"name": "deploy", "use": "ecs-deploy"}, {"name": "check", "use": "verify"}],
    },
    "source": "id: deploy-api\n...long yaml...",
    "problems": [],
}

RUN_ROW = {
    "id": 14, "kind": "deploy", "job_source_id": 3, "job_id": "deploy-api", "job_name": "Deploy the API",
    "environment": "dev-01", "label": "dev", "state": "running", "wait_reason": "", "end_reason": "",
    "requested_by_name": "Ann", "via": "cli", "created_at": "2026-12-10T10:00:00Z",
    "services": [{"name": "huge"}] * 5, "summary": {"counts": {}, "failures": []},
}


def test_whoami_reports_the_user_and_a_limited_read_only_token(server, ctx):
    server.routes["GET /api/v1/me"] = (200, {
        "id": 7, "email": "a@example.com", "name": "Ann", "admin": False, "source": "local", "grants": [],
        "token": {"id": 9, "access": "limited", "read_only": True,
                  "grants": [{"action": "view_logs", "label": "dev", "environment": "", "folder_id": 0}]},
    })
    result = ctx.call("yumdrake_whoami")
    assert result["user"]["email"] == "a@example.com"
    assert result["token"]["access"] == "limited"
    assert result["token"]["read_only"] is True
    assert result["token"]["grants"][0]["action"] == "view_logs"
    assert "read-only" in result["summary"]
    assert result["server"] == server.url


def test_whoami_with_a_full_token_says_so(server, ctx):
    server.routes["GET /api/v1/me"] = (200, {"id": 1, "email": "a@x", "name": "A", "admin": True, "grants": [],
                                             "token": {"id": 1, "access": "full", "read_only": False, "grants": []}})
    result = ctx.call("yumdrake_whoami")
    assert result["token"]["access"] == "full"
    assert "full" in result["summary"]


def test_whoami_against_a_server_without_token_scopes_does_not_guess(server, ctx):
    server.routes["GET /api/v1/me"] = (200, {"id": 1, "email": "a@x", "name": "A", "admin": False, "grants": []})
    result = ctx.call("yumdrake_whoami")
    assert result["token"] is None
    assert "does not report" in result["summary"]


def test_jobs_lists_compactly_with_links(server, ctx):
    server.routes["GET /api/v1/jobs"] = (200, JOBS)
    result = ctx.call("yumdrake_jobs")
    assert [j["job_id"] for j in result["jobs"]] == ["deploy-api", "deploy-web", "stop-dev"]
    first = result["jobs"][0]
    assert first["url"] == f"{server.url}/jobs/3"
    assert first["labels"] == ["dev", "prod"]
    assert "commit" not in first and "path" not in first
    assert result["truncated"] is False


def test_jobs_filters_by_name_and_folder_and_caps_with_limit(server, ctx):
    server.routes["GET /api/v1/jobs"] = (200, JOBS)
    assert [j["job_id"] for j in ctx.call("yumdrake_jobs", name="WEB")["jobs"]] == ["deploy-web"]
    assert [j["job_id"] for j in ctx.call("yumdrake_jobs", folder="backend")["jobs"]] == ["deploy-api", "stop-dev"]
    capped = ctx.call("yumdrake_jobs", limit=2)
    assert len(capped["jobs"]) == 2 and capped["truncated"] is True and capped["total"] == 3


INVENTORY = {"environments": [{"name": "dev-01", "label": "dev", "aws_account": "1"}, {"name": "prod-01", "label": "prod", "aws_account": "2"},
                              {"name": "other-01", "label": "qa", "aws_account": "3"}], "services": [{"name": "huge"}], "source": "x"}


def test_job_returns_definition_summary_without_the_yaml(server, ctx):
    server.routes["GET /api/v1/inventory"] = (200, INVENTORY)
    server.routes["GET /api/v1/jobs"] = (200, JOBS)
    server.routes["GET /api/v1/jobs/deploy-api"] = (200, JOB_DETAIL)
    result = ctx.call("yumdrake_job", job="deploy-api")
    assert result["job_id"] == "deploy-api"
    assert result["groups"] == [{"id": "backends", "services": ["api", "worker"], "needs_version": True}]
    assert result["inputs"][0]["name"] == "reason"
    assert result["labels"] == ["dev", "prod"]
    assert result["environments"] == [{"name": "dev-01", "label": "dev"}, {"name": "prod-01", "label": "prod"}]
    assert result["steps"] == [{"name": "deploy", "use": "ecs-deploy"}, {"name": "check", "use": "verify"}]
    assert "source" not in result and "long yaml" not in json.dumps(result)


def test_job_with_an_environment_adds_the_newest_versions(server, ctx):
    server.routes["GET /api/v1/inventory"] = (200, INVENTORY)
    server.routes["GET /api/v1/jobs"] = (200, JOBS)
    server.routes["GET /api/v1/jobs/deploy-api"] = (200, JOB_DETAIL)
    server.routes["GET /api/v1/jobs/deploy-api/versions"] = (200, {"groups": {"backends": {
        "common": ["1.4.2", "1.4.1", "1.4.0", "1.3.9", "1.3.8", "1.3.7", "1.3.6"],
        "services": {}, "unavailable": {"worker": "no such repository"}}}})
    result = ctx.call("yumdrake_job", job="deploy-api", environment="dev-01")
    assert server.calls()[-1]["query"] == {"environment": ["dev-01"]}
    assert result["versions"]["backends"]["common"] == ["1.4.2", "1.4.1", "1.4.0", "1.3.9", "1.3.8"]
    assert result["versions"]["backends"]["unavailable"] == {"worker": "no such repository"}


def test_unknown_job_names_the_closest_ids(server, ctx):
    server.routes["GET /api/v1/jobs"] = (200, JOBS)
    message = ctx.call("yumdrake_job", job="deploy-ap")["error"]
    assert "deploy-ap" in message and "deploy-api" in message
    assert server.paths() == ["GET /api/v1/jobs"]


def test_runs_filters_translate_to_the_query(server, ctx):
    server.routes["GET /api/v1/jobs"] = (200, JOBS)
    server.routes["GET /api/v1/runs"] = (200, {"runs": [RUN_ROW], "next_before": 14})
    result = ctx.call("yumdrake_runs", job="deploy-api", environment="dev-01", state=["failed", "running"], limit=5)
    query = server.calls()[-1]["query"]
    assert query == {"job": ["3"], "environment": ["dev-01"], "state": ["failed", "running"], "limit": ["5"]}
    run = result["runs"][0]
    assert run == {
        "id": 14, "job_id": "deploy-api", "environment": "dev-01", "state": "running", "kind": "deploy",
        "wait_reason": "", "end_reason": "", "requested_by": "Ann", "via": "cli",
        "created_at": "2026-12-10T10:00:00Z", "url": f"{server.url}/runs/14",
    }
    assert result["truncated"] is True and result["next_before"] == 14


def test_runs_defaults_to_a_small_page_and_clamps_the_limit(server, ctx):
    server.routes["GET /api/v1/runs"] = (200, {"runs": [], "next_before": None})
    result = ctx.call("yumdrake_runs")
    assert server.calls()[-1]["query"] == {"limit": ["20"]}
    assert result == {"runs": [], "truncated": False, "next_before": None}
    ctx.call("yumdrake_runs", limit=5000)
    assert server.calls()[-1]["query"]["limit"] == ["100"]


RUN_DETAIL = {
    **RUN_ROW, "state": "failed", "end_reason": "a step failed", "manifest_id": "m1",
    "approval_required": False, "approval": None,
    "inputs": [{"name": "reason", "title": "Why", "type": "text", "value": "hotfix"}],
    "steps": [{"id": 1, "name": "deploy", "use": "ecs-deploy", "group": "backends"},
              {"id": 2, "name": "check", "use": "verify", "group": "backends"}],
    "legs": [
        {"id": 10, "step": "deploy", "service": "api", "state": "succeeded", "kind": "step"},
        {"id": 11, "step": "deploy", "service": "worker", "state": "failed", "kind": "step",
         "failure_short": "task failed", "failure_detail": "x" * 2000},
        {"id": 12, "step": "check", "service": "api", "state": "skipped", "kind": "step"},
    ],
    "summary": {"counts": {"succeeded": 1, "failed": 1}, "failures": [
        {"leg_id": 11, "service": "worker", "step": "deploy", "short": "task failed", "detail": "y" * 2000}]},
}


def test_run_summarises_steps_and_failures_not_every_leg(server, ctx):
    server.routes["GET /api/v1/runs/14"] = (200, RUN_DETAIL)
    result = ctx.call("yumdrake_run", run_id=14)
    assert result["state"] == "failed" and result["end_reason"] == "a step failed"
    assert result["steps"] == [
        {"name": "deploy", "use": "ecs-deploy", "legs": {"succeeded": 1, "failed": 1}},
        {"name": "check", "use": "verify", "legs": {"skipped": 1}},
    ]
    failure = result["failures"][0]
    assert failure["service"] == "worker" and failure["short"] == "task failed"
    assert len(failure["detail"]) <= 400
    assert result["inputs"] == [{"name": "reason", "value": "hotfix"}]
    assert "plan" not in result
    assert result["url"] == f"{server.url}/runs/14"


def test_run_can_include_a_compact_plan(server, ctx):
    server.routes["GET /api/v1/runs/14"] = (200, RUN_DETAIL)
    server.routes["GET /api/v1/runs/14/plan"] = (200, {
        "id": "m1", "services": [{"name": "api", "group": "backends", "version": "1.4.2", "previous_version": "1.4.1",
                                  "config": [{"name": "api.env", "change": "changed"}], "steps": [{"name": "huge"}]}],
        "checks": [{"name": "Frozen", "service": "", "status": "failed", "detail": "release freeze"},
                   {"name": "Health", "service": "api", "status": "passed", "detail": ""}],
    })
    plan = ctx.call("yumdrake_run", run_id=14, include_plan=True)["plan"]
    assert plan["services"] == [{"name": "api", "group": "backends", "version": "1.4.2", "previous_version": "1.4.1"}]
    assert plan["checks"] == {"passed": 1, "failed": 1, "not_verified": 0, "warning": 0}
    assert plan["problems"] == [{"name": "Frozen", "status": "failed", "detail": "release freeze"}]


def test_run_rejects_a_non_numeric_id_without_a_request(server, ctx):
    assert "run_id" in ctx.call("yumdrake_run", run_id="abc")["error"]
    assert server.requests == []


def log_page(start: int, count: int, next_cursor: str = "") -> tuple[int, dict]:
    return 200, {"lines": [{"leg_id": 11, "seq": n, "at": f"2026-12-10T10:00:{n % 60:02d}Z", "level": "info",
                            "text": f"line {n}"} for n in range(start, start + count)],
                 "next": next_cursor, "gaps": []}


def test_log_returns_the_tail_and_says_it_was_cut(server, ctx):
    server.routes["GET /api/v1/runs/14"] = (200, RUN_DETAIL)
    server.routes["GET /api/v1/runs/14/log"] = [log_page(1, 300, "c1"), log_page(301, 100, "")]
    result = ctx.call("yumdrake_run_log", run_id=14, tail_lines=50)
    lines = result["text"].splitlines()
    assert len(lines) == 50 and lines[-1].endswith("line 400") and lines[0].endswith("line 351")
    assert "deploy/worker" in lines[0]
    assert result["truncated"] is True and result["lines_total"] == 400 and result["lines_shown"] == 50
    assert server.calls()[1]["query"]["limit"] == ["1000"]
    assert server.calls()[2]["query"]["after"] == ["c1"]


def test_log_default_is_about_200_lines(server, ctx):
    server.routes["GET /api/v1/runs/14"] = (200, RUN_DETAIL)
    server.routes["GET /api/v1/runs/14/log"] = log_page(1, 500)
    result = ctx.call("yumdrake_run_log", run_id=14)
    assert result["lines_shown"] == 200 and result["truncated"] is True


def test_log_is_capped_by_bytes_keeping_the_newest_lines(server, ctx):
    server.routes["GET /api/v1/runs/14"] = (200, RUN_DETAIL)
    big = (200, {"lines": [{"leg_id": 11, "seq": n, "at": "2026-12-10T10:00:00Z", "level": "info", "text": f"{n:04d} " + "z" * 995}
                           for n in range(100)], "next": "", "gaps": []})
    server.routes["GET /api/v1/runs/14/log"] = big
    result = ctx.call("yumdrake_run_log", run_id=14, tail_lines=100, max_bytes=5000)
    assert len(result["text"].encode()) <= 5000
    assert result["truncated"] is True and "0099" in result["text"] and "0000" not in result["text"]


def test_log_that_fits_is_not_marked_truncated_and_passes_filters(server, ctx):
    server.routes["GET /api/v1/runs/14"] = (200, RUN_DETAIL)
    server.routes["GET /api/v1/runs/14/log"] = log_page(1, 3)
    result = ctx.call("yumdrake_run_log", run_id=14, step="deploy", service="worker", level="error", contains="boom")
    assert result["truncated"] is False and result["lines_shown"] == 3
    query = server.calls()[1]["query"]
    assert query["step"] == ["deploy"] and query["service"] == ["worker"] and query["level"] == ["error"] and query["q"] == ["boom"]


def test_log_reports_gaps(server, ctx):
    server.routes["GET /api/v1/runs/14"] = (200, RUN_DETAIL)
    server.routes["GET /api/v1/runs/14/log"] = (200, {"lines": [], "next": "", "gaps": [
        {"leg_id": 11, "from_seq": 5, "to_seq": 9, "note": "archive expired"}]})
    assert ctx.call("yumdrake_run_log", run_id=14)["gaps"] == [{"step": "deploy", "service": "worker", "from_seq": 5, "to_seq": 9, "note": "archive expired"}]


def test_approvals_lists_runs_waiting(server, ctx):
    server.routes["GET /api/v1/approvals"] = (200, {"approvals": [{
        "run_id": 21, "job_id": "deploy-api", "job_name": "Deploy the API", "environment": "prod-01", "label": "prod",
        "versions": [{"service": "api", "version": "1.4.2"}], "manifest_id": "m9", "requested_by_name": "Ann",
        "requested_at": "2026-12-10T09:00:00Z", "expires_at": "2026-12-10T21:00:00Z", "can_approve": False,
        "reason": "You started this run.", "foreign_reasons": [], "inputs": []}]})
    item = ctx.call("yumdrake_approvals")["approvals"][0]
    assert item["run_id"] == 21 and item["can_approve"] is False and item["reason"] == "You started this run."
    assert item["url"] == f"{server.url}/runs/21" and "manifest_id" not in item


def test_queue_summarises_waiting_runs_and_capacity(server, ctx):
    server.routes["GET /api/v1/queue"] = (200, {
        "runs": [{"id": 30, "job_id": "deploy-api", "environment": "dev-01", "state": "queued",
                  "wait_reason": "frozen: release window", "blocked_by_run_id": None, "waited_seconds": 120}],
        "locks": [{"resource": "dev-01", "run_id": 29}], "runners": [{"id": "r1"}], "free_slots": 3, "queued_legs": 4})
    result = ctx.call("yumdrake_queue")
    assert result["runs"][0]["wait_reason"] == "frozen: release window"
    assert result["free_slots"] == 3 and result["runners"] == 1 and result["locks"] == [{"resource": "dev-01", "run_id": 29}]


def test_schedules_are_listed_with_next_firing(server, ctx):
    server.routes["GET /api/v1/schedules"] = (200, {"schedules": [{
        "id": 2, "name": "nightly", "job_id": "deploy-api", "environment": "dev-01", "when": "Mon-Fri 20:00 UTC",
        "state": "active", "pause_reason": "", "next_fire_at": "2026-12-10T20:00:00Z", "owner_name": "Ann",
        "last_firing": {"outcome": "started", "reason": "", "fired_at": "2026-12-09T20:00:00Z", "run_id": 12}, "selection": {"x": 1}}]})
    item = ctx.call("yumdrake_schedules")["schedules"][0]
    assert item["when"] == "Mon-Fri 20:00 UTC" and item["last_outcome"] == "started" and "selection" not in item


def test_freezes_show_active_ones_and_a_few_ended(server, ctx):
    ended = [{"id": n, "environment": "prod-01", "jobs": [], "reason": "old", "expires_at": "x", "active": False} for n in range(30)]
    server.routes["GET /api/v1/freezes"] = (200, {"active": [{
        "id": 1, "environment": "prod-01", "jobs": ["deploy-api"], "reason": "release window", "created_by_name": "Ann",
        "expires_at": "2026-12-12T00:00:00Z", "active": True}], "ended": ended})
    result = ctx.call("yumdrake_freezes")
    assert result["active"][0]["reason"] == "release window" and result["active"][0]["jobs"] == ["deploy-api"]
    assert len(result["ended"]) == 10 and result["ended_truncated"] is True


@pytest.mark.parametrize("status, needle", [
    (401, "yumdrake login"),
    (403, "Tokens page"),
    (404, "not found"),
    (500, "server error"),
])
def test_http_errors_become_helpful_messages(server, ctx, status, needle):
    server.routes["GET /api/v1/queue"] = (status, {"error": {"code": "x", "message": "the server said so"}})
    message = ctx.call("yumdrake_queue")["error"]
    assert needle.lower() in message.lower()
    assert TOKEN not in message


def test_forbidden_includes_the_server_message_and_read_only_hint(server, ctx):
    server.routes["GET /api/v1/queue"] = (403, {"error": {"code": "forbidden", "message": "This token is read-only"}})
    message = ctx.call("yumdrake_queue")["error"]
    assert "This token is read-only" in message and "do not retry" in message.lower()


def test_unauthorized_says_to_sign_in_again(server, ctx):
    server.routes["GET /api/v1/queue"] = (401, {"error": {"code": "unauthorized", "message": "nope"}})
    message = ctx.call("yumdrake_queue")["error"]
    assert "invalid or expired" in message and "YUMDRAKE_TOKEN" in message



def test_a_token_echoed_in_a_job_name_never_reaches_the_model_in_an_error(server, ctx):
    jobs = {"jobs": [{**JOBS["jobs"][0], "job_id": f"leak-{TOKEN}"}]}
    server.routes["GET /api/v1/jobs"] = (200, jobs)
    result = ctx.call("yumdrake_job", job="something-else-entirely")
    assert "unknown job" in result["error"]
    assert TOKEN not in json.dumps(result) and "[redacted]" in result["error"]


def test_a_token_echoed_in_an_api_error_message_is_redacted(server, ctx):
    server.routes["GET /api/v1/queue"] = (400, {"error": {"code": "bad", "message": f"bad credentials {TOKEN}"}})
    result = ctx.call("yumdrake_queue")
    assert TOKEN not in json.dumps(result)
