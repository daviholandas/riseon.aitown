"""Defect API state machine: lease + fencing, idempotency, caps, closure requests, intents (ADR-0013 §2).

All state lives in one SQLite database owned by this process. Every write is a `BEGIN IMMEDIATE` transaction on a
single shared connection serialised by a lock, so lease acquisition, fencing bumps and cap counting are atomic.
"""
from __future__ import annotations

import hashlib
import json
import re
import sqlite3
import threading
import time
import uuid
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from dataclasses import dataclass
from typing import Any

from .config import Config
from .forge import ForgeVerifier, MergeVerification
from .redact import redact_obj, redact_text, strip_control

_ID = re.compile(r"\A[A-Za-z0-9][A-Za-z0-9._:\-]{0,127}\Z")
_SHA40 = re.compile(r"\A[0-9a-f]{40}\Z")
_MAX_FUTURE_S = 30 * 86400
_DAY_S = 86400
_OPERATOR_ACTIONS = ("retry", "handoff", "applied", "note")
_CONTROL_ACTIONS = ("pause", "resume")
# Where an operator command came from. `workstation` is the operator's own `aitown housekeeper ...` over an SSH
# forward; it is still checked against the Telegram-id allowlist. Its update ids live above the Telegram id space
# (Telegram's are 32-bit) so the two sources can never collide in the shared `updates` dedupe table.
_SOURCES = ("telegram", "workstation")
WORKSTATION_UPDATE_ID_MIN = 1 << 40
_CLOSED_STATUSES = frozenset({"done", "archived"})
# Closure evidence shapes per defect category: a repository change vs a credential / operational fix.
_REPO_CATEGORIES = frozenset({"needs_capability", "worker_failure"})
_OPERATIONAL_CATEGORIES = frozenset({"needs_credential"})
_EITHER_CATEGORIES = frozenset({"policy_conflict", "transient"})

_SCHEMA = """
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS defects (
  id TEXT PRIMARY KEY, ord INTEGER NOT NULL, first_seen INTEGER NOT NULL, title TEXT NOT NULL, status TEXT NOT NULL,
  assignee TEXT, fingerprint TEXT, generation INTEGER NOT NULL, category TEXT, cause TEXT, owner TEXT,
  source_board TEXT, affected TEXT NOT NULL, body TEXT NOT NULL, comments TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS state (
  defect_id TEXT PRIMARY KEY, version INTEGER NOT NULL DEFAULT 0, lease_run_id TEXT, lease_expires_at INTEGER,
  lease_ttl_s INTEGER, handoff INTEGER NOT NULL DEFAULT 0, handoff_reason TEXT, next_check_after INTEGER,
  deferred_reason TEXT, deferred_at INTEGER, applied_update_id INTEGER, applied_at INTEGER);
CREATE TABLE IF NOT EXISTS leases (
  id INTEGER PRIMARY KEY AUTOINCREMENT, defect_id TEXT NOT NULL, cap_key TEXT NOT NULL, run_id TEXT NOT NULL,
  version INTEGER NOT NULL, granted_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS leases_cap_key ON leases (cap_key);
CREATE INDEX IF NOT EXISTS leases_granted_at ON leases (granted_at);
CREATE TABLE IF NOT EXISTS idempotency (
  key TEXT NOT NULL, route TEXT NOT NULL, defect_id TEXT NOT NULL, digest TEXT NOT NULL, status INTEGER NOT NULL,
  response TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY (key, route, defect_id));
CREATE TABLE IF NOT EXISTS updates (
  update_id INTEGER PRIMARY KEY, digest TEXT NOT NULL, response TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS operator_inputs (
  id INTEGER PRIMARY KEY AUTOINCREMENT, update_id INTEGER NOT NULL, defect_id TEXT, action TEXT NOT NULL,
  telegram_user_id TEXT NOT NULL, chat_id TEXT, text TEXT, at INTEGER NOT NULL, source TEXT NOT NULL DEFAULT 'telegram');
CREATE INDEX IF NOT EXISTS operator_inputs_defect ON operator_inputs (defect_id);
CREATE TABLE IF NOT EXISTS comments (
  id INTEGER PRIMARY KEY AUTOINCREMENT, defect_id TEXT NOT NULL, run_id TEXT NOT NULL, version INTEGER NOT NULL,
  kind TEXT NOT NULL, text TEXT NOT NULL, at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS closures (
  request_id TEXT PRIMARY KEY, defect_id TEXT NOT NULL, run_id TEXT NOT NULL, version INTEGER NOT NULL,
  category TEXT, state TEXT NOT NULL, reason TEXT, evidence TEXT NOT NULL, evidence_digest TEXT NOT NULL,
  merge_sha TEXT, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS closures_defect ON closures (defect_id);
CREATE TABLE IF NOT EXISTS intents (
  id INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT NOT NULL, defect_id TEXT NOT NULL, text TEXT, evidence TEXT,
  actor TEXT NOT NULL, run_id TEXT, created_at INTEGER NOT NULL, state TEXT NOT NULL DEFAULT 'queued',
  result_detail TEXT, acked_at INTEGER, closure_request_id TEXT);
CREATE INDEX IF NOT EXISTS intents_state ON intents (state, id);
"""


class ApiError(Exception):
    def __init__(self, status: int, code: str, detail: str = "") -> None:
        super().__init__(f"{status} {code}")
        self.status = status
        self.code = code
        self.detail = detail


Response = tuple[int, dict[str, Any]]
LivenessCheck = Callable[[dict[str, Any], dict[str, Any], MergeVerification | None], tuple[bool, str]]


