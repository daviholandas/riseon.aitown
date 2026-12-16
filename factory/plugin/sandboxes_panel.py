"""Live Hub gVisor sandbox listing and termination over the restricted broker Unix socket."""
from __future__ import annotations

import datetime as dt
import http.client
import json
import os
import re
import socket
import sys
from pathlib import Path
from typing import Any

_PLUGIN_DIR = Path(__file__).resolve().parent

try:
    from .boards import _kanban
    from .guards import redact
    from .panel_core import FactoryContext, _normalize_actor
except ImportError:  # loaded outside package context (control_panel.py imported by path)
    if str(_PLUGIN_DIR) not in sys.path:
        sys.path.append(str(_PLUGIN_DIR))
    from boards import _kanban  # type: ignore
    from guards import redact  # type: ignore
    from panel_core import FactoryContext, _normalize_actor  # type: ignore

__all__ = [
    "SANDBOX_ID_RE",
    "broker_socket_path",
    "broker_request",
    "probe_broker_health",
    "get_sandboxes",
    "terminate_sandbox",
]

SANDBOX_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$")
_ACTIVE_SANDBOX_STATES = frozenset({"created", "running", "restarting", "paused"})
_MAX_BROKER_RESPONSE_BYTES = 1024 * 1024


def broker_socket_path() -> str:
    """Return the configured Unix domain socket path for `sandbox-broker`."""
    return (
        os.environ.get("AITOWN_SANDBOX_BROKER_SOCKET", "/run/sandbox-broker/broker.sock").strip()
        or "/run/sandbox-broker/broker.sock"
    )


class _UnixHTTPConnection(http.client.HTTPConnection):
    """HTTP/1.1 client connected directly to the broker Unix domain socket."""

    def __init__(self, socket_path: str, timeout: float = 3.0):
        super().__init__("localhost", timeout=timeout)
        self._socket_path = socket_path

    def connect(self) -> None:
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        try:
            sock.connect(self._socket_path)
        except OSError:
            sock.close()
            raise
        self.sock = sock


def broker_request(
    method: str,
    path: str,
    *,
    socket_path: str | None = None,
    timeout: float = 3.0,
) -> tuple[int, Any]:
    """Perform a single HTTP request to `sandbox-broker` over its Unix socket."""
    sock_path = socket_path or broker_socket_path()
    conn = _UnixHTTPConnection(sock_path, timeout=timeout)
    try:
        conn.request(method.upper(), path, headers={"Accept": "application/json"})
        resp = conn.getresponse()
        raw_bytes = resp.read(_MAX_BROKER_RESPONSE_BYTES)
        raw_text = raw_bytes.decode("utf-8", errors="replace").strip()
        if not raw_text:
            return resp.status, {}
        try:
            return resp.status, json.loads(raw_text)
        except ValueError:
            return resp.status, {"raw": redact(raw_text[:500])}
    finally:
        conn.close()


def _error_detail(body: Any, status: int) -> str:
    if isinstance(body, dict):
        err = body.get("error") or body.get("detail") or body.get("raw")
        if err:
            return redact(str(err))
    return f"HTTP {status}"


def probe_broker_health(*, socket_path: str | None = None, timeout: float = 2.0) -> dict[str, Any]:
    """Check `sandbox-broker` socket availability and `/healthz` response."""
    sock_path = socket_path or broker_socket_path()
    if not sock_path or not Path(sock_path).exists():
        return {
            "ok": False,
            "socket": sock_path,
            "runtime": None,
            "max_concurrent": None,
            "detail": "sandbox-broker socket unavailable",
        }
    try:
        status, body = broker_request("GET", "/healthz", socket_path=sock_path, timeout=timeout)
    except (OSError, http.client.HTTPException, ValueError) as exc:
        return {
            "ok": False,
            "socket": sock_path,
            "runtime": None,
            "max_concurrent": None,
            "detail": redact(str(exc)),
        }
    if status != 200 or not isinstance(body, dict) or not body.get("ok"):
        return {
            "ok": False,
            "socket": sock_path,
            "runtime": body.get("runtime") if isinstance(body, dict) else None,
            "max_concurrent": body.get("max_concurrent") if isinstance(body, dict) else None,
            "detail": _error_detail(body, status),
        }
    return {
        "ok": True,
        "socket": sock_path,
        "runtime": str(body.get("runtime") or "runsc"),
        "max_concurrent": body.get("max_concurrent"),
        "detail": "ok",
    }


def _kanban_cards_by_id(ctx: FactoryContext) -> tuple[str | None, dict[str, dict[str, Any]]]:
    try:
        snap = _kanban(ctx).snapshot()
        board = str(snap.get("board") or "default")
        tasks = {str(t.get("id")): t for t in (snap.get("tasks") or []) if t.get("id") is not None}
        return board, tasks
    except Exception:
        return None, {}


