"""Minimal JSON-over-HTTP helper: no redirects, bounded body, errors that never echo URLs or headers."""
from __future__ import annotations

import json
import urllib.error
import urllib.request

MAX_BODY_BYTES = 4 * 1024 * 1024


class TransportError(Exception):
    """Network failure or unreadable response. Safe to log: carries no URL, header or body."""


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):  # noqa: D401, ANN001
        return None


_OPENER = urllib.request.build_opener(_NoRedirect)


def request_json(
    method: str, url: str, *, headers: dict[str, str], body: object | None, timeout: float
) -> tuple[int, object | None]:
    """Return (status, parsed JSON or None). HTTP error statuses are returned, not raised."""
    data = None if body is None else json.dumps(body, separators=(",", ":")).encode()
    hdrs = {"Accept": "application/json", **headers}
    if data is not None:
        hdrs["Content-Type"] = "application/json"
    req = urllib.request.Request(url, data=data, method=method, headers=hdrs)
    try:
        with _OPENER.open(req, timeout=timeout) as resp:
            status, raw = resp.status, resp.read(MAX_BODY_BYTES + 1)
    except urllib.error.HTTPError as exc:
        status = exc.code
        try:
            raw = exc.read(MAX_BODY_BYTES + 1)
        except Exception:  # noqa: BLE001
            raw = b""
    except (urllib.error.URLError, OSError, ValueError) as exc:
        raise TransportError(type(exc).__name__) from None
    if len(raw) > MAX_BODY_BYTES:
        raise TransportError("response too large")
    if not raw:
        return status, None
    try:
        return status, json.loads(raw)
    except ValueError:
        return status, None
