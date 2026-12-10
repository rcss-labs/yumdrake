"""Where the server and token come from, what is refused, and what never leaks."""
from __future__ import annotations

import json
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

import pytest

import yumdrake
from conftest import TOKEN, FakeContext, FakeYumdrake

ME = (200, {"id": 7, "email": "a@example.com", "name": "A", "admin": False, "source": "local", "grants": []})


def write_cli_config(tmp_path: Path, server: str, token: str, mode: int = 0o600) -> Path:
    path = tmp_path / "xdg" / "yumdrake" / "config.json"
    path.parent.mkdir(parents=True)
    path.write_text(json.dumps({"server": server, "token": token}))
    path.chmod(mode)
    return path


def write_cli_config_v2(tmp_path: Path, profiles: dict[str, dict], current: str | None = None, mode: int = 0o600, version: int = 2) -> Path:
    """The CLI's version 2 file: named profiles and the current one."""
    path = tmp_path / "xdg" / "yumdrake" / "config.json"
    path.parent.mkdir(parents=True)
    body: dict = {"version": version, "profiles": profiles}
    if current is not None:
        body["current_profile"] = current
    path.write_text(json.dumps(body))
    path.chmod(mode)
    return path


def authorization_of(server: FakeYumdrake) -> str:
    return server.requests[-1]["headers"].get("authorization", "")


def test_config_server_and_env_token_are_used_and_sent_as_bearer(server, make_ctx):
    server.routes["GET /api/v1/me"] = ME
    ctx = make_ctx()
    assert ctx.call("yumdrake_whoami")["user"]["email"] == "a@example.com"
    assert authorization_of(server) == f"Bearer {TOKEN}"


def test_environment_variables_work_without_any_plugin_setting(server, monkeypatch):
    server.routes["GET /api/v1/me"] = ME
    monkeypatch.setenv("YUMDRAKE_SERVER", server.url)
    monkeypatch.setenv("YUMDRAKE_TOKEN", "ymd_from_env")
    ctx = FakeContext()
    yumdrake.register(ctx)
    ctx.call("yumdrake_whoami")
    assert authorization_of(server) == "Bearer ymd_from_env"


def test_cli_config_file_is_the_last_resort(server, tmp_path):
    server.routes["GET /api/v1/me"] = ME
    write_cli_config(tmp_path, server.url, "ymd_from_file")
    ctx = FakeContext()
    yumdrake.register(ctx)
    ctx.call("yumdrake_whoami")
    assert authorization_of(server) == "Bearer ymd_from_file"


def test_cli_config_file_respects_home_when_xdg_is_unset(server, tmp_path, monkeypatch):
    server.routes["GET /api/v1/me"] = ME
    monkeypatch.delenv("XDG_CONFIG_HOME")
    path = tmp_path / "home" / ".config" / "yumdrake" / "config.json"
    path.parent.mkdir(parents=True)
    path.write_text(json.dumps({"server": server.url, "token": "ymd_home"}))
    path.chmod(0o600)
    ctx = FakeContext()
    yumdrake.register(ctx)
    ctx.call("yumdrake_whoami")
    assert authorization_of(server) == "Bearer ymd_home"


def test_plugin_setting_wins_over_environment_server(server, monkeypatch):
    server.routes["GET /api/v1/me"] = ME
    monkeypatch.setenv("YUMDRAKE_SERVER", "https://elsewhere.invalid")
    monkeypatch.setenv("YUMDRAKE_TOKEN", TOKEN)
    ctx = FakeContext({"server_url": server.url})
    yumdrake.register(ctx)
    assert ctx.call("yumdrake_whoami")["user"]["id"] == 7


def test_hermes_secret_wins_over_environment_token(server, make_ctx, monkeypatch):
    server.routes["GET /api/v1/me"] = ME
    ctx = make_ctx()
    monkeypatch.setattr(yumdrake.credentials, "read_secret", lambda name: "ymd_from_secret_scope")
    ctx.call("yumdrake_whoami")
    assert authorization_of(server) == "Bearer ymd_from_secret_scope"


def test_cli_file_token_is_not_sent_to_a_different_server(server, tmp_path, monkeypatch):
    other = FakeYumdrake()
    try:
        write_cli_config(tmp_path, other.url, "ymd_for_the_other_server")
        monkeypatch.setenv("YUMDRAKE_SERVER", server.url)
        ctx = FakeContext()
        yumdrake.register(ctx)
        assert ctx.tools["yumdrake_whoami"]["check_fn"]() is False
        assert "error" in ctx.call("yumdrake_whoami")
        assert server.requests == []
    finally:
        other.close()


def test_cli_config_readable_by_others_is_ignored(server, tmp_path):
    write_cli_config(tmp_path, server.url, "ymd_loose", mode=0o644)
    ctx = FakeContext()
    yumdrake.register(ctx)
    assert ctx.tools["yumdrake_whoami"]["check_fn"]() is False
    result = ctx.call("yumdrake_whoami")
    assert "chmod 600" in result["error"]
    assert "ymd_loose" not in json.dumps(result)


