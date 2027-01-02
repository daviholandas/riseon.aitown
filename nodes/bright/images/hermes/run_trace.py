"""Build, redact, bound, and persist per-run execution traces for Hermes runs.

Sources are read in order of structure:
  1. ``<profile_home>/state.db`` opened read-only and tolerant of a live WAL
     (``messages`` and ``session_model_usage`` if present).
  2. ``<profile_home>/logs/{agent.log,errors.log,gateway-stdio.log}`` for facts
     Hermes does not persist in SQLite: per-call latencies, provider/fallback
     switches and their reasons, tool error durations, and abnormal turn ends.

Every string is redacted BEFORE truncation and BEFORE anything is written to
disk, so a secret split across a truncation boundary can never leak partially.
No function in this module raises on corrupt, missing, or slow inputs.
"""

from __future__ import annotations

import json
import os
import re
import sqlite3
import tempfile
import time
import urllib.parse
from datetime import datetime, timezone
from pathlib import Path

MAX_STEPS = 500
KEEP_HEAD_STEPS = 100
KEEP_TAIL_STEPS = 400
MAX_COMMAND_BYTES = 8 * 1024
MAX_OUTPUT_BYTES = 16 * 1024
MAX_RUN_BYTES = 2 * 1024 * 1024
MAX_STDERR_BYTES = 16 * 1024
MAX_LOG_READ_BYTES = 4 * 1024 * 1024
MAX_BUILD_SECONDS = 1.5
RETENTION_MAX_AGE_SECONDS = 30 * 86400
RETENTION_MAX_TOTAL_BYTES = 200 * 1024 * 1024
# Per-run event log of the sandbox plugin (factory/sandbox/__init__.py): one JSON object per line telling how the
# run's sandbox ended, under <profile_home>/logs/.
SANDBOX_LOG = "aitown-sandbox.log"

TRACE_RUN_ID = re.compile(r"[a-z0-9][a-z0-9_-]{0,63}")
REDACTED = "[REDACTED]"
MIDDLE_CUT = "\n[... truncated ...]\n"

# ---------------------------------------------------------------------------
# Redaction (single place; applied BEFORE truncation and disk writes)
# ---------------------------------------------------------------------------

_PEM_RE = re.compile(
    r"-----BEGIN [A-Z0-9 ]*(?:PRIVATE KEY|CERTIFICATE|RSA|EC|OPENSSH)-----[\s\S]*?"
    r"(?:-----END [A-Z0-9 ]*(?:PRIVATE KEY|CERTIFICATE|RSA|EC|OPENSSH)-----|$)"
)
_URL_CREDS_RE = re.compile(
    r"([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)[^@\s/]+(@)"
)
_AUTH_HEADER_RE = re.compile(
    r"""(?i)((?:proxy-)?authorization["']?\s*[:=]\s*["']?(?:bearer|basic|token|digest)\s+)(?!\[REDACTED\])[^\s"',;}\]]+"""
)
_BEARER_RE = re.compile(
    r"(?i)\b(bearer\s+)(?!\[REDACTED\])[A-Za-z0-9._~+/=-]{16,}"
)
_ENV_KV_RE = re.compile(
    r"""(?i)(?<![A-Za-z0-9])([A-Za-z0-9_-]*(?:_|-|\b)(?:key|token|secret|password|passwd)["']?\s*[:=]\s*)(?!["']?\[REDACTED\])(?:"[^"\n]*"|'[^'\n]*'|[^\s"',;}\]()]+)"""
)
_JSON_KV_RE = re.compile(
    r"""(?i)("(?:[A-Za-z0-9_-]*(?:api_?key|auth_?token|access_?token|refresh_?token|client_?secret|private_?key|secret|password|passwd|token|x-api-key|x-auth-token))"\s*:\s*)"(?:\\.|[^"\\])*\""""
)
_JWT_RE = re.compile(
    r"\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*"
)
_KNOWN_TOKEN_RE = re.compile(
    r"\b(?:"
    r"sk-ant-[A-Za-z0-9_-]{12,}"
    r"|sk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_-]{16,}"
    r"|gh[pousr]_[A-Za-z0-9]{20,}"
    r"|github_pat_[A-Za-z0-9_]{20,}"
    r"|AKIA[0-9A-Z]{16}"
    r"|xox[baprs]-[A-Za-z0-9-]{10,}"
    r"|ya29\.[A-Za-z0-9_.-]{20,}|1//0[A-Za-z0-9_-]{30,}"
    r"|AIza[0-9A-Za-z_-]{30,}"
    r"|hf_[A-Za-z0-9]{20,}"
    r"|glpat-[A-Za-z0-9_-]{20,}"
    r"|npm_[A-Za-z0-9]{20,}"
    r"|\d{8,12}:AA[A-Za-z0-9_-]{25,}"
    r")"
)
_HEADER_KEY_RE = re.compile(
    r"""(?i)(x-(?:api-key|auth-token|access-token|anthropic-api-key)\s*[:=]\s*["']?)(?!["']?\[REDACTED\])[^\s"',;}\]()]+"""
)


def redact_text(text: str) -> str:
    """Redact credentials, tokens, headers, JWTs, PEM blocks, URL passwords,
    and KEY/TOKEN/SECRET/PASSWORD assignments from text.

    Always call this BEFORE truncating so secrets straddling a cut point are
    removed in full.
    """
    if not text:
        return ""
    out = _PEM_RE.sub(REDACTED, text)
    out = _URL_CREDS_RE.sub(r"\1" + REDACTED + r"\2", out)
    out = _JSON_KV_RE.sub(r'\1"' + REDACTED + '"', out)
    out = _AUTH_HEADER_RE.sub(r"\1" + REDACTED, out)
    out = _HEADER_KEY_RE.sub(r"\1" + REDACTED, out)
    out = _BEARER_RE.sub(r"\1" + REDACTED, out)
    out = _ENV_KV_RE.sub(r"\1" + REDACTED, out)
    out = _JWT_RE.sub(REDACTED, out)
    out = _KNOWN_TOKEN_RE.sub(REDACTED, out)
    return out


# ---------------------------------------------------------------------------
# UTF-8 middle truncation and redaction-first sanitization
# ---------------------------------------------------------------------------

def _truncate_utf8_prefix(data: bytes, limit: int) -> bytes:
    if len(data) <= limit:
        return data
    end = limit
    while end > 0 and (data[end] & 0xC0) == 0x80:
        end -= 1
    return data[:end]


def _truncate_utf8_suffix(data: bytes, limit: int) -> bytes:
    if len(data) <= limit:
        return data
    start = len(data) - limit
    while start < len(data) and (data[start] & 0xC0) == 0x80:
        start += 1
    return data[start:]


