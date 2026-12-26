"""Mobile-first interactive Telegram UI for AI Town Factory (zero LLM tokens).

All formatting and routing helpers stay pure-Python so unit tests run without
`python-telegram-bot` installed. `telegram` / `telegram.ext` are imported lazily
inside `install_telegram_handlers` and PTB delivery helpers at gateway runtime.
"""
from __future__ import annotations

import asyncio
from dataclasses import dataclass
import datetime as dt
import hashlib
import html
import json
import logging
import os
from pathlib import Path
import re
import sys
import threading
import time
from typing import Any, Callable
import weakref
from zoneinfo import ZoneInfo

from . import control_panel as cp
from . import gates_and_blockers as gb
from . import guards, instruction_guard as ig, panel_core, tools

logger = logging.getLogger(__name__)

TZ_BRT = ZoneInfo("America/Fortaleza")
TELEGRAM_HTML_LIMIT = 3900
CALLBACK_BYTES_LIMIT = 64
PENDING_NOTE_TTL_SECONDS = 600.0
MAX_PROACTIVE_PER_TICK = 3
MAX_MERGED_NOTIFY_KEYS = 200
NOTIFY_STATE_FILENAME = "aitown_telegram_notified.json"
_DOMAIN_RE = re.compile(r"^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$")
_LINE = "━━━━━━━━━━━━━━━━━━━━━━"

_KIND_BADGES: dict[str, str] = {
    "merge_approval": "🔀 Aprovação de Merge",
    "spec_approval": "📝 Aprovação de Spec",
    "instruction_write_approval": "🔐 Autorização de Instrução",
    "monitor_triage": "🔎 Triagem Monitor → Plan",
    "loop_escalation": "⚠️ Loop no Limite",
    "factory_defect": "🛠️ Defeito da Factory",
    "blocked": "🔒 Bloqueio",
}

_STATUS_BADGES: dict[str, str] = {
    "triage": "🟡 TRIAGE",
    "todo": "🔵 TODO",
    "ready": "🟣 READY",
    "running": "⚙️ RUNNING",
    "review": "🔎 REVIEW",
    "blocked": "🔒 BLOCKED",
    "done": "✅ DONE",
}

_STAGE_LABELS: tuple[tuple[str, str], ...] = (
    ("plan", "Plan"),
    ("code", "Code"),
    ("build", "Build"),
    ("test", "Test"),
    ("release", "Release"),
    ("deploy", "Deploy"),
)


@dataclass(frozen=True)
class CallbackOutcome:
    """Result returned by the pure callback router for display or note prompt."""

    html_text: str
    buttons: list[list[dict[str, str]]]
    toast: str = ""
    mode: str = "edit"  # "edit" | "prompt_note" | "noop"
    note_action: str | None = None
    task_id: str | None = None
    src: str = "att"
    page: int = 0


@dataclass
class PendingNote:
    """Short-lived state waiting for a ForceReply adjustment note from an operator."""

    task_id: str
    action: str
    src: str
    page: int
    prompt_message_id: int | None
    expires_at: float


_TOKEN_LOCK = threading.Lock()
_TASK_TO_TOKEN: dict[str, str] = {}
_TOKEN_TO_TASK: dict[str, str] = {}
_PENDING_LOCK = threading.Lock()
_PENDING_NOTES: dict[tuple[str, str], PendingNote] = {}
_NOTIFY_LOCK = threading.Lock()
_INSTALL_LOCK = threading.Lock()
_RUNTIME_ATTR = "_aitown_tg_ui_runtime"
_INSTALLED_ATTR = "_aitown_tg_ui_installed_apps"


# ------------------------------------------------------------------ Formatting & safety helpers


def _esc(value: Any) -> str:
    return html.escape(str(value or ""), quote=True)


def _clip(value: Any, limit: int) -> str:
    compact = " ".join(str(value or "").split())
    if len(compact) <= limit:
        return compact
    return compact[: max(0, limit - 1)].rstrip() + "…"


def _fmt_brt(ts: Any) -> str:
    if ts is None or ts == "":
        return "n/d"
    parsed: dt.datetime | None = None
    if isinstance(ts, (int, float)):
        parsed = dt.datetime.fromtimestamp(float(ts), tz=dt.timezone.utc)
    else:
        raw = str(ts).strip()
        if raw.endswith("Z"):
            raw = raw[:-1] + "+00:00"
        try:
            parsed = dt.datetime.fromisoformat(raw)
        except ValueError:
            return _clip(ts, 24)
        if parsed.tzinfo is None:
            parsed = parsed.replace(tzinfo=dt.timezone.utc)
    return parsed.astimezone(TZ_BRT).strftime("%d/%m %H:%M BRT")


def _fmt_age(age_hours: Any) -> str:
    if age_hours is None:
        return ""
    try:
        hours = float(age_hours)
    except (TypeError, ValueError):
        return ""
    if hours < 1.0 / 60.0:
        return "&lt;1m"
    if hours < 1.0:
        return f"há {int(round(hours * 60))}m"
    if hours < 48.0:
        return f"há {int(hours)}h" if hours >= 10 else f"há {hours:.1f}h"
    return f"há {int(hours // 24)}d"


def _bar(pct: Any, width: int = 8) -> str:
    if pct is None:
        return "░" * width + " n/d"
    try:
        val = max(0.0, min(100.0, float(pct)))
    except (TypeError, ValueError):
        return "░" * width + " n/d"
    filled = int(round((val / 100.0) * width))
    return f"{'█' * filled}{'░' * (width - filled)} {val:.0f}%"


def _num(value: Any, suffix: str = "") -> str:
    return "n/d" if value is None else f"{value}{suffix}"


def _dashboard_url(internal_domain: str | None = None) -> str | None:
    domain = (internal_domain if internal_domain is not None else os.environ.get("AITOWN_INTERNAL_DOMAIN", "")).strip().lower()
    if not domain or domain == "internal.example.com" or not _DOMAIN_RE.fullmatch(domain):
        return None
    return f"https://hermes.{domain}"


def _safe_url_btn(text: str, url: Any) -> dict[str, str] | None:
    raw = str(url or "").strip()
    if raw.startswith("https://") and len(raw) <= 512 and not any(ch.isspace() for ch in raw):
        return {"text": text, "url": raw}
    return None


def _clamp_html(text: str, limit: int = TELEGRAM_HTML_LIMIT) -> str:
    if len(text) <= limit:
        return text
    # Avoid splitting inside an open tag or HTML entity; prefer trimming at a line boundary.
    head = text[: limit - 40]
    cut = head.rfind("\n")
    if cut > limit // 2:
        head = head[:cut]
    # Close dangling expandable/code/bold tags safely if cut inside one.
    if head.count("<blockquote") > head.count("</blockquote>"):
        head += "</blockquote>"
    if head.count("<code>") > head.count("</code>"):
        head += "</code>"
    if head.count("<i>") > head.count("</i>"):
        head += "</i>"
    if head.count("<b>") > head.count("</b>"):
        head += "</b>"
    return head.rstrip() + "\n\n<i>… saída resumida para caber no Telegram.</i>"


def _finish_view(lines: list[str], buttons: list[list[dict[str, str]]]) -> tuple[str, list[list[dict[str, str]]]]:
    text = guards.redact("\n".join(lines))
    return _clamp_html(text), buttons


def _encode_ref(value: str, *, max_raw: int = 16) -> str:
    clean = str(value or "").strip()
    if clean and len(clean.encode("utf-8")) <= max_raw and ":" not in clean:
        return clean
    tok = "k" + hashlib.sha1(clean.encode("utf-8")).hexdigest()[:8]
    with _TOKEN_LOCK:
        if len(_TASK_TO_TOKEN) >= 2048:
            _TASK_TO_TOKEN.clear()
            _TOKEN_TO_TASK.clear()
        _TASK_TO_TOKEN[clean] = tok
        _TOKEN_TO_TASK[tok] = clean
    return tok


def _decode_ref(ref: str) -> str:
    with _TOKEN_LOCK:
        return _TOKEN_TO_TASK.get(ref, ref)


def _cb(*parts: Any) -> str:
    data = ":".join(str(p) for p in parts)
    if len(data.encode("utf-8")) <= CALLBACK_BYTES_LIMIT:
        return data
    # Hash the third element (usually task_id or board slug) if oversized.
    encoded = list(str(p) for p in parts)
    if len(encoded) >= 3:
        encoded[2] = _encode_ref(encoded[2], max_raw=10)
    data = ":".join(encoded)
    if len(data.encode("utf-8")) <= CALLBACK_BYTES_LIMIT:
        return data
    return hashlib.sha1(data.encode("utf-8")).hexdigest()[:24]


def _nav_footer(refresh_target: str | None = None) -> list[dict[str, str]]:
    row: list[dict[str, str]] = []
    if refresh_target:
        row.append({"text": "🔄 Atualizar", "callback_data": _cb("aitown", "v", refresh_target)})
    row.append({"text": "⬅️ Painel", "callback_data": _cb("aitown", "v", "home")})
    return row


def _clear_test_state() -> None:
    """Reset in-memory callback tokens, pending notes, and runtime hook (tests only)."""
    with _TOKEN_LOCK:
        _TASK_TO_TOKEN.clear()
        _TOKEN_TO_TASK.clear()
    with _PENDING_LOCK:
        _PENDING_NOTES.clear()
    if hasattr(sys, _RUNTIME_ATTR):
        delattr(sys, _RUNTIME_ATTR)
    if hasattr(sys, _INSTALLED_ATTR):
        delattr(sys, _INSTALLED_ATTR)


# ------------------------------------------------------------------ Shared runtime registry


def set_live_telegram_runtime(bot: Any, adapter: Any, loop: Any) -> None:
    """Store process-wide Telegram Bot/Adapter/Loop for proactive Action Cards across profile scopes."""
    setattr(sys, _RUNTIME_ATTR, (bot, adapter, loop))


