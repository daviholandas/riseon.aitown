"""Token / cost budgets for factory cards and profiles (config: `config/budgets.yaml`).

Pure evaluation (`evaluate`) is separated from side effects (`enforce`) so budget breaches can be replayed
offline. Usage is read from Kanban run rows; token columns are matched tolerantly (see `extract_usage`).
Cost is an estimate from the configured price table, never an invoice.

Enforcement layers:
- dispatcher tick (`enforce`): `kanban_block` the offending card(s) with a budget reason, notify the operator,
  and persist the halted profiles/cards in a small state file;
- `pre_tool_call` kill switch (`check_halted`): a halted profile or card may only use Kanban coordination tools.
"""
from __future__ import annotations

import datetime as dt
import json
import logging
import os
import re
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Iterable

try:
    from . import gates_and_blockers as gb
    from .guards import redact
    from .panel_core import _yaml_safe_load
except ImportError:  # pragma: no cover - direct path import
    import gates_and_blockers as gb  # type: ignore
    from guards import redact  # type: ignore
    from panel_core import _yaml_safe_load  # type: ignore

logger = logging.getLogger(__name__)
_SUBJECT_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$")

RISK_CLASSES = ("routine", "feature", "sensitive", "infra")
STATE_FILE = "aitown-budget-state.json"
# Tools a halted worker may still call so it can report and stop cleanly.
HALT_ALLOWED_TOOLS = frozenset({"kanban_block", "kanban_comment", "kanban_show", "kanban_heartbeat"})
_IN_KEYS = ("input_tokens", "tokens_in", "prompt_tokens")
_OUT_KEYS = ("output_tokens", "tokens_out", "completion_tokens")
_TOTAL_KEYS = ("total_tokens", "tokens")
_COST_KEYS = ("cost_usd", "estimated_cost_usd", "cost")


class BudgetConfigError(ValueError):
    pass


def _num(value: Any) -> float | None:
    if isinstance(value, bool) or value is None:
        return None
    try:
        out = float(value)
    except (TypeError, ValueError):
        return None
    return out if out >= 0 else None


def _limit(raw: Any, where: str) -> dict[str, float]:
    if not isinstance(raw, dict):
        raise BudgetConfigError(f"{where}: expected a mapping with max_tokens/max_usd")
    out: dict[str, float] = {}
    for key in ("max_tokens", "max_usd"):
        if key in raw:
            val = _num(raw[key])
            if val is None or val <= 0:
                raise BudgetConfigError(f"{where}.{key}: must be a positive number")
            out[key] = val
    if not out:
        raise BudgetConfigError(f"{where}: needs max_tokens and/or max_usd")
    return out


def validate_config(data: Any) -> dict[str, Any]:
    if not isinstance(data, dict) or data.get("version") != 1:
        raise BudgetConfigError("budgets.yaml: expected a mapping with version: 1")
    cfg: dict[str, Any] = {"enabled": bool(data.get("enabled", True)), "warn_ratio": 0.8}
    ratio = _num(data.get("warn_ratio", 0.8))
    if ratio is None or not 0 < ratio < 1:
        raise BudgetConfigError("budgets.yaml: warn_ratio must be in (0, 1)")
    cfg["warn_ratio"] = ratio
    prices = data.get("prices_per_mtok") or {}
    default = prices.get("default") or {}
    if _num(default.get("input")) is None or _num(default.get("output")) is None:
        raise BudgetConfigError("budgets.yaml: prices_per_mtok.default needs input and output")
    cfg["prices"] = {"default": {"input": float(default["input"]), "output": float(default["output"])},
                     "models": {str(k): {"input": float(v["input"]), "output": float(v["output"])}
                                for k, v in (prices.get("models") or {}).items()}}
    card = data.get("card") or {}
    missing = [r for r in RISK_CLASSES if r not in card]
    if missing:
        raise BudgetConfigError(f"budgets.yaml: card budgets missing risk classes {missing}")
    cfg["card"] = {r: _limit(card[r], f"card.{r}") for r in RISK_CLASSES}
    cfg["profile_daily"] = {str(p): _limit(v, f"profile_daily.{p}") for p, v in (data.get("profile_daily") or {}).items()}
    if not cfg["profile_daily"]:
        raise BudgetConfigError("budgets.yaml: profile_daily must list at least one profile")
    return cfg