def test_every_tool_is_hidden_without_credentials():
    ctx = FakeContext()
    yumdrake.register(ctx)
    assert ctx.tools
    for name, tool in ctx.tools.items():
        assert tool["check_fn"]() is False, name


def test_every_tool_is_visible_with_credentials(ctx):
    for name, tool in ctx.tools.items():
        assert tool["check_fn"]() is True, name


def test_missing_credentials_error_says_how_to_fix_it():
    ctx = FakeContext()
    yumdrake.register(ctx)
    message = ctx.call("yumdrake_runs")["error"]
    assert "yumdrake configure" in message and "YUMDRAKE_TOKEN" in message


def test_plain_http_to_a_remote_host_is_refused_without_a_request(monkeypatch):
    monkeypatch.setenv("YUMDRAKE_TOKEN", TOKEN)
    ctx = FakeContext({"server_url": "http://deploy.example.com"})
    yumdrake.register(ctx)
    assert ctx.tools["yumdrake_whoami"]["check_fn"]() is False
    message = ctx.call("yumdrake_whoami")["error"]
    assert "allow_insecure_http" in message and "https" in message


def test_plain_http_to_a_remote_host_is_allowed_when_the_setting_says_so():
    credentials = yumdrake.credentials.resolve(
        {"server_url": "http://deploy.example.com", "allow_insecure_http": True},
        environ={"YUMDRAKE_TOKEN": TOKEN},
    )
    assert credentials.server == "http://deploy.example.com"


def test_environment_variable_also_allows_plain_http():
    credentials = yumdrake.credentials.resolve(
        {"server_url": "http://deploy.example.com"},
        environ={"YUMDRAKE_TOKEN": TOKEN, "YUMDRAKE_INSECURE_HTTP": "1"},
    )
    assert credentials.server == "http://deploy.example.com"


@pytest.mark.parametrize("url", ["http://localhost:8080", "http://127.0.0.1:1", "http://[::1]:9", "https://deploy.example.com"])
def test_loopback_http_and_any_https_are_accepted(url):
    assert yumdrake.credentials.resolve({"server_url": url}, environ={"YUMDRAKE_TOKEN": TOKEN}).server == url


@pytest.mark.parametrize("url", ["ftp://x.example.com", "deploy.example.com", "https://x.example.com/?a=1"])
def test_other_server_values_are_refused(url):
    with pytest.raises(yumdrake.credentials.CredentialError):
        yumdrake.credentials.resolve({"server_url": url}, environ={"YUMDRAKE_TOKEN": TOKEN})


def test_a_slow_server_hits_the_timeout(server, make_ctx):
    server.routes["GET /api/v1/me"] = ME
    server.delay = 1.5
    ctx = make_ctx(timeout_seconds=0.3)
    message = ctx.call("yumdrake_whoami")["error"]
    assert "timed out" in message


def test_redirect_to_another_host_is_not_followed_and_gets_no_token(server, make_ctx):
    other = FakeYumdrake()
    try:
        other.routes["GET /api/v1/me"] = ME
        server.routes["GET /api/v1/me"] = (302, {})
        server.headers_out["Location"] = other.url + "/api/v1/me"
        ctx = make_ctx()
        result = ctx.call("yumdrake_whoami")
        assert "redirect" in result["error"].lower()
        assert other.requests == []
        assert TOKEN not in json.dumps(result)
    finally:
        other.close()


def test_token_never_appears_in_results_even_when_the_server_echoes_it(server, make_ctx):
    server.routes["GET /api/v1/runs"] = (400, {"error": {"code": "invalid", "message": f"bad header Bearer {TOKEN}"}})
    server.routes["GET /api/v1/me"] = (200, {"id": 1, "email": TOKEN, "name": "x", "grants": []})
    ctx = make_ctx()
    for result in (ctx.call("yumdrake_runs"), ctx.call("yumdrake_whoami")):
        assert TOKEN not in json.dumps(result)


def test_token_never_appears_when_the_connection_fails(make_ctx):
    listener = HTTPServer(("127.0.0.1", 0), BaseHTTPRequestHandler)
    port = listener.server_address[1]
    listener.server_close()  # nothing listens here any more
    ctx = make_ctx(server_url=f"http://127.0.0.1:{port}")
    result = ctx.call("yumdrake_whoami")
    assert "cannot reach" in result["error"].lower()
    assert TOKEN not in json.dumps(result)


def test_token_is_not_logged(server, make_ctx, caplog):
    server.routes["GET /api/v1/me"] = ME
    with caplog.at_level("DEBUG"):
        make_ctx().call("yumdrake_whoami")
    assert TOKEN not in caplog.text


