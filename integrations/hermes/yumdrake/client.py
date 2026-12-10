"""A small HTTP client for Yumdrake's /api/v1: bearer token, timeouts, no cross-host redirects, safe errors."""
from __future__ import annotations

import json
import socket
import urllib.error
import urllib.request
from typing import Any, Mapping
from urllib.parse import urlencode, urlsplit

from .credentials import Credentials

USER_AGENT = "hermes-yumdrake-plugin/0.1"
MAX_RESPONSE_BYTES = 16 << 20

FORBIDDEN_HINT = (
    "This token may lack this permission or be read-only; its owner can edit the token's permissions on the "
    "Tokens page (CLI in the sidebar) in Yumdrake. Do not retry this call."
)


class ApiError(Exception):
    """A failure the model can read: never contains the token."""

    def __init__(self, message: str, status: int | None = None) -> None:
        super().__init__(message)
        self.message = message
        self.status = status


def _origin(url: str) -> tuple[str, str, int | None]:
    parts = urlsplit(url)
    return parts.scheme, (parts.hostname or "").lower(), parts.port


class _SameOriginGetRedirects(urllib.request.HTTPRedirectHandler):
    """Follow a redirect only for a GET that stays on the same scheme, host and port: the token travels with it."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):  # type: ignore[no-untyped-def]
        if req.get_method() != "GET" or _origin(newurl) != _origin(req.full_url):
            raise ApiError(
                "The Yumdrake server answered with a redirect to another address; it was not followed so the token "
                "is not sent there. Check the server_url setting (use the final https:// address)."
            )
        return super().redirect_request(req, fp, code, msg, headers, newurl)


class YumdrakeClient:
    def __init__(self, credentials: Credentials, timeout: float = 30.0) -> None:
        self._server = credentials.server
        self._token = credentials.token
        self._timeout = timeout
        self._opener = urllib.request.build_opener(_SameOriginGetRedirects)

    @property
    def server(self) -> str:
        return self._server

    def scrub(self, text: str) -> str:
        return text.replace(self._token, "[redacted]") if self._token else text

    def request(
        self,
        method: str,
        path: str,
        body: Any = None,
        query: Mapping[str, Any] | None = None,
    ) -> Any:
        """Send one request and return the decoded JSON answer (None for an empty one). Raises ApiError."""
        url = self._server + path
        if query:
            pairs = [(k, v) for k, vs in query.items() for v in (vs if isinstance(vs, (list, tuple)) else [vs]) if v is not None]
            if pairs:
                url += "?" + urlencode(pairs)
        headers = {"Accept": "application/json", "Authorization": f"Bearer {self._token}", "User-Agent": USER_AGENT}
        data = None
        if body is not None:
            data = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        request = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with self._opener.open(request, timeout=self._timeout) as response:
                payload = response.read(MAX_RESPONSE_BYTES + 1)
        except ApiError:
            raise
        except urllib.error.HTTPError as err:
            if 300 <= err.code < 400:
                raise ApiError(
                    "The Yumdrake server answered with a redirect that was not followed so the token is not sent "
                    "elsewhere. Check the server_url setting.", err.code
                ) from None
            raise self._status_error(err.code, err.headers.get("Retry-After"), err.read(65536)) from None
        except (TimeoutError, socket.timeout):
            raise ApiError(f"The request to Yumdrake timed out after {self._timeout:g} seconds.") from None
        except urllib.error.URLError as err:
            reason = err.reason
            if isinstance(reason, (TimeoutError, socket.timeout)):
                raise ApiError(f"The request to Yumdrake timed out after {self._timeout:g} seconds.") from None
            raise ApiError(f"Cannot reach Yumdrake at {self._server}: {self.scrub(str(reason))}") from None
        except OSError as err:
            raise ApiError(f"Cannot reach Yumdrake at {self._server}: {self.scrub(str(err))}") from None
        if len(payload) > MAX_RESPONSE_BYTES:
            raise ApiError("The Yumdrake answer was too large to read.")
        if not payload:
            return None
        try:
            return json.loads(payload)
        except ValueError:
            raise ApiError("The Yumdrake answer was not understood (not JSON). Is server_url the Yumdrake address?") from None

    def _status_error(self, status: int, retry_after: str | None, raw: bytes) -> ApiError:
        message, problems = "", []
        try:
            error = json.loads(raw).get("error", {})
            message = str(error.get("message") or "")
            problems = [str(p.get("message", "")) for p in error.get("problems") or [] if isinstance(p, dict)]
        except (ValueError, AttributeError):
            pass
        message = self.scrub(message)
        detail = message + "".join(f"\n  - {self.scrub(p)}" for p in problems if p)
        if status == 401:
            return ApiError(
                "The token is invalid or expired (401). Sign in again with `yumdrake login` on this machine, or set a "
                "new token in YUMDRAKE_TOKEN.", status)
        if status == 403:
            return ApiError(f"Not allowed (403): {detail or 'forbidden'}. {FORBIDDEN_HINT}", status)
        if status == 404:
            return ApiError(f"Not found (404): {detail or 'no such item, or the token cannot see it'}", status)
        if status == 409:
            return ApiError(f"Conflict (409): {detail or 'the item is in a different state'}", status)
        if status == 429:
            wait = f" Wait {retry_after} seconds and try once more." if retry_after and retry_after.isdigit() else ""
            return ApiError(f"Too many requests (429): {detail or 'rate limited'}.{wait}", status)
        if status >= 500:
            return ApiError(f"Yumdrake server error ({status}): {detail or 'try again later'}", status)
        return ApiError(f"{detail or 'The request was refused'} ({status})", status)