def get_live_telegram_runtime() -> tuple[Any, Any, Any] | None:
    val = getattr(sys, _RUNTIME_ATTR, None)
    if isinstance(val, tuple) and len(val) == 3:
        return val
    return None


# ------------------------------------------------------------------ Pure view renderers


def render_home_view(ctx: cp.FactoryContext, *, internal_domain: str | None = None) -> tuple[str, list[list[dict[str, str]]]]:
    ov = cp.get_overview(ctx)
    wf = cp.get_workflows(ctx)
    att = cp.get_attention(ctx)

    board = str(ov.get("current_board") or "default")
    disp_active = bool(ov.get("dispatcher_active"))
    disp_label = "🟢 Ativo" if disp_active else "⏸️ Pausado"
    workers_now = int(ov.get("active_workers") or 0)
    workers_max = int(ov.get("max_in_progress") or 3)
    sandbox = str(ov.get("sandbox_mode") or "docker-gvisor")
    lead_model = str(ov.get("lead_model") or "desconhecido")
    drift = int(ov.get("drifted_count") or 0)
    counts = ov.get("counts") or {}
    metrics = ov.get("metrics") or {}
    host = metrics.get("host") or {}
    vm = metrics.get("victoriametrics") or {}

    needs_count = len(att.get("needs_you") or [])
    parked_count = len(att.get("parked_queue") or [])
    queue_open = int(ov.get("open_cards") or 0)
    defects_count = len(att.get("factory_defects") or [])

    lines = [
        f"🏭 <b>AI Town Factory</b> · <code>{_esc(board)}</code>",
        _LINE,
        f"⚡ <b>Dispatcher:</b> {disp_label} · <b>Workers:</b> <code>{workers_now}/{workers_max}</code> (<code>{_esc(sandbox)}</code>)",
        f"🧠 <b>Lead:</b> <code>{_esc(lead_model)}</code> · <b>Drift:</b> <code>{drift}</code>",
        "",
        "📊 <b>Kanban</b>",
        f"  Triage <b>{counts.get('triage', 0)}</b> │ Todo <b>{counts.get('todo', 0)}</b> │ Ready <b>{counts.get('ready', 0)}</b>",
        f"  Run <b>{counts.get('running', 0)}</b> │ Rev <b>{counts.get('review', 0)}</b> │ Block <b>{counts.get('blocked', 0)}</b> │ Done <b>{counts.get('done', 0)}</b>",
    ]

    if host or vm:
        lines += ["", "🖥️ <b>Infra</b>"]
        if host:
            lines.append(
                f"  <b>Hub:</b> CPU <code>{host.get('load_percent', 0)}%</code> · "
                f"RAM <code>{_bar(host.get('mem_used_percent'), 6)}</code> · "
                f"Disco <code>{_bar(host.get('disk_used_percent'), 6)}</code>"
            )
        if vm.get("available"):
            lines.append(
                f"  <b>Spoke:</b> 🟢 <code>{vm.get('targets_up')}/{vm.get('targets_total')}</code> targets · "
                f"<code>{vm.get('k3s_running_pods') or 0}</code> pods Running"
            )
        elif vm:
            lines.append(f"  <b>Spoke:</b> 🔴 <code>{_esc(vm.get('error') or 'indisponível')}</code>")

    lines.append("")
    if needs_count > 0 or defects_count > 0:
        parts = []
        if needs_count:
            parts.append(f"<b>{needs_count}</b> pendência(s) sua(s)")
        if defects_count:
            parts.append(f"<b>{defects_count}</b> defeito(s) da factory")
        lines.append(f"⚠️ {' · '.join(parts)}")
    elif parked_count > 0:
        lines.append(f"📋 <b>{parked_count}</b> cartão(ões) estacionado(s) na fila TRIAGE/TODO.")
    else:
        lines.append("✅ Tudo fluindo · nenhuma ação humana pendente.")

    att_label = f"🔔 Atenção ({needs_count})" if needs_count else "🔔 Atenção"
    queue_label = f"📋 Fila ({queue_open})" if queue_open else "📋 Fila"
    buttons: list[list[dict[str, str]]] = [
        [
            {"text": att_label, "callback_data": _cb("aitown", "v", "att", 0)},
            {"text": queue_label, "callback_data": _cb("aitown", "v", "q", 0)},
            {"text": "🔁 Fluxo", "callback_data": _cb("aitown", "v", "flow")},
        ],
        [
            {"text": "🚀 Entrega", "callback_data": _cb("aitown", "v", "del")},
            {"text": "📈 Métricas", "callback_data": _cb("aitown", "v", "met")},
            {"text": "🩺 Probes", "callback_data": _cb("aitown", "v", "prb")},
        ],
        [
            {"text": "🗂️ Boards", "callback_data": _cb("aitown", "v", "brd")},
            {"text": "⚡ Dispatch", "callback_data": _cb("aitown", "act", "dispatch")},
            {"text": "🔄 Atualizar", "callback_data": _cb("aitown", "v", "home")},
        ],
    ]
    if url_btn := _safe_url_btn("🌐 Abrir Painel Web (Tailnet)", _dashboard_url(internal_domain)):
        buttons.append([url_btn])
    return _finish_view(lines, buttons)


def _attention_card_html_and_buttons(
    item: dict[str, Any],
    *,
    board: str,
    src: str,
    page: int,
    total: int,
    extra: dict[str, Any] | None = None,
    proactive: bool = False,
) -> tuple[list[str], list[list[dict[str, str]]]]:
    tid = str(item.get("task_id") or "")
    tok = _encode_ref(tid)
    kind_key = str(item.get("decision_kind") or "")
    badge = _KIND_BADGES.get(kind_key, f"📌 {_clip(item.get('category') or 'Atenção', 28)}")
    age_txt = _fmt_age(item.get("age_hours"))
    header_meta = f" · {age_txt}" if age_txt else ""
    header_pos = "Ação necessária" if proactive else f"({page + 1} de {total})"

    ev = (extra or {}).get("evidence") or {}
    pr_url = ev.get("pr_url") or item.get("pr_url")
    head_sha = ev.get("head_sha")
    ci_green = ev.get("ci_all_green")
    last_summary = ev.get("last_run_summary")
    risk = (extra or {}).get("risk")
    loop = item.get("devsecops") or {}

    lines = [
        f"🔔 <b>{_esc(badge)}</b> · {_esc(header_pos)} · <code>{_esc(board)}</code>",
        _LINE,
        f"🏷️ <b>#{_esc(tid)}</b>{header_meta}",
        f"<b>{_esc(_clip(item.get('title') or tid, 140))}</b>",
        "",
        f"❓ {_esc(_clip(item.get('question') or 'Decisão necessária.', 500))}",
    ]

    status_bits: list[str] = []
    if ci_green is True:
        status_bits.append("🧪 CI: 🟢 Verde")
    elif ci_green is False:
        status_bits.append("🧪 CI: 🔴 Pendente/Falha")
    if head_sha:
        status_bits.append(f"<code>{_esc(str(head_sha)[:10])}</code>")
    if risk:
        status_bits.append(f"Risco: <code>{_esc(risk)}</code>")
    if loop.get("escalated"):
        status_bits.append(
            f"CI-fix <code>{loop.get('ci_fix_attempts', 0)}/{loop.get('ci_fix_max', 3)}</code> · "
            f"Review <code>{loop.get('review_rounds', 0)}/{loop.get('review_rounds_max', 3)}</code>"
        )
    if status_bits:
        lines += ["", " · ".join(status_bits)]

    if last_summary:
        lines += [
            "",
            f"<blockquote expandable><b>Resumo da última execução</b>\n{_esc(_clip(last_summary, 700))}</blockquote>",
        ]

    req_targets = [
        t
        for raw in (item.get("requested_instruction_targets") or (extra or {}).get("requested_instruction_targets") or [])
        if (t := ig.normalize_scoped_instruction_target(raw))
    ]
    if kind_key == "instruction_write_approval" and req_targets:
        auth_target = req_targets[0] if len(req_targets) == 1 else "repo-instructions"
        tgt_code = ig.scoped_target_code(auth_target)
        auth_btn_label = (
            f"🔐 Autorizar {auth_target}" if auth_target != "repo-instructions" else "🔐 Autorizar instruções"
        )
        buttons: list[list[dict[str, str]]] = [
            [{"text": auth_btn_label, "callback_data": _cb("aitown", "ask", "aiw", tok, src, page, tgt_code)}],
            [
                {"text": "🔓 Destravar (sem autorizar)", "callback_data": _cb("aitown", "do", "unb", tok, src, page)},
                {"text": "✏️ Ajustes", "callback_data": _cb("aitown", "note", "chg", tok, src, page)},
            ],
        ]
    else:
        buttons = [
            [
                {"text": "✅ Aprovar", "callback_data": _cb("aitown", "ask", "app", tok, src, page)},
                {"text": "🔓 Destravar", "callback_data": _cb("aitown", "do", "unb", tok, src, page)},
                {"text": "✏️ Ajustes", "callback_data": _cb("aitown", "note", "chg", tok, src, page)},
            ]
        ]
    if item.get("can_request_review") or (extra or {}).get("can_request_review"):
        buttons.append([{"text": "🔍 Enviar p/ Review", "callback_data": _cb("aitown", "do", "rev", tok, src, page)}])
    if item.get("followup_objective"):
        buttons.append([{"text": "🚀 Iniciar próximo card", "callback_data": _cb("aitown", "ask", "fup", tok, src, page)}])
    if pr_btn := _safe_url_btn("🔗 Abrir PR", pr_url):
        buttons.append([pr_btn])
    return lines, buttons