def deny_liveness(_defect: dict[str, Any], _evidence: dict[str, Any], _verification: MergeVerification | None) -> tuple[bool, str]:
    """Default out-of-band "the change is live" check: cannot verify, so deployment-required closures fail closed."""
    return False, "no liveness check is configured"


def _canonical(value: Any) -> str:
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False)


def _digest(value: Any) -> str:
    return hashlib.sha256(_canonical(value).encode()).hexdigest()


def _req_str(body: dict[str, Any], key: str, *, pattern: re.Pattern[str] | None = None, limit: int = 512) -> str:
    value = body.get(key)
    if not isinstance(value, str) or not value or len(value) > limit or (pattern and not pattern.match(value)):
        raise ApiError(422, "invalid_field", key)
    return value


def _req_int(body: dict[str, Any], key: str, *, minimum: int = 0) -> int:
    value = body.get(key)
    if isinstance(value, bool) or not isinstance(value, int) or value < minimum:
        raise ApiError(422, "invalid_field", key)
    return value


def _opt_future_ts(body: dict[str, Any], key: str, now: int) -> int | None:
    if body.get(key) is None:
        return None
    value = _req_int(body, key, minimum=1)
    if value > now + _MAX_FUTURE_S:
        raise ApiError(422, "invalid_field", key)
    return value


@dataclass
class _Plan:
    category: str | None
    repo_form: bool
    pr_url: str
    merge_sha: str
    evidence: dict[str, Any]
    defect: dict[str, Any]


