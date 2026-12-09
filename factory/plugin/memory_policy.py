"""Provenance, quarantine and TTL for writes to the shared Holographic memory (`config/memory-policy.yaml`).

The Holographic plugin is third-party and pinned, so enforcement lives in the factory's `pre_tool_call` hook:

* every memory write must start with a provenance header `[prov source=<operator|forge|web|mcp|agent> card=<id>]`;
  the hook stamps `profile` and `ts` (and `exp` for untrusted data) deterministically;
* writes from untrusted sources, or from a session that already read untrusted content (taint), are diverted to a
  factory-owned quarantine ledger and never reach the fact store, so they cannot be recalled into worker prompts;
* the operator promotes a quarantined entry (`scripts/memory_quarantine.py promote`); only then can the same content
  be written, carrying `quarantine=<id>`; the hook verifies status, expiry and the content hash;
* quarantined and promoted-untrusted entries expire after `untrusted_ttl_days`.

Not enforceable here (prompt-level only): the declared `card=`; trust in a Telegram/operator message that
arrives as the user turn (hooks only see tool calls); deleting expired promoted facts from the fact store; and
tampering by an agent with arbitrary shell access in the same uid (only the obvious paths are blocked).
"""
from __future__ import annotations

import datetime as dt
import hashlib
import json
import os
import re
import threading
from pathlib import Path
from typing import Any

try:
    from .panel_core import _yaml_safe_load, resolve_hermes_root
except ImportError:  # pragma: no cover - direct path import
    from panel_core import _yaml_safe_load, resolve_hermes_root  # type: ignore

DEFAULT_POLICY: dict[str, Any] = {
    "enabled": True,
    "sources": ["operator", "forge", "web", "mcp", "agent"],
    "untrusted_sources": ["forge", "web", "mcp"],
    "tainting_tool_prefixes": ["web_", "browser_", "mcp_", "fetch_", "firecrawl_"],
    "tainting_tools": ["web_search", "web_extract"],
    "untrusted_ttl_days": 30,
    "ledger_file": "memory/quarantine.jsonl",
}
# Tools/actions that put new text into long-term memory (deletes carry no content and stay allowed).
CONTENT_WRITE_TOOLS = frozenset({"memory_retain", "hindsight_retain", "memory_store", "memory_save", "memory_add"})
CONTENT_WRITE_ACTIONS = frozenset({"add", "retain", "store", "save", "write", "change", "correct", "update", "merge", "enrich"})
CONTAINER_TOOLS = frozenset({"memory", "hindsight", "fact_store", "fact_experience"})
CONTENT_KEYS = ("content", "text", "fact", "value", "memory")
HEADER = re.compile(r"\A\s*\[prov\s+([^\]]*)\]\s*\n?", re.IGNORECASE)
KV = re.compile(r"(\w+)=(\S+)")
# Obvious bypass paths for an agent with a terminal: the fact-store database and the operator memory tooling.
BYPASS = re.compile(r"factory_memory\.db|quarantine\.jsonl|memory_(?:quarantine|export)(?:\.py)?|\bsqlite3\b.*memory", re.IGNORECASE)

_lock = threading.Lock()
_tainted: dict[str, set[str]] = {}


_clock = lambda: dt.datetime.now(dt.timezone.utc)  # noqa: E731  (replaced by offline evals / tests)


def set_clock(clock) -> None:
    """Override the time source (offline scenario evals and tests); `None` restores the wall clock."""
    global _clock
    _clock = clock or (lambda: dt.datetime.now(dt.timezone.utc))


def _now() -> dt.datetime:
    return _clock()


def _iso(ts: dt.datetime) -> str:
    return ts.strftime("%Y-%m-%dT%H:%M:%SZ")


def _parse_iso(raw: Any) -> dt.datetime | None:
    try:
        return dt.datetime.fromisoformat(str(raw).replace("Z", "+00:00"))
    except ValueError:
        return None