def render_attention_view(ctx: cp.FactoryContext, *, board: str | None = None, page: int = 0) -> tuple[str, list[list[dict[str, str]]]]:
    att = cp.get_attention(ctx, board=board)
    target_board = str(att.get("board") or board or "default")
    needs = att.get("needs_you") or []
    defects = att.get("factory_defects") or []
    parked = att.get("parked_queue") or []
    lh = att.get("line_health") or {}
    lost = lh.get("lost_minutes") or {}

    dr_by_id: dict[str, dict[str, Any]] = {}
    if needs:
        try:
            dr_res = cp.get_decision_requests(ctx, board=target_board)
            dr_by_id = {str(d.get("task_id")): d for d in (dr_res.get("decision_requests") or []) if d.get("task_id")}
        except Exception:
            dr_by_id = {}

    if needs:
        idx = max(0, min(page, len(needs) - 1))
        item = needs[idx]
        item_board = str(item.get("board") or target_board)
        extra = dr_by_id.get(str(item.get("task_id")))
        lines, buttons = _attention_card_html_and_buttons(
            item, board=item_board, src="att", page=idx, total=len(needs), extra=extra, proactive=False
        )
        if len(needs) > 1:
            prev_idx = (idx - 1) % len(needs)
            next_idx = (idx + 1) % len(needs)
            buttons.append([
                {"text": "◀️ Ant", "callback_data": _cb("aitown", "v", "att", prev_idx)},
                {"text": f"{idx + 1}/{len(needs)}", "callback_data": _cb("aitown", "noop", f"p{idx + 1}")},
                {"text": "Próx ▶️", "callback_data": _cb("aitown", "v", "att", next_idx)},
            ])
        buttons.append([
            {"text": "🔄 Atualizar", "callback_data": _cb("aitown", "v", "att", idx)},
            {"text": "📋 Ver Fila", "callback_data": _cb("aitown", "v", "q", 0)},
            {"text": "⬅️ Painel", "callback_data": _cb("aitown", "v", "home")},
        ])
    else:
        lines = [
            f"🔔 <b>Atenção da Factory</b> · <code>{_esc(target_board)}</code>",
            _LINE,
            "✅ <b>Tudo em dia!</b> Nenhuma decisão ou gate humano pendente.",
        ]
        if parked:
            lines.append(f"📋 Há <b>{len(parked)}</b> cartão(ões) estacionado(s) em TRIAGE/TODO.")
        buttons = []
        if parked:
            buttons.append([{"text": f"📋 Ver Fila ({len(parked)})", "callback_data": _cb("aitown", "v", "q", 0)}])
        buttons.append(_nav_footer("att:0"))

    health_details = [
        f"• <b>Saúde ({lh.get('window_days', 30)}d):</b> {lh.get('delivered_cards', 0)} entregues · "
        f"{_num(lh.get('runs_per_delivered_card'))} exec/cartão · "
        f"aprovação 1ª {_num(lh.get('first_time_approval_rate_pct'), '%')} · "
        f"lead {_num(lh.get('median_lead_time_hours'), 'h')}",
        f"• <b>Paradas:</b> factory {lh.get('factory_stops', 0)} / produto {lh.get('product_stops', 0)} · "
        f"min perdidos: lock {lost.get('stale_lock', 0)}, queda {lost.get('crashed', 0)}",
    ]
    if defects:
        health_details.append(f"• <b>Defeitos da factory abertos ({len(defects)}):</b>")
        for d in defects[:5]:
            owner = f"{d.get('owner')} (você)" if d.get("needs_operator") else str(d.get("owner") or "?")
            health_details.append(
                f"  - #{_esc(d.get('task_id'))} {_esc(_clip(d.get('cause'), 70))} · "
                f"{len(d.get('affected_cards') or [])} afetado(s) · {_esc(owner)}"
            )
    else:
        health_details.append("• <b>Defeitos da factory:</b> nenhum aberto.")

    lines += [
        "",
        "<blockquote expandable><b>Saúde da linha &amp; defeitos</b>\n" + "\n".join(health_details) + "</blockquote>",
    ]
    return _finish_view(lines, buttons)


def _parked_card_buttons(item: dict[str, Any], *, src: str, page: int) -> list[list[dict[str, str]]]:
    tid = str(item.get("task_id") or item.get("id") or "")
    tok = _encode_ref(tid)
    st = str(item.get("status") or "").lower()
    bp = item.get("blocking_parents") or []
    rows: list[list[dict[str, str]]] = []
    if "request_review" in (item.get("available_actions") or ()):
        rows.append([{"text": "🔍 Enviar p/ Review", "callback_data": _cb("aitown", "do", "rev", tok, src, page)}])
    if st in {"triage", "todo", "ready"}:
        if bp:
            rows.append([
                {"text": "🔗 Desvincular & Promover", "callback_data": _cb("aitown", "do", "unl", tok, src, page)},
                {"text": "🗄️ Arquivar", "callback_data": _cb("aitown", "ask", "arc", tok, src, page)},
            ])
        else:
            rows.append([
                {"text": "🚀 Promover (Eng)", "callback_data": _cb("aitown", "do", "pme", tok, src, page)},
                {"text": "🔍 Promover (Rev)", "callback_data": _cb("aitown", "do", "pmr", tok, src, page)},
            ])
            rows.append([{"text": "🗄️ Arquivar", "callback_data": _cb("aitown", "ask", "arc", tok, src, page)}])
    elif st in {"blocked", "review"}:
        rows.append([
            {"text": "✅ Aprovar", "callback_data": _cb("aitown", "ask", "app", tok, src, page)},
            {"text": "🔓 Destravar", "callback_data": _cb("aitown", "do", "unb", tok, src, page)},
            {"text": "🗄️ Arquivar", "callback_data": _cb("aitown", "ask", "arc", tok, src, page)},
        ])
    else:
        rows.append([{"text": "🗄️ Arquivar", "callback_data": _cb("aitown", "ask", "arc", tok, src, page)}])
    return rows


def render_queue_view(
    ctx: cp.FactoryContext,
    *,
    board: str | None = None,
    page: int = 0,
    all_boards: bool = False,
) -> tuple[str, list[list[dict[str, str]]]]:
    q = cp.get_queue(ctx, board=board, all_boards=all_boards)
    scope = "todos os boards" if q.get("all_boards") else str(q.get("selected_board") or "default")
    counts = q.get("counts") or {}
    cols = q.get("columns") or {}

    ordered: list[dict[str, Any]] = []
    seen_ids: set[str] = set()
    for col in ("triage", "todo", "blocked", "review", "ready", "running"):
        for item in cols.get(col) or []:
            tid = str(item.get("id") or "")
            if tid and tid not in seen_ids:
                seen_ids.add(tid)
                ordered.append(item)

    total_open = len(ordered)
    lines = [
        f"📋 <b>Fila Kanban</b> · <code>{_esc(scope)}</code> ({total_open} aberto(s))",
        _LINE,
        f"  Triage <b>{counts.get('triage', 0)}</b> · Todo <b>{counts.get('todo', 0)}</b> · Ready <b>{counts.get('ready', 0)}</b>",
        f"  Run <b>{counts.get('running', 0)}</b> · Rev <b>{counts.get('review', 0)}</b> · Block <b>{counts.get('blocked', 0)}</b>",
    ]
    buttons: list[list[dict[str, str]]] = []
    if ordered:
        idx = max(0, min(page, len(ordered) - 1))
        card = ordered[idx]
        tid = str(card.get("id") or "")
        st = str(card.get("status") or "").lower()
        who = str(card.get("assignee") or "sem dono")
        badge = _STATUS_BADGES.get(st, st.upper())
        bp = card.get("blocking_parents") or []
        reason = card.get("parked_reason")
        c_board = str(card.get("board") or scope)

        lines += [
            "",
            f"{badge} · <b>#{_esc(tid)}</b> (<code>{_esc(who)}</code>) · ({idx + 1} de {total_open})",
            f"<b>{_esc(_clip(card.get('title') or tid, 140))}</b>",
        ]
        if q.get("all_boards"):
            lines.append(f"🗂️ Board: <code>{_esc(c_board)}</code>")
        if reason:
            lines.append(f"💬 {_esc(_clip(reason, 240))}")
        if bp:
            parents_txt = ", ".join(f"#{p.get('id')} ({p.get('status')})" for p in bp[:3])
            lines.append(f"⏳ Aguardando pai(s): <code>{_esc(parents_txt)}</code>")

        buttons.extend(_parked_card_buttons(card, src="q", page=idx))
        if len(ordered) > 1:
            prev_idx = (idx - 1) % len(ordered)
            next_idx = (idx + 1) % len(ordered)
            buttons.append([
                {"text": "◀️ Ant", "callback_data": _cb("aitown", "v", "q", prev_idx)},
                {"text": f"{idx + 1}/{len(ordered)}", "callback_data": _cb("aitown", "noop", f"q{idx + 1}")},
                {"text": "Próx ▶️", "callback_data": _cb("aitown", "v", "q", next_idx)},
            ])
        buttons.append([
            {"text": "🔄 Atualizar", "callback_data": _cb("aitown", "v", "q", idx)},
            {"text": "⬅️ Painel", "callback_data": _cb("aitown", "v", "home")},
        ])
    else:
        lines += ["", "✅ Nenhum cartão aberto neste escopo."]
        buttons.append(_nav_footer("q:0"))

    others = q.get("other_boards_summary") or []
    if others:
        summary = ", ".join(f"{o.get('board')} ({o.get('open_count')})" for o in others[:6])
        lines += ["", f"🗂️ <b>Outros boards com fila:</b> <code>{_esc(summary)}</code>"]
    return _finish_view(lines, buttons)


