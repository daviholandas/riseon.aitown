"""Writer client of the Factory Housekeeper defect API (ADR-0013).

The factory plugin inside Hermes is the single Kanban writer. This module is its only link to the Housekeeper:

- push a redacted snapshot of the open `DF — …` defect cards (`PUT /v1/snapshot`);
- drain Kanban intents (`GET /v1/intents`) and apply them through the existing Kanban adapter: a `comment` intent adds
  a card comment, a `close` intent applies the approve-gate transition as actor `housekeeper:<run_id>`; every intent
  is acknowledged (`POST /v1/intents/{id}/ack`);
- report operator transitions of a defect card (`POST /v1/defects/{id}/operator-override`), which revokes a live lease;
- expose the live-lease index (`GET /v1/defects`, cached) so the Telegram bot, the attention queue and the desktop
  Control Tower show "Being handled by the Housekeeper" instead of approval buttons.

The feature is OFF (every entry point is a silent no-op) unless `AITOWN_HOUSEKEEPER_API_URL` and
`HOUSEKEEPER_WRITER_TOKEN` are both set. Nothing here ever raises into the Hermes dispatcher, and an unreachable API
only means "no lease known": cards fall back to the normal operator flow.
"""
from __future__ import annotations

import json
import logging
import os
import re
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from collections import deque
from typing import Any, Callable

try:
    from . import gates_and_blockers as gb
    from .guards import redact
except ImportError:  # loaded outside package context (control_panel.py imported by path)
    import gates_and_blockers as gb  # type: ignore
    from guards import redact  # type: ignore

logger = logging.getLogger(__name__)

ENV_API_URL = "AITOWN_HOUSEKEEPER_API_URL"
ENV_WRITER_TOKEN = "HOUSEKEEPER_WRITER_TOKEN"

HANDLED_LABEL = "Being handled by the Housekeeper"
ACTOR_PREFIX = "housekeeper"

REQUEST_TIMEOUT_S = 3.0
OVERRIDE_TIMEOUT_S = 2.0
TICK_MIN_INTERVAL_S = 20.0
LEASE_CACHE_TTL_S = 30.0
LEASE_FAILURE_TTL_S = 15.0
MAX_INTENTS_PER_TICK = 20
MAX_PENDING_OVERRIDES = 50
BODY_MAX_CHARS = 8000
COMMENT_MAX_CHARS = 2000
COMMENTS_MAX = 40
INTENT_TEXT_MAX_CHARS = 4000
EVIDENCE_VALUE_MAX_CHARS = 500

_SOURCE_BOARD_RE = re.compile(r"^Board de origem:\s*(.+?)\s*$", re.MULTILINE)
_GENERATION_RE = re.compile(r":r(\d+)$")
_ACTOR_OK_RE = re.compile(r"^housekeeper(?::[A-Za-z0-9._-]{1,48})?$")
_RUN_ID_CLEAN_RE = re.compile(r"[^A-Za-z0-9._-]")

_monotonic = time.monotonic
_time = time.time
_state_lock = threading.Lock()
_last_tick: float | None = None
_lease_cache: dict[str, Any] = {"at": None, "ttl": 0.0, "data": {}}
_pending_overrides: deque[tuple[str, dict[str, Any]]] = deque(maxlen=MAX_PENDING_OVERRIDES)


class HousekeeperError(Exception):
    """The API answered with an error status, or could not be reached. Never carries the token."""

    def __init__(self, message: str, status: int | None = None):
        super().__init__(message)
        self.status = status


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):  # the Hub API never redirects; never forward the bearer token
        return None