def test_plugin_survives_concurrent_calls(server, make_ctx):
    server.routes["GET /api/v1/me"] = ME
    ctx = make_ctx()
    results: list[dict] = []
    threads = [threading.Thread(target=lambda: results.append(ctx.call("yumdrake_whoami"))) for _ in range(4)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    assert len(results) == 4 and all("user" in r for r in results)


def whoami_token(server: FakeYumdrake, ctx: FakeContext) -> str:
    server.routes["GET /api/v1/me"] = ME
    assert "user" in ctx.call("yumdrake_whoami")
    return authorization_of(server)


def test_version_2_file_uses_the_current_profile(server, tmp_path):
    write_cli_config_v2(
        tmp_path,
        {"prod": {"server": "https://prod.invalid", "token": "ymd_prod"}, "dev": {"server": server.url, "token": "ymd_dev"}},
        current="dev",
    )
    ctx = FakeContext()
    yumdrake.register(ctx)
    assert whoami_token(server, ctx) == "Bearer ymd_dev"


def test_version_2_file_falls_back_to_the_profile_named_default(server, tmp_path):
    write_cli_config_v2(
        tmp_path,
        {"default": {"server": server.url, "token": "ymd_default"}, "other": {"server": "https://o.invalid", "token": "ymd_other"}},
    )
    ctx = FakeContext()
    yumdrake.register(ctx)
    assert whoami_token(server, ctx) == "Bearer ymd_default"


def test_profile_choice_setting_beats_environment_beats_current(server, tmp_path, monkeypatch):
    write_cli_config_v2(
        tmp_path,
        {name: {"server": server.url, "token": f"ymd_{name}"} for name in ("flag", "env", "current")},
        current="current",
    )
    ctx = FakeContext()
    yumdrake.register(ctx)
    assert whoami_token(server, ctx) == "Bearer ymd_current"
    monkeypatch.setenv("YUMDRAKE_PROFILE", "env")
    ctx = FakeContext()
    yumdrake.register(ctx)
    assert whoami_token(server, ctx) == "Bearer ymd_env"
    ctx = FakeContext({"profile": "flag"})
    yumdrake.register(ctx)
    assert whoami_token(server, ctx) == "Bearer ymd_flag"


def test_a_named_profile_that_is_not_in_the_file_is_an_error(server, tmp_path):
    write_cli_config_v2(tmp_path, {"prod": {"server": server.url, "token": "ymd_prod"}}, current="prod")
    ctx = FakeContext({"profile": "nope"})
    yumdrake.register(ctx)
    assert ctx.tools["yumdrake_whoami"]["check_fn"]() is False
    message = ctx.call("yumdrake_whoami")["error"]
    assert "nope" in message and "ymd_prod" not in message
    assert server.requests == []


def test_a_missing_default_profile_just_means_not_configured(tmp_path):
    write_cli_config_v2(tmp_path, {"prod": {"server": "https://prod.invalid", "token": "ymd_prod"}})
    ctx = FakeContext()
    yumdrake.register(ctx)
    assert ctx.tools["yumdrake_whoami"]["check_fn"]() is False
    assert "yumdrake configure" in ctx.call("yumdrake_whoami")["error"]


def test_version_2_token_is_only_used_for_the_server_its_profile_names(server, tmp_path, monkeypatch):
    write_cli_config_v2(
        tmp_path,
        {"prod": {"server": "https://prod.invalid", "token": "ymd_prod"}, "dev": {"server": server.url, "token": "ymd_dev"}},
        current="prod",
    )
    # The server of the other profile does not make prod's token usable there.
    ctx = FakeContext({"server_url": server.url})
    yumdrake.register(ctx)
    assert ctx.tools["yumdrake_whoami"]["check_fn"]() is False
    assert "different server" in ctx.call("yumdrake_whoami")["error"]
    assert server.requests == []


def test_version_2_file_readable_by_others_is_refused(server, tmp_path):
    write_cli_config_v2(tmp_path, {"default": {"server": server.url, "token": "ymd_loose"}}, mode=0o640)
    ctx = FakeContext()
    yumdrake.register(ctx)
    result = ctx.call("yumdrake_whoami")
    assert "chmod 600" in result["error"] and "ymd_loose" not in json.dumps(result)


def test_a_file_version_this_plugin_does_not_know_is_refused(server, tmp_path):
    write_cli_config_v2(tmp_path, {"default": {"server": server.url, "token": "ymd_future"}}, version=3)
    ctx = FakeContext()
    yumdrake.register(ctx)
    result = ctx.call("yumdrake_whoami")
    assert "version" in result["error"] and "ymd_future" not in json.dumps(result)
    assert server.requests == []


def test_the_old_flat_file_is_still_read(server, tmp_path):
    write_cli_config(tmp_path, server.url, "ymd_flat")
    ctx = FakeContext()
    yumdrake.register(ctx)
    assert whoami_token(server, ctx) == "Bearer ymd_flat"


def test_the_profile_setting_is_declared_with_an_empty_default():
    import re

    manifest = (Path(yumdrake.__file__).parent / "plugin.yaml").read_text()
    block = re.search(r"^  profile:\n((?:    .*\n)+)", manifest, re.M)
    assert block and 'default: ""' in block.group(1)
    assert yumdrake.SETTING_DEFAULTS["profile"] == ""