def render_flow_view(ctx: cp.FactoryContext, *, board: str | None = None) -> tuple[str, list[list[dict[str, str]]]]:
    wf = cp.get_workflows(ctx, board=board)
    board_name = str(wf.get("selected_board") or "default")
    loops = wf.get("devsecops") or {}
    by_stage = loops.get("by_stage") or {}
    tasks = [t for t in (wf.get("tasks") or []) if str(t.get("status") or "") not in {"done", "archived"}]

    stage_line = " → ".join(f"{lbl} <b>{by_stage.get(key, 0)}</b>" for key, lbl in _STAGE_LABELS)
    lines = [
        f"🔁 <b>Fluxo DevSecOps &amp; Loops</b> · <code>{_esc(board_name)}</code>",
        _LINE,
        f"• {stage_line}",
        f"• <b>Meso-Loop:</b> CI pendente <code>{loops.get('ci_pending', 0)}</code> · "
        f"CI-fix <code>{loops.get('ci_fix_cards', 0)}</code> (máx. {loops.get('ci_fix_max', 3)}) · "
        f"Review <code>{loops.get('review_loop_cards', 0)}</code> (máx. {loops.get('review_rounds_max', 3)}) · "
        f"Escalados <code>{loops.get('escalated', 0)}</code>",
    ]
    if not tasks:
        lines += ["", "✅ Nenhum cartão ativo em execução ou revisão."]
    else:
        details: list[str] = []
        for t in tasks[:8]:
            st = t.get("devsecops") or {}
            col = str(t.get("status") or "?")
            esc_flag = " ⚠️" if st.get("escalated") else ""
            ci_flag = " ⏳CI" if st.get("ci_pending") else ""
            details.append(
                f"• <b>#{_esc(t.get('id'))}</b> [{_esc(col)} · {_esc(st.get('stage', '?'))}] "
                f"{_esc(_clip(t.get('title'), 60))} — "
                f"CI {st.get('ci_fix_attempts', 0)}/{st.get('ci_fix_max', 3)} · "
                f"Rev {st.get('review_rounds', 0)}/{st.get('review_rounds_max', 3)}{ci_flag}{esc_flag}"
            )
        if len(tasks) > 8:
            details.append(f"… e mais {len(tasks) - 8} cartão(ões). Use /factory_fila.")
        lines += ["", "<blockquote expandable><b>Cartões ativos (" + str(len(tasks)) + ")</b>\n" + "\n".join(details) + "</blockquote>"]

    buttons = [
        [
            {"text": "🔄 Atualizar", "callback_data": _cb("aitown", "v", "flow")},
            {"text": "🔔 Atenção", "callback_data": _cb("aitown", "v", "att", 0)},
            {"text": "⬅️ Painel", "callback_data": _cb("aitown", "v", "home")},
        ]
    ]
    return _finish_view(lines, buttons)


def render_delivery_view(ctx: cp.FactoryContext) -> tuple[str, list[list[dict[str, str]]]]:
    dlv = cp.get_delivery(ctx)
    envs = dlv.get("environments") or {}
    err = (dlv.get("argocd") or {}).get("error")
    lines = ["🚀 <b>Entrega &amp; Runtime (Argo CD)</b>", _LINE]
    if err:
        lines.append(f"⚠️ <b>Argo CD:</b> <code>{_esc(err)}</code>")

    detail_rows: list[str] = []
    for env in ("staging", "production", "platform"):
        info = envs.get(env) or {}
        apps = info.get("applications") or []
        synced = int(info.get("synced") or 0)
        healthy = int(info.get("healthy") or 0)
        icon = "🟢" if (apps and synced == len(apps) and healthy == len(apps)) else ("⚪" if not apps else "🟡")
        lines.append(
            f"{icon} <b>{_esc(env)}:</b> <code>{len(apps)}</code> app(s) · "
            f"Synced <code>{synced}/{len(apps)}</code> · Healthy <code>{healthy}/{len(apps)}</code>"
        )
        for app in apps[:8]:
            rev = str(app.get("revision") or "")[:8]
            ok = app.get("sync") == "Synced" and app.get("health") == "Healthy"
            a_icon = "✅" if ok else "⚠️"
            rev_txt = f" @ <code>{_esc(rev)}</code>" if rev else ""
            detail_rows.append(
                f"{a_icon} <b>{_esc(app.get('name'))}</b> ({_esc(env)}): "
                f"{_esc(app.get('sync'))}/{_esc(app.get('health'))}{rev_txt}"
            )
    if detail_rows:
        lines += ["", "<blockquote expandable><b>Aplicações Argo CD</b>\n" + "\n".join(detail_rows) + "</blockquote>"]

    buttons = [
        [
            {"text": "🔄 Atualizar", "callback_data": _cb("aitown", "v", "del")},
            {"text": "🩺 Probes", "callback_data": _cb("aitown", "v", "prb")},
            {"text": "⬅️ Painel", "callback_data": _cb("aitown", "v", "home")},
        ]
    ]
    return _finish_view(lines, buttons)


def render_metrics_view(ctx: cp.FactoryContext) -> tuple[str, list[list[dict[str, str]]]]:
    m = cp.get_metrics(ctx)
    dora = m.get("dora_sec") or {}
    ci_loops = dora.get("ci_fix_loops") or {}
    rv_loops = dora.get("review_loops") or {}
    sec = dora.get("security") or {}
    vm = m.get("victoriametrics") or {}
    win = dora.get("window_days", 30)

    vm_txt = (
        f"🟢 ONLINE (<code>{vm.get('targets_up')}/{vm.get('targets_total')}</code> targets · <code>{vm.get('k3s_running_pods') or 0}</code> pods)"
        if vm.get("available")
        else f"🔴 <code>{_esc(vm.get('error') or 'indisponível')}</code>"
    )
    lines = [
        f"📈 <b>Métricas DORA+Sec ({win}d)</b>",
        _LINE,
        f"🤖 <b>Zero-Touch:</b> <code>{_num(dora.get('zero_touch_execution_rate_pct'), '%')}</code> · <b>Convergência:</b> <code>{_num(dora.get('loop_convergence_rate_pct'), '%')}</code>",
        f"⏱️ <b>Lead time:</b> <code>{_num(dora.get('lead_time_hours_median'), 'h')}</code> · <b>Deploys/sem:</b> <code>{_num(dora.get('deployment_frequency_per_week'))}</code>",
        f"🛡️ <b>CFR:</b> <code>{_num(dora.get('change_failure_rate_pct'), '%')}</code> · <b>MTTR:</b> <code>{_num(dora.get('mttr_hours_median'), 'h')}</code>",
        f"📦 <b>Entregues ({win}d):</b> <code>{dora.get('delivered_cards', 0)}</code>",
        f"📡 <b>VictoriaMetrics:</b> {vm_txt}",
        "",
        "<blockquote expandable><b>Loops &amp; Segurança</b>\n"
        f"• <b>CI-fix:</b> {ci_loops.get('cards', 0)} cartão(ões) · {ci_loops.get('attempts', 0)} tentativa(s) · {ci_loops.get('escalated', 0)} no limite\n"
        f"• <b>Review:</b> {rv_loops.get('cards', 0)} cartão(ões) · {rv_loops.get('rounds', 0)} rodada(s) · {rv_loops.get('escalated', 0)} no limite\n"
        f"• <b>Sec abertos:</b> sensitive/infra <code>{sec.get('sensitive_or_infra_open', 0)}</code> · gate humano <code>{sec.get('awaiting_human_gate', 0)}</code>"
        "</blockquote>",
    ]
    return _finish_view(lines, [_nav_footer("met")])


def render_probes_view(ctx: cp.FactoryContext) -> tuple[str, list[list[dict[str, str]]]]:
    pr = cp.run_probes(ctx)
    checked = _fmt_brt(pr.get("checked_at"))
    probes = pr.get("probes") or {}
    lines = [
        f"🩺 <b>Health Probes</b> · <code>{_esc(checked)}</code>",
        _LINE,
    ]
    for name, info in probes.items():
        ok = bool(info.get("ok"))
        icon = "✅" if ok else "❌"
        if name == "github" and ok and info.get("limit"):
            detail = f"{info.get('remaining')}/{info.get('limit')} req"
        elif name == "k8s_observer" and ok:
            detail = f"{info.get('applications', 0)} apps Argo CD"
        elif name == "forge" and ok:
            detail = f"{info.get('provider', 'forge')} HTTP {info.get('status_code', 200)}"
        else:
            detail = str(info.get("detail") or info.get("version") or ("ok" if ok else "falhou"))
        lines.append(f"{icon} <b>{_esc(name)}:</b> <code>{_esc(_clip(detail, 80))}</code>")
    buttons = [[
        {"text": "🔄 Rodar Novamente", "callback_data": _cb("aitown", "v", "prb")},
        {"text": "⬅️ Painel", "callback_data": _cb("aitown", "v", "home")},
    ]]
    return _finish_view(lines, buttons)


def render_boards_view(ctx: cp.FactoryContext) -> tuple[str, list[list[dict[str, str]]]]:
    info = cp.list_boards(ctx)
    cur = str(info.get("current") or "default")
    boards = info.get("boards") or []
    lines = [
        "🗂️ <b>Boards Kanban</b>",
        _LINE,
        f"Board ativo: <code>{_esc(cur)}</code>",
        "",
    ]
    buttons: list[list[dict[str, str]]] = []
    row: list[dict[str, str]] = []
    for b in boards[:10]:
        slug = str(b.get("slug") or "")
        if not slug:
            continue
        is_cur = slug == cur
        counts = b.get("counts") or {}
        open_n = sum(int(counts.get(c, 0)) for c in ("triage", "todo", "ready", "running", "review", "blocked"))
        mark = "● " if is_cur else ""
        lines.append(f"{'🟢' if is_cur else '⚪'} <code>{_esc(slug)}</code> — <b>{open_n}</b> aberto(s)")
        row.append({
            "text": f"{mark}{slug}"[:24],
            "callback_data": _cb("aitown", "brd", slug),
        })
        if len(row) == 2:
            buttons.append(row)
            row = []
    if row:
        buttons.append(row)
    buttons.append(_nav_footer("brd"))
    return _finish_view(lines, buttons)


