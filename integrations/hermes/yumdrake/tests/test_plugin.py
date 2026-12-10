"""Registration, the manifest, the approval hook and the promise that handlers never raise."""
from __future__ import annotations

import json
import re
from pathlib import Path

import pytest

import yumdrake
from conftest import PLUGIN_DIR, TOKEN, FakeContext

READ_TOOLS = {"yumdrake_whoami", "yumdrake_jobs", "yumdrake_job", "yumdrake_runs", "yumdrake_run", "yumdrake_run_log",
              "yumdrake_approvals", "yumdrake_queue", "yumdrake_schedules", "yumdrake_freezes"}
WRITE_TOOLS = {"yumdrake_start_run", "yumdrake_cancel_run", "yumdrake_approve_run", "yumdrake_reject_run", "yumdrake_rerun_failed"}


def manifest_list(key: str) -> list[str]:
    """The items of a top-level `key:` list in plugin.yaml (no YAML library is needed or installed)."""
    items: list[str] = []
    inside = False
    for line in (PLUGIN_DIR / "plugin.yaml").read_text().splitlines():
        if re.match(rf"^{key}:\s*$", line):
            inside = True
        elif inside and (match := re.match(r"^\s+-\s+(\S+)\s*$", line)):
            items.append(match.group(1))
        elif inside and line and not line.startswith((" ", "#")):
            break
    return items


def manifest_scalar(key: str) -> str:
    match = re.search(rf"^{key}:\s*(.+?)\s*$", (PLUGIN_DIR / "plugin.yaml").read_text(), re.M)
    assert match, key
    return match.group(1).strip("\"'")


def test_provides_tools_matches_what_register_registers(ctx):
    assert set(manifest_list("provides_tools")) == set(ctx.tools) == READ_TOOLS | WRITE_TOOLS
    assert len(manifest_list("provides_tools")) == len(ctx.tools)


def test_provides_hooks_matches_what_register_registers(ctx):
    assert manifest_list("provides_hooks") == list(ctx.hooks) == ["pre_tool_call"]


def test_manifest_basics_and_no_required_env():
    text = (PLUGIN_DIR / "plugin.yaml").read_text()
    assert manifest_scalar("name") == "yumdrake"
    assert manifest_scalar("manifest_version") == "2"
    assert "requires_env" not in text and "python_dependencies" not in text and not re.search(r"^kind:", text, re.M)
    for key in ("version", "description", "author", "license", "homepage"):
        assert manifest_scalar(key)


def test_config_schema_declares_every_setting_the_plugin_reads():
    text = (PLUGIN_DIR / "plugin.yaml").read_text()
    for key in ("server_url", "token", "allow_insecure_http", "timeout_seconds", "confirm_changes"):
        assert re.search(rf"^  {key}:", text, re.M), key
    assert re.search(r"env:\s*YUMDRAKE_TOKEN", text)


def test_tool_schemas_are_strict_and_described(ctx):
    for name, tool in ctx.tools.items():
        schema = tool["schema"]
        assert schema["name"] == name and tool["toolset"] == "yumdrake"
        assert len(schema["description"]) > 60, name
        assert schema["parameters"]["type"] == "object" and schema["parameters"]["additionalProperties"] is False
        for required in schema["parameters"].get("required", []):
            assert required in schema["parameters"]["properties"]
        assert callable(tool["handler"]) and callable(tool["check_fn"])


def test_skill_is_registered_and_exists(ctx):
    path = Path(ctx.skills["yumdrake"])
    assert path.name == "SKILL.md" and path.parent.name == "yumdrake" and path.exists()
    assert "yumdrake_whoami" in path.read_text()


def test_tools_still_register_on_an_older_hermes_without_hooks_or_skills(monkeypatch):
    class OldContext:
        def __init__(self) -> None:
            self.tools: dict = {}

        def get_config(self, key, default=None):
            return default

        def register_tool(self, **kwargs):
            self.tools[kwargs["name"]] = kwargs

    old = OldContext()
    yumdrake.register(old)
    assert set(old.tools) == READ_TOOLS | WRITE_TOOLS
    refused = json.loads(old.tools["yumdrake_cancel_run"]["handler"]({"run_id": 1}))
    assert "cannot ask for confirmation" in refused["error"]


class NoHookContext(FakeContext):
    """A Hermes whose register_hook is missing or broken."""

    def __init__(self, config, *, missing: bool) -> None:
        super().__init__(config)
        self.missing = missing

    def __getattribute__(self, name):
        if name == "register_hook" and object.__getattribute__(self, "missing"):
            raise AttributeError(name)
        return super().__getattribute__(name)

    def register_hook(self, name, fn):
        raise RuntimeError("hooks are broken")


@pytest.mark.parametrize("missing", [True, False], ids=["no register_hook", "register_hook raises"])
def test_write_tools_refuse_when_confirmation_is_wanted_but_the_hook_could_not_be_registered(server, monkeypatch, missing):
    monkeypatch.setenv("YUMDRAKE_TOKEN", TOKEN)
    ctx = NoHookContext({"server_url": server.url}, missing=missing)
    yumdrake.register(ctx)
    for tool in sorted(WRITE_TOOLS):
        error = ctx.call(tool, run_id=15, job="deploy-api", environment="dev-01")["error"]
        assert "cannot ask for confirmation" in error and "confirm_changes" in error and "false" in error
    assert server.requests == []
    server.routes["GET /api/v1/queue"] = (200, {"queue": []})
    assert "error" not in ctx.call("yumdrake_queue")