class Service:
    def __init__(
        self,
        config: Config,
        *,
        forge: ForgeVerifier | None = None,
        liveness: LivenessCheck = deny_liveness,
        clock: Callable[[], float] = time.time,
    ) -> None:
        self.config = config
        self.forge = forge
        self.liveness = liveness
        self._clock = clock
        self._lock = threading.RLock()
        self._cx = sqlite3.connect(config.db_path, check_same_thread=False, isolation_level=None)
        self._cx.row_factory = sqlite3.Row
        self._cx.execute("PRAGMA journal_mode=WAL")
        self._cx.execute("PRAGMA synchronous=FULL")
        self._cx.execute("PRAGMA busy_timeout=5000")
        self._cx.executescript(_SCHEMA)
        if "source" not in {r["name"] for r in self._cx.execute("PRAGMA table_info(operator_inputs)")}:
            self._cx.execute("ALTER TABLE operator_inputs ADD COLUMN source TEXT NOT NULL DEFAULT 'telegram'")
        self._routes = self._build_routes()

    def close(self) -> None:
        with self._lock:
            self._cx.close()

    def now(self) -> int:
        return int(self._clock())

    @contextmanager
    def _tx(self) -> Iterator[sqlite3.Connection]:
        with self._lock:
            self._cx.execute("BEGIN IMMEDIATE")
            try:
                yield self._cx
            except BaseException:
                self._cx.execute("ROLLBACK")
                raise
            self._cx.execute("COMMIT")

    # ------------------------------------------------------------------ routing

    def _build_routes(self) -> list[tuple[str, tuple[str, ...], frozenset[str], Callable[..., Response]]]:
        agent, poller, writer = "agent", "poller", "writer"
        table = [
            ("GET", "v1/defects", (agent, poller, writer), self._list_defects),
            ("GET", "v1/defects/{id}", (agent,), self._get_defect),
            ("POST", "v1/defects/{id}/lease", (agent,), self._lease),
            ("DELETE", "v1/defects/{id}/lease", (agent,), self._release),
            ("POST", "v1/defects/{id}/comments", (agent,), self._comment),
            ("POST", "v1/defects/{id}/handoff", (agent,), self._handoff),
            ("POST", "v1/defects/{id}/close", (agent,), self._close),
            ("POST", "v1/defects/{id}/deferral", (agent,), self._defer),
            ("POST", "v1/defects/{id}/operator-input", (poller,), self._operator_input),
            ("POST", "v1/defects/{id}/operator-override", (writer,), self._operator_override),
            ("POST", "v1/control", (poller,), self._control),
            ("PUT", "v1/snapshot", (writer,), self._snapshot),
            ("GET", "v1/intents", (writer,), self._list_intents),
            ("POST", "v1/intents/{id}/ack", (writer,), self._ack_intent),
        ]
        return [(m, tuple(p.split("/")), frozenset(s), fn) for m, p, s, fn in table]

    def handle(self, scope: str, method: str, segments: list[str], body: dict[str, Any] | None) -> Response:
        """Dispatch one authenticated request. `scope` is the token scope already proven by the transport."""
        path_known = False
        for r_method, pattern, scopes, fn in self._routes:
            if len(pattern) != len(segments):
                continue
            params = []
            for want, got in zip(pattern, segments):
                if want == "{id}":
                    if not got or len(got) > 256 or strip_control(got) != got:
                        break
                    params.append(got)
                elif want != got:
                    break
            else:
                path_known = True
                if r_method != method:
                    continue
                if scope not in scopes:
                    raise ApiError(403, "forbidden", "token scope does not permit this route")
                if method != "GET" and body is None:
                    raise ApiError(400, "invalid_json", "a JSON object body is required")
                return fn(*params, body or {})
        raise ApiError(405 if path_known else 404, "method_not_allowed" if path_known else "not_found")

    # ------------------------------------------------------------------ shared helpers

    @staticmethod
    def _meta(cx: sqlite3.Connection, key: str, default: str = "") -> str:
        row = cx.execute("SELECT value FROM meta WHERE key=?", (key,)).fetchone()
        return row["value"] if row else default

    def _paused(self, cx: sqlite3.Connection) -> bool:
        return self._meta(cx, "paused") == "1"

    @staticmethod
    def _defect_row(cx: sqlite3.Connection, defect_id: str) -> sqlite3.Row:
        row = cx.execute("SELECT * FROM defects WHERE id=?", (defect_id,)).fetchone()
        if row is None:
            raise ApiError(404, "unknown_defect")
        return row

    @staticmethod
    def _state(cx: sqlite3.Connection, defect_id: str) -> sqlite3.Row:
        cx.execute("INSERT OR IGNORE INTO state (defect_id) VALUES (?)", (defect_id,))
        return cx.execute("SELECT * FROM state WHERE defect_id=?", (defect_id,)).fetchone()

    @staticmethod
    def _cap_key(row: sqlite3.Row) -> str:
        return f"fp:{row['fingerprint']}" if row["fingerprint"] else f"id:{row['id']}"

    @staticmethod
    def _lease_live(st: sqlite3.Row, now: int) -> bool:
        return st["lease_run_id"] is not None and (st["lease_expires_at"] or 0) > now

    def _enqueue(
        self,
        cx: sqlite3.Connection,
        kind: str,
        defect_id: str,
        *,
        actor: str,
        run_id: str | None = None,
        text: str | None = None,
        evidence: dict[str, Any] | None = None,
        closure_request_id: str | None = None,
    ) -> None:
        cx.execute(
            "INSERT INTO intents (kind, defect_id, text, evidence, actor, run_id, created_at, closure_request_id)"
            " VALUES (?,?,?,?,?,?,?,?)",
            (kind, defect_id, text, _canonical(evidence) if evidence is not None else None, actor, run_id, self.now(), closure_request_id),
        )

    def _clean_text(self, value: Any, key: str, *, limit: int | None = None) -> str:
        if not isinstance(value, str):
            raise ApiError(422, "invalid_field", key)
        text = redact_text(value).strip()
        if not text or len(text) > (limit or self.config.comment_max_chars):
            raise ApiError(422, "invalid_field", key)
        return text

    @staticmethod
    def _idem_prologue(body: dict[str, Any]) -> tuple[str, str]:
        key = _req_str(body, "idempotency_key", pattern=_ID, limit=128)
        return key, _digest({k: v for k, v in body.items() if k != "idempotency_key"})

    @staticmethod
    def _idem_lookup(cx: sqlite3.Connection, key: str, route: str, defect_id: str, digest: str) -> Response | None:
        row = cx.execute("SELECT * FROM idempotency WHERE key=? AND route=? AND defect_id=?", (key, route, defect_id)).fetchone()
        if row is None:
            return None
        if row["digest"] != digest:
            raise ApiError(409, "idempotency_key_reused", "the key was used with a different payload")
        return row["status"], json.loads(row["response"])

    def _idem_store(self, cx: sqlite3.Connection, key: str, route: str, defect_id: str, digest: str, response: Response) -> Response:
        cx.execute(
            "INSERT INTO idempotency (key, route, defect_id, digest, status, response, created_at) VALUES (?,?,?,?,?,?,?)",
            (key, route, defect_id, digest, response[0], _canonical(response[1]), self.now()),
        )
        return response

    def _require_lease(self, st: sqlite3.Row, run_id: str, version: int, now: int) -> None:
        """Fencing: only the live lease at the current version may write."""
        if st["lease_run_id"] != run_id or st["version"] != version:
            raise ApiError(409, "stale_lease", "lease was taken over, revoked or released")
        if not self._lease_live(st, now):
            raise ApiError(409, "lease_expired")

    @staticmethod
    def _lease_body(st: sqlite3.Row) -> dict[str, Any]:
        return {"run_id": st["lease_run_id"], "version": st["version"], "expires_at": st["lease_expires_at"]}

    @staticmethod
    def _revoke(cx: sqlite3.Connection, defect_id: str) -> None:
        cx.execute("UPDATE state SET version=version+1, lease_run_id=NULL, lease_expires_at=NULL, lease_ttl_s=NULL WHERE defect_id=?", (defect_id,))

    @staticmethod
    def _drop_lease(cx: sqlite3.Connection, defect_id: str) -> None:
        cx.execute("UPDATE state SET lease_run_id=NULL, lease_expires_at=NULL, lease_ttl_s=NULL WHERE defect_id=?", (defect_id,))

    # ------------------------------------------------------------------ views

    def _render(self, cx: sqlite3.Connection, row: sqlite3.Row, now: int, *, detail: bool) -> dict[str, Any]:
        st = self._state(cx, row["id"])
        cap_key = self._cap_key(row)
        attempts = cx.execute("SELECT COUNT(*) FROM leases WHERE cap_key=?", (cap_key,)).fetchone()[0]
        closure = cx.execute("SELECT * FROM closures WHERE defect_id=? ORDER BY created_at DESC, rowid DESC LIMIT 1", (row["id"],)).fetchone()
        inputs = cx.execute(
            "SELECT update_id, action, telegram_user_id, source, at FROM operator_inputs WHERE defect_id=? ORDER BY id DESC LIMIT 20", (row["id"],)
        ).fetchall()
        pending = cx.execute("SELECT 1 FROM intents WHERE defect_id=? AND state='queued' LIMIT 1", (row["id"],)).fetchone()
        affected = json.loads(row["affected"])
        if not detail:
            affected = [{"board": a.get("board"), "id": a.get("id")} for a in affected]
        out: dict[str, Any] = {
            "id": row["id"],
            "title": row["title"],
            "status": row["status"],
            "fingerprint": row["fingerprint"],
            "generation": row["generation"],
            "category": row["category"],
            "cause": row["cause"],
            "owner": row["owner"],
            "source_board": row["source_board"],
            "affected": affected,
            "lease": self._lease_body(st) if self._lease_live(st, now) else None,
            "handoff": bool(st["handoff"]),
            "attempts": attempts,
            "attempt_cap": self.config.max_leases_per_fingerprint,
            "next_check_after": st["next_check_after"],
            "deferred": {"reason": st["deferred_reason"], "at": st["deferred_at"]} if st["deferred_reason"] else None,
            "closure_request": (
                {
                    "request_id": closure["request_id"],
                    "state": closure["state"],
                    "evidence_digest": closure["evidence_digest"],
                    "created_at": closure["created_at"],
                }
                if closure
                else None
            ),
            "operator_inputs": [
                {"update_id": i["update_id"], "action": i["action"], "telegram_user_id": i["telegram_user_id"], "source": i["source"], "at": i["at"]}
                for i in inputs
            ],
            "apply_state": "pending_apply" if pending else "synced",
        }
        if detail:
            out["body"] = redact_text(row["body"])
            out["comments"] = [{"at": c.get("at"), "text": redact_text(str(c.get("text") or ""))} for c in json.loads(row["comments"])]
            out["housekeeper_comments"] = [
                {"at": c["at"], "run_id": c["run_id"], "kind": c["kind"], "text": c["text"]}
                for c in cx.execute("SELECT at, run_id, kind, text FROM comments WHERE defect_id=? ORDER BY id", (row["id"],))
            ]
        return out

    def _list_defects(self, _body: dict[str, Any]) -> Response:
        with self._tx() as cx:  # `_render` may create state rows, so reads take the writer transaction too
            now = self.now()
            rows = cx.execute("SELECT * FROM defects ORDER BY first_seen DESC, ord ASC").fetchall()
            defects = [self._render(cx, r, now, detail=False) for r in rows]
            paused = self._paused(cx)
            taken = int(self._meta(cx, "snapshot_taken_at", "0") or 0)
        return 200, {"paused": paused, "snapshot_taken_at": taken, "defects": defects}

    def _get_defect(self, defect_id: str, _body: dict[str, Any]) -> Response:
        with self._tx() as cx:
            row = self._defect_row(cx, defect_id)
            return 200, self._render(cx, row, self.now(), detail=True)

    # ------------------------------------------------------------------ lease

    def _lease(self, defect_id: str, body: dict[str, Any]) -> Response:
        route = "POST lease"
        run_id = _req_str(body, "run_id", pattern=_ID, limit=128)
        ttl = _req_int(body, "ttl_s", minimum=1)
        if ttl > self.config.lease_ttl_max_s:
            raise ApiError(422, "ttl_too_large", f"ttl_s must be <= {self.config.lease_ttl_max_s}")
        key, digest = self._idem_prologue(body)
        with self._tx() as cx:
            row = self._defect_row(cx, defect_id)
            replay = self._idem_lookup(cx, key, route, defect_id, digest)
            if replay:
                return replay
            now = self.now()
            st = self._state(cx, defect_id)
            if self._paused(cx):
                raise ApiError(423, "paused", "the factory is paused")
            if row["status"] in _CLOSED_STATUSES:
                raise ApiError(423, "not_open")
            if st["handoff"]:
                raise ApiError(423, "handed_off", "the defect was returned to the operator")
            pending = cx.execute("SELECT 1 FROM closures WHERE defect_id=? AND state='pending_apply'", (defect_id,)).fetchone()
            if pending:
                raise ApiError(423, "closure_pending")
            if self._lease_live(st, now):
                if st["lease_run_id"] != run_id:
                    raise ApiError(409, "lease_held", "another run holds a live lease")
                return self._idem_store(cx, key, route, defect_id, digest, (200, {**self._lease_body(st), "lease": self._lease_body(st)}))
            if st["next_check_after"] and st["next_check_after"] > now:
                raise ApiError(423, "not_before", "next_check_after has not elapsed")
            cap_key = self._cap_key(row)
            if cx.execute("SELECT COUNT(*) FROM leases WHERE cap_key=?", (cap_key,)).fetchone()[0] >= self.config.max_leases_per_fingerprint:
                raise ApiError(423, "attempt_cap", "lease cap per fingerprint reached")
            # Rolling 24 h window: a burst at a calendar-day boundary cannot double the daily cap.
            if cx.execute("SELECT COUNT(*) FROM leases WHERE granted_at>?", (now - _DAY_S,)).fetchone()[0] >= self.config.max_leases_per_day:
                raise ApiError(423, "daily_cap", "daily lease cap reached")
            live_other = cx.execute(
                "SELECT COUNT(*) FROM state WHERE lease_run_id IS NOT NULL AND lease_expires_at>? AND defect_id<>?", (now, defect_id)
            ).fetchone()[0]
            if live_other >= self.config.max_concurrent:
                raise ApiError(423, "concurrency_cap", "concurrent lease cap reached")
            version = st["version"] + 1
            expires = now + ttl
            cx.execute(
                "UPDATE state SET version=?, lease_run_id=?, lease_expires_at=?, lease_ttl_s=?, deferred_reason=NULL, deferred_at=NULL WHERE defect_id=?",
                (version, run_id, expires, ttl, defect_id),
            )
            cx.execute("INSERT INTO leases (defect_id, cap_key, run_id, version, granted_at) VALUES (?,?,?,?,?)", (defect_id, cap_key, run_id, version, now))
            lease = {"run_id": run_id, "version": version, "expires_at": expires}
            self._enqueue(cx, "comment", defect_id, actor=f"housekeeper:{run_id}", run_id=run_id, text=f"[housekeeper-lease={run_id}@{expires}#{version}]")
            return self._idem_store(cx, key, route, defect_id, digest, (200, {**lease, "lease": lease}))

    def _lease_prologue(self, cx: sqlite3.Connection, route: str, defect_id: str, body: dict[str, Any]) -> tuple[str, int, str, str, Response | None, sqlite3.Row]:
        run_id = _req_str(body, "run_id", pattern=_ID, limit=128)
        version = _req_int(body, "lease_version", minimum=1)
        key, digest = self._idem_prologue(body)
        self._defect_row(cx, defect_id)
        replay = self._idem_lookup(cx, key, route, defect_id, digest)
        st = self._state(cx, defect_id)
        if replay is None:
            self._require_lease(st, run_id, version, self.now())
        return run_id, version, key, digest, replay, st

    def _release(self, defect_id: str, body: dict[str, Any]) -> Response:
        route = "DELETE lease"
        with self._tx() as cx:
            run_id, _v, key, digest, replay, _st = self._lease_prologue(cx, route, defect_id, body)
            if replay:
                return replay
            self._drop_lease(cx, defect_id)
            return self._idem_store(cx, key, route, defect_id, digest, (200, {"released": True, "run_id": run_id}))

    # ------------------------------------------------------------------ comments, handoff, deferral

    def _comment(self, defect_id: str, body: dict[str, Any]) -> Response:
        route = "POST comments"
        kind = body.get("kind")
        if kind not in ("progress", "checkpoint"):
            raise ApiError(422, "invalid_field", "kind")
        text = self._clean_text(body.get("text"), "text")
        with self._tx() as cx:
            now = self.now()
            nca = _opt_future_ts(body, "next_check_after", now)
            run_id, version, key, digest, replay, st = self._lease_prologue(cx, route, defect_id, body)
            if replay:
                return replay
            cx.execute("INSERT INTO comments (defect_id, run_id, version, kind, text, at) VALUES (?,?,?,?,?,?)", (defect_id, run_id, version, kind, text, now))
            if kind == "checkpoint":
                expires = now + min(st["lease_ttl_s"] or self.config.lease_ttl_max_s, self.config.lease_ttl_max_s)
                cx.execute("UPDATE state SET lease_expires_at=?, next_check_after=COALESCE(?, next_check_after) WHERE defect_id=?", (expires, nca, defect_id))
                marker = f"[housekeeper-checkpoint={run_id}" + (f" next_check_after={nca}" if nca else "") + "]"
            else:
                marker = f"[housekeeper-progress={run_id}]"
            self._enqueue(cx, "comment", defect_id, actor=f"housekeeper:{run_id}", run_id=run_id, text=f"{marker}\n{text}")
            lease = self._lease_body(self._state(cx, defect_id))
            return self._idem_store(cx, key, route, defect_id, digest, (200, {"ok": True, "lease": lease}))

    def _handoff_locked(self, cx: sqlite3.Connection, defect_id: str, run_id: str, reason: str) -> None:
        cx.execute("UPDATE state SET handoff=1, handoff_reason=? WHERE defect_id=?", (reason, defect_id))
        self._drop_lease(cx, defect_id)
        self._enqueue(cx, "comment", defect_id, actor=f"housekeeper:{run_id}", run_id=run_id, text=f"[housekeeper-handoff={run_id}]\n{reason}")

    def _handoff(self, defect_id: str, body: dict[str, Any]) -> Response:
        route = "POST handoff"
        reason = self._clean_text(body.get("reason"), "reason")
        with self._tx() as cx:
            run_id, _v, key, digest, replay, _st = self._lease_prologue(cx, route, defect_id, body)
            if replay:
                return replay
            self._handoff_locked(cx, defect_id, run_id, reason)
            return self._idem_store(cx, key, route, defect_id, digest, (200, {"handoff": True}))

    def _defer(self, defect_id: str, body: dict[str, Any]) -> Response:
        """Scheduler admission outcome: record why a defect was not worked on. Never takes a lease."""
        route = "POST deferral"
        reason = self._clean_text(body.get("reason"), "reason", limit=500)
        key, digest = self._idem_prologue(body)
        with self._tx() as cx:
            now = self.now()
            nca = _opt_future_ts(body, "next_check_after", now)
            if nca is None:
                raise ApiError(422, "invalid_field", "next_check_after")
            self._defect_row(cx, defect_id)
            replay = self._idem_lookup(cx, key, route, defect_id, digest)
            if replay:
                return replay
            st = self._state(cx, defect_id)
            if self._lease_live(st, now):
                raise ApiError(409, "lease_held", "a live lease exists; the defect is being worked on")
            cx.execute("UPDATE state SET deferred_reason=?, deferred_at=?, next_check_after=? WHERE defect_id=?", (reason, now, nca, defect_id))
            return self._idem_store(cx, key, route, defect_id, digest, (200, {"deferred": {"reason": reason, "at": now}, "next_check_after": nca}))

    # ------------------------------------------------------------------ closure

    def _validate_evidence(self, defect: sqlite3.Row, evidence: Any) -> _Plan:
        if not isinstance(evidence, dict):
            raise ApiError(422, "invalid_field", "evidence")
        category = defect["category"]
        has_repo = evidence.get("pr_url") is not None or evidence.get("merge_sha") is not None
        if category in _REPO_CATEGORIES:
            repo_form = True
        elif category in _OPERATIONAL_CATEGORIES:
            repo_form = False
        elif category in _EITHER_CATEGORIES:
            repo_form = has_repo
        else:
            raise ApiError(422, "category_not_closable", f"category {category!r} has no closure evidence shape")
        pr_url = evidence.get("pr_url")
        merge_sha = evidence.get("merge_sha")
        if repo_form:
            if not isinstance(pr_url, str) or not pr_url or not isinstance(merge_sha, str) or not _SHA40.match(merge_sha):
                raise ApiError(422, "wrong_evidence_type", f"category {category} requires pr_url and a 40-hex merge_sha")
        elif has_repo:
            raise ApiError(422, "wrong_evidence_type", f"category {category} is not closed by a pull request; send reverification only")
        rv = evidence.get("reverification")
        if not isinstance(rv, dict) or rv.get("status") not in ("passed", "failed", "unverified"):
            raise ApiError(422, "invalid_field", "reverification.status")
        return _Plan(category, repo_form, pr_url if repo_form else "", merge_sha if repo_form else "", evidence, dict(defect))

    def _reject_reason(self, plan: _Plan, st: sqlite3.Row, verification: MergeVerification | None) -> str | None:
        evidence = plan.evidence
        if evidence["reverification"]["status"] != "passed":
            return "reverification did not pass: the fix is unverified"
        if plan.repo_form:
            if verification is None:
                return "merge cannot be verified out of band: forge verification is not configured"
            if not verification.ok:
                return f"merge could not be verified: {verification.reason}"
        elif evidence.get("checks_passed"):
            return "claimed passing checks cannot be confirmed out of band"
        applied = st["applied_update_id"] is not None
        operator_needed = plan.category in _OPERATIONAL_CATEGORIES or bool(evidence.get("requires_operator_action"))
        deploy_needed = bool(evidence.get("requires_deployment")) or (
            verification is not None and any(f.startswith(self.config.deploy_path_prefixes) for f in verification.changed_files)
        )
        if (operator_needed or deploy_needed) and not applied:
            return "an operator `applied` must be recorded before this closure"
        if deploy_needed:
            live, why = self.liveness(plan.defect, evidence, verification)
            if not live:
                return f"the change is not confirmed live: {why}"
        return None

    def _close(self, defect_id: str, body: dict[str, Any]) -> Response:
        route = "POST close"
        with self._tx() as cx:
            run_id, _v, key, digest, replay, _st = self._lease_prologue(cx, route, defect_id, body)
            if replay:
                return replay
            plan = self._validate_evidence(self._defect_row(cx, defect_id), body.get("evidence"))
        # Network I/O to the forge happens outside the database lock.
        verification: MergeVerification | None = None
        if plan.repo_form and self.forge is not None:
            try:
                verification = self.forge.verify_merge(plan.pr_url, plan.merge_sha)
            except Exception:  # noqa: BLE001 - any verifier failure is "not verified"
                verification = MergeVerification(False, "verification failed")
        with self._tx() as cx:
            run_id, version, key, digest, replay, st = self._lease_prologue(cx, route, defect_id, body)
            if replay:
                return replay
            now = self.now()
            reason = self._reject_reason(plan, st, verification)
            evidence = redact_obj(plan.evidence)
            request_id = f"cr_{uuid.uuid4().hex[:16]}"
            evidence_digest = _digest(evidence)
            cx.execute(
                "INSERT INTO closures (request_id, defect_id, run_id, version, category, state, reason, evidence, evidence_digest, merge_sha, created_at)"
                " VALUES (?,?,?,?,?,?,?,?,?,?,?)",
                (request_id, defect_id, run_id, version, plan.category, "rejected" if reason else "pending_apply", reason,
                 _canonical(evidence), evidence_digest, plan.merge_sha or None, now),
            )
            actor = f"housekeeper:{run_id}"
            if reason:
                shown = _canonical(evidence)[: self.config.comment_max_chars]
                self._handoff_locked(cx, defect_id, run_id, f"[housekeeper-close-request={request_id}]\nclosure rejected: {reason}\nevidence: {shown}")
                response = (200, {"request_id": request_id, "state": "rejected", "handoff": True, "reason": reason})
            else:
                self._enqueue(cx, "comment", defect_id, actor=actor, run_id=run_id, text=f"[housekeeper-close-request={request_id}]")
                self._enqueue(cx, "close", defect_id, actor=actor, run_id=run_id, evidence={**evidence, "request_id": request_id}, closure_request_id=request_id)
                self._drop_lease(cx, defect_id)
                response = (200, {"request_id": request_id, "state": "pending_apply", "handoff": False})
            return self._idem_store(cx, key, route, defect_id, digest, response)

    # ------------------------------------------------------------------ operator channel

    def _check_operator(self, body: dict[str, Any]) -> tuple[int, str, str | None, str]:
        update_id = _req_int(body, "update_id")
        source = body.get("source", "telegram")
        if source not in _SOURCES:
            raise ApiError(422, "invalid_field", "source")
        if (source == "workstation") != (update_id >= WORKSTATION_UPDATE_ID_MIN):
            raise ApiError(422, "invalid_field", "update_id")
        uid_raw = body.get("telegram_user_id")
        if isinstance(uid_raw, bool) or not isinstance(uid_raw, (int, str)) or not str(uid_raw).isdigit():
            raise ApiError(422, "invalid_field", "telegram_user_id")
        chat = body.get("telegram_chat_id")
        if chat is not None and (isinstance(chat, bool) or not isinstance(chat, (int, str))):
            raise ApiError(422, "invalid_field", "telegram_chat_id")
        uid = str(int(uid_raw))
        # The id in the body is only what the poller reports: it is never proof by itself, the API's own allowlist decides.
        if uid not in self.config.operator_user_ids:
            raise ApiError(403, "operator_not_allowed")
        return update_id, uid, str(chat) if chat is not None else None, source

    @staticmethod
    def _update_lookup(cx: sqlite3.Connection, update_id: int, digest: str) -> Response | None:
        row = cx.execute("SELECT * FROM updates WHERE update_id=?", (update_id,)).fetchone()
        if row is None:
            return None
        if row["digest"] != digest:
            raise ApiError(409, "update_id_reused", "the update_id was recorded with a different payload")
        return 200, json.loads(row["response"])

    def _update_store(self, cx: sqlite3.Connection, update_id: int, digest: str, response: dict[str, Any]) -> Response:
        cx.execute("INSERT INTO updates (update_id, digest, response, created_at) VALUES (?,?,?,?)", (update_id, digest, _canonical(response), self.now()))
        return 200, response

    def _operator_input(self, defect_id: str, body: dict[str, Any]) -> Response:
        update_id, uid, chat, source = self._check_operator(body)
        action = body.get("action")
        if action not in _OPERATOR_ACTIONS:
            raise ApiError(422, "invalid_field", "action")
        text = None
        if body.get("text") is not None:
            text = self._clean_text(body["text"], "text")
        digest = _digest({"defect_id": defect_id, "action": action, "uid": uid, "chat": chat, "text": text, "source": source})
        with self._tx() as cx:
            self._defect_row(cx, defect_id)
            replay = self._update_lookup(cx, update_id, digest)
            if replay:
                return replay
            now = self.now()
            st = self._state(cx, defect_id)
            cx.execute(
                "INSERT INTO operator_inputs (update_id, defect_id, action, telegram_user_id, chat_id, text, at, source) VALUES (?,?,?,?,?,?,?,?)",
                (update_id, defect_id, action, uid, chat, text, now, source),
            )
            revoked = False
            if action in ("handoff", "retry"):
                if st["lease_run_id"] is not None:
                    self._revoke(cx, defect_id)
                    revoked = True
                if action == "handoff":
                    cx.execute("UPDATE state SET handoff=1, handoff_reason=? WHERE defect_id=?", ("operator handoff", defect_id))
                else:
                    cx.execute("UPDATE state SET handoff=0, handoff_reason=NULL, deferred_reason=NULL, deferred_at=NULL, next_check_after=NULL WHERE defect_id=?", (defect_id,))
            elif action == "applied":
                cx.execute("UPDATE state SET applied_update_id=?, applied_at=? WHERE defect_id=?", (update_id, now, defect_id))
            marker = f"[housekeeper-input={update_id}:{action}]"
            if source != "telegram":
                marker += f"\n[source={source}]"
            self._enqueue(cx, "comment", defect_id, actor=f"operator:{uid}", text=marker + (f"\n{text}" if text else ""))
            return self._update_store(cx, update_id, digest, {"recorded": True, "update_id": update_id, "action": action, "lease_revoked": revoked})

    def _control(self, body: dict[str, Any]) -> Response:
        update_id, uid, chat, source = self._check_operator(body)
        action = body.get("action")
        if action not in _CONTROL_ACTIONS:
            raise ApiError(422, "invalid_field", "action")
        digest = _digest({"action": action, "uid": uid, "chat": chat, "source": source})
        with self._tx() as cx:
            replay = self._update_lookup(cx, update_id, digest)
            if replay:
                return replay
            paused = action == "pause"
            cx.execute("INSERT INTO meta (key, value) VALUES ('paused', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", ("1" if paused else "0",))
            cx.execute(
                "INSERT INTO operator_inputs (update_id, defect_id, action, telegram_user_id, chat_id, text, at, source) VALUES (?,?,?,?,?,?,?,?)",
                (update_id, None, action, uid, chat, None, self.now(), source),
            )
            return self._update_store(cx, update_id, digest, {"paused": paused, "update_id": update_id})

    # ------------------------------------------------------------------ writer: snapshot, intents, override

    def _snapshot(self, body: dict[str, Any]) -> Response:
        taken_at = _req_int(body, "taken_at")
        raw = body.get("defects")
        if not isinstance(raw, list) or len(raw) > 1000:
            raise ApiError(422, "invalid_field", "defects")
        rows = []
        seen: set[str] = set()
        for index, d in enumerate(raw):
            if not isinstance(d, dict):
                raise ApiError(422, "invalid_field", "defects")
            did = _req_str(d, "id", limit=256)
            if did in seen:
                raise ApiError(422, "duplicate_defect", did)
            seen.add(did)
            generation = d.get("generation", 1)
            if isinstance(generation, bool) or not isinstance(generation, int):
                raise ApiError(422, "invalid_field", "generation")

            def s(key: str, limit: int = 1000, d: dict[str, Any] = d) -> str | None:
                v = d.get(key)
                if v is None:
                    return None
                if not isinstance(v, str):
                    raise ApiError(422, "invalid_field", key)
                return redact_text(v)[:limit]

            affected = []
            for a in d.get("affected") or []:
                if not isinstance(a, dict):
                    raise ApiError(422, "invalid_field", "affected")
                entry = {"board": redact_text(str(a.get("board") or ""))[:128], "id": redact_text(str(a.get("id") or ""))[:128]}
                if a.get("blocked_reason") is not None:
                    entry["blocked_reason"] = redact_text(str(a["blocked_reason"]))[:1000]
                affected.append(entry)
            comments = []
            for c in (d.get("comments") or [])[-200:]:
                if not isinstance(c, dict):
                    raise ApiError(422, "invalid_field", "comments")
                at = c.get("at")
                comments.append({"at": at if isinstance(at, int) and not isinstance(at, bool) else None, "text": redact_text(str(c.get("text") or ""))[:8000]})
            rows.append(
                (did, index, s("title", 500) or "", s("status", 64) or "open", s("assignee", 128), s("fingerprint", 512), generation,
                 s("category", 128), s("cause", 512), s("owner", 128), s("source_board", 128), _canonical(affected), s("body", 50_000) or "", _canonical(comments))
            )
        with self._tx() as cx:
            if taken_at < int(self._meta(cx, "snapshot_taken_at", "0") or 0):
                raise ApiError(409, "stale_snapshot", "a newer snapshot was already stored")
            now = self.now()
            for r in rows:
                cx.execute(
                    "INSERT INTO defects (id, ord, first_seen, title, status, assignee, fingerprint, generation, category, cause, owner, source_board, affected, body, comments)"
                    " VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)"
                    " ON CONFLICT(id) DO UPDATE SET ord=excluded.ord, title=excluded.title, status=excluded.status, assignee=excluded.assignee,"
                    " fingerprint=excluded.fingerprint, generation=excluded.generation, category=excluded.category, cause=excluded.cause,"
                    " owner=excluded.owner, source_board=excluded.source_board, affected=excluded.affected, body=excluded.body, comments=excluded.comments",
                    (r[0], r[1], now, *r[2:]),
                )
            for (existing,) in cx.execute("SELECT id FROM defects").fetchall():
                if existing not in seen:
                    cx.execute("DELETE FROM defects WHERE id=?", (existing,))
            cx.execute("INSERT INTO meta (key, value) VALUES ('snapshot_taken_at', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", (str(taken_at),))
            return 200, {"defects": len(rows), "taken_at": taken_at}

    def _list_intents(self, _body: dict[str, Any]) -> Response:
        with self._lock:
            rows = self._cx.execute("SELECT * FROM intents WHERE state='queued' ORDER BY id LIMIT 100").fetchall()
        intents = []
        for r in rows:
            item: dict[str, Any] = {"id": str(r["id"]), "kind": r["kind"], "defect_id": r["defect_id"], "actor": r["actor"], "run_id": r["run_id"], "created_at": r["created_at"]}
            if r["text"] is not None:
                item["text"] = r["text"]
            if r["evidence"] is not None:
                item["evidence"] = json.loads(r["evidence"])
            intents.append(item)
        return 200, {"intents": intents}

    def _ack_intent(self, intent_id: str, body: dict[str, Any]) -> Response:
        result = body.get("result")
        if result not in ("applied", "failed"):
            raise ApiError(422, "invalid_field", "result")
        detail = redact_text(str(body.get("detail") or ""))[:2000]
        if not intent_id.isdigit():
            raise ApiError(404, "unknown_intent")
        with self._tx() as cx:
            row = cx.execute("SELECT * FROM intents WHERE id=?", (int(intent_id),)).fetchone()
            if row is None:
                raise ApiError(404, "unknown_intent")
            if row["state"] != "queued":
                if row["state"] != result:
                    raise ApiError(409, "already_acknowledged", f"intent was acknowledged as {row['state']}")
                return 200, {"id": intent_id, "state": row["state"]}
            cx.execute("UPDATE intents SET state=?, result_detail=?, acked_at=? WHERE id=?", (result, detail, self.now(), row["id"]))
            if row["kind"] == "close" and row["closure_request_id"]:
                closure = cx.execute("SELECT * FROM closures WHERE request_id=?", (row["closure_request_id"],)).fetchone()
                if closure and result == "applied":
                    cx.execute("UPDATE closures SET state='applied' WHERE request_id=?", (closure["request_id"],))
                    self._enqueue(cx, "comment", row["defect_id"], actor=row["actor"], run_id=row["run_id"],
                                  text=f"[housekeeper-closed={closure['request_id']}@{closure['merge_sha'] or 'none'}]")
                elif closure:
                    cx.execute("UPDATE closures SET state='failed', reason=? WHERE request_id=?", (detail or "plugin failed to apply", closure["request_id"]))
                    self._state(cx, row["defect_id"])
                    cx.execute("UPDATE state SET handoff=1, handoff_reason=? WHERE defect_id=?", ("closure could not be applied", row["defect_id"]))
            return 200, {"id": intent_id, "state": result}

    def _operator_override(self, defect_id: str, body: dict[str, Any]) -> Response:
        route = "POST operator-override"
        reason = self._clean_text(body.get("reason"), "reason", limit=500)
        key, digest = self._idem_prologue(body)
        with self._tx() as cx:
            known = cx.execute("SELECT 1 FROM defects WHERE id=? UNION SELECT 1 FROM state WHERE defect_id=?", (defect_id, defect_id)).fetchone()
            if not known:
                raise ApiError(404, "unknown_defect")
            replay = self._idem_lookup(cx, key, route, defect_id, digest)
            if replay:
                return replay
            st = self._state(cx, defect_id)
            revoked = st["lease_run_id"] is not None
            if revoked:
                self._revoke(cx, defect_id)
            version = self._state(cx, defect_id)["version"]
            return self._idem_store(cx, key, route, defect_id, digest, (200, {"revoked": revoked, "version": version, "reason": reason}))