def truncate_middle_utf8(text: str, max_bytes: int) -> tuple[str, bool]:
    """Truncate UTF-8 text in the middle, keeping head and tail, without
    splitting multi-byte code points."""
    raw = text.encode("utf-8", errors="replace")
    if len(raw) <= max_bytes:
        return text, False
    marker = MIDDLE_CUT.encode("utf-8")
    if max_bytes <= len(marker) + 2:
        return _truncate_utf8_prefix(raw, max_bytes).decode("utf-8", errors="replace"), True
    budget = max_bytes - len(marker)
    head_budget = budget // 2
    tail_budget = budget - head_budget
    head = _truncate_utf8_prefix(raw, head_budget)
    tail = _truncate_utf8_suffix(raw, tail_budget)
    return (head + marker + tail).decode("utf-8", errors="replace"), True


def sanitize_field(text: str, max_bytes: int) -> tuple[str, bool]:
    """Redact first, then middle-truncate to ``max_bytes`` UTF-8 bytes."""
    if not text:
        return "", False
    return truncate_middle_utf8(redact_text(str(text)), max_bytes)


def sanitize_stderr(raw: bytes, max_bytes: int = MAX_STDERR_BYTES) -> str:
    """Redact captured stderr bytes and bound them to ``max_bytes`` UTF-8 bytes,
    keeping the beginning (diagnostic header) intact when no truncation margin
    is exceeded."""
    if not raw:
        return ""
    text = redact_text(raw.decode("utf-8", errors="replace"))
    encoded = text.encode("utf-8", errors="replace")
    if len(encoded) <= max_bytes:
        return text
    return _truncate_utf8_prefix(encoded, max_bytes).decode("utf-8", errors="replace")


# ---------------------------------------------------------------------------
# Time helpers
# ---------------------------------------------------------------------------

def _to_rfc3339(value) -> tuple[float, str]:
    """Convert unix epoch, ISO string, or log timestamp into (epoch, RFC3339 UTC)."""
    if isinstance(value, (int, float)) and not isinstance(value, bool) and value > 0:
        epoch = float(value)
        dt = datetime.fromtimestamp(epoch, tz=timezone.utc)
        return epoch, dt.strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"
    if isinstance(value, str) and value.strip():
        raw = value.strip().replace(",", ".")
        if raw.endswith("Z"):
            raw = raw[:-1] + "+00:00"
        if " " in raw and "T" not in raw:
            raw = raw.replace(" ", "T", 1)
        try:
            dt = datetime.fromisoformat(raw)
            if dt.tzinfo is None:
                dt = dt.replace(tzinfo=timezone.utc)
            else:
                dt = dt.astimezone(timezone.utc)
            return dt.timestamp(), dt.strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"
        except ValueError:
            pass
    now = time.time()
    dt = datetime.fromtimestamp(now, tz=timezone.utc)
    return now, dt.strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"


def _int_or_none(value) -> int | None:
    if isinstance(value, bool):
        return None
    if isinstance(value, int):
        return value
    if isinstance(value, float) and value.is_integer():
        return int(value)
    if isinstance(value, str) and re.fullmatch(r"-?\d+", value.strip()):
        return int(value.strip())
    return None


def _nonneg_int(value) -> int | None:
    parsed = _int_or_none(value)
    if parsed is not None and parsed >= 0:
        return parsed
    return None


def _tool_title(tool_name: str) -> str:
    labels = {
        "terminal": "Comando no terminal",
        "bash": "Comando no terminal",
        "shell": "Comando no terminal",
        "read_file": "Leitura de arquivo",
        "write_file": "Escrita de arquivo",
        "patch": "Edição de arquivo",
        "search_files": "Busca de arquivos",
        "memory": "Memória",
    }
    if tool_name in labels:
        return labels[tool_name]
    clean = re.sub(r"[^A-Za-z0-9._:-]+", " ", tool_name or "").strip()[:40]
    return f"Ferramenta: {clean}" if clean else "Ferramenta"


def _extract_command(tool_name: str, args) -> str:
    if isinstance(args, str):
        stripped = args.strip()
        if stripped.startswith("{"):
            try:
                args = json.loads(stripped)
            except ValueError:
                return stripped
        else:
            return stripped
    if not isinstance(args, dict):
        return ""
    if tool_name in {"terminal", "bash", "shell"}:
        for key in ("command", "cmd"):
            if isinstance(args.get(key), str):
                return args[key]
    if tool_name in {"read_file", "write_file", "patch", "search_files"}:
        for key in ("path", "file_path", "target", "pattern", "query"):
            if isinstance(args.get(key), str):
                return args[key]
    for key in ("command", "cmd", "path", "file_path"):
        if isinstance(args.get(key), str):
            return args[key]
    try:
        return json.dumps(args, ensure_ascii=False, separators=(",", ":"))
    except (TypeError, ValueError):
        return str(args)


def _parse_tool_result(content) -> tuple[str, int | None, int | None, bool]:
    """Return (output_text, exit_code_or_none, duration_ms_or_none, failed)."""
    if content is None:
        return "", None, None, False
    if not isinstance(content, str):
        try:
            content = json.dumps(content, ensure_ascii=False)
        except (TypeError, ValueError):
            content = str(content)
    stripped = content.strip()
    exit_code = None
    duration_ms = None
    failed = False
    output_text = content
    if stripped.startswith("{"):
        try:
            payload = json.loads(stripped)
        except ValueError:
            payload = None
        if isinstance(payload, dict):
            for key in ("exit_code", "returncode"):
                if key in payload:
                    exit_code = _int_or_none(payload[key])
                    break
            if "duration_ms" in payload:
                duration_ms = _nonneg_int(payload["duration_ms"])
            elif isinstance(payload.get("duration"), (int, float)) and not isinstance(payload.get("duration"), bool):
                duration_ms = max(0, int(round(payload["duration"] * 1000)))
            if "output" in payload and isinstance(payload["output"], str):
                out = payload["output"]
                stderr = payload.get("stderr")
                if isinstance(stderr, str) and stderr:
                    output_text = out + ("\n" if out else "") + stderr
                else:
                    output_text = out
            elif "error" in payload and isinstance(payload["error"], str):
                output_text = payload["error"]
            elif "content" in payload and isinstance(payload["content"], str):
                output_text = payload["content"]
            if exit_code is not None and exit_code != 0:
                failed = True
            elif payload.get("error") or payload.get("status") in {"error", "failed"}:
                failed = True
            elif payload.get("ok") is False or payload.get("success") is False:
                failed = True
    return output_text, exit_code, duration_ms, failed