def load_policy(factory_dir: str | Path | None = None) -> dict[str, Any]:
    """Policy from `config/memory-policy.yaml`; a missing or broken file falls back to the strict defaults."""
    base = Path(factory_dir) if factory_dir else Path(os.environ.get(
        "AITOWN_FACTORY_DIR", os.environ.get("RISEON_GOVERNANCE_REPO", str(Path(__file__).resolve().parent.parent))))
    policy = dict(DEFAULT_POLICY)
    try:
        data = _yaml_safe_load((base / "config" / "memory-policy.yaml").read_text(encoding="utf-8"))
        if isinstance(data, dict) and data.get("version") == 1:
            policy.update({k: v for k, v in data.items() if k in DEFAULT_POLICY})
    except Exception:
        pass
    return policy


def ledger_path(policy: dict[str, Any], hermes_root: str | Path | None = None) -> Path:
    override = os.environ.get("AITOWN_MEMORY_LEDGER", "").strip()
    if override:
        return Path(override)
    return Path(hermes_root or resolve_hermes_root()) / str(policy["ledger_file"])


# ----------------------------------------------------------------------------------------------- taint

def is_tainting(tool_name: str, policy: dict[str, Any]) -> bool:
    return tool_name in policy["tainting_tools"] or any(tool_name.startswith(p) for p in policy["tainting_tool_prefixes"])


def observe(tool_name: str, session_key: str | None, policy: dict[str, Any] | None = None) -> None:
    """Record that a session has ingested untrusted content (call for every tool call)."""
    pol = policy or load_policy()
    if is_tainting(tool_name, pol):
        with _lock:
            _tainted.setdefault(session_key or "default", set()).add(tool_name)


def taint_of(session_key: str | None) -> list[str]:
    with _lock:
        return sorted(_tainted.get(session_key or "default", ()))


def reset_taint() -> None:
    with _lock:
        _tainted.clear()


# ---------------------------------------------------------------------------------------------- ledger

def read_ledger(path: Path) -> list[dict[str, Any]]:
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except OSError:
        return []
    out: dict[str, dict[str, Any]] = {}
    for line in lines:
        try:
            rec = json.loads(line)
        except ValueError:
            continue
        if isinstance(rec, dict) and rec.get("id"):
            out[str(rec["id"])] = {**out.get(str(rec["id"]), {}), **rec}  # later lines update earlier ones
    return list(out.values())