def load_config(path: str | Path) -> dict[str, Any]:
    return validate_config(_yaml_safe_load(Path(path).read_text(encoding="utf-8")))


def default_config_path(governance_repo_dir: str | Path) -> Path:
    return Path(governance_repo_dir) / "config" / "budgets.yaml"


@dataclass(frozen=True)
class Usage:
    tokens_in: int = 0
    tokens_out: int = 0
    cost_usd: float = 0.0
    tokens: int = 0

    @property
    def total_tokens(self) -> int:
        return max(self.tokens, self.tokens_in + self.tokens_out)


def _first(row: dict[str, Any], keys: Iterable[str]) -> float | None:
    for key in keys:
        val = _num(row.get(key))
        if val is not None:
            return val
    return None


def estimate_cost(cfg: dict[str, Any], model: str | None, tokens_in: float, tokens_out: float) -> float:
    price = cfg["prices"]["models"].get(str(model or ""), cfg["prices"]["default"])
    return (tokens_in * price["input"] + tokens_out * price["output"]) / 1_000_000.0


def extract_usage(cfg: dict[str, Any], row: dict[str, Any]) -> Usage:
    """Usage of one run row. Token-less rows count as zero; only an explicit cost column overrides the estimate."""
    t_in = _first(row, _IN_KEYS) or 0.0
    t_out = _first(row, _OUT_KEYS) or 0.0
    total = _first(row, _TOTAL_KEYS) or 0.0
    explicit = _first(row, _COST_KEYS)
    if explicit is not None:
        cost = explicit
    elif t_in or t_out:
        cost = estimate_cost(cfg, row.get("model"), t_in, t_out)
    else:  # only a total: price it all as output (pessimistic)
        cost = estimate_cost(cfg, row.get("model"), 0, total)
    return Usage(int(t_in), int(t_out), cost, int(total))


_clock = lambda: dt.datetime.now(dt.timezone.utc).timestamp()  # noqa: E731  (replaced by offline evals / tests)


def set_clock(clock) -> None:
    """Override the time source (epoch seconds); `None` restores the wall clock."""
    global _clock
    _clock = clock or (lambda: dt.datetime.now(dt.timezone.utc).timestamp())


def _day(ts: Any) -> str | None:
    epoch = gb.parse_epoch(ts)
    if epoch is None:
        return None
    return dt.datetime.fromtimestamp(epoch, dt.timezone.utc).strftime("%Y-%m-%d")


def task_risk(task: dict[str, Any]) -> str:
    for cand in (task.get("risk_class"), task.get("risk"), (task.get("devsecops") or {}).get("risk_class"),
                 (task.get("devsecops") or {}).get("risk")):
        if str(cand or "").lower() in RISK_CLASSES:
            return str(cand).lower()
    return "feature"


@dataclass
class Breach:
    scope: str  # "card" | "profile_daily"
    subject: str  # card id or profile name
    metric: str  # "tokens" | "usd"
    used: float
    limit: float
    level: str  # "breach" | "warn"
    detail: str = ""
    risk: str | None = None

    def reason(self) -> str:
        unit = "tokens" if self.metric == "tokens" else "USD (estimated)"
        what = f"card {self.subject}" if self.scope == "card" else f"profile {self.subject} daily"
        return (f"Budget {'exceeded' if self.level == 'breach' else 'warning'}: {what} used {self.used:,.2f} of "
                f"{self.limit:,.2f} {unit}" + (f" ({self.detail})" if self.detail else ""))

    def as_dict(self) -> dict[str, Any]:
        return {"scope": self.scope, "subject": self.subject, "metric": self.metric, "used": self.used,
                "limit": self.limit, "level": self.level, "risk": self.risk, "reason": self.reason()}


@dataclass
class Evaluation:
    breaches: list[Breach] = field(default_factory=list)
    card_usage: dict[str, Usage] = field(default_factory=dict)
    profile_usage: dict[str, Usage] = field(default_factory=dict)

    @property
    def hard(self) -> list[Breach]:
        return [b for b in self.breaches if b.level == "breach"]