class HousekeeperClient:
    """Minimal JSON-over-HTTP client with a bearer writer token, short timeouts and no proxy or redirects."""

    def __init__(self, base_url: str, token: str, *, timeout: float = REQUEST_TIMEOUT_S):
        self.base_url = base_url.rstrip("/")
        self._token = token
        self.timeout = timeout
        self._opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), _NoRedirect)

    def request(self, method: str, path: str, payload: Any = None, *, timeout: float | None = None) -> Any:
        data = None if payload is None else json.dumps(payload, ensure_ascii=False).encode("utf-8")
        req = urllib.request.Request(self.base_url + path, data=data, method=method)
        req.add_header("Authorization", f"Bearer {self._token}")
        req.add_header("Accept", "application/json")
        if data is not None:
            req.add_header("Content-Type", "application/json")
        try:
            with self._opener.open(req, timeout=timeout or self.timeout) as resp:
                raw = resp.read()
        except urllib.error.HTTPError as exc:
            raise HousekeeperError(f"{method} {path} -> HTTP {exc.code}", status=exc.code) from None
        except (urllib.error.URLError, OSError, ValueError) as exc:
            raise HousekeeperError(f"{method} {path} failed: {type(exc).__name__}") from None
        if not raw:
            return {}
        try:
            return json.loads(raw.decode("utf-8"))
        except ValueError:
            raise HousekeeperError(f"{method} {path} returned invalid JSON") from None


def enabled() -> bool:
    return bool(os.environ.get(ENV_API_URL, "").strip() and os.environ.get(ENV_WRITER_TOKEN, "").strip())


def from_env() -> HousekeeperClient | None:
    """Client for the configured API, or None when the feature is off (either variable unset or a non-HTTP URL)."""
    url = os.environ.get(ENV_API_URL, "").strip()
    token = os.environ.get(ENV_WRITER_TOKEN, "").strip()
    if not url or not token or not url.lower().startswith(("http://", "https://")):
        return None
    return HousekeeperClient(url, token)


def reset_state() -> None:
    """Forget throttle, lease cache and pending overrides (tests; process restarts start clean anyway)."""
    global _last_tick
    with _state_lock:
        _last_tick = None
        _lease_cache.update(at=None, ttl=0.0, data={})
        _pending_overrides.clear()


# ------------------------------------------------------------------ snapshot

def _epoch(value: Any) -> int:
    parsed = gb.parse_epoch(value)
    return int(parsed) if parsed is not None else 0


def _load_defect_cards(kanban: Any) -> list[dict[str, Any]] | None:
    """Non-archived `DF — …` cards of the `factory` board, oldest first; None when the Kanban cannot be read.

    A missing board is a legitimate "no defects" ([]), but an unreadable Kanban must never become an empty snapshot
    that would erase the API's view of the open defects.
    """
    snap_fn = getattr(kanban, "snapshot", None)
    if not callable(snap_fn):
        return None
    try:
        snap = snap_fn(board=gb.FACTORY_BOARD)
    except (FileNotFoundError, KeyError):
        return []
    if not isinstance(snap, dict) or snap.get("kanban_unavailable"):
        return None
    cards = [
        t for t in (snap.get("tasks") or ())
        if isinstance(t, dict) and str(t.get("status") or "").lower() != "archived" and gb.is_factory_defect_card(t)
    ]
    cards.sort(key=lambda t: (_epoch(t.get("created_at")), str(t.get("id") or "")))
    return cards


def _generations(cards: list[dict[str, Any]]) -> dict[str, int]:
    """Recurrence generation per defect card id: the `:rN` idempotency suffix, else the creation rank per fingerprint."""
    ranks: dict[str | None, int] = {}
    out: dict[str, int] = {}
    for card in cards:  # oldest first
        fingerprint = gb.parse_factory_defect(card)["fingerprint"]
        ranks[fingerprint] = ranks.get(fingerprint, 0) + 1
        match = _GENERATION_RE.search(str(card.get("idempotency_key") or ""))
        out[str(card.get("id"))] = int(match.group(1)) if match else ranks[fingerprint]
    return out


def _card_comments(kanban: Any, task_id: str) -> list[dict[str, Any]]:
    try:
        rows = kanban.list_comments(board=gb.FACTORY_BOARD, task_id=task_id)
    except Exception:
        return []
    out: list[dict[str, Any]] = []
    for row in list(rows or ())[-COMMENTS_MAX:]:
        text = redact(str(row.get("body") or row.get("text") or ""))[:COMMENT_MAX_CHARS]
        if text:
            out.append({"at": _epoch(row.get("created_at") or row.get("at")), "text": text})
    return out