@pytest.mark.parametrize("missing", [True, False], ids=["no register_hook", "register_hook raises"])
def test_write_tools_run_without_the_hook_when_confirm_changes_is_off(server, monkeypatch, missing):
    monkeypatch.setenv("YUMDRAKE_TOKEN", TOKEN)
    ctx = NoHookContext({"server_url": server.url, "confirm_changes": False}, missing=missing)
    yumdrake.register(ctx)
    server.routes["POST /api/v1/runs/15/cancel"] = (200, {"id": 15, "state": "canceled"})
    assert "cannot ask for confirmation" not in json.dumps(ctx.call("yumdrake_cancel_run", run_id=15))
    assert server.paths() == ["POST /api/v1/runs/15/cancel"]


def test_tools_register_even_if_a_new_register_tool_keyword_is_unknown():
    class StrictContext(FakeContext):
        def register_tool(self, *, name, toolset, schema, handler, check_fn=None):
            super().register_tool(name=name, toolset=toolset, schema=schema, handler=handler, check_fn=check_fn)

    strict = StrictContext()
    yumdrake.register(strict)
    assert len(strict.tools) == 15


@pytest.mark.parametrize("tool, args, expected", [
    ("yumdrake_start_run", {"job": "deploy-api", "environment": "prod-01"}, "Start job deploy-api in prod-01"),
    ("yumdrake_start_run", {"job": "deploy-api", "environment": "prod-01", "plan_only": True}, "Plan (without starting) job deploy-api in prod-01"),
    ("yumdrake_cancel_run", {"run_id": 15}, "Cancel run 15"),
    ("yumdrake_approve_run", {"run_id": 15}, "Approve run 15"),
    ("yumdrake_reject_run", {"run_id": 15}, "Reject run 15"),
    ("yumdrake_rerun_failed", {"run_id": 15}, "Re-run the failed parts of run 15"),
])
def test_hook_sends_every_write_tool_to_human_approval(ctx, tool, args, expected):
    decision = ctx.hooks["pre_tool_call"](tool_name=tool, args=args, task_id="t1")
    assert decision["action"] == "approve"
    assert decision["message"].startswith(expected) and "\n" not in decision["message"]


def test_hook_message_names_the_job_and_environment_of_a_run_when_it_can(server, ctx):
    server.routes["GET /api/v1/runs/15"] = (200, {"id": 15, "job_id": "deploy-api", "environment": "prod-01", "state": "waiting_approval"})
    decision = ctx.hooks["pre_tool_call"](tool_name="yumdrake_approve_run", args={"run_id": 15}, task_id="t")
    assert decision["message"] == "Approve run 15 (deploy-api in prod-01)"


@pytest.mark.parametrize("tool", sorted(READ_TOOLS))
def test_hook_lets_read_tools_through(ctx, tool):
    assert ctx.hooks["pre_tool_call"](tool_name=tool, args={}, task_id="t") is None


def test_hook_ignores_other_plugins_tools(ctx):
    assert ctx.hooks["pre_tool_call"](tool_name="terminal", args={"command": "ls"}, task_id="t") is None


def test_confirm_changes_off_removes_the_gate(make_ctx):
    ctx = make_ctx(confirm_changes=False)
    assert ctx.hooks["pre_tool_call"](tool_name="yumdrake_cancel_run", args={"run_id": 1}, task_id="t") is None


def test_confirm_changes_defaults_to_on_and_accepts_text_values(make_ctx):
    assert make_ctx().hooks["pre_tool_call"](tool_name="yumdrake_cancel_run", args={"run_id": 1}, task_id="t")
    assert make_ctx(confirm_changes="false").hooks["pre_tool_call"](tool_name="yumdrake_cancel_run", args={"run_id": 1}, task_id="t") is None


def test_hook_never_raises_on_odd_input(ctx):
    assert ctx.hooks["pre_tool_call"](tool_name="yumdrake_start_run", args=None, task_id=None)["action"] == "approve"
    assert ctx.hooks["pre_tool_call"](tool_name=None, args="x") is None


BAD_ARGUMENTS = [{}, {"run_id": None}, {"run_id": "x"}, {"run_id": -3}, {"job": 5, "environment": []}, {"limit": "many"},
                 {"state": 3}, {"versions": "1.0"}, {"inputs": [1]}, {"tail_lines": "all"}, {"unexpected": True}]


@pytest.mark.parametrize("tool", sorted(READ_TOOLS | WRITE_TOOLS))
def test_handlers_never_raise_and_always_return_json(server, ctx, tool):
    for args in BAD_ARGUMENTS:
        raw = ctx.tools[tool]["handler"](args)
        assert isinstance(json.loads(raw), dict)


def test_handlers_survive_a_non_dict_argument_and_extra_kwargs(ctx):
    assert "error" in json.loads(ctx.tools["yumdrake_run"]["handler"]("garbage", task_id="t"))
    assert "error" in json.loads(ctx.tools["yumdrake_run"]["handler"](None))


def test_handler_reports_an_unexpected_exception_as_an_error(ctx, monkeypatch):
    def explode(*args, **kwargs):
        raise RuntimeError("boom")

    monkeypatch.setattr(yumdrake.client.YumdrakeClient, "request", explode)
    result = json.loads(ctx.tools["yumdrake_queue"]["handler"]({}))
    assert "boom" in result["error"] or "unexpected" in result["error"].lower()
