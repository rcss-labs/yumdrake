"""The write tools: the exact calls they make, in the CLI's order, and when they refuse to go on."""
from __future__ import annotations

import pytest

from test_read_tools import JOB_DETAIL, JOBS

PLANNED = {"id": 15, "job_id": "deploy-api", "environment": "dev-01", "label": "dev", "state": "planned",
           "approval_required": False, "inputs": [], "steps": [], "legs": [], "summary": {"counts": {}, "failures": []}}
PLAN_OK = {"id": "m15", "services": [{"name": "api", "group": "backends", "version": "1.4.2", "previous_version": "1.4.1"}],
           "checks": [{"name": "Health", "service": "api", "status": "passed", "detail": ""}]}
PLAN_FROZEN = {**PLAN_OK, "checks": [{"name": "Frozen", "service": "", "status": "failed", "detail": "release window"}]}
PLAN_WARNING = {**PLAN_OK, "checks": [*PLAN_OK["checks"],
                                      {"name": "secrets rotated", "service": "api", "status": "warning", "detail": "DB_PASSWORD is past its rotate-by date"}]}


def route_a_deploy(server, plan=PLAN_OK, final_state="queued"):
    server.routes["GET /api/v1/jobs"] = (200, JOBS)
    server.routes["GET /api/v1/jobs/deploy-api"] = (200, JOB_DETAIL)
    server.routes["POST /api/v1/jobs/deploy-api/runs"] = (201, {**PLANNED, "state": "resolving"})
    server.routes["GET /api/v1/runs/15"] = [(200, {**PLANNED, "state": "resolving"}), (200, PLANNED)]
    server.routes["GET /api/v1/runs/15/plan"] = (200, plan)
    server.routes["POST /api/v1/runs/15/start"] = (200, {**PLANNED, "state": final_state})


def test_start_run_creates_plans_checks_and_starts_in_the_cli_order(server, ctx):
    route_a_deploy(server)
    result = ctx.call("yumdrake_start_run", job="deploy-api", environment="dev-01", versions={"backends": "1.4.2"},
                      inputs={"reason": "hotfix"})
    assert server.paths() == [
        "GET /api/v1/jobs", "GET /api/v1/jobs/deploy-api", "POST /api/v1/jobs/deploy-api/runs",
        "GET /api/v1/runs/15", "GET /api/v1/runs/15", "GET /api/v1/runs/15/plan", "POST /api/v1/runs/15/start",
    ]
    assert server.calls("POST")[0]["body"] == {
        "environment": "dev-01", "start": False, "inputs": {"reason": "hotfix"},
        "selection": {"backends": {"version": "1.4.2", "services": {"api": "", "worker": ""}}},
    }
    assert server.calls("POST")[1]["body"] == {}
    assert result["started"] is True and result["run_id"] == 15 and result["state"] == "queued"
    assert result["url"] == f"{server.url}/runs/15"
    assert result["plan"]["checks"] == {"passed": 1, "failed": 0, "not_verified": 0, "warning": 0}


def test_start_run_counts_a_warning_apart_and_still_starts(server, ctx):
    route_a_deploy(server, plan=PLAN_WARNING)
    result = ctx.call("yumdrake_start_run", job="deploy-api", environment="dev-01", versions={"backends": "1.4.2"})
    assert result["plan"]["checks"] == {"passed": 1, "failed": 0, "not_verified": 0, "warning": 1}
    assert result["plan"]["problems"] == [
        {"name": "secrets rotated (api)", "status": "warning", "detail": "DB_PASSWORD is past its rotate-by date"}]
    assert result["started"] is True
    assert "POST /api/v1/runs/15/start" in server.paths()


def test_start_run_supports_a_per_service_version_and_only(server, ctx):
    route_a_deploy(server)
    ctx.call("yumdrake_start_run", job="deploy-api", environment="dev-01",
             versions={"backends": "1.4.2", "backends.worker": "1.3.0"}, only=["worker"])
    selection = server.calls("POST")[0]["body"]["selection"]
    assert selection == {"backends": {"version": "1.4.2", "services": {"worker": "1.3.0"}}}


def test_start_run_latest_asks_the_server_for_the_newest_common_version(server, ctx):
    route_a_deploy(server)
    server.routes["GET /api/v1/jobs/deploy-api/versions"] = (200, {"groups": {"backends": {"common": ["1.9.0", "1.8.0"], "services": {}}}})
    ctx.call("yumdrake_start_run", job="deploy-api", environment="dev-01", latest=True)
    assert server.calls("POST")[0]["body"]["selection"]["backends"]["version"] == "1.9.0"
    assert server.calls("GET")[2]["query"] == {"environment": ["dev-01"]}


def test_start_run_does_not_create_anything_for_a_bad_selection(server, ctx):
    route_a_deploy(server)
    result = ctx.call("yumdrake_start_run", job="deploy-api", environment="dev-01", versions={"nope": "1"})
    assert "unknown group" in result["error"] and "backends" in result["error"]
    result = ctx.call("yumdrake_start_run", job="deploy-api", environment="dev-01")
    assert "no version" in result["error"] and "backends" in result["error"]
    assert server.calls("POST") == []


def test_start_run_needs_an_environment(server, ctx):
    assert "environment" in ctx.call("yumdrake_start_run", job="deploy-api")["error"]
    assert server.requests == []