def _make_step(
    *,
    epoch: float,
    at: str,
    priority: int,
    order: int,
    kind: str,
    status: str,
    title: str,
    provider: str = "",
    model: str = "",
    tool: str = "",
    command: str = "",
    output: str = "",
    exit_code: int | None = None,
    duration_ms: int | None = None,
    input_tokens: int | None = None,
    output_tokens: int | None = None,
    call_id: str = "",
    truncated: bool = False,
    from_provider: str = "",
    reason_class: str = "",
) -> dict:
    cmd_clean, cmd_cut = sanitize_field(command, MAX_COMMAND_BYTES)
    out_clean, out_cut = sanitize_field(output, MAX_OUTPUT_BYTES)
    is_truncated = truncated or cmd_cut or out_cut
    step = {
        "at": at,
        "kind": kind,
        "status": status,
        "title": title,
    }
    if provider:
        step["provider"] = provider
    if from_provider:
        step["from_provider"] = from_provider
    if reason_class:
        step["reason_class"] = reason_class
    if model:
        step["model"] = model
    if tool:
        step["tool"] = tool
    if cmd_clean:
        step["command"] = cmd_clean
    if out_clean:
        step["output"] = out_clean
    if exit_code is not None:
        step["exit_code"] = exit_code
    if duration_ms is not None and duration_ms >= 0:
        step["duration_ms"] = duration_ms
    if input_tokens is not None and input_tokens >= 0:
        step["input_tokens"] = input_tokens
    if output_tokens is not None and output_tokens >= 0:
        step["output_tokens"] = output_tokens
    if is_truncated:
        step["truncated"] = True
    return {
        "_epoch": epoch,
        "_priority": priority,
        "_order": order,
        "_call_id": call_id,
        "step": step,
    }


_REASON_CLASS_LABELS = {
    "quota": "cota ou limite de uso",
    "login": "erro de autenticação",
    "unknown_model": "modelo não encontrado",
    "unavailable": "provedor indisponível",
}


def _classify_reason_class(text: str) -> str:
    low = (text or "").lower()
    if any(tok in low for tok in ("billing", "credit", "quota", "rate_limit", "rate limit", "429", "too many requests")):
        return "quota"
    if any(tok in low for tok in ("auth", "401", "403", "unauthorized", "forbidden", "credential", "login")):
        return "login"
    if any(tok in low for tok in ("model_not_found", "unknown model", "entitlement", "404")):
        return "unknown_model"
    if any(tok in low for tok in ("overload", "503", "529", "502", "504", "500", "server_error", "timeout", "unreachable", "connection")):
        return "unavailable"
    return ""


def _classify_reason(text: str) -> str:
    return _REASON_CLASS_LABELS.get(_classify_reason_class(text), "")


# ---------------------------------------------------------------------------
# SQLite reader (read-only, WAL-tolerant, schema-adaptive)
# ---------------------------------------------------------------------------

def _table_columns(conn: sqlite3.Connection, table: str) -> list[str]:
    try:
        rows = conn.execute(f"PRAGMA table_info({table})").fetchall()
    except sqlite3.Error:
        return []
    return [row[1] for row in rows if len(row) > 1]


def _pick(row: dict, *names: str):
    for name in names:
        if name in row and row[name] is not None:
            return row[name]
    return None


def _read_state_db(db_path: Path, deadline: float, order_counter: list[int]) -> tuple[list[dict], tuple[bool, list[dict]]]:
    """Read structured steps from state.db. Returns (records, (had_data, usage_rows))."""
    if not db_path.is_file() or time.monotonic() >= deadline:
        return [], (False, [])
    records: list[dict] = []
    had_data = False
    conn = None
    try:
        uri = "file:" + urllib.parse.quote(str(db_path)) + "?mode=ro"
        conn = sqlite3.connect(uri, uri=True, timeout=0.5)
        conn.row_factory = sqlite3.Row
        conn.execute("PRAGMA query_only = ON")
        conn.execute("PRAGMA busy_timeout = 500")
        tables = {
            row[0]
            for row in conn.execute("SELECT name FROM sqlite_master WHERE type='table'").fetchall()
        }
        if not tables:
            return [], (False, [])
        pending_by_id: dict[str, dict] = {}
        pending_by_name: dict[str, list[dict]] = {}

        if "messages" in tables and time.monotonic() < deadline:
            cols = _table_columns(conn, "messages")
            order_col = "timestamp ASC, id ASC" if {"timestamp", "id"} <= set(cols) else (
                "id ASC" if "id" in cols else "rowid ASC"
            )
            want = [c for c in (
                "id", "session_id", "role", "content", "tool_calls",
                "tool_call_id", "tool_name", "timestamp", "finish_reason",
                "provider", "model",
            ) if c in cols]
            if want:
                query = f"SELECT {', '.join(want)} FROM messages ORDER BY {order_col} LIMIT 2000"
                for row in conn.execute(query):
                    if time.monotonic() >= deadline:
                        break
                    had_data = True
                    data = dict(row)
                    role = str(_pick(data, "role") or "").lower()
                    epoch, at = _to_rfc3339(_pick(data, "timestamp"))
                    provider = str(_pick(data, "provider") or "")
                    model = str(_pick(data, "model") or "")
                    if role == "assistant":
                        content = _pick(data, "content")
                        text_content = ""
                        if isinstance(content, str) and content.strip():
                            text_content = content
                        elif isinstance(content, list):
                            parts = []
                            for item in content:
                                if isinstance(item, dict) and isinstance(item.get("text"), str):
                                    parts.append(item["text"])
                            text_content = "\n".join(parts)
                        raw_calls = _pick(data, "tool_calls")
                        calls = []
                        if isinstance(raw_calls, str) and raw_calls.strip():
                            try:
                                parsed = json.loads(raw_calls)
                                if isinstance(parsed, list):
                                    calls = parsed
                            except ValueError:
                                calls = []
                        elif isinstance(raw_calls, list):
                            calls = raw_calls
                        if text_content.strip():
                            title = "Texto do agente" if calls else "Resposta do agente"
                            order_counter[0] += 1
                            records.append(_make_step(
                                epoch=epoch, at=at, priority=20, order=order_counter[0],
                                kind="message", status="ok", title=title,
                                provider=provider, model=model, output=text_content,
                            ))
                        for call in calls:
                            if not isinstance(call, dict):
                                continue
                            fn = call.get("function") if isinstance(call.get("function"), dict) else call
                            name = str(fn.get("name") or call.get("name") or "")
                            args = fn.get("arguments") if "arguments" in fn else call.get("arguments")
                            cmd = _extract_command(name, args)
                            cid = str(call.get("id") or "")
                            entry = {
                                "tool": name,
                                "command": cmd,
                                "epoch": epoch,
                                "at": at,
                                "call_id": cid,
                                "provider": provider,
                                "model": model,
                            }
                            if cid:
                                pending_by_id[cid] = entry
                            pending_by_name.setdefault(name, []).append(entry)
                    elif role == "tool":
                        tool_name = str(_pick(data, "tool_name") or "")
                        cid = str(_pick(data, "tool_call_id") or "")
                        matched = None
                        if cid and cid in pending_by_id:
                            matched = pending_by_id.pop(cid)
                            queue = pending_by_name.get(matched["tool"])
                            if queue:
                                pending_by_name[matched["tool"]] = [q for q in queue if q is not matched]
                        elif tool_name and pending_by_name.get(tool_name):
                            matched = pending_by_name[tool_name].pop(0)
                            if matched["call_id"]:
                                pending_by_id.pop(matched["call_id"], None)
                        if matched and not tool_name:
                            tool_name = matched["tool"]
                        output_text, exit_code, duration_ms, failed = _parse_tool_result(_pick(data, "content"))
                        command = matched["command"] if matched else ""
                        duration_estimated = False
                        if duration_ms is None and matched and epoch >= matched["epoch"]:
                            diff_ms = int(round((epoch - matched["epoch"]) * 1000))
                            if 0 < diff_ms <= 3600 * 1000:
                                duration_ms = diff_ms
                                duration_estimated = True
                        order_counter[0] += 1
                        rec = _make_step(
                            epoch=epoch, at=at, priority=30, order=order_counter[0],
                            kind="tool",
                            status="failed" if failed else "ok",
                            title=_tool_title(tool_name),
                            tool=tool_name,
                            command=command,
                            output=output_text,
                            exit_code=exit_code,
                            duration_ms=duration_ms,
                            call_id=cid or (matched["call_id"] if matched else ""),
                        )
                        rec["_duration_estimated"] = duration_estimated
                        records.append(rec)

            # Unmatched tool calls remain visible as running (live run).
            seen_pending = set()
            for entry in list(pending_by_id.values()) + [
                item for items in pending_by_name.values() for item in items
            ]:
                marker = id(entry)
                if marker in seen_pending:
                    continue
                seen_pending.add(marker)
                order_counter[0] += 1
                rec = _make_step(
                    epoch=entry["epoch"], at=entry["at"], priority=30, order=order_counter[0],
                    kind="tool", status="running", title=_tool_title(entry["tool"]),
                    tool=entry["tool"], command=entry["command"],
                    call_id=entry["call_id"],
                )
                records.append(rec)

        usage_rows = []
        if "session_model_usage" in tables and time.monotonic() < deadline:
            cols = _table_columns(conn, "session_model_usage")
            if cols:
                query = "SELECT * FROM session_model_usage LIMIT 200"
                for row in conn.execute(query):
                    had_data = True
                    usage_rows.append(dict(row))
        return records, (had_data, usage_rows)
    except (sqlite3.Error, OSError, ValueError):
        return records, (had_data, [])
    finally:
        if conn is not None:
            try:
                conn.close()
            except sqlite3.Error:
                pass


