"""Yumdrake for Hermes Agent: read runs, jobs and approvals, and start, cancel or approve runs, with a personal API token."""
from __future__ import annotations

import logging
from pathlib import Path
from typing import Any

from . import client, credentials, shaping, tools
from .tools import HANDLERS, SCHEMAS, TOOLSET, WRITE_TOOLS, Toolbox

log = logging.getLogger(__name__)

SKILL_PATH = Path(__file__).resolve().parent / "skills" / "yumdrake" / "SKILL.md"
SETTING_DEFAULTS: dict[str, Any] = {
    "server_url": "",
    "profile": "",
    "allow_insecure_http": False,
    "timeout_seconds": tools.DEFAULT_TIMEOUT,
    "confirm_changes": True,
}


def _read_settings(ctx: Any) -> dict[str, Any]:
    settings: dict[str, Any] = {}
    for key, default in SETTING_DEFAULTS.items():
        try:
            value = ctx.get_config(key, default=default)
        except Exception:  # an older Hermes without get_config, or a broken config: use the default
            value = default
        settings[key] = default if value is None else value
    return settings


def register(ctx: Any) -> None:
    """Hermes entry point: register the tools, the approval hook and the bundled skill."""
    toolbox = Toolbox(_read_settings(ctx))
    for name, schema in SCHEMAS.items():
        handler = toolbox._safe(getattr(toolbox, HANDLERS[name]), changes_state=name in WRITE_TOOLS)
        try:
            ctx.register_tool(name=name, toolset=TOOLSET, schema=schema, handler=handler, check_fn=toolbox.available)
        except TypeError:  # a Hermes that does not know check_fn: the tools stay visible and say what is missing
            ctx.register_tool(name=name, toolset=TOOLSET, schema=schema, handler=handler)

    register_hook = getattr(ctx, "register_hook", None)
    try:
        if register_hook is None:
            raise AttributeError("register_hook")
        register_hook("pre_tool_call", toolbox.pre_tool_call)
    except Exception:
        toolbox.can_ask_for_confirmation = False
        if toolbox.confirm_changes:
            log.warning("yumdrake: this Hermes cannot register the approval hook; write tools are refused while confirm_changes is on")
    register_skill = getattr(ctx, "register_skill", None)
    if register_skill is not None and SKILL_PATH.exists():
        try:
            register_skill("yumdrake", SKILL_PATH)
        except Exception:
            log.warning("yumdrake: this Hermes cannot register the bundled skill")


__all__ = ["register", "client", "credentials", "shaping", "tools"]