def get_sandboxes(ctx: FactoryContext, *, socket_path: str | None = None) -> dict[str, Any]:
    """List live gVisor sandboxes from `sandbox-broker` enriched with Kanban card context."""
    checked_at = dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    sock_path = socket_path or broker_socket_path()
    health = probe_broker_health(socket_path=sock_path)
    if not health["ok"]:
        return {
            "checked_at": checked_at,
            "available": False,
            "socket": sock_path,
            "runtime": health.get("runtime"),
            "max_concurrent": health.get("max_concurrent"),
            "active_count": 0,
            "sandboxes": [],
            "error": health.get("detail") or "sandbox-broker unavailable",
        }

    try:
        status, body = broker_request("GET", "/v1/sandboxes", socket_path=sock_path)
    except (OSError, http.client.HTTPException, ValueError) as exc:
        return {
            "checked_at": checked_at,
            "available": False,
            "socket": sock_path,
            "runtime": health.get("runtime"),
            "max_concurrent": health.get("max_concurrent"),
            "active_count": 0,
            "sandboxes": [],
            "error": redact(str(exc)),
        }

    if status != 200 or not isinstance(body, dict):
        return {
            "checked_at": checked_at,
            "available": False,
            "socket": sock_path,
            "runtime": health.get("runtime"),
            "max_concurrent": health.get("max_concurrent"),
            "active_count": 0,
            "sandboxes": [],
            "error": _error_detail(body, status),
        }

    board_name, cards_by_id = _kanban_cards_by_id(ctx)
    items: list[dict[str, Any]] = []
    for raw in body.get("sandboxes") or []:
        if not isinstance(raw, dict):
            continue
        task_id = str(raw.get("task_id") or "")
        state = str(raw.get("state") or "").lower()
        card = cards_by_id.get(task_id)
        card_status = str(card.get("status") or "").lower() if card else None
        is_lead_scratch = task_id == "architect-lead" or task_id.startswith("lead-")
        active = state in _ACTIVE_SANDBOX_STATES
        orphan = bool(active and not is_lead_scratch and (card_status is None or card_status != "running"))
        items.append({
            "id": str(raw.get("id") or ""),
            "name": str(raw.get("name") or ""),
            "task_id": task_id,
            "image": str(raw.get("image") or ""),
            "runtime": str(raw.get("runtime") or ""),
            "state": state,
            "active": active,
            "is_lead_scratch": is_lead_scratch,
            "orphan": orphan,
            "card_title": redact(str(card.get("title") or "")) if card and card.get("title") else None,
            "card_status": card_status,
            "assignee": card.get("assignee") if card else None,
            "board": (card.get("board") or board_name) if card else None,
        })

    return {
        "checked_at": checked_at,
        "available": True,
        "socket": sock_path,
        "runtime": health.get("runtime"),
        "max_concurrent": health.get("max_concurrent"),
        "active_count": sum(1 for item in items if item["active"]),
        "sandboxes": items,
        "error": None,
    }


def terminate_sandbox(
    ctx: FactoryContext,  # noqa: ARG001  (kept consistent with panel service signatures)
    sandbox_id: str,
    *,
    actor: str = "operator",
    note: str | None = None,
    socket_path: str | None = None,
) -> dict[str, Any]:
    """Terminate and remove a managed gVisor sandbox container via `sandbox-broker`."""
    clean_id = str(sandbox_id or "").strip()
    if clean_id in {"", ".", ".."} or not SANDBOX_ID_RE.fullmatch(clean_id):
        raise ValueError(f"sandbox_id inválido: {sandbox_id!r}")
    sock_path = socket_path or broker_socket_path()
    try:
        status, body = broker_request("DELETE", f"/v1/sandboxes/{clean_id}", socket_path=sock_path, timeout=15.0)
    except (OSError, http.client.HTTPException) as exc:
        raise ValueError(f"falha ao encerrar sandbox {clean_id}: {redact(str(exc))}") from exc

    if status == 404:
        raise KeyError(f"sandbox {clean_id!r} não encontrado")
    if status != 200:
        raise ValueError(f"falha ao encerrar sandbox {clean_id}: {_error_detail(body, status)}")

    clean_note = redact(note.strip()) if note and note.strip() else None
    removed_id = body.get("id") if isinstance(body, dict) and body.get("id") else clean_id
    return {
        "ok": True,
        "removed": True,
        "id": str(removed_id),
        "actor": _normalize_actor(actor),
        "note": clean_note,
    }