def build_snapshot(kanban: Any, *, cards: list[dict[str, Any]] | None = None, now: float | None = None) -> dict[str, Any] | None:
    """Redacted `PUT /v1/snapshot` body for the open defect cards, or None when the Kanban is unreadable."""
    all_cards = _load_defect_cards(kanban) if cards is None else cards
    if all_cards is None:
        return None
    generations = _generations(all_cards)
    defects: list[dict[str, Any]] = []
    for card in all_cards:
        status = str(card.get("status") or "").lower()
        if status in {"done", "archived"}:
            continue
        tid = str(card.get("id") or "")
        body = str(card.get("body") or "")
        info = gb.parse_factory_defect(card)
        affected = [{"board": str(b), "id": str(i)} for b, i in info["affected"]]
        origin = _SOURCE_BOARD_RE.search(body)
        defects.append({
            "id": tid,
            "title": redact(str(card.get("title") or "")),
            "status": status,
            "assignee": str(card.get("assignee") or ""),
            "fingerprint": info["fingerprint"] or "",
            "generation": generations.get(tid, 1),
            "category": info["category"] or "",
            "cause": redact(str(info["cause"] or "")),
            "owner": info["owner"],
            "source_board": origin.group(1) if origin else (affected[0]["board"] if affected else ""),
            "affected": affected,
            "body": redact(body)[:BODY_MAX_CHARS],
            "comments": _card_comments(kanban, tid),
        })
    defects.sort(key=lambda d: d["id"])
    return {"taken_at": int(now if now is not None else _time()), "defects": defects}


# ------------------------------------------------------------------ intents

def _intent_actor(intent: dict[str, Any]) -> str:
    """Actor recorded on the card: always a `housekeeper` actor, whatever the API sent."""
    actor = str(intent.get("actor") or "")
    if _ACTOR_OK_RE.fullmatch(actor):
        return actor
    run_id = _RUN_ID_CLEAN_RE.sub("", str(intent.get("run_id") or ""))[:48]
    return f"{ACTOR_PREFIX}:{run_id}" if run_id else ACTOR_PREFIX


def _render_evidence(evidence: Any) -> str:
    if isinstance(evidence, dict):
        lines = [
            f"- {redact(str(k))[:60]}: {redact(' '.join(str(v).split()))[:EVIDENCE_VALUE_MAX_CHARS]}"
            for k, v in evidence.items()
        ]
        return "\n".join(lines)
    return redact(str(evidence or "")).strip()[:INTENT_TEXT_MAX_CHARS]


def _apply_intent(
    intent: dict[str, Any],
    cards_by_id: dict[str, dict[str, Any]],
    *,
    ctx: Any,
    kanban: Any,
    transition_fn: Callable[..., dict[str, Any]],
) -> tuple[str, str]:
    """Apply one Kanban intent. Returns ("applied"|"failed", detail); raises only for unexpected adapter errors."""
    kind = str(intent.get("kind") or "")
    intent_id = str(intent.get("id") or "")
    defect_id = str(intent.get("defect_id") or "")
    if kind not in {"comment", "close"}:
        return "failed", f"unsupported intent kind {kind!r}"
    if not intent_id or not defect_id:
        return "failed", "intent without id or defect_id"
    card = cards_by_id.get(defect_id)
    if card is None:
        return "failed", f"defect card {defect_id} not found on the {gb.FACTORY_BOARD} board"

    marker = f"[housekeeper-intent={intent_id}]"
    if kanban.has_comment(board=gb.FACTORY_BOARD, task_id=defect_id, contains=marker):
        return "applied", "already applied"
    actor = _intent_actor(intent)

    if kind == "comment":
        text = redact(str(intent.get("text") or "")).strip()[:INTENT_TEXT_MAX_CHARS]
        if not text:
            return "failed", "empty comment"
        kanban.add_comment(board=gb.FACTORY_BOARD, task_id=defect_id, body=f"{text}\n\n{marker}", author=actor)
        return "applied", "comment added"

    status = str(card.get("status") or "").lower()
    if status in {"done", "archived"}:
        return "failed", f"defect card already {status}"
    evidence = _render_evidence(intent.get("evidence"))
    run_id = redact(str(intent.get("run_id") or ""))[:64]
    note = f"## Housekeeper closure {marker}\nRun: {run_id or '-'}\n\n## Evidence\n{evidence or '- (none)'}"
    res = transition_fn(ctx, task_id=defect_id, action="approve_gate", note=note, board=gb.FACTORY_BOARD, actor=actor)
    return "applied", f"card -> {((res or {}).get('card') or {}).get('status') or 'done'}"