# ---------------------------------------------------------------------------
# Log parser (only for facts not persisted in state.db)
# ---------------------------------------------------------------------------

_LOG_LINE_RE = re.compile(
    r"^(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:[.,]\d{1,6})?)\s+"
    r"(INFO|WARNING|ERROR|CRITICAL|DEBUG)(?:\s+\[[^\]]+\])?\s+"
    r"([^:]+):\s+(.*)$"
)
_API_CALL_RE = re.compile(
    r"API call #(\d+):\s*model=(\S+)\s+provider=(\S+)\s+in=(\d+|\?)\s+out=(\d+|\?)"
    r"(?:\s+total=(?:\d+|\?))?(?:\s+latency=([0-9.]+)s)?"
)
_API_FAILED_RE = re.compile(
    r"API call failed \(([^)]*)\)\s*error_type=(\S+)\s*(.*?)(?:\s+summary=(.*))?$"
)
_KV_PAIR_RE = re.compile(r"\b(provider|model)=([^\s,]+)")
_FALLBACK_ACTIVATED_RE = re.compile(
    r"Fallback activated:\s*(.+?)\s*(?:→|->)\s*(\S+)\s*\((\S+)\)"
)
_BILLING_FALLBACK_RE = re.compile(
    r"Profile\s+\S+:\s*(.+?)\s+via\s+(\S+)\s+refused for ([^—]+?)\s*[—-]+\s*using fallback\s+(\S+)\s+via\s+(\S+)"
)
_MODEL_FALLBACK_NOTICE_RE = re.compile(
    r"Model fallback:\s*(.+?)\s+via\s+(\S+)\s+could not respond\s*\(([^)]+)\);\s*using\s+(\S+)\s+via\s+(\S+)"
)
_NOUS_RL_RE = re.compile(
    r"Nous rate limit recorded \(resets in ([^)]+)\)\s*[—-]+\s*switched to fallback"
)
_FALLBACK_FAILED_RE = re.compile(r"Fallback to (\S+) failed:\s*(.+)")
_FALLBACK_SKIP_RE = re.compile(r"Fallback skip:\s*([^/\s]+)/(\S+)\s+(.+)")
_FALLBACK_ACTIVATE_ERR_RE = re.compile(r"Failed to activate fallback (\S+):\s*(.+)")
_TOOL_ERROR_RE = re.compile(r"Tool (\S+) returned error \(([0-9.]+)s\):\s*(.+)")
_TOOL_FAILED_RE = re.compile(r"tool (\S+) failed \(([0-9.]+)s\):\s*(.+)")
_TOOL_COMPLETED_RE = re.compile(r"tool (\S+) completed \(([0-9.]+)s")
_TOOL_TIMEOUT_RE = re.compile(r"sequential tool (\S+) timed out after ([0-9.]+)s")
_TURN_ENDED_RE = re.compile(r"Turn ended:\s*reason=(\S+)\s+model=(\S+)")
_HTTP_STATUS_RE = re.compile(r"\b(?:HTTP\s*|status[_ ]?code\s*[:=]\s*)([45]\d{2})\b", re.IGNORECASE)


def _read_bounded_lines(path: Path, max_bytes: int = MAX_LOG_READ_BYTES) -> list[str]:
    if not path.is_file():
        return []
    try:
        size = path.stat().st_size
        with path.open("rb") as handle:
            if size > max_bytes:
                handle.seek(size - max_bytes)
                raw = handle.read(max_bytes)
                # Drop potentially partial first line.
                nl = raw.find(b"\n")
                if nl != -1:
                    raw = raw[nl + 1:]
            else:
                raw = handle.read(max_bytes)
        return raw.decode("utf-8", errors="replace").splitlines()
    except OSError:
        return []


def _format_switch_reason(raw_reason: str) -> str:
    clean = redact_text((raw_reason or "").strip())
    if not clean:
        return "Provedor anterior falhou."
    category = _classify_reason(clean)
    status_match = _HTTP_STATUS_RE.search(clean)
    prefix_parts = []
    if category:
        prefix_parts.append(category)
    if status_match:
        prefix_parts.append(f"HTTP {status_match.group(1)}")
    if prefix_parts and not any(part.lower() in clean.lower() for part in prefix_parts):
        return f"{', '.join(prefix_parts)}: {clean}"
    return clean


