"""Fixed message templates. Only validated API scalars are interpolated; agent comments are never read.

Free-text scalars (titles) are stripped of control and format characters, truncated, HTML-escaped and rendered
inside <code>, where Telegram clients neither linkify nor resolve mentions. Enumerated scalars must match a
conservative token pattern or are replaced by a placeholder. Callback data is built only from a validated id.
"""
from __future__ import annotations

import html
import re
import unicodedata

from .parsing import valid_defect_id

TITLE_MAX = 80
MAX_LISTED = 15
_TOKEN_RE = re.compile(r"[a-z0-9][a-z0-9_.:-]{0,39}")

UNKNOWN_INPUT = (
    "Unrecognized input. Commands: /status, /defects, /pause, /resume, "
    "/retry &lt;id&gt;, /handoff &lt;id&gt;, /applied &lt;id&gt;."
)
INVALID_ACTION = "Invalid action."
CALLBACK_RECORDED = "Recorded."
CALLBACK_REJECTED = "Rejected."

_ACTION_DONE = {
    "retry": "Retry recorded for",
    "handoff": "Handoff recorded for",
    "applied": "Applied recorded for",
}
_CONTROL_DONE = {"pause": "Housekeeper paused.", "resume": "Housekeeper resumed."}


def scalar_text(value: object, limit: int = TITLE_MAX) -> str:
    """Neutralise an API string for display. Non-strings become an empty placeholder."""
    if not isinstance(value, str):
        return "-"
    cleaned = "".join(
        " " if ch.isspace() else ch for ch in value if not unicodedata.category(ch).startswith(("C", "Z")) or ch.isspace()
    )
    cleaned = " ".join(cleaned.split())
    if len(cleaned) > limit:
        cleaned = cleaned[: limit - 1] + "…"
    return html.escape(cleaned or "-", quote=False)


def scalar_token(value: object) -> str:
    return value if isinstance(value, str) and _TOKEN_RE.fullmatch(value) else "?"


def _int(value: object) -> int | None:
    return value if isinstance(value, int) and not isinstance(value, bool) else None


def _defects(payload: dict) -> list[dict]:
    raw = payload.get("defects")
    return [d for d in raw if isinstance(d, dict) and valid_defect_id(d.get("id"))] if isinstance(raw, list) else []


def _is_deferred(defect: dict) -> bool:
    return isinstance(defect.get("deferred"), dict)


def status_text(payload: dict) -> str:
    defects = _defects(payload)
    handed = sum(1 for d in defects if d.get("handoff") is True)
    deferred = sum(1 for d in defects if _is_deferred(d))
    leased = sum(1 for d in defects if isinstance(d.get("lease"), dict))
    pending = sum(1 for d in defects if d.get("apply_state") == "pending_apply")
    return (
        "Housekeeper status\n"
        f"State: {'paused' if payload.get('paused') is True else 'running'}\n"
        f"Open defects: {len(defects)}\n"
        f"Being handled: {leased}\n"
        f"Handed off: {handed}\n"
        f"Deferred: {deferred}\n"
        f"Pending apply: {pending}"
    )


def defects_text(payload: dict) -> str:
    defects = _defects(payload)
    if not defects:
        return "No open defects."
    lines = [f"Open defects ({len(defects)})"]
    for d in defects[:MAX_LISTED]:
        flags = []
        if isinstance(d.get("lease"), dict):
            flags.append("handling")
        if d.get("handoff") is True:
            flags.append("handed-off")
        if _is_deferred(d):
            flags.append("deferred")
        if d.get("apply_state") == "pending_apply":
            flags.append("pending-apply")
        flag_text = f" [{', '.join(flags)}]" if flags else ""
        lines.append(
            f"- <code>{d['id']}</code> {scalar_token(d.get('status'))}{flag_text}: <code>{scalar_text(d.get('title'))}</code>"
        )
    if len(defects) > MAX_LISTED:
        lines.append(f"... and {len(defects) - MAX_LISTED} more.")
    return "\n".join(lines)


def action_done_text(action: str, defect_id: str) -> str:
    return f"{_ACTION_DONE[action]} <code>{defect_id}</code>."


def control_done_text(action: str) -> str:
    return _CONTROL_DONE[action]


def rejected_text(status: int) -> str:
    return f"The API rejected this request (HTTP {status if isinstance(status, int) else 0})."


def buttons(*actions: str, defect_id: str) -> dict | None:
    """Inline keyboard with fixed labels and callback data `<action>:<id>`; id must already be valid."""
    if not valid_defect_id(defect_id):
        return None
    labels = {"retry": "Retry", "handoff": "Hand off"}
    row = [{"text": labels[a], "callback_data": f"{a}:{defect_id}"} for a in actions if a in labels]
    return {"inline_keyboard": [row]} if row else None


def _header(defect: dict) -> str:
    return (
        f"Defect <code>{defect['id']}</code>\n"
        f"Title: <code>{scalar_text(defect.get('title'))}</code>\n"
        f"Category: {scalar_token(defect.get('category'))}"
    )


def notification(kind: str, defect: dict) -> tuple[str, dict | None]:
    """Build a fixed-template notification for kind in handoff|applied|deferred|closed."""
    did = defect["id"]
    head = _header(defect)
    if kind == "handoff":
        attempts, cap = _int(defect.get("attempts")), _int(defect.get("attempt_cap"))
        tail = f"\nAttempts: {attempts}/{cap}" if attempts is not None and cap is not None else ""
        return (
            f"The Housekeeper handed this defect off to you.\n{head}{tail}",
            buttons("retry", defect_id=did),
        )
    if kind == "deferred":
        reason = (defect.get("deferred") or {}).get("reason") if _is_deferred(defect) else None
        return (
            f"The Housekeeper deferred this defect.\n{head}\nReason: {scalar_token(reason)}",
            buttons("handoff", "retry", defect_id=did),
        )
    if kind == "applied":
        return f"A closure was applied.\n{head}", None
    if kind == "closed":
        return f"This defect left the open list after a closure request.\n{head}", None
    raise ValueError(kind)