def drain_intents(client: HousekeeperClient, *, ctx: Any, kanban: Any, transition_fn: Callable[..., dict[str, Any]]) -> dict[str, int]:
    """Apply and acknowledge every queued intent (bounded per tick). Per-intent failures are acked as `failed`."""
    summary = {"applied": 0, "failed": 0, "unacked": 0}
    data = client.request("GET", "/v1/intents")
    intents = [i for i in ((data or {}).get("intents") or ()) if isinstance(i, dict)][:MAX_INTENTS_PER_TICK]
    if not intents:
        return summary
    cards = _load_defect_cards(kanban)
    if cards is None:
        return summary  # Kanban unreadable: leave the intents queued for the next tick
    cards_by_id = {str(c.get("id")): c for c in cards}
    for intent in intents:
        try:
            result, detail = _apply_intent(intent, cards_by_id, ctx=ctx, kanban=kanban, transition_fn=transition_fn)
        except Exception as exc:
            logger.exception("riseon-governance: housekeeper intent %s failed", intent.get("id"))
            result, detail = "failed", redact(f"{type(exc).__name__}: {exc}")[:300]
        summary[result] += 1
        try:
            client.request("POST", f"/v1/intents/{urllib.parse.quote(str(intent.get('id')), safe='')}/ack",
                           {"result": result, "detail": detail})
        except HousekeeperError as exc:
            summary["unacked"] += 1
            logger.warning("riseon-governance: housekeeper ack failed for intent %s: %s", intent.get("id"), exc)
    return summary


# ------------------------------------------------------------------ tick

def run_tick(
    ctx: Any,
    *,
    kanban: Any,
    transition_fn: Callable[..., dict[str, Any]],
    min_interval_s: float = TICK_MIN_INTERVAL_S,
    force: bool = False,
) -> dict[str, Any] | None:
    """One writer cycle: retry pending overrides, apply intents, push the snapshot. Throttled; never raises."""
    global _last_tick
    try:
        client = from_env()
        if client is None:
            return None
        now = _monotonic()
        with _state_lock:
            if not force and _last_tick is not None and now - _last_tick < min_interval_s:
                return None
            _last_tick = now
        out: dict[str, Any] = {}
        flush_pending_overrides(client)
        try:
            out["intents"] = drain_intents(client, ctx=ctx, kanban=kanban, transition_fn=transition_fn)
        except HousekeeperError as exc:
            out["intents_error"] = str(exc)
        snapshot = build_snapshot(kanban)
        if snapshot is None:
            out["snapshot"] = "kanban_unavailable"
        else:
            try:
                client.request("PUT", "/v1/snapshot", snapshot)
                out["snapshot"] = len(snapshot["defects"])
            except HousekeeperError as exc:
                out["snapshot_error"] = str(exc)
        return out
    except Exception:
        logger.exception("riseon-governance: housekeeper tick failed")
        return None


# ------------------------------------------------------------------ operator override

def _post_override(client: HousekeeperClient, task_id: str, payload: dict[str, Any]) -> bool:
    """True when the call is settled (accepted or permanently rejected); False when it should be retried."""
    try:
        client.request("POST", f"/v1/defects/{urllib.parse.quote(task_id, safe='')}/operator-override", payload,
                       timeout=OVERRIDE_TIMEOUT_S)
        return True
    except HousekeeperError as exc:
        if exc.status is not None and 400 <= exc.status < 500 and exc.status != 429:
            return True  # not a known defect / refused: retrying cannot help
        logger.warning("riseon-governance: housekeeper override for %s deferred: %s", task_id, exc)
        return False