def _sum(usages: Iterable[Usage]) -> Usage:
    items = list(usages)
    return Usage(sum(u.tokens_in for u in items), sum(u.tokens_out for u in items),
                 sum(u.cost_usd for u in items), sum(u.total_tokens for u in items))


def _check(scope: str, subject: str, usage: Usage, limits: dict[str, float], warn_ratio: float,
           risk: str | None = None) -> list[Breach]:
    out: list[Breach] = []
    for metric, key, used in (("tokens", "max_tokens", float(usage.total_tokens)), ("usd", "max_usd", usage.cost_usd)):
        if key not in limits:
            continue
        limit = limits[key]
        if used >= limit:
            out.append(Breach(scope, subject, metric, used, limit, "breach", risk=risk))
        elif used >= limit * warn_ratio:
            out.append(Breach(scope, subject, metric, used, limit, "warn", risk=risk))
    return out


def evaluate(cfg: dict[str, Any], tasks: Iterable[dict[str, Any]], run_rows: Iterable[dict[str, Any]],
             *, now: float | None = None) -> Evaluation:
    """Pure budget evaluation: per-card (all runs) and per-profile (current UTC day)."""
    if not cfg.get("enabled", True):
        return Evaluation()
    today = _day(now if now is not None else _clock())
    risks = {str(t.get("id")): task_risk(t) for t in tasks}
    per_card: dict[str, list[Usage]] = {}
    per_profile: dict[str, list[Usage]] = {}
    for row in run_rows:
        usage = extract_usage(cfg, row)
        if not (usage.total_tokens or usage.cost_usd):
            continue
        tid = str(row.get("task_id") or "")
        if tid:
            per_card.setdefault(tid, []).append(usage)
        prof = str(row.get("profile") or "")
        if prof and _day(row.get("started_at")) == today:
            per_profile.setdefault(prof, []).append(usage)
    ev = Evaluation(card_usage={k: _sum(v) for k, v in per_card.items()},
                    profile_usage={k: _sum(v) for k, v in per_profile.items()})
    for tid, usage in sorted(ev.card_usage.items()):
        risk = risks.get(tid, "feature")
        ev.breaches += _check("card", tid, usage, cfg["card"][risk], cfg["warn_ratio"], risk)
    for prof, usage in sorted(ev.profile_usage.items()):
        limits = cfg["profile_daily"].get(prof)
        if limits:
            ev.breaches += _check("profile_daily", prof, usage, limits, cfg["warn_ratio"])
    return ev


# ----------------------------------------------------------------------------------------------- state

def state_path(hermes_root: str | Path) -> Path:
    override = os.environ.get("AITOWN_BUDGET_STATE", "").strip()
    return Path(override) if override else Path(hermes_root) / STATE_FILE