def _parse_logs(logs_dir: Path, deadline: float, order_counter: list[int]) -> tuple[list[dict], bool, int]:
    """Parse agent.log, errors.log, and gateway-stdio.log.

    Returns (records, had_log_data, model_calls_seen).
    """
    records: list[dict] = []
    had_data = False
    model_calls_seen = 0
    if not logs_dir.is_dir():
        return records, False, 0

    last_api_error: dict[str, str] = {}
    last_failed_route: tuple[str, str] = ("", "")
    last_model_route: tuple[str, str] | None = None
    recent_switches: list[dict] = []

    def add_switch(epoch: float, at: str, old_provider: str, old_model: str,
                   new_provider: str, new_model: str, reason: str,
                   status: str = "info", title: str = "Troca de provedor"):
        formatted = _format_switch_reason(reason)
        reason_class = _classify_reason_class(reason) if status != "failed" else ""
        if old_provider or old_model:
            header = f"{old_provider or '?'}/{old_model or '?'} -> {new_provider or '?'}/{new_model or '?'}"
            output = f"{header}: {formatted}"
        else:
            output = formatted
        # Deduplicate repeated lines emitted for the exact same switch within 5s.
        for existing in reversed(recent_switches):
            step = existing["step"]
            if (
                step.get("provider", "") == new_provider
                and step.get("model", "") == new_model
                and step.get("title") == title
                and abs(existing["_epoch"] - epoch) <= 5.0
            ):
                if len(output) > len(step.get("output", "")):
                    out_clean, out_cut = sanitize_field(output, MAX_OUTPUT_BYTES)
                    step["output"] = out_clean
                    if out_cut:
                        step["truncated"] = True
                if old_provider and not step.get("from_provider"):
                    step["from_provider"] = old_provider
                if reason_class and not step.get("reason_class"):
                    step["reason_class"] = reason_class
                return
        order_counter[0] += 1
        rec = _make_step(
            epoch=epoch, at=at, priority=15, order=order_counter[0],
            kind="provider_switch", status=status, title=title,
            provider=new_provider, model=new_model, output=output,
            from_provider=old_provider, reason_class=reason_class,
        )
        records.append(rec)
        recent_switches.append(rec)

    def handle_message(epoch: float, at: str, logger_name: str, msg: str):
        nonlocal model_calls_seen, last_model_route, last_failed_route
        m = _API_CALL_RE.search(msg)
        if m:
            model_calls_seen += 1
            model = m.group(2)
            provider = m.group(3)
            inp = _nonneg_int(m.group(4))
            out = _nonneg_int(m.group(5))
            dur_ms = int(round(float(m.group(6)) * 1000)) if m.group(6) else None
            if last_model_route and last_model_route != (provider, model):
                old_p, old_m = last_model_route
                # Only synthesize if no explicit switch was logged near this call.
                has_explicit = any(
                    r["step"].get("provider", "") == provider
                    and r["step"].get("model", "") == model
                    and r["step"].get("title") == "Troca de provedor"
                    and epoch - r["_epoch"] <= 120.0
                    and r["_epoch"] <= epoch + 2.0
                    for r in recent_switches
                )
                if not has_explicit:
                    reason = last_api_error.get(old_p) or last_api_error.get("*") or "Provedor alterado entre chamadas."
                    add_switch(epoch, at, old_p, old_m, provider, model, reason)
            last_model_route = (provider, model)
            order_counter[0] += 1
            records.append(_make_step(
                epoch=epoch, at=at, priority=10, order=order_counter[0],
                kind="model", status="ok", title="Chamada ao modelo",
                provider=provider, model=model,
                input_tokens=inp, output_tokens=out, duration_ms=dur_ms,
            ))
            return

        m = _API_FAILED_RE.search(msg)
        if m:
            attempt_info, error_type, kv_text, summary = m.groups()
            kv = dict(_KV_PAIR_RE.findall(kv_text or ""))
            provider = kv.get("provider", "")
            model = kv.get("model", "")
            detail = f"{error_type} ({attempt_info})"
            if summary:
                detail = f"{detail}: {summary.strip()}"
            if provider:
                last_api_error[provider] = detail
            last_api_error["*"] = detail
            last_failed_route = (provider, model)
            order_counter[0] += 1
            records.append(_make_step(
                epoch=epoch, at=at, priority=12, order=order_counter[0],
                kind="error", status="failed", title="Falha na chamada ao modelo",
                provider=provider, model=model, output=detail,
            ))
            return

        m = _BILLING_FALLBACK_RE.search(msg)
        if m:
            old_m, old_p, why, new_m, new_p = (part.strip().rstrip(".,;:") for part in m.groups())
            err = last_api_error.get(old_p) or last_api_error.get("*") or ""
            reason = f"{why}" + (f" ({err})" if err else "")
            add_switch(epoch, at, old_p, old_m, new_p, new_m, reason)
            last_model_route = (new_p, new_m)
            return

        m = _MODEL_FALLBACK_NOTICE_RE.search(msg)
        if m:
            old_m, old_p, why, new_m, new_p = (part.strip().rstrip(".,;:") for part in m.groups())
            add_switch(epoch, at, old_p, old_m, new_p, new_m, why)
            last_model_route = (new_p, new_m)
            return

        m = _FALLBACK_ACTIVATED_RE.search(msg)
        if m:
            old_m, new_m, new_p = (part.strip().rstrip(".,;:") for part in m.groups())
            # Hermes names only the model it leaves; the provider is in the failure just before it.
            old_p = last_failed_route[0] if last_failed_route[1] == old_m else ""
            old_p = old_p or (last_model_route[0] if last_model_route else "")
            reason = last_api_error.get(old_p) or last_api_error.get("*") or "Provedor anterior indisponível."
            add_switch(epoch, at, old_p, old_m, new_p, new_m, reason)
            last_model_route = (new_p, new_m)
            return

        m = _NOUS_RL_RE.search(msg)
        if m:
            reset = m.group(1).strip()
            old_p, old_m = last_model_route or ("nous", "")
            add_switch(epoch, at, old_p, old_m, "", "", f"rate limit (renova em {reset})")
            return

        m = _FALLBACK_FAILED_RE.search(msg)
        if m:
            fb_provider, why = m.groups()
            add_switch(epoch, at, "", "", fb_provider, "", why.strip(),
                       status="failed", title="Falha ao trocar de provedor")
            return

        m = _FALLBACK_SKIP_RE.search(msg)
        if m:
            fb_provider, fb_model, why = m.groups()
            add_switch(epoch, at, "", "", fb_provider, fb_model, why.strip(),
                       status="info", title="Fallback ignorado")
            return

        m = _FALLBACK_ACTIVATE_ERR_RE.search(msg)
        if m:
            fb_model, why = m.groups()
            order_counter[0] += 1
            records.append(_make_step(
                epoch=epoch, at=at, priority=16, order=order_counter[0],
                kind="error", status="failed", title="Falha ao ativar fallback",
                model=fb_model, output=why.strip(),
            ))
            return

        m = _TOOL_ERROR_RE.search(msg)
        if m:
            tool_name, dur_s, err_text = m.groups()
            order_counter[0] += 1
            records.append(_make_step(
                epoch=epoch, at=at, priority=35, order=order_counter[0],
                kind="tool", status="failed", title=_tool_title(tool_name),
                tool=tool_name, duration_ms=int(round(float(dur_s) * 1000)),
                output=err_text.strip(),
            ))
            return

        m = _TOOL_FAILED_RE.search(msg)
        if m:
            tool_name, dur_s, err_text = m.groups()
            order_counter[0] += 1
            records.append(_make_step(
                epoch=epoch, at=at, priority=35, order=order_counter[0],
                kind="tool", status="failed", title=_tool_title(tool_name),
                tool=tool_name, duration_ms=int(round(float(dur_s) * 1000)),
                output=err_text.strip(),
            ))
            return

        m = _TOOL_TIMEOUT_RE.search(msg)
        if m:
            tool_name, dur_s = m.groups()
            order_counter[0] += 1
            records.append(_make_step(
                epoch=epoch, at=at, priority=35, order=order_counter[0],
                kind="tool", status="failed", title=_tool_title(tool_name),
                tool=tool_name, duration_ms=int(round(float(dur_s) * 1000)),
                output=f"Tempo limite excedido ({dur_s}s).",
            ))
            return

        m = _TOOL_COMPLETED_RE.search(msg)
        if m:
            tool_name, dur_s = m.groups()
            order_counter[0] += 1
            records.append(_make_step(
                epoch=epoch, at=at, priority=36, order=order_counter[0],
                kind="tool", status="ok", title=_tool_title(tool_name),
                tool=tool_name, duration_ms=int(round(float(dur_s) * 1000)),
            ))
            return

        m = _TURN_ENDED_RE.search(msg)
        if m:
            reason, model = m.groups()
            low = reason.lower()
            abnormal = any(tok in low for tok in ("error", "fail", "interrupt", "timeout", "overflow", "cancel", "limit"))
            if abnormal or "Turn ended with pending tool" in msg:
                order_counter[0] += 1
                records.append(_make_step(
                    epoch=epoch, at=at, priority=40, order=order_counter[0],
                    kind="error", status="failed", title="Turno encerrado com erro",
                    model=model, output=reason,
                ))
            return

    # Process agent.log first (richest), then errors.log and gateway-stdio.log (fallback notices).
    # Warnings are written to more than one of them.
    seen: set[tuple[str, str]] = set()
    for filename in ("agent.log", "errors.log", "gateway-stdio.log"):
        if time.monotonic() >= deadline:
            break
        lines = _read_bounded_lines(logs_dir / filename)
        if not lines:
            continue
        had_data = True
        for line in lines:
            if time.monotonic() >= deadline:
                break
            m = _LOG_LINE_RE.match(line)
            if m:
                ts, _level, logger_name, msg = m.groups()
                if (ts, msg) in seen:
                    continue
                seen.add((ts, msg))
                epoch, at = _to_rfc3339(ts)
                handle_message(epoch, at, logger_name, msg)
            elif "Model fallback:" in line:
                epoch, at = _to_rfc3339(None)
                handle_message(epoch, at, "gateway", line)

    return records, had_data, model_calls_seen


