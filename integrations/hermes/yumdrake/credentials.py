"""Find the Yumdrake server and token: plugin settings first, then the CLI's environment, then its config file."""
from __future__ import annotations

import ipaddress
import json
import logging
import os
import stat
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Mapping
from urllib.parse import urlsplit

log = logging.getLogger(__name__)

TOKEN_ENV = "YUMDRAKE_TOKEN"
SERVER_ENV = "YUMDRAKE_SERVER"
INSECURE_ENV = "YUMDRAKE_INSECURE_HTTP"
PROFILE_ENV = "YUMDRAKE_PROFILE"
CLI_FILE_VERSION = 2
DEFAULT_PROFILE = "default"

NOT_CONFIGURED = (
    "Yumdrake is not configured. Set the server_url setting and the YUMDRAKE_TOKEN secret, or the "
    "YUMDRAKE_SERVER and YUMDRAKE_TOKEN environment variables, or set up this machine with `yumdrake configure`."
)


class CredentialError(Exception):
    """The server or token is missing or unusable. The message never contains the token."""


@dataclass(frozen=True)
class Credentials:
    server: str
    token: str = field(repr=False)
    source: str = ""


def read_secret(name: str) -> str | None:
    """A secret through Hermes' secret scope; None when Hermes is not there or has no such secret."""
    try:
        from agent.secret_scope import get_secret  # type: ignore[import-not-found]
    except ImportError:
        return None
    try:
        value = get_secret(name)
    except Exception:  # a broken secret store must not take the plugin down
        log.warning("yumdrake: the Hermes secret scope failed for %s", name)
        return None
    return value or None


def as_bool(value: Any, default: bool = False) -> bool:
    if value is None or value == "":
        return default
    if isinstance(value, str):
        return value.strip().lower() in {"1", "true", "yes", "on"}
    return bool(value)


def cli_config_path(environ: Mapping[str, str]) -> Path:
    """Where `yumdrake configure` and `yumdrake login` write their file: $XDG_CONFIG_HOME/yumdrake/config.json, else ~/.config/yumdrake/config.json."""
    base = environ.get("XDG_CONFIG_HOME")
    if base:
        return Path(base) / "yumdrake" / "config.json"
    home = environ.get("HOME") or str(Path.home())
    return Path(home) / ".config" / "yumdrake" / "config.json"


def normalise_server(url: str) -> str:
    return url.strip().rstrip("/")


def _is_loopback(host: str) -> bool:
    if host == "localhost":
        return True
    try:
        return ipaddress.ip_address(host).is_loopback
    except ValueError:
        return False


def check_server(url: str, allow_insecure_http: bool) -> str:
    """The server URL if it is usable, else CredentialError. Plain http:// is for loopback unless allowed."""
    url = normalise_server(url)
    parts = urlsplit(url)
    if parts.scheme not in ("http", "https") or not parts.hostname:
        raise CredentialError("The Yumdrake server must be an http:// or https:// URL.")
    if parts.query or parts.fragment:
        raise CredentialError("The Yumdrake server URL must not have a query string or fragment.")
    if parts.scheme == "http" and not allow_insecure_http and not _is_loopback(parts.hostname):
        raise CredentialError(
            "The Yumdrake server URL is plain http:// to a remote host, so the token would be sent unencrypted. "
            "Use https://, or set allow_insecure_http (or YUMDRAKE_INSECURE_HTTP=1) if you accept that."
        )
    return url


def _read_cli_file(path: Path) -> dict[str, Any]:
    """The CLI config file as a dict, {} when there is none. Refuses a file other users can read, like the CLI."""
    try:
        info = path.stat()
    except FileNotFoundError:
        return {}
    except OSError:
        raise CredentialError(f"Cannot read the Yumdrake CLI config file {path}.") from None
    if os.name != "nt" and info.st_mode & (stat.S_IRWXG | stat.S_IRWXO):
        raise CredentialError(
            f"The Yumdrake CLI config file {path} can be read by other users and holds a token; run: chmod 600 {path}"
        )
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        raise CredentialError(f"The Yumdrake CLI config file {path} is not valid JSON.") from None
    return data if isinstance(data, dict) else {}


def _selected_profile(data: dict[str, Any], settings: Mapping[str, Any], env: Mapping[str, str]) -> dict[str, Any]:
    """The server and token the CLI file holds for the profile in use, {} when there are none.

    The old flat file is one profile. In a version 2 file the profile is the `profile` setting, else
    YUMDRAKE_PROFILE, else the file's current_profile, else "default". A profile that was named but is not
    in the file is an error; one that is only the fallback just means nothing is configured.
    """
    version = data.get("version")
    if version is None:
        return data
    if version != CLI_FILE_VERSION:
        raise CredentialError(
            f"The Yumdrake CLI config file has version {version!r}, which this plugin does not understand; update the plugin."
        )
    profiles = data.get("profiles")
    profiles = profiles if isinstance(profiles, dict) else {}
    named = str(settings.get("profile") or "").strip() or env.get(PROFILE_ENV, "").strip()
    name = named or str(data.get("current_profile") or "") or DEFAULT_PROFILE
    profile = profiles.get(name)
    if profile is None and named:
        raise CredentialError(
            f"The Yumdrake CLI config file has no profile named {name!r}. Check the profile setting or YUMDRAKE_PROFILE; "
            "`yumdrake configure list` shows the profiles."
        )
    return profile if isinstance(profile, dict) else {}


def resolve(settings: Mapping[str, Any], environ: Mapping[str, str] | None = None) -> Credentials:
    """Settings, then environment, then the CLI file. Raises CredentialError when nothing usable is found.

    The server and the token are looked up independently, except that a token from the CLI file is only
    used for the server that file names, so it is never sent anywhere else.
    """
    env = os.environ if environ is None else environ
    allow_http = as_bool(settings.get("allow_insecure_http")) or env.get(INSECURE_ENV) == "1"

    server_value = str(settings.get("server_url") or "").strip()
    server_source = "plugin setting"
    if not server_value:
        server_value, server_source = env.get(SERVER_ENV, "").strip(), "environment"

    token = read_secret(TOKEN_ENV)
    token_source = "Hermes secret"
    if not token:
        token, token_source = (env.get(TOKEN_ENV) or "").strip() or None, "environment"

    file_data: dict[str, Any] | None = None
    if not server_value or not token:
        file_data = _selected_profile(_read_cli_file(cli_config_path(env)), settings, env)
    if not server_value and file_data:
        server_value, server_source = str(file_data.get("server") or "").strip(), "yumdrake CLI config file"
    if not server_value:
        raise CredentialError(NOT_CONFIGURED)
    server = check_server(server_value, allow_http)

    if not token and file_data:
        file_server = normalise_server(str(file_data.get("server") or ""))
        file_token = str(file_data.get("token") or "").strip()
        if file_token and file_server.lower() == server.lower():
            token, token_source = file_token, "yumdrake CLI config file"
        elif file_token:
            raise CredentialError(
                "The Yumdrake CLI config file holds a token for a different server than the one configured here, "
                "so it is not used. Set YUMDRAKE_TOKEN for this server."
            )
    if not token:
        raise CredentialError(NOT_CONFIGURED)
    return Credentials(server=server, token=token, source=f"server from {server_source}, token from {token_source}")