def _append(path: Path, rec: dict[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("a", encoding="utf-8") as fh:
        fh.write(json.dumps(rec, sort_keys=True) + "\n")


def _sha(text: str) -> str:
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


def expire(path: Path, now: dt.datetime | None = None) -> list[str]:
    """Mark overdue quarantined entries expired and drop their content; return ids of promoted entries now overdue."""
    now = now or _now()
    overdue_promoted: list[str] = []
    for rec in read_ledger(path):
        exp = _parse_iso(rec.get("expires_at"))
        if exp is None or exp > now:
            continue
        if rec.get("status") == "quarantined":
            _append(path, {"id": rec["id"], "status": "expired", "content": "", "expired_at": _iso(now)})
        elif rec.get("status") == "promoted":
            overdue_promoted.append(str(rec["id"]))
    return overdue_promoted


def list_entries(path: Path, status: str | None = None) -> list[dict[str, Any]]:
    return [r for r in read_ledger(path) if status in (None, r.get("status"))]


def promote(path: Path, entry_id: str, *, now: dt.datetime | None = None, by: str = "operator") -> dict[str, Any]:
    """Operator action: allow a quarantined, unexpired entry to be written to the fact store."""
    now = now or _now()
    expire(path, now)
    rec = next((r for r in read_ledger(path) if r.get("id") == entry_id), None)
    if rec is None:
        raise KeyError(f"unknown quarantine entry {entry_id!r}")
    if rec.get("status") != "quarantined":
        raise ValueError(f"entry {entry_id} is {rec.get('status')}, only quarantined entries can be promoted")
    update = {"id": entry_id, "status": "promoted", "promoted_at": _iso(now), "promoted_by": by}
    _append(path, update)
    return {**rec, **update}


def reject(path: Path, entry_id: str, *, now: dt.datetime | None = None) -> None:
    _append(path, {"id": entry_id, "status": "rejected", "content": "", "rejected_at": _iso(now or _now())})


# --------------------------------------------------------------------------------------------- the hook

def parse_header(text: str) -> tuple[dict[str, str], str]:
    m = HEADER.match(text or "")
    if not m:
        return {}, text or ""
    return {k.lower(): v for k, v in KV.findall(m.group(1))}, text[m.end():]


def _format_header(fields: dict[str, str]) -> str:
    return "[prov " + " ".join(f"{k}={v}" for k, v in fields.items()) + "]\n"


def is_content_write(tool_name: str, args: dict[str, Any]) -> bool:
    if tool_name in CONTENT_WRITE_TOOLS:
        return True
    act = str(args.get("action") or args.get("op") or args.get("mode") or "").strip().lower()
    return tool_name in CONTAINER_TOOLS and act in CONTENT_WRITE_ACTIONS


def _block(msg: str) -> dict[str, Any]:
    return {"action": "block", "message": "riseon-governance: memory policy — " + msg}


def check_terminal_bypass(command: str, profile: str | None, policy: dict[str, Any] | None = None) -> dict | None:
    pol = policy or load_policy()
    if pol.get("enabled", True) and BYPASS.search(command or ""):
        return _block("direct access to the memory database, quarantine ledger or promotion tool from the terminal is "
                      "not allowed; write through the fact_store tool with a provenance header and ask the operator to promote.")
    return None


def check_memory_write(tool_name: str, args: dict[str, Any], *, profile: str | None, session_key: str | None = None,
                       policy: dict[str, Any] | None = None, ledger: Path | None = None,
                       now: dt.datetime | None = None) -> dict | None:
    """Directive for a memory write (block / modify) or None when the call is not a memory content write."""
    pol = policy or load_policy()
    if not pol.get("enabled", True) or not is_content_write(tool_name, args):
        return None
    now = now or _now()
    key = next((k for k in CONTENT_KEYS if isinstance(args.get(k), str) and args[k].strip()), None)
    if key is None:
        return _block("memory write without content; nothing to record.")
    fields, body = parse_header(args[key])
    source = fields.get("source", "").lower()
    if source not in pol["sources"]:
        return _block(f"every memory write must start with a provenance header "
                      f"'[prov source=<{'|'.join(pol['sources'])}> card=<card id>]' (got source={source or 'none'}).")
    if not body.strip():
        return _block("memory write has a provenance header but no content.")
    ledger = ledger or ledger_path(pol)
    ttl = dt.timedelta(days=int(pol["untrusted_ttl_days"]))
    taint = taint_of(session_key)
    untrusted = source in pol["untrusted_sources"]
    qid = fields.get("quarantine")
    if qid:
        expire(ledger, now)
        rec = next((r for r in read_ledger(ledger) if r.get("id") == qid), None)
        if rec is None or rec.get("status") != "promoted":
            return _block(f"quarantine entry {qid} is not promoted by the operator (status: {(rec or {}).get('status', 'unknown')}).")
        if rec.get("content_sha256") != _sha(body.strip()):
            return _block(f"content differs from the quarantined entry {qid}; only the exact promoted content may be written.")
        stamped = {"source": rec["source"], "card": rec.get("card", "none"), "profile": profile or "unknown",
                   "ts": _iso(now), "quarantine": qid, "promoted": "operator", "exp": str(rec.get("expires_at") or "none")}
        return {"action": "modify", "args": {**args, key: _format_header(stamped) + body.strip()}}
    if untrusted or taint:
        eid = "q_" + _sha(f"{now.isoformat()}|{source}|{body}")[:12]
        _append(ledger, {
            "id": eid, "status": "quarantined", "source": source, "card": fields.get("card", "none"),
            "profile": profile or "unknown", "ts": _iso(now), "expires_at": _iso(now + ttl),
            "reason": "untrusted source" if untrusted else "session ingested untrusted content",
            "tainted_by": taint, "tool": tool_name, "content": body.strip(), "content_sha256": _sha(body.strip()),
        })
        return _block(f"write quarantined as {eid} (source={source}{', session tainted by ' + ','.join(taint) if taint else ''}). "
                      "It is not stored in the fact store or recalled until the operator promotes it; do not retry or rephrase it.")
    stamped = {"source": source, "card": fields.get("card", "none"), "profile": profile or "unknown", "ts": _iso(now)}
    return {"action": "modify", "args": {**args, key: _format_header(stamped) + body.strip()}}