def render_help_view(*, internal_domain: str | None = None) -> tuple[str, list[list[dict[str, str]]]]:
    lines = [
        "❓ <b>Comandos da AI Town Factory</b> (custo zero de tokens)",
        _LINE,
        "📱 <b>Painel &amp; Visão Rápida</b>",
        "• /factory — Abre este painel interativo",
        "• /factory_atencao — Gates, bloqueios e saúde da linha",
        "• /factory_fila — Fila Kanban com botões de ação",
        "• /factory_fluxo — Estágios DevSecOps e Meso-Loops",
        "• /factory_entrega — Apps em staging, prod e plataforma",
        "• /factory_metricas — KPIs DORA+Sec e VictoriaMetrics",
        "",
        "🛠️ <b>Operação &amp; Criação</b>",
        "• /factory_launch <code>&lt;tpl&gt; &lt;repo|-&gt; | &lt;resumo&gt;</code>",
        "• /factory <code>migrate &lt;URL HTTPS&gt;</code> — migrar sem onboarding",
        "• /factory_launch <code>repo-onboarding owner/repo | resumo</code> — onboarding separado",
        "• /factory_card <code>&lt;engineer|reviewer&gt; | &lt;título&gt;</code>",
        "• /factory_board <code>[slug]</code> · /factory_probe",
        "",
        "<i>Dica: os comandos restantes (approve, unblock, promote, archive, dispatch, pause, resume) continuam funcionando via texto ou pelos botões dos cards.</i>",
    ]
    buttons: list[list[dict[str, str]]] = [[{"text": "🏭 Abrir Painel", "callback_data": _cb("aitown", "v", "home")}]]
    if url_btn := _safe_url_btn("🌐 Painel Web (Tailnet)", _dashboard_url(internal_domain)):
        buttons.append([url_btn])
    return _finish_view(lines, buttons)


def render_confirm_view(
    action_kind: str,
    task_id: str,
    src: str,
    page: int,
    *,
    title: str = "",
    target_code: str | None = None,
    tpl_label: str = "feature-slice",
) -> tuple[str, list[list[dict[str, str]]]]:
    tok = _encode_ref(task_id)
    cancel_cb = _cb("aitown", "v", src, page) if src in {"att", "q"} else _cb("aitown", "v", "home")
    if action_kind == "aiw":
        target = ig.resolve_scoped_target_code(target_code)
        if target is None:
            raise ValueError("alvo de instrução inválido")
        lines = [
            "🔐 <b>Confirmar autorização de escrita?</b>",
            _LINE,
            f"Autorizar edição de <code>{_esc(target)}</code> exclusivamente no workspace do cartão <b>#{_esc(task_id)}</b>?",
        ]
        if title:
            lines.append(f"<i>{_esc(_clip(title, 120))}</i>")
        lines.append("A mudança continua passando por <b>Draft PR</b>, revisão independente e <b>merge humano</b>.")
        buttons = [[
            {"text": "🔐 Confirmar e retomar", "callback_data": _cb("aitown", "do", "aiw", tok, src, page, target_code)},
            {"text": "↩️ Cancelar", "callback_data": cancel_cb},
        ]]
        return _finish_view(lines, buttons)

    if action_kind == "fup":
        lines = [
            "🚀 <b>Confirmar próximo card</b>",
            _LINE,
            f"Criar um <b>{_esc(tpl_label)}</b> a partir do onboarding <b>#{_esc(task_id)}</b> e despachar?",
        ]
        if title:
            lines.append(f"<i>{_esc(_clip(title, 120))}</i>")
        buttons = [[
            {"text": "🚀 Confirmar próximo card", "callback_data": _cb("aitown", "do", "fup", tok, src, page)},
            {"text": "↩️ Cancelar", "callback_data": cancel_cb},
        ]]
        return _finish_view(lines, buttons)

    is_approve = action_kind == "app"
    verb = "Aprovar e concluir" if is_approve else "Arquivar"
    emoji = "✅" if is_approve else "🗄️"
    lines = [
        f"{emoji} <b>Confirmar ação?</b>",
        _LINE,
        f"Você deseja <b>{verb}</b> o cartão <b>#{_esc(task_id)}</b>?",
    ]
    if title:
        lines.append(f"<i>{_esc(_clip(title, 120))}</i>")
    buttons = [[
        {"text": f"{emoji} Confirmar", "callback_data": _cb("aitown", "do", action_kind, tok, src, page)},
        {"text": "↩️ Cancelar", "callback_data": cancel_cb},
    ]]
    return _finish_view(lines, buttons)


def render_text_result_card(title: str, plain_text: str) -> tuple[str, list[list[dict[str, str]]]]:
    body = _esc((plain_text or "").strip())
    lines = [
        f"🏭 <b>{_esc(title)}</b>",
        _LINE,
        body or "Sem saída.",
    ]
    return _finish_view(lines, [[{"text": "🏭 Abrir Painel", "callback_data": _cb("aitown", "v", "home")}]])


# ------------------------------------------------------------------ Authorization & ForceReply notes


def _parse_allowed_ids(raw: str) -> set[str]:
    return {part.strip() for part in str(raw or "").split(",") if part.strip()}


def is_authorized_telegram_user(
    user_id: str | int | None,
    *,
    chat_id: str | int | None = None,
    chat_type: str | None = "private",
    thread_id: str | None = None,
    user_name: str | None = None,
    adapter: Any = None,
    hermes_root: Path | None = None,
) -> bool:
    """Fail-closed authorization matching Hermes Telegram adapter allowlist."""
    uid = str(user_id or "").strip()
    if not uid:
        return False
    cb_auth = getattr(adapter, "_is_callback_user_authorized", None)
    if callable(cb_auth):
        try:
            return bool(
                cb_auth(
                    uid,
                    chat_id=str(chat_id) if chat_id is not None else uid,
                    chat_type=str(chat_type or "private"),
                    thread_id=thread_id,
                    user_name=user_name,
                )
            )
        except Exception:
            logger.debug("adapter callback auth failed; falling back to env check", exc_info=True)

    allowed = _parse_allowed_ids(os.environ.get("TELEGRAM_ALLOWED_USERS", ""))
    root = Path(hermes_root) if hermes_root is not None else cp.resolve_hermes_root()
    for candidate in (root / "profiles" / "architect-lead" / ".env", root / ".env"):
        if candidate.is_file():
            val = panel_core._read_env_secret_in_memory(candidate, ("TELEGRAM_ALLOWED_USERS",))
            if val:
                allowed |= _parse_allowed_ids(val)
    return "*" in allowed or uid in allowed


def register_pending_note(
    chat_id: str | int,
    user_id: str | int,
    *,
    task_id: str,
    action: str = "request_changes",
    src: str = "att",
    page: int = 0,
    prompt_message_id: int | None = None,
    ttl_seconds: float = PENDING_NOTE_TTL_SECONDS,
) -> None:
    key = (str(chat_id), str(user_id))
    with _PENDING_LOCK:
        _PENDING_NOTES[key] = PendingNote(
            task_id=task_id,
            action=action,
            src=src,
            page=page,
            prompt_message_id=prompt_message_id,
            expires_at=time.monotonic() + max(1.0, ttl_seconds),
        )


def has_pending_note(
    chat_id: str | int,
    user_id: str | int,
    *,
    reply_to_message_id: int | None = None,
    text: str | None = None,
) -> bool:
    key = (str(chat_id), str(user_id))
    now = time.monotonic()
    with _PENDING_LOCK:
        entry = _PENDING_NOTES.get(key)
        if entry is None:
            return False
        if now > entry.expires_at:
            _PENDING_NOTES.pop(key, None)
            return False
        if (text or "").strip().lower() == "cancelar":
            return True
        if entry.prompt_message_id is None:
            return True
        return reply_to_message_id == entry.prompt_message_id


def consume_pending_note(
    chat_id: str | int,
    user_id: str | int,
    text: str,
    *,
    reply_to_message_id: int | None = None,
) -> tuple[str, dict[str, Any] | None]:
    key = (str(chat_id), str(user_id))
    now = time.monotonic()
    with _PENDING_LOCK:
        entry = _PENDING_NOTES.get(key)
        if entry is None:
            return "none", None
        if now > entry.expires_at:
            _PENDING_NOTES.pop(key, None)
            return "none", None
        clean = (text or "").strip()
        if clean.lower() == "cancelar":
            _PENDING_NOTES.pop(key, None)
            return "cancelled", {"src": entry.src, "page": entry.page, "task_id": entry.task_id}
        if entry.prompt_message_id is not None and reply_to_message_id != entry.prompt_message_id:
            return "none", None
        if not clean:
            return "empty", None
        _PENDING_NOTES.pop(key, None)
        return "apply", {
            "task_id": entry.task_id,
            "action": entry.action,
            "note": clean,
            "src": entry.src,
            "page": entry.page,
        }


# ------------------------------------------------------------------ Callback & slash command routing


def _render_source_view(ctx: cp.FactoryContext, src: str, page: int, *, internal_domain: str | None = None) -> tuple[str, list[list[dict[str, str]]]]:
    if src == "q":
        return render_queue_view(ctx, page=page)
    if src == "home":
        return render_home_view(ctx, internal_domain=internal_domain)
    return render_attention_view(ctx, page=page)


def _find_card_title(ctx: cp.FactoryContext, task_id: str) -> str:
    try:
        q = cp.get_queue(ctx, all_boards=True)
        for col_items in (q.get("columns") or {}).values():
            for item in col_items:
                if str(item.get("id") or "") == task_id:
                    return str(item.get("title") or "")
    except Exception:
        pass
    return ""


def _find_onboarding_card(ctx: cp.FactoryContext, task_id: str) -> tuple[str | None, dict[str, Any]]:
    """Locate an onboarding card on any board (current first): callbacks carry no board and the card may be `done`."""
    try:
        listing = cp.list_boards(ctx)
        current = str(listing.get("current") or "")
        slugs = [str(b.get("slug") or "") for b in listing.get("boards") or []]
        for slug in sorted((s for s in slugs if s), key=lambda s: s != current):
            for card in cp._kanban(ctx).snapshot(board=slug).get("tasks") or []:
                if (
                    str(card.get("id") or "") == task_id
                    and str(card.get("workflow_template_id") or "").strip().lower() == "repo-onboarding"
                ):
                    return slug, card
    except Exception:
        logger.warning("lookup do cartão de onboarding %s falhou", task_id, exc_info=True)
    return None, {}


