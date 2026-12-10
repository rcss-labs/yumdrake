"""Shared fixtures: a fake Yumdrake server in a thread and a fake Hermes plugin context."""
from __future__ import annotations

import json
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any, Callable
from urllib.parse import parse_qs, urlsplit

import pytest

# The plugin directory is the package "yumdrake"; make its parent importable.
sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

import yumdrake  # noqa: E402

PLUGIN_DIR = Path(__file__).resolve().parents[1]
TOKEN = "ymd_secret_token_0123456789"


class FakeYumdrake:
    """Answers /api/v1 requests from `routes` and records every request it gets.

    A route value is (status, body), a list of those (served in order, the last one repeats),
    or a callable taking the recorded request and returning (status, body).
    """

    def __init__(self) -> None:
        self.routes: dict[str, Any] = {}
        self.requests: list[dict[str, Any]] = []
        self.delay = 0.0
        self.headers_out: dict[str, str] = {}
        self._calls: dict[str, int] = {}
        owner = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args: Any) -> None:  # keep test output quiet
                pass

            def _serve(self) -> None:
                parts = urlsplit(self.path)
                length = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(length) if length else b""
                request = {
                    "method": self.command,
                    "path": parts.path,
                    "query": parse_qs(parts.query),
                    "headers": {k.lower(): v for k, v in self.headers.items()},
                    "body": json.loads(raw) if raw else None,
                }
                owner.requests.append(request)
                if owner.delay:
                    threading.Event().wait(owner.delay)
                key = f"{self.command} {parts.path}"
                route = owner.routes.get(key)
                if route is None:
                    status, body = 404, {"error": {"code": "not_found", "message": "no such route"}}
                else:
                    if isinstance(route, list):
                        index = owner._calls.get(key, 0)
                        owner._calls[key] = index + 1
                        route = route[min(index, len(route) - 1)]
                    if callable(route):
                        route = route(request)
                    status, body = route
                data = json.dumps(body).encode()
                self.send_response(status)
                for name, value in owner.headers_out.items():
                    self.send_header(name, value)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            do_GET = do_POST = do_PUT = do_DELETE = _serve

        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.httpd.server_address[1]}"
        threading.Thread(target=lambda: self.httpd.serve_forever(poll_interval=0.01), daemon=True).start()

    def close(self) -> None:
        self.httpd.shutdown()
        self.httpd.server_close()

    def calls(self, method: str | None = None) -> list[dict[str, Any]]:
        return [r for r in self.requests if method is None or r["method"] == method]

    def paths(self) -> list[str]:
        return [f"{r['method']} {r['path']}" for r in self.requests]


class FakeContext:
    """Records what a plugin registers, and serves settings like Hermes' ctx.get_config."""

    def __init__(self, config: dict[str, Any] | None = None) -> None:
        self.config = config or {}
        self.tools: dict[str, dict[str, Any]] = {}
        self.hooks: dict[str, Callable[..., Any]] = {}
        self.skills: dict[str, str] = {}

    def get_config(self, key: str, default: Any = None) -> Any:
        return self.config.get(key, default)

    def register_tool(self, **kwargs: Any) -> None:
        self.tools[kwargs["name"]] = kwargs

    def register_hook(self, name: str, fn: Callable[..., Any]) -> None:
        self.hooks[name] = fn

    def register_skill(self, name: str, path: Any) -> None:
        self.skills[name] = str(path)

    def call(self, tool: str, **args: Any) -> dict[str, Any]:
        raw = self.tools[tool]["handler"](args)
        assert isinstance(raw, str), "a handler must return a JSON string"
        return json.loads(raw)


@pytest.fixture(autouse=True)
def clean_environment(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    for name in ("YUMDRAKE_SERVER", "YUMDRAKE_TOKEN", "YUMDRAKE_INSECURE_HTTP", "YUMDRAKE_PROFILE"):
        monkeypatch.delenv(name, raising=False)
    monkeypatch.setenv("HOME", str(tmp_path / "home"))
    monkeypatch.setenv("XDG_CONFIG_HOME", str(tmp_path / "xdg"))
    monkeypatch.setattr(yumdrake.credentials, "read_secret", lambda name: None)
    monkeypatch.setattr(yumdrake.tools, "_sleep", lambda seconds: None)


@pytest.fixture
def server():
    fake = FakeYumdrake()
    yield fake
    fake.close()


@pytest.fixture
def make_ctx(server: FakeYumdrake, monkeypatch: pytest.MonkeyPatch):
    """A registered plugin pointed at the fake server with TOKEN, unless told otherwise."""

    def build(**config: Any) -> FakeContext:
        monkeypatch.setenv("YUMDRAKE_TOKEN", TOKEN)
        settings = {"server_url": server.url, **config}
        ctx = FakeContext(settings)
        yumdrake.register(ctx)
        return ctx

    return build


@pytest.fixture
def ctx(make_ctx):
    return make_ctx()