# ---------------------------------------------------------------------------
# Sandbox events (the plugin's own log: a sandbox that ran out of memory and was recreated, or ended the run)
# ---------------------------------------------------------------------------

_SANDBOX_EVENT_TITLES = {
    "out_of_memory": "Ambiente de trabalho sem memória",
    "expired": "Ambiente de trabalho expirado",
}


def _memory_limit(memory_mb) -> str:
    mb = _int_or_none(memory_mb)
    if mb is None or mb <= 0:
        return "o limite de memória"
    if mb % 1024 == 0:
        return f"o limite de {mb // 1024} GB de memória"
    return f"o limite de {mb} MB de memória"


def _sandbox_event_text(event: dict) -> str:
    """Plain pt-BR for the owner: what happened to the sandbox and what it means for the run."""
    kind = str(event.get("event") or "")
    restarts = _nonneg_int(event.get("memory_restarts")) or 0
    terminal = event.get("terminal") is True
    if kind == "out_of_memory" and not terminal:
        attempt = _nonneg_int(event.get("restart")) or restarts
        limit = _memory_limit(event.get("memory_mb"))
        return (f"O ambiente de trabalho ultrapassou {limit} e foi encerrado pelo sistema. Ele foi recriado "
                f"(tentativa {attempt} de {_nonneg_int(event.get('max_restarts')) or 2}) com os mesmos arquivos; "
                "processos em segundo plano e /tmp foram perdidos. O comando que falhou não foi repetido.")
    if kind == "out_of_memory":
        kills = restarts + 1
        limit = _memory_limit(event.get("memory_mb"))
        return (f"O ambiente de trabalho ultrapassou {limit} pela {kills}ª vez, mesmo após {restarts} recriações. "
                "A execução foi encerrada por falta de memória: use menos paralelismo nos testes e builds.")
    if kind == "expired":
        return "O tempo de vida do ambiente de trabalho acabou e a execução foi encerrada."
    return "O ambiente de trabalho foi encerrado e a execução não pode continuar."


def _read_sandbox_events(logs_dir: Path, deadline: float, order_counter: list[int]) -> list[dict]:
    """Steps from the sandbox plugin's event log. Corrupt lines are skipped; nothing here raises."""
    path = logs_dir / SANDBOX_LOG
    records: list[dict] = []
    try:
        if not path.is_file() or path.stat().st_size > MAX_LOG_READ_BYTES or time.monotonic() >= deadline:
            return records
        raw = path.read_bytes()[:MAX_LOG_READ_BYTES].decode("utf-8", errors="replace")
    except OSError:
        return records
    for line in raw.splitlines():
        if time.monotonic() >= deadline:
            break
        line = line.strip()
        if not line.startswith("{"):
            continue
        try:
            event = json.loads(line)
        except ValueError:
            continue
        if not isinstance(event, dict) or not isinstance(event.get("event"), str):
            continue
        kind = event["event"]
        epoch, at = _to_rfc3339(event.get("at"))
        order_counter[0] += 1
        rec = _make_step(
            epoch=epoch, at=at, priority=25, order=order_counter[0],
            kind="sandbox", status="failed",
            title=_SANDBOX_EVENT_TITLES.get(kind, "Ambiente de trabalho encerrado"),
            output=_sandbox_event_text(event),
        )
        rec["step"]["event"] = kind
        rec["step"]["terminal"] = event.get("terminal") is True
        records.append(rec)
    return records


def sandbox_memory_exhausted(trace: dict | None) -> bool:
    """True when the run ended because its sandbox ran out of memory one time too many (the plugin's terminal
    event): the run failed for memory, whatever the agent answered afterwards."""
    if not isinstance(trace, dict):
        return False
    for step in trace.get("steps") or []:
        if (isinstance(step, dict) and step.get("kind") == "sandbox" and step.get("event") == "out_of_memory"
                and step.get("terminal") is True):
            return True
    return False


def _merge_tool_log_events(db_records: list[dict], log_records: list[dict]) -> list[dict]:
    """Attach log-only durations/errors to state.db tool steps to avoid duplicates,
    keeping log-only tool errors that never reached state.db."""
    db_tools = [r for r in db_records if r["step"]["kind"] == "tool"]
    kept: list[dict] = []
    for rec in log_records:
        step = rec["step"]
        if step["kind"] != "tool":
            kept.append(rec)
            continue
        matched = None
        for candidate in db_tools:
            cstep = candidate["step"]
            if cstep.get("tool") == step.get("tool") and abs(candidate["_epoch"] - rec["_epoch"]) <= 5.0:
                matched = candidate
                break
        if matched is not None:
            mstep = matched["step"]
            if "duration_ms" in step and ("duration_ms" not in mstep or matched.get("_duration_estimated")):
                mstep["duration_ms"] = step["duration_ms"]
                matched["_duration_estimated"] = False
            if step["status"] == "failed" and mstep["status"] == "ok":
                mstep["status"] = "failed"
            if not mstep.get("output") and step.get("output"):
                mstep["output"] = step["output"]
            continue
        # Only keep unmatched log tool entries that indicate a real failure/error
        # (bare "completed (0.2s)" lines without DB context add noise).
        if step["status"] == "failed":
            kept.append(rec)
    return db_records + kept