def _launch_followup_outcome(ctx: cp.FactoryContext, task_id: str, src: str, page: int) -> CallbackOutcome:
    try:
        board, _card = _find_onboarding_card(ctx, task_id)
        res = cp.boards.launch_post_onboarding_followup(
            ctx, task_id=task_id, board=board, actor="operator (telegram)", auto_dispatch=True
        )
        if res.get("already_exists"):
            existing = res.get("card") or {}
            toast = f"ℹ️ Próximo card já existe: #{existing.get('id')}"
            text = f"{toast} ({existing.get('status')}).\nNenhum cartão novo foi criado."
        else:
            created = ((res.get("launched") or {}).get("cards") or [{}])[0]
            toast = f"🚀 Próximo card criado: #{created.get('id')}"
            text = f"{toast}\n{res['followup']['summary']}\nRepo: {res['followup']['repo']}"
    except Exception as exc:
        toast = f"⚠️ {_clip(exc, 110)}"
        text = f"⚠️ Não foi possível iniciar o próximo card.\n{_clip(exc, 600)}"
    html_text, buttons = render_text_result_card("Próximo card", text)
    buttons.insert(0, [{"text": "↩️ Voltar", "callback_data": _cb("aitown", "v", src, page)}])
    return CallbackOutcome(html_text, buttons, toast=guards.redact(toast))


def handle_callback_data(
    ctx: cp.FactoryContext,
    data: str,
    *,
    internal_domain: str | None = None,
) -> CallbackOutcome:
    """Route `aitown:*` inline keyboard callback queries purely synchronously."""
    parts = str(data or "").split(":")
    if len(parts) < 2 or parts[0] != "aitown":
        return CallbackOutcome(*render_home_view(ctx, internal_domain=internal_domain), toast="Ação desconhecida")

    kind = parts[1]
    if kind == "noop":
        return CallbackOutcome("", [], toast="", mode="noop")

    if kind == "v":
        view = parts[2] if len(parts) > 2 else "home"
        page = int(parts[3]) if len(parts) > 3 and parts[3].lstrip("-").isdigit() else 0
        view_map: dict[str, Callable[[], tuple[str, list[list[dict[str, str]]]]]] = {
            "home": lambda: render_home_view(ctx, internal_domain=internal_domain),
            "att": lambda: render_attention_view(ctx, page=page),
            "q": lambda: render_queue_view(ctx, page=page),
            "flow": lambda: render_flow_view(ctx),
            "del": lambda: render_delivery_view(ctx),
            "met": lambda: render_metrics_view(ctx),
            "prb": lambda: render_probes_view(ctx),
            "brd": lambda: render_boards_view(ctx),
            "hlp": lambda: render_help_view(internal_domain=internal_domain),
        }
        renderer = view_map.get(view, view_map["home"])
        return CallbackOutcome(*renderer())

    if kind == "act" and len(parts) > 2 and parts[2] == "dispatch":
        try:
            res = cp.nudge_dispatcher(ctx)
            d = res.get("dispatch") if isinstance(res.get("dispatch"), dict) else {}
            raw_sp = d.get("spawned")
            sp_n = len(raw_sp) if isinstance(raw_sp, list) else int(raw_sp or 0)
            toast = f"⚡ Dispatch: {sp_n} iniciado(s), {int(d.get('promoted') or 0)} promovido(s)"
        except Exception as exc:
            toast = f"⚠️ Dispatch falhou: {_clip(exc, 80)}"
        return CallbackOutcome(*render_home_view(ctx, internal_domain=internal_domain), toast=guards.redact(toast))

    if kind == "brd" and len(parts) > 2:
        slug = _decode_ref(parts[2])
        try:
            res = cp.switch_board(ctx, slug)
            toast = f"🗂️ Board ativo: {res.get('current', slug)}"
        except Exception as exc:
            toast = f"⚠️ {_clip(exc, 80)}"
        return CallbackOutcome(*render_home_view(ctx, internal_domain=internal_domain), toast=guards.redact(toast))

    if kind == "ask" and len(parts) >= 5:
        op, tok, src = parts[2], parts[3], parts[4]
        page = int(parts[5]) if len(parts) > 5 and parts[5].isdigit() else 0
        task_id = _decode_ref(tok)
        target_code: str | None = None
        if op == "aiw":
            target_code = parts[6] if len(parts) >= 7 else None
            if ig.resolve_scoped_target_code(target_code) is None:
                return CallbackOutcome(
                    *render_home_view(ctx, internal_domain=internal_domain),
                    toast="⚠️ Alvo de instrução inválido",
                )
        tpl_label = "feature-slice"
        if op == "fup":
            followup = gb.extract_post_onboarding_followup(_find_onboarding_card(ctx, task_id)[1])
            tpl_label = (followup or {}).get("template_id") or tpl_label
            title = followup["summary"] if followup else ""
        else:
            title = _find_card_title(ctx, task_id)
        return CallbackOutcome(*render_confirm_view(op, task_id, src, page, title=title, target_code=target_code, tpl_label=tpl_label))

    if kind == "note" and len(parts) >= 5 and parts[2] == "chg":
        tok, src = parts[3], parts[4]
        page = int(parts[5]) if len(parts) > 5 and parts[5].isdigit() else 0
        task_id = _decode_ref(tok)
        prompt_html = (
            f"✏️ <b>Solicitar ajustes em #{_esc(task_id)}</b>\n"
            "Responda esta mensagem escrevendo o que deve ser ajustado "
            "(ou envie <code>cancelar</code>)."
        )
        return CallbackOutcome(
            html_text=guards.redact(prompt_html),
            buttons=[],
            toast="✏️ Envie o motivo como resposta",
            mode="prompt_note",
            note_action="request_changes",
            task_id=task_id,
            src=src,
            page=page,
        )

    if kind == "do" and len(parts) >= 5:
        op, tok, src = parts[2], parts[3], parts[4]
        page = int(parts[5]) if len(parts) > 5 and parts[5].isdigit() else 0
        task_id = _decode_ref(tok)
        if op == "fup":
            return _launch_followup_outcome(ctx, task_id, src, page)
        try:
            if op == "app":
                res = cp.transition_card(ctx, task_id=task_id, action="approve_gate", actor="operator (telegram)")
                toast = f"✅ #{task_id} aprovado → {(res.get('card') or {}).get('status', 'done')}"
            elif op == "unb":
                res = cp.transition_card(ctx, task_id=task_id, action="unblock", actor="operator (telegram)")
                toast = f"🔓 #{task_id} destravado → {(res.get('card') or {}).get('status', 'ready')}"
            elif op == "rev":
                cp.transition_card(
                    ctx, task_id=task_id, action="request_review", auto_dispatch=True, actor="operator (telegram)"
                )
                toast = f"🔍 #{task_id} enviado para review"
            elif op == "aiw":
                target = ig.resolve_scoped_target_code(parts[6] if len(parts) >= 7 else None)
                if target is None:
                    toast = "⚠️ Alvo de instrução inválido"
                else:
                    res = cp.transition_card(
                        ctx,
                        task_id=task_id,
                        action="unblock",
                        allow_instruction_write=[target],
                        auto_dispatch=True,
                        actor="operator (telegram)",
                    )
                    toast = f"🔐 #{task_id} autorizado ({target}) → {(res.get('card') or {}).get('status', 'ready')}"
            elif op == "arc":
                cp.transition_card(
                    ctx, task_id=task_id, action="archive", note="Arquivado via Telegram", actor="operator (telegram)"
                )
                toast = f"🗄️ #{task_id} arquivado"
            elif op == "pme":
                cp.transition_card(
                    ctx, task_id=task_id, action="promote", assignee="engineer", auto_dispatch=True, actor="operator (telegram)"
                )
                toast = f"🚀 #{task_id} promovido (engineer)"
            elif op == "pmr":
                cp.transition_card(
                    ctx, task_id=task_id, action="promote", assignee="reviewer", auto_dispatch=True, actor="operator (telegram)"
                )
                toast = f"🔍 #{task_id} promovido (reviewer)"
            elif op == "unl":
                cp.transition_card(
                    ctx, task_id=task_id, action="promote", unlink_parents=True, auto_dispatch=True, actor="operator (telegram)"
                )
                toast = f"🔗 #{task_id} desvinculado e promovido"
            else:
                toast = "⚠️ Operação inválida"
        except Exception as exc:
            toast = f"⚠️ {_clip(exc, 110)}"
        return CallbackOutcome(*_render_source_view(ctx, src, page, internal_domain=internal_domain), toast=guards.redact(toast))

    return CallbackOutcome(*render_home_view(ctx, internal_domain=internal_domain), toast="⚠️ Botão inválido")