def notify_operator_override(task_id: str, *, board: str | None, action: str, actor: str) -> bool:
    """Tell the API an operator transitioned a defect card, so it revokes a live lease. Never raises.

    Housekeeper-applied transitions never count as an override. A call that cannot reach the API is retried on the
    next tick. Returns True when the API acknowledged (or definitively rejected) the call.
    """
    try:
        if str(board or "") != gb.FACTORY_BOARD or str(actor or "").startswith(ACTOR_PREFIX):
            return False
        client = from_env()
        if client is None:
            return False
        with _state_lock:
            _lease_cache["at"] = None  # the card is now the operator's: refresh the display immediately
        payload = {
            "reason": redact(f"operator {action} by {actor}")[:200],
            "idempotency_key": f"plugin-override-{uuid.uuid4().hex}",
        }
        if _post_override(client, str(task_id), payload):
            return True
        with _state_lock:
            _pending_overrides.append((str(task_id), payload))
        return False
    except Exception:
        logger.exception("riseon-governance: housekeeper override failed for %s", task_id)
        return False


def flush_pending_overrides(client: HousekeeperClient) -> int:
    """Retry overrides that could not reach the API; returns how many are still pending."""
    with _state_lock:
        items = list(_pending_overrides)
        _pending_overrides.clear()
    failed = [(tid, payload) for tid, payload in items if not _post_override(client, tid, payload)]
    if failed:
        with _state_lock:
            _pending_overrides.extendleft(reversed(failed))
    return len(failed)


# ------------------------------------------------------------------ lease display

def _lease_live(defect: dict[str, Any], now: float) -> dict[str, Any] | None:
    lease = defect.get("lease")
    if not isinstance(lease, dict) or defect.get("handoff") or defect.get("deferred"):
        return None
    expires = lease.get("expires_at")
    if expires is not None:
        epoch = gb.parse_epoch(expires)
        if epoch is not None and epoch <= now:
            return None
    return lease


def lease_index(*, now: float | None = None) -> dict[str, dict[str, Any]]:
    """Defect card id -> `{state, run_id, version, expires_at, label}` for defects with a live housekeeper lease.

    Cached for ~30 s; an unreachable API is cached as empty for a shorter time so every card falls back to the
    normal operator flow. Empty when the feature is off. Never raises.
    """
    try:
        client = from_env()
        if client is None:
            return {}
        mono = _monotonic()
        with _state_lock:
            at = _lease_cache["at"]
            if at is not None and mono - at < _lease_cache["ttl"]:
                return dict(_lease_cache["data"])
        data: dict[str, dict[str, Any]] = {}
        ttl = LEASE_CACHE_TTL_S
        try:
            body = client.request("GET", "/v1/defects", timeout=OVERRIDE_TIMEOUT_S)
            wall = _time() if now is None else now
            for defect in (body or {}).get("defects") or ():
                if not isinstance(defect, dict):
                    continue
                lease = _lease_live(defect, wall)
                if lease is not None:
                    data[str(defect.get("id"))] = {
                        "state": "handling",
                        "run_id": str(lease.get("run_id") or ""),
                        "version": lease.get("version"),
                        "expires_at": lease.get("expires_at"),
                        "label": HANDLED_LABEL,
                    }
        except HousekeeperError:
            ttl = LEASE_FAILURE_TTL_S
        with _state_lock:
            _lease_cache.update(at=mono, ttl=ttl, data=data)
        return dict(data)
    except Exception:
        logger.exception("riseon-governance: housekeeper lease lookup failed")
        return {}


def housekeeper_state(task_id: Any, *, board: str | None = None, index: dict[str, dict[str, Any]] | None = None) -> dict[str, Any] | None:
    """`{state, run_id, …}` when the defect card has a live lease, else None. Only the factory board has defect cards."""
    if board is not None and str(board) != gb.FACTORY_BOARD:
        return None
    idx = lease_index() if index is None else index
    entry = idx.get(str(task_id))
    return dict(entry) if entry else None