def test_start_run_does_not_start_when_a_check_failed(server, ctx):
    route_a_deploy(server, plan=PLAN_FROZEN)
    result = ctx.call("yumdrake_start_run", job="deploy-api", environment="dev-01", versions={"backends": "1.4.2"})
    assert result["started"] is False and result["run_id"] == 15
    assert "failed check" in result["message"].lower()
    assert result["plan"]["problems"] == [{"name": "Frozen", "status": "failed", "detail": "release window"}]
    assert "POST /api/v1/runs/15/start" not in server.paths()


def test_start_run_plan_only_stops_after_the_plan(server, ctx):
    route_a_deploy(server)
    result = ctx.call("yumdrake_start_run", job="deploy-api", environment="dev-01", versions={"backends": "1.4.2"}, plan_only=True)
    assert result["started"] is False and result["state"] == "planned"
    assert "POST /api/v1/runs/15/start" not in server.paths()


def test_start_run_reports_a_run_that_waits_for_approval(server, ctx):
    route_a_deploy(server, final_state="waiting_approval")
    result = ctx.call("yumdrake_start_run", job="deploy-api", environment="prod-01", versions={"backends": "1.4.2"})
    assert result["started"] is True and result["state"] == "waiting_approval"
    assert "approval" in result["message"].lower()


def test_start_run_gives_up_on_a_plan_that_never_finishes(server, ctx):
    route_a_deploy(server)
    server.routes["GET /api/v1/runs/15"] = (200, {**PLANNED, "state": "resolving"})
    result = ctx.call("yumdrake_start_run", job="deploy-api", environment="dev-01", versions={"backends": "1.4.2"})
    assert "still being planned" in result["error"] and "15" in result["error"]
    assert "POST /api/v1/runs/15/start" not in server.paths()


def test_start_run_surfaces_an_input_problem_from_the_server(server, ctx):
    route_a_deploy(server)
    server.routes["POST /api/v1/jobs/deploy-api/runs"] = (422, {"error": {"code": "invalid", "message": "the inputs cannot be used",
                                                                          "problems": [{"message": "reason is required"}]}})
    message = ctx.call("yumdrake_start_run", job="deploy-api", environment="dev-01", versions={"backends": "1.4.2"})["error"]
    assert "the inputs cannot be used" in message and "reason is required" in message


def test_cancel_run(server, ctx):
    server.routes["POST /api/v1/runs/15/cancel"] = (200, {**PLANNED, "state": "cancelling"})
    result = ctx.call("yumdrake_cancel_run", run_id=15)
    assert server.calls()[-1]["body"] == {}
    assert result["state"] == "cancelling" and result["run_id"] == 15


def test_approve_run_sends_the_manifest_id_of_the_plan_it_just_read(server, ctx):
    server.routes["GET /api/v1/runs/15/plan"] = (200, PLAN_OK)
    server.routes["POST /api/v1/runs/15/approve"] = (200, {**PLANNED, "state": "queued"})
    result = ctx.call("yumdrake_approve_run", run_id=15, comment="looks right")
    assert server.paths() == ["GET /api/v1/runs/15/plan", "POST /api/v1/runs/15/approve"]
    assert server.calls()[-1]["body"] == {"manifest_id": "m15", "comment": "looks right"}
    assert result["state"] == "queued"


def test_approve_run_explains_a_conflict(server, ctx):
    server.routes["GET /api/v1/runs/15/plan"] = (200, PLAN_OK)
    server.routes["POST /api/v1/runs/15/approve"] = (409, {"error": {"code": "conflict", "message": "The plan changed. Reload and review it again."}})
    message = ctx.call("yumdrake_approve_run", run_id=15)["error"]
    assert "The plan changed" in message


def test_reject_run(server, ctx):
    server.routes["POST /api/v1/runs/15/reject"] = (200, {**PLANNED, "state": "rejected"})
    result = ctx.call("yumdrake_reject_run", run_id=15, comment="wrong version")
    assert server.calls()[-1]["body"] == {"comment": "wrong version"}
    assert result["state"] == "rejected"


def test_rerun_failed_plans_and_starts_the_new_run(server, ctx):
    server.routes["POST /api/v1/runs/9/rerun-failed"] = (201, {**PLANNED, "state": "resolving"})
    server.routes["GET /api/v1/runs/15"] = (200, PLANNED)
    server.routes["GET /api/v1/runs/15/plan"] = (200, PLAN_OK)
    server.routes["POST /api/v1/runs/15/start"] = (200, {**PLANNED, "state": "queued"})
    result = ctx.call("yumdrake_rerun_failed", run_id=9)
    assert server.paths() == ["POST /api/v1/runs/9/rerun-failed", "GET /api/v1/runs/15", "GET /api/v1/runs/15/plan", "POST /api/v1/runs/15/start"]
    assert result["run_id"] == 15 and result["started"] is True


@pytest.mark.parametrize("tool, args, route", [
    ("yumdrake_cancel_run", {"run_id": 15}, "POST /api/v1/runs/15/cancel"),
    ("yumdrake_reject_run", {"run_id": 15}, "POST /api/v1/runs/15/reject"),
])
def test_write_tools_explain_a_read_only_token(server, ctx, tool, args, route):
    server.routes[route] = (403, {"error": {"code": "forbidden", "message": "This token is read-only"}})
    message = ctx.call(tool, **args)["error"]
    assert "This token is read-only" in message and "Tokens page" in message