def handle_telegram_command(
    ctx: cp.FactoryContext,
    command_name: str,
    raw_args: str = "",
    *,
    internal_domain: str | None = None,
) -> tuple[str, list[list[dict[str, str]]]]:
    """Route `/factory` and `/factory_*` commands to rich HTML views or wrapped CLI outputs."""
    clean_cmd = str(command_name or "factory").strip().lstrip("/").lower().replace("-", "_")
    args = (raw_args or "").strip()

    subcmd = ""
    rest_args = args
    if clean_cmd == "factory":
        tokens = args.split()
        if tokens:
            subcmd = tokens[0].lower().replace("-", "_")
            rest_args = " ".join(tokens[1:]).strip()
    elif clean_cmd.startswith("factory_"):
        subcmd = clean_cmd[len("factory_") :]

    if subcmd in {"", "status", "s"} and not rest_args:
        return render_home_view(ctx, internal_domain=internal_domain)
    if subcmd in {"atencao", "atenção", "attention"}:
        board_arg = rest_args.split()[0] if rest_args else None
        return render_attention_view(ctx, board=board_arg, page=0)
    if subcmd in {"fila", "queue", "cards"}:
        tokens = rest_args.split()
        all_boards = any(t.lower() in {"all", "--all", "todos"} for t in tokens)
        board_tokens = [t for t in tokens if t.lower() not in {"all", "--all", "todos"}]
        return render_queue_view(ctx, board=board_tokens[0] if board_tokens else None, all_boards=all_boards)
    if subcmd in {"fluxo", "flow", "loops"}:
        return render_flow_view(ctx, board=rest_args.split()[0] if rest_args else None)
    if subcmd in {"entrega", "delivery"}:
        return render_delivery_view(ctx)
    if subcmd in {"metricas", "métricas", "metrics"}:
        return render_metrics_view(ctx)
    if subcmd == "probe":
        return render_probes_view(ctx)
    if subcmd == "board" and not rest_args:
        return render_boards_view(ctx)
    if subcmd in {"help", "h", "?"}:
        return render_help_view(internal_domain=internal_domain)

    combined = f"{subcmd.replace('_', '-')} {rest_args}".strip() if subcmd else rest_args
    out = tools.handle_factory_slash_command(combined, hermes_root=ctx.hermes_root)
    return render_text_result_card(f"/factory {subcmd or 'comando'}", out)


# ------------------------------------------------------------------ Proactive interactive Action Cards


def _load_notify_state(path: Path) -> dict[str, float]:
    if not path.is_file():
        return {}
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
        if isinstance(raw, dict):
            return {str(k): float(v) for k, v in raw.items()}
    except Exception:
        pass
    return {}