def load_state(path: str | Path) -> dict[str, Any]:
    try:
        data = json.loads(Path(path).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {}
    return data if isinstance(data, dict) else {}


def _save_state(path: Path, state: dict[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(state, sort_keys=True), encoding="utf-8")
    os.chmod(tmp, 0o600)
    os.replace(tmp, path)


def check_halted(tool_name: str, *, profile: str | None, task_id: str | None, state: dict[str, Any] | None = None,
                 hermes_root: str | Path | None = None, now: float | None = None) -> dict | None:
    """Kill switch for `pre_tool_call`: a halted profile (today) or card may only coordinate through Kanban."""
    if tool_name in HALT_ALLOWED_TOOLS:
        return None
    if state is None:
        if hermes_root is None:
            return None
        state = load_state(state_path(hermes_root))
    today = _day(now if now is not None else _clock())
    halted_profile = state.get("halted_profiles", {}).get(str(profile or "")) if profile else None
    halted_card = state.get("halted_cards", {}).get(str(task_id or "")) if task_id else None
    reason = None
    if isinstance(halted_profile, dict) and halted_profile.get("day") == today:
        reason = halted_profile.get("reason")
    elif isinstance(halted_card, dict):
        reason = halted_card.get("reason")
    if not reason:
        return None
    return {"action": "block", "message": f"riseon-governance: budget kill switch — {reason}. "
                                          "Call kanban_block with this reason and stop; the operator must raise the budget or unblock."}


# ------------------------------------------------------------------------------------------- enforcement

ACTIVE_STATUSES = frozenset({"ready", "running", "todo"})


def enforce(ctx: Any, kb: Any, *, board: str | None = None, config: dict[str, Any] | None = None,
            now: float | None = None) -> dict[str, Any]:
    """Evaluate budgets and apply them: block cards, halt profiles, notify the operator. Idempotent per breach."""
    cfg = config
    if cfg is None:
        path = default_config_path(ctx.governance_repo_dir)
        if not path.is_file():
            return {"enabled": False, "skipped": "no budgets.yaml"}
        cfg = load_config(path)
    if not cfg.get("enabled", True):
        return {"enabled": False, "skipped": "disabled"}
    snap = kb.snapshot(board=board)
    target = str(snap.get("board") or board or "default")
    tasks = list(snap.get("tasks") or ())
    by_id = {str(t.get("id")): t for t in tasks}
    ev = evaluate(cfg, tasks, snap.get("raw_run_rows") or (), now=now)
    path = state_path(ctx.hermes_root)
    state = load_state(path)
    state.setdefault("halted_profiles", {})
    state.setdefault("halted_cards", {})
    state.setdefault("notified", {})
    today = _day(now if now is not None else _clock())
    actions: list[dict[str, Any]] = []

    def notify(task_id: str, key: str, breach: Breach, status: str) -> None:
        if state["notified"].get(key) == today:
            return
        emit = getattr(kb, "emit_queue_wake_alert", None)
        if callable(emit):
            emit(board=target, task_id=task_id, alert_key=key, reason=breach.reason(), queue_status=status)
        state["notified"][key] = today

    def block(task_id: str, breach: Breach) -> None:
        task = by_id.get(task_id) or {}
        status = str(task.get("status") or "").lower()
        if status in {"done", "archived", "blocked"}:
            return
        kb.block_card(board=target, task_id=task_id, reason=breach.reason(), kind="needs_input",
                      note=f"[factory-budget] {breach.reason()}. Raise the limit in factory/config/budgets.yaml (PR) or unblock to resume.",
                      actor="factory-budget")
        actions.append({"action": "block", "task_id": task_id, "reason": breach.reason()})

    for breach in ev.breaches:
        if breach.level == "warn":
            task_id = breach.subject if breach.scope == "card" else next(
                (str(t.get("id")) for t in tasks if t.get("assignee") == breach.subject), "")
            if task_id:
                notify(task_id, f"budget-warn:{breach.scope}:{breach.subject}:{breach.metric}", breach, "warn")
            continue
        if breach.scope == "card":
            state["halted_cards"][breach.subject] = {"reason": breach.reason()}
            block(breach.subject, breach)
            notify(breach.subject, f"budget:card:{breach.subject}:{breach.metric}", breach, "blocked")
        else:
            state["halted_profiles"][breach.subject] = {"day": today, "reason": breach.reason()}
            for t in tasks:
                if t.get("assignee") == breach.subject and str(t.get("status") or "").lower() in {"ready", "todo"}:
                    block(str(t.get("id")), breach)
            anchor = next((str(t.get("id")) for t in tasks if t.get("assignee") == breach.subject), "")
            if anchor:
                notify(anchor, f"budget:profile:{breach.subject}:{breach.metric}:{today}", breach, "blocked")
    # Forget profile halts from previous days; keep card halts until the operator clears them (card unblocked).
    state["halted_profiles"] = {p: v for p, v in state["halted_profiles"].items() if v.get("day") == today}
    state["halted_cards"] = {c: v for c, v in state["halted_cards"].items()
                             if str((by_id.get(c) or {}).get("status") or "blocked").lower() == "blocked"
                             or c in {b.subject for b in ev.hard if b.scope == "card"}}
    state["notified"] = {k: v for k, v in state["notified"].items() if v == today or k.startswith("budget:card:")}
    try:
        _save_state(path, state)
    except OSError:
        logger.exception("riseon-governance: could not persist budget state")
    return {"enabled": True, "board": target, "breaches": [b.as_dict() for b in ev.breaches], "actions": actions}


def _pct_ratio(used: float, limit: float | None) -> float | None:
    if not limit:
        return None
    return round((float(used) / float(limit)) * 100.0, 1)


def _resolve_budget_config(ctx: Any, config: dict[str, Any] | None) -> dict[str, Any] | None:
    if config is not None:
        return config
    repo_dir = Path(ctx.governance_repo_dir)
    for cand in (default_config_path(repo_dir), repo_dir / "factory" / "config" / "budgets.yaml"):
        if cand.is_file():
            return load_config(cand)
    return None


def get_budget_status(
    ctx: Any,
    kb: Any,
    *,
    board: str | None = None,
    config: dict[str, Any] | None = None,
    now: float | None = None,
    snap: dict[str, Any] | None = None,
) -> dict[str, Any]:
    """Return structured per-profile daily and per-card budget usage, breaches, and active halts."""
    ts_now = now if now is not None else _clock()
    checked_at = dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    cfg = _resolve_budget_config(ctx, config)
    if cfg is None:
        return {
            "checked_at": checked_at,
            "board": board or "default",
            "enabled": False,
            "available": False,
            "error": "budgets.yaml não encontrado",
            "warn_ratio": 0.8,
            "limits": {},
            "profiles": [],
            "cards": [],
            "breaches": [],
            "halted_profiles": {},
            "halted_cards": {},
            "halted_count": 0,
            "breach_count": 0,
            "warn_count": 0,
        }

    snap_data = snap if snap is not None else kb.snapshot(board=board)
    target = str(snap_data.get("board") or board or "default")
    tasks = list(snap_data.get("tasks") or ())
    by_id = {str(t.get("id")): t for t in tasks if t.get("id") is not None}
    today = _day(ts_now)
    ev = evaluate(cfg, tasks, snap_data.get("raw_run_rows") or (), now=ts_now)

    state = load_state(state_path(ctx.hermes_root))
    active_halted_profiles: dict[str, dict[str, Any]] = {
        str(p): {
            **v,
            "reason": redact(str(v.get("reason") or "")) if v.get("reason") else None,
        }
        for p, v in (state.get("halted_profiles") or {}).items()
        if isinstance(v, dict) and v.get("day") == today
    }
    active_halted_cards: dict[str, dict[str, Any]] = {
        str(c): {
            **v,
            "reason": redact(str(v.get("reason") or "")) if v.get("reason") else None,
        }
        for c, v in (state.get("halted_cards") or {}).items()
        if isinstance(v, dict)
    }

    profiles_out: list[dict[str, Any]] = []
    for prof in sorted(cfg["profile_daily"]):
        limits = cfg["profile_daily"][prof]
        usage = ev.profile_usage.get(prof, Usage())
        halt = active_halted_profiles.get(prof)
        lim_tok = limits.get("max_tokens")
        lim_usd = limits.get("max_usd")
        profiles_out.append({
            "profile": prof,
            "tokens_in": usage.tokens_in,
            "tokens_out": usage.tokens_out,
            "total_tokens": usage.total_tokens,
            "cost_usd": round(usage.cost_usd, 4),
            "limit_tokens": lim_tok,
            "limit_usd": lim_usd,
            "pct_tokens": _pct_ratio(usage.total_tokens, lim_tok),
            "pct_usd": _pct_ratio(usage.cost_usd, lim_usd),
            "halted": halt is not None,
            "halt_reason": halt.get("reason") if halt else None,
            "halted_day": halt.get("day") if halt else None,
        })

    cards_out: list[dict[str, Any]] = []
    for tid in sorted(set(ev.card_usage) | set(active_halted_cards)):
        usage = ev.card_usage.get(tid, Usage())
        task = by_id.get(tid) or {}
        risk = task_risk(task) if task else "feature"
        limits = cfg["card"].get(risk, cfg["card"]["feature"])
        lim_tok = limits.get("max_tokens")
        lim_usd = limits.get("max_usd")
        halt = active_halted_cards.get(tid)
        cards_out.append({
            "task_id": tid,
            "title": redact(str(task.get("title") or tid)),
            "status": task.get("status"),
            "assignee": task.get("assignee"),
            "risk": risk,
            "tokens_in": usage.tokens_in,
            "tokens_out": usage.tokens_out,
            "total_tokens": usage.total_tokens,
            "cost_usd": round(usage.cost_usd, 4),
            "limit_tokens": lim_tok,
            "limit_usd": lim_usd,
            "pct_tokens": _pct_ratio(usage.total_tokens, lim_tok),
            "pct_usd": _pct_ratio(usage.cost_usd, lim_usd),
            "halted": halt is not None,
            "halt_reason": halt.get("reason") if halt else None,
        })
    cards_out.sort(key=lambda c: (not c["halted"], -(c["pct_tokens"] or 0.0), c["task_id"]))
    cards_out = cards_out[:50]

    breaches_out = [{**b.as_dict(), "reason": redact(b.reason())} for b in ev.breaches]
    return {
        "checked_at": checked_at,
        "board": target,
        "enabled": bool(cfg.get("enabled", True)),
        "available": True,
        "error": None,
        "warn_ratio": cfg["warn_ratio"],
        "limits": {"card": cfg["card"], "profile_daily": cfg["profile_daily"]},
        "profiles": profiles_out,
        "cards": cards_out,
        "breaches": breaches_out,
        "halted_profiles": active_halted_profiles,
        "halted_cards": active_halted_cards,
        "halted_count": len(active_halted_profiles) + len(active_halted_cards),
        "breach_count": len(ev.hard),
        "warn_count": sum(1 for b in ev.breaches if b.level == "warn"),
    }


def clear_halt(
    ctx: Any,
    *,
    scope: str,
    subject: str,
    board: str | None = None,
    unblock: bool = False,
    actor: str = "operator",
    note: str | None = None,
    transition_fn=None,
    now: float | None = None,
) -> dict[str, Any]:
    """Clear a persisted budget kill-switch halt for a profile or card (optionally unblocking the card)."""
    clean_scope = str(scope or "").strip().lower()
    if clean_scope not in {"profile", "card"}:
        raise ValueError(f"escopo inválido: {scope!r} (use 'profile' ou 'card')")
    clean_subject = str(subject or "").strip()
    if clean_subject in {"", ".", ".."} or not _SUBJECT_RE.fullmatch(clean_subject):
        raise ValueError(f"subject inválido: {subject!r}")

    path = state_path(ctx.hermes_root)
    state = load_state(path)
    bucket_key = "halted_profiles" if clean_scope == "profile" else "halted_cards"
    bucket = state.get(bucket_key)
    removed = bucket.pop(clean_subject, None) if isinstance(bucket, dict) else None

    notified = state.get("notified")
    if isinstance(notified, dict):
        prefixes = (f"budget:{clean_scope}:{clean_subject}:", f"budget-warn:{clean_scope}:{clean_subject}:")
        exact = {f"budget:{clean_scope}:{clean_subject}", f"budget-warn:{clean_scope}:{clean_subject}"}
        state["notified"] = {
            k: v for k, v in notified.items()
            if not (k in exact or any(k.startswith(pref) for pref in prefixes))
        }
    _save_state(path, state)

    today = _day(now if now is not None else _clock())
    remaining_profiles = {
        p: v for p, v in (state.get("halted_profiles") or {}).items()
        if isinstance(v, dict) and v.get("day") == today
    }
    remaining_cards = {
        c: v for c, v in (state.get("halted_cards") or {}).items()
        if isinstance(v, dict)
    }

    unblocked = False
    unblock_detail: str | None = None
    if clean_scope == "card" and unblock and transition_fn is not None:
        unblock_note = (
            redact(note.strip()) if note and note.strip()
            else f"[{actor}] Kill-switch de orçamento liberado via Control Panel"
        )
        try:
            transition_fn(
                ctx,
                task_id=clean_subject,
                action="unblock",
                note=unblock_note,
                board=board,
                actor=actor,
            )
            unblocked = True
        except (KeyError, ValueError) as exc:
            unblock_detail = redact(str(exc))

    return {
        "ok": True,
        "scope": clean_scope,
        "subject": clean_subject,
        "was_halted": removed is not None,
        "unblocked": unblocked,
        "unblock_detail": unblock_detail,
        "actor": actor,
        "halted_count": len(remaining_profiles) + len(remaining_cards),
    }