# ---------------------------------------------------------------------------
# Bounding (500 steps: first 100 + last 400; 2 MiB total)
# ---------------------------------------------------------------------------

def bound_steps(steps: list[dict], truncated: bool = False) -> tuple[list[dict], bool]:
    """Enforce per-field bounds, 500-step limit (first 100 + last 400),
    sequential 1-based seq, and the 2 MiB total payload cap."""
    out: list[dict] = []
    is_truncated = truncated
    for raw in steps:
        if not isinstance(raw, dict):
            continue
        step = dict(raw)
        if isinstance(step.get("command"), str):
            cmd, cut = sanitize_field(step["command"], MAX_COMMAND_BYTES)
            if cmd:
                step["command"] = cmd
            else:
                step.pop("command", None)
            if cut:
                step["truncated"] = True
                is_truncated = True
        if isinstance(step.get("output"), str):
            txt, cut = sanitize_field(step["output"], MAX_OUTPUT_BYTES)
            if txt:
                step["output"] = txt
            else:
                step.pop("output", None)
            if cut:
                step["truncated"] = True
                is_truncated = True
        if step.get("exit_code") is None:
            step.pop("exit_code", None)
        if step.get("truncated"):
            is_truncated = True
        else:
            step.pop("truncated", None)
        for opt in ("provider", "model", "tool", "command", "output"):
            if not step.get(opt):
                step.pop(opt, None)
        for opt in ("duration_ms", "input_tokens", "output_tokens"):
            if step.get(opt) is None:
                step.pop(opt, None)
        out.append(step)

    if len(out) > MAX_STEPS:
        out = out[:KEEP_HEAD_STEPS] + out[-KEEP_TAIL_STEPS:]
        is_truncated = True

    for idx, step in enumerate(out, start=1):
        step["seq"] = idx

    # Enforce 2 MiB total JSON size (trimming middle steps if needed).
    def encoded_len(items: list[dict]) -> int:
        return len(json.dumps({"steps": items}, ensure_ascii=False).encode("utf-8"))

    while len(out) > 2 and encoded_len(out) > MAX_RUN_BYTES - 64 * 1024:
        mid = len(out) // 2
        del out[mid]
        is_truncated = True
        for idx, step in enumerate(out, start=1):
            step["seq"] = idx

    return out, is_truncated


def _empty_trace(*, live: bool = False, available: bool = False, diagnostics: str = "") -> dict:
    return {
        "live": live,
        "available": available,
        "truncated": False,
        "steps": [],
        "diagnostics": diagnostics,
    }


def build_trace(
    home: Path | str,
    *,
    live: bool = False,
    final_output: str = "",
    diagnostics: str = "",
    deadline_seconds: float = MAX_BUILD_SECONDS,
) -> dict:
    """Build a redacted, bounded trace payload from a Hermes profile home."""
    deadline = time.monotonic() + max(0.1, deadline_seconds)
    order_counter = [0]
    home_path = Path(home)
    clean_diag = sanitize_stderr(diagnostics.encode("utf-8", errors="replace")) if diagnostics else ""

    try:
        db_records, (db_had_data, usage_rows) = _read_state_db(home_path / "state.db", deadline, order_counter)
        log_records, log_had_data, model_calls_seen = _parse_logs(home_path / "logs", deadline, order_counter)
        sandbox_records = _read_sandbox_events(home_path / "logs", deadline, order_counter)
        log_had_data = log_had_data or bool(sandbox_records)
        log_records = log_records + sandbox_records

        # Fallback to session_model_usage when agent.log had no per-call API lines.
        if model_calls_seen == 0 and usage_rows:
            for row in usage_rows:
                model = str(_pick(row, "model") or "")
                provider = str(_pick(row, "billing_provider", "provider") or "")
                inp = sum(
                    _nonneg_int(row.get(k)) or 0
                    for k in ("input_tokens", "cache_read_tokens", "cache_write_tokens")
                )
                out = _nonneg_int(row.get("output_tokens")) or 0
                epoch, at = _to_rfc3339(_pick(row, "last_seen", "first_seen"))
                order_counter[0] += 1
                db_records.append(_make_step(
                    epoch=epoch, at=at, priority=10, order=order_counter[0],
                    kind="model", status="ok", title="Chamada ao modelo",
                    provider=provider, model=model, input_tokens=inp, output_tokens=out,
                ))

        combined = _merge_tool_log_events(db_records, log_records)
        combined.sort(key=lambda r: (r["_epoch"], r["_priority"], r["_order"]))
        steps = [r["step"] for r in combined]

        if final_output and final_output.strip():
            final_clean, final_cut = sanitize_field(final_output.strip(), MAX_OUTPUT_BYTES)
            already_present = any(
                s.get("kind") == "message" and s.get("output") == final_clean
                for s in steps[-3:]
            )
            if not already_present and final_clean:
                _, at = _to_rfc3339(None)
                msg_step = {
                    "at": at,
                    "kind": "message",
                    "status": "ok",
                    "title": "Resposta final do agente",
                    "output": final_clean,
                }
                if final_cut:
                    msg_step["truncated"] = True
                steps.append(msg_step)

        available = bool(db_had_data or log_had_data or steps or clean_diag)
        bounded_steps, truncated = bound_steps(steps)
        return {
            "live": live,
            "available": available,
            "truncated": truncated,
            "steps": bounded_steps,
            "diagnostics": clean_diag,
        }
    except Exception:
        return _empty_trace(live=live, available=bool(clean_diag), diagnostics=clean_diag)


def append_final_output(trace: dict, final_output: str, diagnostics: str = "") -> dict:
    """Attach the runner's captured final answer and redacted stderr to an existing
    trace payload, re-applying redaction and contract bounds."""
    steps = list(trace.get("steps") or []) if isinstance(trace, dict) else []
    truncated = bool(trace.get("truncated")) if isinstance(trace, dict) else False
    diag = trace.get("diagnostics", "") if isinstance(trace, dict) else ""
    if diagnostics:
        diag = sanitize_stderr(diagnostics.encode("utf-8", errors="replace"))
    elif diag:
        diag = sanitize_stderr(str(diag).encode("utf-8", errors="replace"))

    if final_output and final_output.strip():
        final_clean, final_cut = sanitize_field(final_output.strip(), MAX_OUTPUT_BYTES)
        already = any(
            s.get("kind") == "message" and s.get("output") == final_clean
            for s in steps[-3:]
        )
        if not already and final_clean:
            _, at = _to_rfc3339(None)
            msg = {
                "at": at,
                "kind": "message",
                "status": "ok",
                "title": "Resposta final do agente",
                "output": final_clean,
            }
            if final_cut:
                msg["truncated"] = True
            steps.append(msg)

    bounded_steps, truncated = bound_steps(steps, truncated=truncated)
    available = bool((trace.get("available") if isinstance(trace, dict) else False) or bounded_steps or diag)
    return {
        "live": False,
        "available": available,
        "truncated": truncated,
        "steps": bounded_steps,
        "diagnostics": diag,
    }