def _save_notify_state(path: Path, state: dict[str, float]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(".tmp")
    fd = os.open(str(tmp), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as handle:
        json.dump(state, handle, ensure_ascii=False, sort_keys=True)
    os.chmod(str(tmp), 0o600)
    os.replace(str(tmp), str(path))


def _link_preview_kwargs(telegram_mod: Any) -> dict[str, Any]:
    """Use PTB v21+ LinkPreviewOptions when available, falling back for minimal stubs."""
    lpo = getattr(telegram_mod, "LinkPreviewOptions", None)
    if lpo is not None:
        return {"link_preview_options": lpo(is_disabled=True)}
    return {"disable_web_page_preview": True}


def _default_proactive_send(chat_id: str, html_text: str, buttons: list[list[dict[str, str]]]) -> bool:
    runtime = get_live_telegram_runtime()
    if runtime is None:
        return False
    bot, _adapter, loop = runtime
    if bot is None or loop is None or getattr(loop, "is_closed", lambda: True)():
        return False
    import telegram
    from telegram import InlineKeyboardButton, InlineKeyboardMarkup

    markup = _build_markup(buttons, InlineKeyboardButton, InlineKeyboardMarkup)
    target_chat: int | str = int(chat_id) if str(chat_id).lstrip("-").isdigit() else str(chat_id)
    coro = bot.send_message(
        chat_id=target_chat,
        text=html_text,
        parse_mode="HTML",
        reply_markup=markup,
        **_link_preview_kwargs(telegram),
    )
    fut = asyncio.run_coroutine_threadsafe(coro, loop)
    fut.result(timeout=15)
    return True


def notify_pending_actions(
    ctx: cp.FactoryContext,
    *,
    board: str | None = None,
    sender: Callable[[str, str, list[list[dict[str, str]]]], bool] | None = None,
) -> dict[str, Any]:
    """Emit deduplicated proactive HTML Action Cards for newly blocked/parked cards."""
    if os.environ.get("AITOWN_TELEGRAM_ACTION_CARDS", "1").strip().lower() in {"0", "false", "no", "off"}:
        return {"sent": 0, "skipped": "disabled"}

    send_fn = sender
    if send_fn is None:
        if get_live_telegram_runtime() is None:
            return {"sent": 0, "skipped": "runtime_unavailable"}
        send_fn = _default_proactive_send

    target = panel_core._resolve_telegram_notify_target(ctx.hermes_root)
    if target is None:
        return {"sent": 0, "skipped": "no_target"}
    chat_id, _ = target

    att = cp.get_attention(ctx, board=board)
    target_board = str(att.get("board") or board or "default")
    needs = att.get("needs_you") or []
    parked = att.get("parked_queue") or []

    dr_by_id: dict[str, dict[str, Any]] = {}
    if needs:
        try:
            dr_res = cp.get_decision_requests(ctx, board=target_board)
            dr_by_id = {str(d.get("task_id")): d for d in (dr_res.get("decision_requests") or []) if d.get("task_id")}
        except Exception:
            dr_by_id = {}

    active_cards: list[tuple[str, str, list[list[dict[str, str]]]]] = []
    active_keys: set[str] = set()

    for item in needs:
        tid = str(item.get("task_id") or "")
        if not tid:
            continue
        item_board = str(item.get("board") or target_board)
        key = f"need:{item_board}:{tid}:{item.get('status')}:{item.get('decision_kind')}"
        active_keys.add(key)
        lines, btns = _attention_card_html_and_buttons(
            item,
            board=item_board,
            src="att",
            page=0,
            total=len(needs),
            extra=dr_by_id.get(tid),
            proactive=True,
        )
        btns.append([{"text": "🏭 Abrir Painel", "callback_data": _cb("aitown", "v", "home")}])
        html_text, clean_btns = _finish_view(lines, btns)
        active_cards.append((key, html_text, clean_btns))

    for item in parked:
        tid = str(item.get("task_id") or "")
        if not tid:
            continue
        bp = item.get("blocking_parents") or []
        bp_key = ",".join(sorted(str(p.get("id") or "") for p in bp))
        key = f"park:{target_board}:{tid}:{item.get('status')}:{bp_key}"
        active_keys.add(key)
        st = str(item.get("status") or "").lower()
        who = str(item.get("assignee") or "sem dono")
        age_txt = _fmt_age(item.get("age_hours"))
        lines = [
            f"📋 <b>Cartão estacionado</b> · {_esc(_STATUS_BADGES.get(st, st.upper()))} · <code>{_esc(target_board)}</code>",
            _LINE,
            f"🏷️ <b>#{_esc(tid)}</b> (<code>{_esc(who)}</code>){' · ' + age_txt if age_txt else ''}",
            f"<b>{_esc(_clip(item.get('title') or tid, 140))}</b>",
        ]
        if item.get("parked_reason"):
            lines += ["", f"💬 {_esc(_clip(item.get('parked_reason'), 240))}"]
        if bp:
            parents_txt = ", ".join(f"#{p.get('id')} ({p.get('status')})" for p in bp[:3])
            lines.append(f"⏳ Aguardando pai(s): <code>{_esc(parents_txt)}</code>")
        btns = _parked_card_buttons(item, src="q", page=0)
        btns.append([{"text": "🏭 Abrir Painel", "callback_data": _cb("aitown", "v", "home")}])
        html_text, clean_btns = _finish_view(lines, btns)
        active_cards.append((key, html_text, clean_btns))

    state_path = ctx.hermes_root / NOTIFY_STATE_FILENAME
    sent_keys: list[str] = []
    with _NOTIFY_LOCK:
        state = _load_notify_state(state_path)
        # `merged:` keys are one-shot events owned by `notify_merged_card_completed`, never "active" cards.
        pruned = {k: v for k, v in state.items() if k in active_keys or k.startswith("merged:")}
        changed = len(pruned) != len(state)
        state = pruned

        for key, html_text, clean_btns in active_cards:
            if key in state:
                continue
            if len(sent_keys) >= MAX_PROACTIVE_PER_TICK:
                break
            try:
                if send_fn(chat_id, html_text, clean_btns):
                    state[key] = time.time()
                    sent_keys.append(key)
                    changed = True
            except Exception:
                logger.exception("proactive Telegram Action Card failed for %s", key)
        if changed:
            try:
                _save_notify_state(state_path, state)
            except Exception:
                logger.exception("failed persisting %s", state_path)

    return {"sent": len(sent_keys), "keys": sent_keys, "active": len(active_cards)}


def notify_merged_card_completed(
    ctx: cp.FactoryContext,
    *,
    board: str | None,
    task: dict[str, Any],
    merged_info: dict[str, Any],
    sender: Callable[[str, str, list[list[dict[str, str]]]], bool] | None = None,
) -> bool:
    """Send one card per merged PR, offering the next slice when the onboarding card declares one."""
    if os.environ.get("AITOWN_TELEGRAM_ACTION_CARDS", "1").strip().lower() in {"0", "false", "no", "off"}:
        return False
    send_fn = sender
    if send_fn is None:
        if get_live_telegram_runtime() is None:
            return False
        send_fn = _default_proactive_send
    target = panel_core._resolve_telegram_notify_target(ctx.hermes_root)
    if target is None:
        return False
    chat_id, _ = target

    tid = str(merged_info.get("task_id") or task.get("id") or "")
    board_slug = str(board or "default")
    pr_number = merged_info.get("pr_number")
    sha = str(merged_info.get("merged_commit_sha") or "")
    lines = [
        f"✅ <b>PR #{_esc(pr_number)} mesclado — cartão concluído</b>",
        _LINE,
        f"📦 <code>{_esc(merged_info.get('repo'))}</code> · <code>{_esc(board_slug)}</code>",
        f"🏷️ <b>#{_esc(tid)}</b> {_esc(_clip(task.get('title') or tid, 140))}",
        f"🔖 Commit: <code>{_esc(sha[:10] or '?')}</code>",
        f"🔗 Dependentes promovidos: {int(merged_info.get('promoted_dependents') or 0)}",
    ]
    buttons: list[list[dict[str, str]]] = []
    if followup := gb.extract_post_onboarding_followup(task):
        lines += ["", f"➡️ <b>Próximo objetivo:</b> {_esc(followup['summary'])}"]
        buttons.append([
            {"text": "🚀 Iniciar próximo card", "callback_data": _cb("aitown", "ask", "fup", _encode_ref(tid), "att", 0)}
        ])
    buttons.append([{"text": "🏭 Abrir Painel", "callback_data": _cb("aitown", "v", "home")}])
    html_text, clean_btns = _finish_view(lines, buttons)

    key = f"merged:{board_slug}:{tid}:{pr_number}"
    state_path = ctx.hermes_root / NOTIFY_STATE_FILENAME
    with _NOTIFY_LOCK:
        state = _load_notify_state(state_path)
        if key in state or not send_fn(chat_id, html_text, clean_btns):
            return False
        state[key] = time.time()
        merged_keys = sorted((k for k in state if k.startswith("merged:")), key=state.__getitem__, reverse=True)
        for stale in merged_keys[MAX_MERGED_NOTIFY_KEYS:]:
            del state[stale]
        _save_notify_state(state_path, state)
    return True


# ------------------------------------------------------------------ Lazy PTB wiring (gateway runtime)


def _build_markup(buttons: list[list[dict[str, str]]], button_cls: Any, markup_cls: Any) -> Any:
    if not buttons:
        return None
    rows: list[list[Any]] = []
    for row in buttons:
        btns: list[Any] = []
        for btn in row:
            if "url" in btn:
                btns.append(button_cls(text=btn["text"], url=btn["url"]))
            else:
                btns.append(button_cls(text=btn["text"], callback_data=btn["callback_data"]))
        if btns:
            rows.append(btns)
    return markup_cls(rows) if rows else None


def _app_registry() -> tuple[weakref.WeakSet[Any], set[int]]:
    reg = getattr(sys, _INSTALLED_ATTR, None)
    if isinstance(reg, tuple) and len(reg) == 2:
        return reg
    reg = (weakref.WeakSet(), set())
    setattr(sys, _INSTALLED_ATTR, reg)
    return reg


def _is_app_installed(native: Any) -> bool:
    with _INSTALL_LOCK:
        weak_apps, id_apps = _app_registry()
        try:
            if native in weak_apps:
                return True
        except TypeError:
            pass
        return id(native) in id_apps


def _mark_app_installed(native: Any) -> None:
    with _INSTALL_LOCK:
        weak_apps, id_apps = _app_registry()
        try:
            weak_apps.add(native)
        except TypeError:
            id_apps.add(id(native))


def install_telegram_handlers(native: Any, adapter: Any) -> None:
    """Register interactive `/factory*`, `aitown:*` callbacks, and ForceReply note handlers on PTB Application."""
    if not tools.is_lead_profile():
        return
    if _is_app_installed(native):
        return

    import telegram
    from telegram import ForceReply, InlineKeyboardButton, InlineKeyboardMarkup
    from telegram.error import BadRequest
    from telegram.ext import CallbackQueryHandler, CommandHandler, MessageHandler, filters
    lp_kwargs = _link_preview_kwargs(telegram)

    try:
        loop = asyncio.get_running_loop()
    except RuntimeError:
        loop = None
    set_live_telegram_runtime(getattr(native, "bot", None), adapter, loop)

    def _ctx() -> cp.FactoryContext:
        return cp.FactoryContext(hermes_root=cp.resolve_hermes_root())

    def _update_auth(update: Any) -> bool:
        user = getattr(update, "effective_user", None)
        chat = getattr(update, "effective_chat", None)
        msg = getattr(update, "effective_message", None)
        tid_val = getattr(msg, "message_thread_id", None)
        return is_authorized_telegram_user(
            getattr(user, "id", None),
            chat_id=getattr(chat, "id", None),
            chat_type=getattr(chat, "type", "private"),
            thread_id=str(tid_val) if tid_val is not None else None,
            user_name=getattr(user, "username", None),
            adapter=adapter,
        )

    async def _on_command(update: Any, context: Any) -> None:
        if not _update_auth(update):
            return
        try:
            set_live_telegram_runtime(getattr(native, "bot", None), adapter, asyncio.get_running_loop())
        except RuntimeError:
            pass
        msg = getattr(update, "effective_message", None)
        if msg is None:
            return
        raw_text = str(getattr(msg, "text", "") or "").strip()
        head = raw_text.split(None, 1)[0] if raw_text else "/factory"
        cmd_name = head.split("@", 1)[0].lstrip("/")
        raw_args = raw_text.split(None, 1)[1] if len(raw_text.split(None, 1)) > 1 else ""
        try:
            html_text, btns = await asyncio.to_thread(handle_telegram_command, _ctx(), cmd_name, raw_args)
        except Exception as exc:
            html_text, btns = render_text_result_card("Erro na Factory", str(exc))
        await msg.reply_text(
            html_text,
            parse_mode="HTML",
            reply_markup=_build_markup(btns, InlineKeyboardButton, InlineKeyboardMarkup),
            **lp_kwargs,
        )

    async def _on_callback(update: Any, context: Any) -> None:
        query = getattr(update, "callback_query", None)
        if query is None:
            return
        if not _update_auth(update):
            await query.answer("⛔ Acesso restrito ao operador autorizado.", show_alert=True)
            return
        try:
            set_live_telegram_runtime(getattr(native, "bot", None), adapter, asyncio.get_running_loop())
        except RuntimeError:
            pass
        data = str(getattr(query, "data", "") or "")
        outcome = await asyncio.to_thread(handle_callback_data, _ctx(), data)
        if outcome.mode == "noop":
            await query.answer(outcome.toast or None)
            return
        if outcome.mode == "prompt_note" and outcome.task_id:
            await query.answer(outcome.toast or "✏️ Envie os detalhes como resposta")
            msg = getattr(query, "message", None)
            user = getattr(query, "from_user", None) or getattr(update, "effective_user", None)
            chat = getattr(update, "effective_chat", None)
            if msg is not None and user is not None and chat is not None:
                sent = await msg.reply_text(
                    outcome.html_text,
                    parse_mode="HTML",
                    reply_markup=ForceReply(selective=True, input_field_placeholder="Descreva os ajustes…"),
                )
                register_pending_note(
                    chat.id,
                    user.id,
                    task_id=outcome.task_id,
                    action=outcome.note_action or "request_changes",
                    src=outcome.src,
                    page=outcome.page,
                    prompt_message_id=getattr(sent, "message_id", None),
                )
            return

        await query.answer(outcome.toast or None)
        markup = _build_markup(outcome.buttons, InlineKeyboardButton, InlineKeyboardMarkup)
        try:
            await query.edit_message_text(
                outcome.html_text,
                parse_mode="HTML",
                reply_markup=markup,
                **lp_kwargs,
            )
        except BadRequest as exc:
            if "not modified" not in str(exc).lower():
                logger.warning("Telegram edit_message_text failed: %s", exc)

    class _PendingNoteFilter(filters.MessageFilter):
        def filter(self, message: Any) -> bool:
            if not message or not getattr(message, "text", None):
                return False
            if str(message.text).lstrip().startswith("/"):
                return False
            user = getattr(message, "from_user", None)
            chat = getattr(message, "chat", None)
            if user is None or chat is None:
                return False
            reply = getattr(message, "reply_to_message", None)
            reply_id = getattr(reply, "message_id", None) if reply is not None else None
            return has_pending_note(chat.id, user.id, reply_to_message_id=reply_id, text=message.text)

    async def _on_pending_note(update: Any, context: Any) -> None:
        if not _update_auth(update):
            return
        msg = getattr(update, "effective_message", None)
        user = getattr(update, "effective_user", None)
        chat = getattr(update, "effective_chat", None)
        if msg is None or user is None or chat is None:
            return
        reply = getattr(msg, "reply_to_message", None)
        reply_id = getattr(reply, "message_id", None) if reply is not None else None
        status, info = consume_pending_note(chat.id, user.id, str(msg.text or ""), reply_to_message_id=reply_id)
        if status == "cancelled" and info is not None:
            html_text, btns = await asyncio.to_thread(_render_source_view, _ctx(), info["src"], info["page"])
            await msg.reply_text(
                "↩️ Solicitação de ajuste cancelada.\n\n" + html_text,
                parse_mode="HTML",
                reply_markup=_build_markup(btns, InlineKeyboardButton, InlineKeyboardMarkup),
                **lp_kwargs,
            )
            return
        if status == "apply" and info is not None:
            def _apply() -> tuple[str, str, list[list[dict[str, str]]]]:
                ctx = _ctx()
                cp.transition_card(
                    ctx,
                    task_id=info["task_id"],
                    action=info["action"],
                    note=info["note"],
                    actor="operator (telegram)",
                )
                txt, rows = _render_source_view(ctx, info["src"], info["page"])
                return f"✏️ Ajustes solicitados em #{info['task_id']}.", txt, rows

            try:
                prefix, html_text, btns = await asyncio.to_thread(_apply)
                out_text = _clamp_html(f"{_esc(prefix)}\n\n{html_text}")
            except Exception as exc:
                out_text, btns = render_text_result_card("Falha ao solicitar ajustes", str(exc))
            await msg.reply_text(
                out_text,
                parse_mode="HTML",
                reply_markup=_build_markup(btns, InlineKeyboardButton, InlineKeyboardMarkup),
                **lp_kwargs,
            )

    # Handlers must register on the same group as core catch-alls so Adapter._wire_plugin_handlers hoists them ahead of core.
    native.add_handler(CallbackQueryHandler(_on_callback, pattern=r"^aitown:"))
    for cmd_name, _, _, _ in tools.FACTORY_SLASH_SUBCOMMANDS:
        tg_cmd = cmd_name.replace("-", "_")
        native.add_handler(CommandHandler(tg_cmd, _on_command))
    native.add_handler(MessageHandler(_PendingNoteFilter(), _on_pending_note))
    _mark_app_installed(native)