# ---------------------------------------------------------------------------
# Persistence and retention (best-effort, never raises)
# ---------------------------------------------------------------------------

def trace_path(state_dir: Path | str, run_id: str) -> Path:
    if not TRACE_RUN_ID.fullmatch(run_id or ""):
        raise ValueError("invalid run id")
    return Path(state_dir) / (run_id + ".trace.json")


def save_trace(state_dir: Path | str, run_id: str, trace: dict) -> bool:
    """Atomically write a redacted, bounded trace JSON (mode 0600)."""
    try:
        target = trace_path(state_dir, run_id)
        target.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        payload = {
            "live": bool(trace.get("live", False)),
            "available": bool(trace.get("available", False)),
            "truncated": bool(trace.get("truncated", False)),
            "steps": list(trace.get("steps") or []),
            "diagnostics": sanitize_stderr(str(trace.get("diagnostics") or "").encode("utf-8", errors="replace")),
        }
        payload["steps"], payload["truncated"] = bound_steps(payload["steps"], truncated=payload["truncated"])
        raw = json.dumps(payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        if len(raw) > MAX_RUN_BYTES:
            payload["steps"] = payload["steps"][:KEEP_HEAD_STEPS] + payload["steps"][-KEEP_TAIL_STEPS:]
            payload["truncated"] = True
            raw = json.dumps(payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
            while len(payload["steps"]) > 2 and len(raw) > MAX_RUN_BYTES:
                del payload["steps"][len(payload["steps"]) // 2]
                for idx, step in enumerate(payload["steps"], start=1):
                    step["seq"] = idx
                raw = json.dumps(payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        fd, tmp_name = tempfile.mkstemp(prefix=".trace-", dir=str(target.parent))
        try:
            os.fchmod(fd, 0o600)
            with os.fdopen(fd, "wb") as handle:
                handle.write(raw)
                handle.flush()
                os.fsync(handle.fileno())
            os.replace(tmp_name, target)
            tmp_name = ""
        finally:
            if tmp_name:
                try:
                    os.unlink(tmp_name)
                except OSError:
                    pass
        prune_traces(target.parent)
        return True
    except Exception:
        return False


def load_trace(state_dir: Path | str, run_id: str) -> dict | None:
    try:
        path = trace_path(state_dir, run_id)
        data = json.loads(path.read_text(encoding="utf-8"))
        if not isinstance(data, dict):
            return None
        return data
    except Exception:
        return None


def snapshot_home_to_file(home: Path | str, state_dir: Path | str, run_id: str) -> bool:
    """Snapshot a Hermes profile home right before the launcher deletes it.
    Does nothing when the home has neither state.db nor logs/."""
    try:
        home_path = Path(home)
        if not home_path.is_dir() or home_path.is_symlink():
            return False
        if not (home_path / "state.db").is_file() and not (home_path / "logs").is_dir():
            return False
        trace = build_trace(home_path, live=False)
        if not trace.get("available"):
            return False
        return save_trace(state_dir, run_id, trace)
    except Exception:
        return False


def live_token_total(home: Path | str) -> int:
    """Return the best-effort cumulative token count (prompt incl. cache + output)
    for a running Hermes profile home. Never raises.

    Reads ``logs/agent.log`` ``API call #N:`` lines (where ``in=`` is already
    ``prompt_tokens`` including cache reads/writes) and ``state.db``
    ``session_model_usage`` (where ``input_tokens`` is uncached and disjoint from
    ``cache_read_tokens`` / ``cache_write_tokens``), returning the larger total.
    """
    home_path = Path(home)
    log_total = 0
    seen: set[tuple[str, str]] = set()
    for line in _read_bounded_lines(home_path / "logs" / "agent.log"):
        m = _LOG_LINE_RE.match(line)
        if not m:
            continue
        ts, _level, _logger, msg = m.groups()
        call = _API_CALL_RE.search(msg)
        if not call or (ts, msg) in seen:
            continue
        seen.add((ts, msg))
        inp = _nonneg_int(call.group(4)) or 0
        out = _nonneg_int(call.group(5)) or 0
        total_match = re.search(r"\btotal=(\d+)", msg)
        reported = int(total_match.group(1)) if total_match else 0
        log_total += max(reported, inp + out)

    db_total = 0
    db_path = home_path / "state.db"
    if db_path.is_file():
        conn = None
        try:
            uri = "file:" + urllib.parse.quote(str(db_path)) + "?mode=ro"
            conn = sqlite3.connect(uri, uri=True, timeout=0.3)
            conn.row_factory = sqlite3.Row
            conn.execute("PRAGMA query_only = ON")
            conn.execute("PRAGMA busy_timeout = 300")
            tables = {
                row[0]
                for row in conn.execute("SELECT name FROM sqlite_master WHERE type='table'").fetchall()
            }
            if "session_model_usage" in tables:
                for row in conn.execute("SELECT * FROM session_model_usage LIMIT 500"):
                    data = dict(row)
                    db_total += sum(
                        _nonneg_int(data.get(k)) or 0
                        for k in ("input_tokens", "cache_read_tokens", "cache_write_tokens", "output_tokens")
                    )
        except (sqlite3.Error, OSError, ValueError):
            pass
        finally:
            if conn is not None:
                try:
                    conn.close()
                except sqlite3.Error:
                    pass

    return max(log_total, db_total)


def prune_traces(
    state_dir: Path | str,
    *,
    now: float | None = None,
    max_age_seconds: float = RETENTION_MAX_AGE_SECONDS,
    max_total_bytes: int = RETENTION_MAX_TOTAL_BYTES,
) -> int:
    """Delete trace files older than max_age_seconds, then oldest first until
    total size is within max_total_bytes. Best-effort, never raises."""
    removed = 0
    try:
        base = Path(state_dir)
        if not base.is_dir():
            return 0
        current = time.time() if now is None else now
        entries = []
        for path in base.glob("*.trace.json"):
            if path.is_symlink() or not path.is_file():
                continue
            try:
                st = path.stat()
            except OSError:
                continue
            if current - st.st_mtime > max_age_seconds:
                try:
                    path.unlink()
                    removed += 1
                except OSError:
                    pass
            else:
                entries.append((st.st_mtime, path.name, st.st_size, path))
        total = sum(item[2] for item in entries)
        if total > max_total_bytes:
            entries.sort(key=lambda item: (item[0], item[1]))
            for _mtime, _name, size, path in entries:
                if total <= max_total_bytes:
                    break
                try:
                    path.unlink()
                    total -= size
                    removed += 1
                except OSError:
                    pass
    except Exception:
        pass
    return removed
