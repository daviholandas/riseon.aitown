"""Asynchronous meso-loop orchestration for AI Town Kanban cards.

Drives post-implementation CI polling on exact PR head SHAs, sanitized CI-fix
loops back to the engineer, same-card escalation after review-round exhaustion,
and one-shot fresh-context checkpoint resumption after turn-budget stops.
"""
from __future__ import annotations

import inspect
import json
import logging
import os
import re
import subprocess
from pathlib import Path
from typing import Any, Callable, Iterable

try:
    from . import control_panel as cp
    from . import factory_platform as fp
    from . import gates_and_blockers as gb
    from . import guards
    from .policy import engine as policy_engine
except ImportError:  # standalone import outside package context
    import control_panel as cp  # type: ignore
    import factory_platform as fp  # type: ignore
    import gates_and_blockers as gb  # type: ignore
    import guards  # type: ignore
    from policy import engine as policy_engine  # type: ignore

logger = logging.getLogger(__name__)

MAX_CI_FIX_ATTEMPTS = 3
MAX_REVIEW_ROUNDS = 3
MAX_FRESH_CONTEXT_RETRIES = 1
MAX_CI_SUMMARY_CHARS = 1500
MARKER_PREFIX = "<!-- riseon-meso-loop"
MESO_COMMENT_AUTHOR = "meso-loop"
MESO_STATES = frozenset({"ci_pending", "review_pending", "ready_for_merge", "escalated"})
BASELINE_RED_TRACKS = frozenset({"repo-onboarding", "baseline-remediation"})
_has_secret_scan_failure = gb._has_secret_scan_failure

_DISABLED_VALUES = frozenset({"0", "false", "no", "off"})
_MARKER_RE = re.compile(r"<!--\s*riseon-meso-loop\s+(\{.*?\})\s*-->", re.DOTALL)
_SHA_RE = re.compile(r"\b([0-9a-f]{40})\b", re.IGNORECASE)
_PR_URL_RE = fp.PR_URL_RE
_TURN_BUDGET_RE = re.compile(
    r"(?:blocked_budget|goal_max_turns|max[_ ]turns|turn[_ ]?budget|turn[_ ]?limit|"
    r"turns?\s+exhausted|budget\s+exhausted|exhausted\s+its\s+turn\s+budget|"
    r"or[çc]amento\s+de\s+turnos|limite\s+de\s+turnos)",
    re.IGNORECASE,
)


def is_enabled() -> bool:
    """Return False when `RISEON_MESO_LOOP_ENABLED` disables the meso-loop."""
    raw = os.environ.get("RISEON_MESO_LOOP_ENABLED", "1").strip().lower()
    return raw not in _DISABLED_VALUES


def _clean_state_payload(state_dict: dict[str, Any]) -> dict[str, Any]:
    """Normalize structured meso-loop state fields and redact string values."""
    payload: dict[str, Any] = {
        "state": state_dict.get("state"),
        "repo": state_dict.get("repo"),
        "pr_number": state_dict.get("pr_number"),
        "head_sha": state_dict.get("head_sha"),
        "ci_fix_attempts": int(state_dict.get("ci_fix_attempts") or 0),
        "review_rounds": int(state_dict.get("review_rounds") or 0),
        "fresh_context_retries": int(state_dict.get("fresh_context_retries") or 0),
        "risk_class": state_dict.get("risk_class"),
    }
    if state_dict.get("last_failed_sha"):
        payload["last_failed_sha"] = str(state_dict["last_failed_sha"])
    if state_dict.get("checkpoint_sha"):
        payload["checkpoint_sha"] = str(state_dict["checkpoint_sha"])
    for key, val in list(payload.items()):
        if isinstance(val, str):
            payload[key] = guards.redact(val)
    return payload


def format_meso_comment(state_dict: dict[str, Any], message: str = "") -> str:
    """Format a structured meso-loop state marker comment, redacting outbound secrets."""
    payload = _clean_state_payload(state_dict)
    marker = f"{MARKER_PREFIX} {json.dumps(payload, ensure_ascii=False, sort_keys=True)} -->"
    clean_msg = guards.redact(str(message or "")).strip()
    return f"{marker}\n{clean_msg}" if clean_msg else marker


def _comment_epoch(comment: Any) -> float | None:
    if not isinstance(comment, dict):
        return None
    return gb.parse_epoch(comment.get("created_at"))


def parse_meso_state(comments: Iterable[Any] | None) -> dict[str, Any] | None:
    """Extract the newest valid structured meso-loop state from card comments."""
    items = list(comments or ())
    if not items:
        return None
    epochs = [ep for ep in (_comment_epoch(c) for c in items) if ep is not None]
    is_desc = len(epochs) >= 2 and epochs[0] > epochs[-1]
    ordered = items if is_desc else reversed(items)
    for item in ordered:
        body = item.get("body") if isinstance(item, dict) else item
        if not isinstance(body, str):
            continue
        matches = list(_MARKER_RE.finditer(body))
        for match in (matches if is_desc else reversed(matches)):
            try:
                parsed = json.loads(match.group(1))
            except ValueError:
                continue
            if isinstance(parsed, dict):
                return parsed
    return None


def _read_card_comments(kb: Any, board: str, task: dict[str, Any]) -> list[dict[str, Any]]:
    tid = str(task.get("id") or "")
    lister = getattr(kb, "list_comments", None)
    if callable(lister):
        try:
            rows = lister(board=board, task_id=tid)
            if isinstance(rows, list):
                return rows
        except Exception:
            pass
    raw = task.get("comments")
    if isinstance(raw, list):
        return list(raw)
    recent = task.get("recent_comments")
    return list(recent) if isinstance(recent, list) else []


def _read_card_events(
    kb: Any,
    board: str,
    task: dict[str, Any],
    raw_event_rows: Iterable[dict[str, Any]] = (),
) -> list[dict[str, Any]]:
    tid = str(task.get("id") or "")
    lister = getattr(kb, "list_events", None)
    if callable(lister):
        try:
            rows = lister(board=board, task_id=tid)
            if isinstance(rows, list):
                return rows
        except Exception:
            pass
    raw = task.get("events")
    if isinstance(raw, list):
        return list(raw)
    return [ev for ev in raw_event_rows if str(ev.get("task_id") or "") == tid]


def count_review_rounds(
    task: dict[str, Any],
    *,
    comments: Iterable[Any] | None = None,
    events: Iterable[dict[str, Any]] | None = None,
    meso_state: dict[str, Any] | None = None,
) -> int:
    """Count `kanban_request_changes` review rounds recorded for a card."""
    tid = str(task.get("id") or "")
    state = meso_state if meso_state is not None else parse_meso_state(comments)
    state_rounds = int((state or {}).get("review_rounds") or 0)
    task_rounds = int(task.get("review_rounds") or 0)

    n_changes = 0
    n_reviews = 0
    for ev in events or ():
        ev_tid = ev.get("task_id")
        if ev_tid is not None and tid and str(ev_tid) != tid:
            continue
        kind = str(ev.get("kind") or "").lower()
        if kind in {"changes_requested", "request_changes"}:
            n_changes += 1
        elif kind == "review_reopened":
            payload = gb.slim_event_payload(ev.get("payload"))
            if payload.get("source") != "control_panel_unblock":
                n_changes += 1
        elif kind == "review_requested":
            n_reviews += 1

    status = str(task.get("status") or "").lower()
    if n_changes > 0:
        event_rounds = n_changes
    elif status in {"ready", "running", "triage"}:
        event_rounds = n_reviews
    elif status == "review":
        event_rounds = max(0, n_reviews - 1)
    else:
        event_rounds = 0
    return max(state_rounds, task_rounds, event_rounds)


def sanitize_ci_failure_summary(ci_result: Any, *, max_chars: int = MAX_CI_SUMMARY_CHARS) -> str:
    """Redact secrets from CI failure output and truncate to a bounded summary."""
    parts: list[str] = []
    if isinstance(ci_result, dict):
        failing = [str(x) for x in (ci_result.get("failing") or []) if x]
        if failing:
            parts.append("Jobs com falha: " + ", ".join(failing))
        for key in ("summary", "error", "logs", "log", "detail", "message"):
            val = ci_result.get(key)
            if isinstance(val, str) and val.strip():
                parts.append(val.strip())
        for fs in ci_result.get("failed_steps") or []:
            if not isinstance(fs, dict):
                continue
            wf = str(fs.get("workflow") or "workflow")
            step = str(fs.get("step") or "step")
            exit_code = fs.get("exit_code")
            label = f"exit={exit_code}" if exit_code is not None else str(fs.get("state") or "failure")
            detail_bits: list[str] = []
            if isinstance(fs.get("error"), str) and fs["error"].strip():
                detail_bits.append(fs["error"].strip())
            if isinstance(fs.get("log_tail"), str) and fs["log_tail"].strip():
                detail_bits.append(fs["log_tail"].strip())
            detail = " ".join(detail_bits)
            parts.append(f"- {wf}/{step} ({label})" + (f": {detail}" if detail else ""))
        for item in ci_result.get("jobs") or ci_result.get("checks") or []:
            if not isinstance(item, dict):
                continue
            conclusion = str(item.get("conclusion") or "").lower()
            if conclusion and conclusion not in {"success", "skipped", "neutral"}:
                name = str(item.get("name") or item.get("workflow") or "check")
                snippet = str(item.get("summary") or item.get("output") or item.get("description") or "").strip()
                parts.append(f"- {name} ({conclusion})" + (f": {snippet}" if snippet else ""))
    elif ci_result:
        parts.append(str(ci_result))

    raw_text = "\n".join(dict.fromkeys(p for p in parts if p)) or "Checks de CI falharam sem detalhes adicionais."
    redacted = guards.redact(raw_text).strip()
    if len(redacted) <= max_chars:
        return redacted
    if max_chars <= 3:
        return redacted[:max_chars]
    return redacted[: max_chars - 3].rstrip() + "..."


def _forge_available(ctx: Any) -> bool:
    with cp._with_platform_env(ctx):
        return bool(fp.github_available())


def _default_ci_checker(ctx: Any, repo: str, head_sha: str, *, pr_number: int | None = None) -> dict[str, Any]:
    with cp._with_platform_env(ctx):
        if not fp.github_available():
            return {"status": "pending", "head_sha": head_sha, "summary": "GitHub read token unavailable"}
        res = fp.ci_status(repo, head_sha, include_logs=True)
    if res.get("failing"):
        status = "failed"
    elif res.get("all_green"):
        status = "success"
    else:
        status = "pending"
    info = {
        "status": status,
        "head_sha": res.get("sha") or head_sha,
        "failing": list(res.get("failing") or []),
        "pending": list(res.get("pending") or []),
        "checks": list(res.get("checks") or []),
        "jobs": list(res.get("jobs") or []),
        "failed_steps": list(res.get("failed_steps") or []),
        "summary": res.get("summary") or "",
    }
    if "woodpecker_active" in res:
        info["woodpecker_active"] = res["woodpecker_active"]
    return info


def _default_pr_checker(ctx: Any, repo: str, pr_number: int) -> dict[str, Any] | None:
    with cp._with_platform_env(ctx):
        if not fp.github_available():
            return None
        return fp.pr_info(repo, pr_number)


def _explicit_pr_link(task: dict[str, Any], meso: dict[str, Any] | None) -> tuple[str, int] | None:
    """PR link from `pr_url` or the meso marker only; PR mentions in the card body do not count."""
    url = task.get("pr_url")
    match = _PR_URL_RE.search(url) if isinstance(url, str) else None
    if match:
        return match.group(1), int(match.group(2))
    repo = str((meso or {}).get("repo") or "").strip()
    number = str((meso or {}).get("pr_number") or "")
    if repo and number.isdigit() and int(number) > 0:
        return repo, int(number)
    return None


def _complete_merged_card(
    ctx: Any,
    kb: Any,
    board: str,
    task: dict[str, Any],
    *,
    repo: str,
    pr_number: int,
    merge_sha: str | None,
    meso: dict[str, Any] | None,
) -> dict[str, Any]:
    tid = str(task.get("id") or "")
    state = {**(meso or {}), "state": "ready_for_merge", "repo": repo, "pr_number": pr_number}
    note = format_meso_comment(
        state,
        f"PR #{pr_number} ({repo}) mesclado no Forge (commit {merge_sha or '?'}). "
        "Concluindo cartão automaticamente e promovendo dependentes.",
    )
    res = None
    if hasattr(kb, "transition_card"):
        res = cp.transition_card(ctx, task_id=tid, action="complete", note=note, board=board, actor=MESO_COMMENT_AUTHOR)
    else:
        _append_comment(kb, board, task, note)
        task["status"] = "done"
    item = {
        "task_id": tid,
        "repo": repo,
        "pr_number": pr_number,
        "merged_commit_sha": merge_sha,
        "promoted_dependents": int((res or {}).get("promoted_dependents") or 0),
    }
    if str(task.get("workflow_template_id") or "").strip().lower() == "repo-onboarding":
        item["is_onboarding"] = True
        item["followup_available"] = bool(gb.extract_post_onboarding_followup(task))
    try:
        try:
            from . import telegram_ui
        except ImportError:
            import telegram_ui  # type: ignore
        telegram_ui.notify_merged_card_completed(ctx, board=board, task=task, merged_info=item)
    except Exception:
        logger.warning("meso-loop: notificação de PR mesclado falhou (cartão %s)", tid, exc_info=True)
    return item


def _invoke_ci_checker(
    ci_checker: Callable[..., Any] | None,
    ctx: Any,
    repo: str,
    head_sha: str,
    *,
    pr_number: int | None = None,
) -> Any:
    if ci_checker is None:
        return _default_ci_checker(ctx, repo, head_sha, pr_number=pr_number)
    try:
        params = inspect.signature(ci_checker).parameters
        accepts_kw = any(p.kind == inspect.Parameter.VAR_KEYWORD for p in params.values())
        if accepts_kw or "pr_number" in params:
            return ci_checker(repo, head_sha, pr_number=pr_number)
    except (TypeError, ValueError):
        pass
    return ci_checker(repo, head_sha)


def _normalize_ci_result(raw: Any, fallback_sha: str) -> dict[str, Any]:
    if isinstance(raw, str):
        norm = raw.strip().lower()
        status = "failed" if norm in {"fail", "failed", "failure", "error"} else (
            "success" if norm in {"success", "green", "passed", "ok"} else "pending"
        )
        return {"status": status, "head_sha": fallback_sha}
    if not isinstance(raw, dict):
        return {"status": "pending", "head_sha": fallback_sha}
    raw_status = str(raw.get("status") or raw.get("state") or "").strip().lower()
    if raw_status in {"failed", "failure", "error", "timed_out", "cancelled", "action_required"}:
        status = "failed"
    elif raw_status in {"success", "green", "passed", "ok"}:
        status = "success"
    elif raw_status in {"pending", "queued", "in_progress", "running", "waiting"}:
        status = "pending"
    elif raw.get("failing"):
        status = "failed"
    elif raw.get("all_green") is True:
        status = "success"
    else:
        status = "pending"
    return {**raw, "status": status, "head_sha": str(raw.get("head_sha") or raw.get("sha") or fallback_sha)}


def _load_policy(ctx: Any, explicit: policy_engine.Policy | None = None) -> policy_engine.Policy:
    if explicit is not None:
        return explicit
    policy_dir = getattr(ctx, "policy_dir", None)
    if policy_dir:
        try:
            return policy_engine.Policy.load(policy_dir)
        except Exception:
            pass
    return policy_engine.Policy.load_default()


def _infer_repo(task: dict[str, Any]) -> str | None:
    for candidate in (task.get("completion_contract"), task.get("repo"), task.get("pr_url"), task.get("body")):
        if not isinstance(candidate, str) or not candidate.strip():
            continue
        m = _PR_URL_RE.search(candidate)
        if m:
            return m.group(1)
        m_repo = re.search(r"(?im)^[\s>*_-]*repo\s*:\s*`?([A-Za-z0-9-]+/[A-Za-z0-9._-]+)`?", candidate)
        if m_repo:
            return m_repo.group(1)
        if re.fullmatch(r"[A-Za-z0-9-]+/[A-Za-z0-9._-]+", candidate.strip()):
            return candidate.strip()
    return None


def _extract_pr_number(task: dict[str, Any]) -> int | None:
    for candidate in (task.get("pr_url"), task.get("body"), task.get("last_run_summary")):
        if isinstance(candidate, str):
            m = _PR_URL_RE.search(candidate)
            if m:
                return int(m.group(2))
    return None


def _extract_sha(task: dict[str, Any]) -> str | None:
    for candidate in (task.get("head_sha"), task.get("last_run_summary"), task.get("body")):
        if isinstance(candidate, str):
            m = _SHA_RE.search(candidate)
            if m:
                return m.group(1)
    return None


def _resolve_risk_class(ctx: Any, task: dict[str, Any], meso: dict[str, Any] | None) -> str:
    for candidate in ((meso or {}).get("risk_class"), task.get("risk_class")):
        if isinstance(candidate, str) and candidate.strip().lower() in policy_engine.RISK_ORDER:
            return candidate.strip().lower()
    tpl_id = str(task.get("workflow_template_id") or "").strip()
    if tpl_id:
        try:
            panel = cp.load_panel_config(ctx)
            tpl = next((t for t in panel.get("workflow_templates") or [] if t.get("id") == tpl_id), None)
            if tpl and str(tpl.get("risk_class") or "").lower() in policy_engine.RISK_ORDER:
                return str(tpl["risk_class"]).lower()
        except Exception:
            pass
    if tpl_id == "architecture-initiative":
        return "sensitive"
    if tpl_id == "routine-fix":
        return "routine"
    return "feature"


def _append_comment(kb: Any, board: str, task: dict[str, Any], body: str) -> None:
    tid = str(task.get("id") or "")
    redacted = guards.redact(body)
    adder = getattr(kb, "add_comment", None)
    if callable(adder):
        adder(board=board, task_id=tid, body=redacted, author=MESO_COMMENT_AUTHOR)
        return
    if isinstance(task, dict):
        task.setdefault("comments", []).append({"author": MESO_COMMENT_AUTHOR, "body": redacted})


def _block_card(
    ctx: Any,
    kb: Any,
    board: str,
    task: dict[str, Any],
    *,
    reason: str,
    note: str,
    kind: str = "needs_input",
) -> None:
    tid = str(task.get("id") or "")
    clean_reason = guards.redact(reason)
    blocker = getattr(kb, "block_card", None)
    if callable(blocker):
        blocker(board=board, task_id=tid, reason=clean_reason, kind=kind, note=note, actor=MESO_COMMENT_AUTHOR)
        return
    _append_comment(kb, board, task, note)
    if isinstance(task, dict):
        task["status"] = "blocked"
        task["block_kind"] = kind
        task["blocked_reason"] = clean_reason
        task["last_failure_error"] = clean_reason


def _requeue_to_engineer(ctx: Any, kb: Any, board: str, task: dict[str, Any], *, note: str) -> None:
    tid = str(task.get("id") or "")
    requeuer = getattr(kb, "requeue_to_engineer", None)
    if callable(requeuer):
        requeuer(board=board, task_id=tid, note=note, actor=MESO_COMMENT_AUTHOR)
        return
    _append_comment(kb, board, task, note)
    if isinstance(task, dict):
        task["status"] = "ready"
        task["assignee"] = "engineer"
        task["block_kind"] = None
        task["blocked_reason"] = None
        task["last_failure_error"] = None


def _send_to_review(ctx: Any, kb: Any, board: str, task: dict[str, Any], *, note: str) -> None:
    tid = str(task.get("id") or "")
    if hasattr(kb, "transition_card"):
        try:
            res = cp.transition_card(
                ctx,
                task_id=tid,
                action="request_review",
                note=note,
                board=board,
                actor=MESO_COMMENT_AUTHOR,
            )
            card = res.get("card") or {}
            if card.get("status") == "review" and card.get("assignee") == "reviewer":
                return
            if isinstance(task, dict):
                task["status"] = "review"
                task["assignee"] = "reviewer"
            existing = [str(c.get("body") or "") for c in (task.get("comments") or []) if isinstance(c, dict)]
            if guards.redact(note) not in existing and note not in existing:
                _append_comment(kb, board, task, note)
            return
        except Exception:
            pass
    _append_comment(kb, board, task, note)
    if isinstance(task, dict):
        task["status"] = "review"
        task["assignee"] = "reviewer"


def _park_ci_pending(ctx: Any, kb: Any, board: str, task: dict[str, Any], *, note: str) -> None:
    tid = str(task.get("id") or "")
    clean_note = guards.redact(str(note))
    parker = getattr(kb, "park_ci_pending", None)
    if callable(parker):
        parker(board=board, task_id=tid, note=clean_note, actor=MESO_COMMENT_AUTHOR)
        return
    _append_comment(kb, board, task, clean_note)
    if isinstance(task, dict):
        task["status"] = "scheduled"
        task["assignee"] = "engineer"


def enter_ci_pending_if_needed(
    ctx: Any,
    *,
    task_id: str | None = None,
    board: str | None = None,
    ci_checker: Callable[..., Any] | None = None,
    pr_checker: Callable[[str, int], Any] | None = None,
    policy: policy_engine.Policy | None = None,
) -> dict[str, Any]:
    """Gate review cards on current PR CI before allowing reviewer dispatch."""
    result: dict[str, Any] = {
        "enabled": is_enabled(), "board": board, "checked": 0, "parked": [],
        "ci_fix_dispatched": [], "ready_for_review": [], "auto_completed_merged": [],
        "escalated": [], "errors": [],
    }
    if not result["enabled"]:
        return result
    kb = cp._kanban(ctx)
    snap = kb.snapshot(board=board)
    target = str(snap.get("board") or board or "default")
    result["board"] = target
    if target == gb.FACTORY_BOARD:
        return result
    if pr_checker is None and ci_checker is None and not _forge_available(ctx):
        return result
    pol = _load_policy(ctx, policy)
    tasks = snap.get("tasks") or []
    for task in tasks:
        tid = str(task.get("id") or "")
        if task_id and tid != str(task_id):
            continue
        if str(task.get("status") or "").lower() != "review":
            continue
        if str(task.get("assignee") or "").lower() == "architect-lead" or gb.is_factory_defect_card(task):
            continue
        comments = _read_card_comments(kb, target, task)
        meso = parse_meso_state(comments)
        if meso is None:
            meso = parse_meso_state([
                value for value in (task.get("last_run_summary"), task.get("body")) if isinstance(value, str)
            ])
        link = _explicit_pr_link(task, meso)
        if not link:
            epochs = [ep for ep in (_comment_epoch(c) for c in comments) if ep is not None]
            is_desc = len(epochs) >= 2 and epochs[0] > epochs[-1]
            ordered_comments = comments if is_desc else reversed(comments)
            for comment in ordered_comments:
                cbody = comment.get("body") if isinstance(comment, dict) else comment
                if isinstance(cbody, str):
                    m_pr = _PR_URL_RE.search(cbody)
                    if m_pr:
                        link = (m_pr.group(1), int(m_pr.group(2)))
                        break
        if not link:
            repo = _infer_repo(task)
            pr_number = _extract_pr_number(task)
            if repo and pr_number:
                link = (repo, pr_number)
        if not link:
            continue
        repo, pr_number = link
        try:
            pr_info = pr_checker(repo, pr_number) if pr_checker is not None else _default_pr_checker(ctx, repo, pr_number)
            if isinstance(pr_info, dict) and pr_info.get("merged") is True:
                result["auto_completed_merged"].append(_complete_merged_card(
                    ctx, kb, target, task, repo=repo, pr_number=pr_number,
                    merge_sha=pr_info.get("merged_commit_sha"), meso=meso,
                ))
                continue
            head_sha = str((pr_info or {}).get("head_sha") or _extract_sha(task) or "") if isinstance(pr_info, dict) else str(_extract_sha(task) or "")
            if not head_sha:
                result["errors"].append({"task_id": tid, "error": "PR head_sha unavailable"})
                continue
            if meso and meso.get("state") == "review_pending" and meso.get("head_sha") == head_sha:
                continue
            result["checked"] += 1
            ci_info = _normalize_ci_result(_invoke_ci_checker(ci_checker, ctx, repo, head_sha, pr_number=pr_number), head_sha)
            head_sha = ci_info["head_sha"]
            state_base = {
                "repo": repo, "pr_number": pr_number, "head_sha": head_sha,
                "ci_fix_attempts": int((meso or {}).get("ci_fix_attempts") or 0),
                "review_rounds": int((meso or {}).get("review_rounds") or 0),
                "fresh_context_retries": int((meso or {}).get("fresh_context_retries") or 0),
                "risk_class": _resolve_risk_class(ctx, task, meso),
            }
            ci_status = ci_info["status"]
            if ci_status == "pending":
                if ci_info.get("woodpecker_active") is False and not (ci_info.get("checks") or []):
                    note = format_meso_comment({**state_base, "state": "ci_pending"}, f"ci_repo_not_activated: `{repo}` não está ativado no Woodpecker CI.")
                    _block_card(ctx, kb, target, task, reason=f"ci_repo_not_activated: {repo}", note=note, kind="needs_input")
                    result["escalated"].append({"task_id": tid, "reason": "ci_repo_not_activated"})
                    continue
                note = format_meso_comment({**state_base, "state": "ci_pending"}, f"Aguardando CI no head SHA `{head_sha}`.")
                _park_ci_pending(ctx, kb, target, task, note=note)
                result["parked"].append({"task_id": tid, "repo": repo, "head_sha": head_sha})
                continue
            template_id = str(task.get("workflow_template_id") or "").strip().lower()
            if ci_status == "failed" and template_id in BASELINE_RED_TRACKS and not _has_secret_scan_failure(ci_info):
                if ci_info.get("pending"):
                    note = format_meso_comment({**state_base, "state": "ci_pending"}, "Aguardando secret-scan e demais checks pendentes.")
                    _park_ci_pending(ctx, kb, target, task, note=note)
                    result["parked"].append({"task_id": tid, "repo": repo, "head_sha": head_sha})
                else:
                    note = format_meso_comment({**state_base, "state": "review_pending"}, "Baseline-red sem falha de secret-scan; encaminhando ao reviewer independente.")
                    _append_comment(kb, target, task, note)
                    result["ready_for_review"].append({"task_id": tid, "repo": repo, "head_sha": head_sha})
                continue
            if ci_status == "failed":
                attempts = int(state_base["ci_fix_attempts"])
                if attempts >= MAX_CI_FIX_ATTEMPTS:
                    note = format_meso_comment({**state_base, "state": "escalated", "last_failed_sha": head_sha}, "Limite de ciclos CI-fix atingido; decisão humana necessária.")
                    _block_card(ctx, kb, target, task, reason="Meso-loop: limite de ciclos CI-fix atingido.", note=note)
                    result["escalated"].append({"task_id": tid, "reason": "max_ci_fix_attempts"})
                else:
                    sanitized = sanitize_ci_failure_summary(ci_info)
                    note = format_meso_comment({**state_base, "state": "ci_pending", "ci_fix_attempts": attempts + 1, "last_failed_sha": head_sha}, f"CI falhou; devolvendo ao engineer para corrigir no mesmo PR.\n\n{sanitized}")
                    _requeue_to_engineer(ctx, kb, target, task, note=note)
                    result["ci_fix_dispatched"].append({"task_id": tid, "repo": repo, "head_sha": head_sha, "ci_fix_attempts": attempts + 1})
                continue
            has_spec = cp.has_spec_reference(task.get("title"), task.get("body"))
            gate = pol.evaluate_gates(repo, risk=state_base["risk_class"], has_spec=has_spec, ci_green=True, review_approved=False, independent_reviewer=False)
            note = format_meso_comment({**state_base, "state": "review_pending", "risk_class": gate.risk}, f"CI verde validado no head SHA `{head_sha}`; encaminhando ao reviewer independente.")
            _append_comment(kb, target, task, note)
            result["ready_for_review"].append({"task_id": tid, "repo": repo, "head_sha": head_sha})
        except Exception as exc:
            result["errors"].append({"task_id": tid, "error": guards.redact(str(exc))[:200]})
    return result


def _collect_previous_ci_failures(comments: Iterable[Any]) -> list[str]:
    snippets: list[str] = []
    for item in comments:
        body = item.get("body") if isinstance(item, dict) else item
        if not isinstance(body, str) or MARKER_PREFIX not in body:
            continue
        state = parse_meso_state([item])
        if not state or not state.get("last_failed_sha"):
            continue
        lines = [ln for ln in body.splitlines() if not ln.lstrip().startswith(MARKER_PREFIX)]
        text = guards.redact("\n".join(lines).strip())
        if text:
            snippets.append(text[:350])
    return snippets[-MAX_CI_FIX_ATTEMPTS:]


def process_meso_loop(
    ctx: Any,
    *,
    board: str | None = None,
    ci_checker: Callable[..., Any] | None = None,
    pr_checker: Callable[[str, int], Any] | None = None,
    policy: policy_engine.Policy | None = None,
) -> dict[str, Any]:
    """Auto-complete merged PR cards, poll `ci_pending` checks and enforce review-round caps on a board."""
    summary: dict[str, Any] = {
        "enabled": is_enabled(),
        "board": board,
        "checked": 0,
        "pending": [],
        "ci_fix_dispatched": [],
        "sent_to_review": [],
        "escalated": [],
        "auto_completed_merged": [],
        "errors": [],
    }
    if not summary["enabled"]:
        return summary

    kb = cp._kanban(ctx)
    snap = kb.snapshot(board=board)
    target_board = str(snap.get("board") or board or "default")
    summary["board"] = target_board
    if target_board == gb.FACTORY_BOARD:
        return summary

    pol = _load_policy(ctx, policy)
    raw_events = snap.get("raw_event_rows") or ()

    for task in snap.get("tasks") or []:
        tid = str(task.get("id") or "")
        status = str(task.get("status") or "").lower()
        assignee = str(task.get("assignee") or "").lower()
        if status in {"done", "archived"} or assignee == "architect-lead" or gb.is_factory_defect_card(task):
            continue

        comments = _read_card_comments(kb, target_board, task)
        meso = parse_meso_state(comments)

        # A merged PR closes its card, including blocked or escalated ones.
        if status in {"blocked", "review", "ready", "triage", "scheduled"}:
            link = _explicit_pr_link(task, meso)
            if link and (pr_checker is not None or status in {"blocked", "review", "triage"} or meso is not None):
                repo, pr_number = link
                try:
                    pr_meta = (
                        pr_checker(repo, pr_number)
                        if pr_checker is not None
                        else _default_pr_checker(ctx, repo, pr_number)
                    )
                    if isinstance(pr_meta, dict) and pr_meta.get("merged") is True:
                        summary["auto_completed_merged"].append(_complete_merged_card(
                            ctx,
                            kb,
                            target_board,
                            task,
                            repo=repo,
                            pr_number=pr_number,
                            merge_sha=pr_meta.get("merged_commit_sha"),
                            meso=meso,
                        ))
                        continue
                except Exception as exc:
                    summary["errors"].append({"task_id": tid, "error": guards.redact(str(exc))[:200]})

        if status == "blocked" or (meso and meso.get("state") == "escalated"):
            continue

        events = _read_card_events(kb, target_board, task, raw_events)
        review_rounds = count_review_rounds(task, comments=comments, events=events, meso_state=meso)
        if review_rounds >= MAX_REVIEW_ROUNDS:
            base_state = dict(meso or {})
            base_state.update({
                "state": "escalated",
                "repo": base_state.get("repo") or _infer_repo(task),
                "pr_number": base_state.get("pr_number") or _extract_pr_number(task),
                "head_sha": base_state.get("head_sha") or _extract_sha(task),
                "review_rounds": review_rounds,
                "risk_class": _resolve_risk_class(ctx, task, meso),
            })
            note = format_meso_comment(
                base_state,
                f"Limite de {MAX_REVIEW_ROUNDS} rodadas de `kanban_request_changes` atingido ({review_rounds} rodadas). "
                "Cartão bloqueado para decisão do operador em vez de continuar em loop.",
            )
            _block_card(
                ctx,
                kb,
                target_board,
                task,
                reason=f"Meso-loop: {review_rounds} rodadas de request_changes atingiram o limite ({MAX_REVIEW_ROUNDS}). Decisão humana necessária.",
                note=note,
                kind="needs_input",
            )
            summary["escalated"].append({"task_id": tid, "reason": "max_review_rounds", "review_rounds": review_rounds})
            continue

        if status == "review" and (
            ci_checker is not None or pr_checker is not None or _forge_available(ctx)
        ):
            entered = enter_ci_pending_if_needed(
                ctx, task_id=tid, board=target_board, ci_checker=ci_checker, pr_checker=pr_checker, policy=pol,
            )
            for key in ("ci_fix_dispatched", "auto_completed_merged", "escalated", "errors"):
                summary[key].extend(entered.get(key) or [])
            summary["sent_to_review"].extend(entered.get("ready_for_review") or [])
            summary["pending"].extend(entered.get("parked") or [])
            summary["checked"] += int(entered.get("checked") or 0)
            continue

        if not meso or meso.get("state") != "ci_pending":
            continue

        repo = str(meso.get("repo") or _infer_repo(task) or "").strip()
        head_sha = str(meso.get("head_sha") or _extract_sha(task) or "").strip()
        pr_number = meso.get("pr_number") or _extract_pr_number(task)
        if not repo or not head_sha:
            summary["errors"].append({"task_id": tid, "error": "ci_pending sem repo ou head_sha"})
            continue

        if meso.get("last_failed_sha") == head_sha:
            continue

        summary["checked"] += 1
        try:
            raw_ci = _invoke_ci_checker(ci_checker, ctx, repo, head_sha, pr_number=pr_number)
            ci_info = _normalize_ci_result(raw_ci, head_sha)
        except Exception as exc:
            summary["errors"].append({"task_id": tid, "error": guards.redact(str(exc))[:200]})
            continue

        ci_status = ci_info["status"]
        verified_sha = ci_info["head_sha"]

        if ci_status == "pending":
            if not (ci_info.get("checks") or []) and ci_info.get("woodpecker_active") is False:
                # Stays `ci_pending`: the block alone stops polling, so unblocking the card resumes CI checks.
                wait_state = {
                    "state": "ci_pending",
                    "repo": repo,
                    "pr_number": pr_number,
                    "head_sha": verified_sha,
                    "ci_fix_attempts": int(meso.get("ci_fix_attempts") or 0),
                    "review_rounds": review_rounds,
                    "fresh_context_retries": int(meso.get("fresh_context_retries") or 0),
                    "risk_class": _resolve_risk_class(ctx, task, meso),
                }
                note = format_meso_comment(
                    wait_state,
                    f"O repositório `{repo}` não está ativado no Woodpecker CI, então o PR #{pr_number or '?'} "
                    "não receberá checks. Ative o repositório para destravar o CI.",
                )
                _block_card(
                    ctx,
                    kb,
                    target_board,
                    task,
                    reason=(
                        f"Defeito de provisionamento CI (ci_repo_not_activated): repositório {repo} não está ativado "
                        f"no Woodpecker CI; nenhum check reportado em {verified_sha[:12]}."
                    ),
                    note=note,
                    kind="needs_input",
                )
                summary["escalated"].append(
                    {"task_id": tid, "repo": repo, "head_sha": verified_sha, "reason": "ci_repo_not_activated"}
                )
                continue
            summary["pending"].append({"task_id": tid, "repo": repo, "head_sha": verified_sha})
            continue

        attempts = int(meso.get("ci_fix_attempts") or 0)
        risk_class = _resolve_risk_class(ctx, task, meso)
        fresh_retries = int(meso.get("fresh_context_retries") or 0)

        if ci_status == "failed":
            sanitized = sanitize_ci_failure_summary(ci_info, max_chars=MAX_CI_SUMMARY_CHARS)
            template_id = str(task.get("workflow_template_id") or "").strip().lower()
            if template_id in BASELINE_RED_TRACKS and not _has_secret_scan_failure(ci_info):
                if ci_info.get("pending"):
                    # The secret scan may still be running.
                    summary["pending"].append({"task_id": tid, "repo": repo, "head_sha": verified_sha})
                    continue
                next_state = {
                    "state": "review_pending",
                    "repo": repo,
                    "pr_number": pr_number,
                    "head_sha": verified_sha,
                    "ci_fix_attempts": attempts,
                    "review_rounds": review_rounds,
                    "fresh_context_retries": fresh_retries,
                    "risk_class": risk_class,
                }
                note = format_meso_comment(
                    next_state,
                    f"CI reportou falhas no head SHA `{verified_sha}` (`{repo}` PR #{pr_number or '?'}) na trilha "
                    f"`{template_id}` (modo `baseline-red` / ratchet; `secret-scan`/`gitleaks` sem falha). "
                    "Encaminhando para o `reviewer` independente separar `baseline-red` de regressões do PR. "
                    f"Sem auto-merge: merge manual humano.\n\n{sanitized}",
                )
                _send_to_review(ctx, kb, target_board, task, note=note)
                summary["sent_to_review"].append({
                    "task_id": tid,
                    "repo": repo,
                    "head_sha": verified_sha,
                    "risk_class": risk_class,
                    "merge_requirement": "human",
                    "baseline_red_forwarded": True,
                })
                continue
            if attempts < MAX_CI_FIX_ATTEMPTS:
                next_attempt = attempts + 1
                next_state = {
                    "state": "ci_pending",
                    "repo": repo,
                    "pr_number": pr_number,
                    "head_sha": verified_sha,
                    "ci_fix_attempts": next_attempt,
                    "review_rounds": review_rounds,
                    "fresh_context_retries": fresh_retries,
                    "risk_class": risk_class,
                    "last_failed_sha": verified_sha,
                }
                note = format_meso_comment(
                    next_state,
                    f"CI falhou no head SHA `{verified_sha}` (ciclo {next_attempt}/{MAX_CI_FIX_ATTEMPTS}). "
                    f"Devolvendo para `engineer` corrigir no mesmo PR.\n\n{sanitized}",
                )
                _requeue_to_engineer(ctx, kb, target_board, task, note=note)
                summary["ci_fix_dispatched"].append({
                    "task_id": tid,
                    "repo": repo,
                    "head_sha": verified_sha,
                    "ci_fix_attempts": next_attempt,
                })
            else:
                history = _collect_previous_ci_failures(comments)
                diag_parts = [*history, f"Falha mais recente ({verified_sha[:12]}): {sanitized}"]
                consolidated = guards.redact("\n\n".join(diag_parts))[:MAX_CI_SUMMARY_CHARS]
                esc_state = {
                    "state": "escalated",
                    "repo": repo,
                    "pr_number": pr_number,
                    "head_sha": verified_sha,
                    "ci_fix_attempts": attempts,
                    "review_rounds": review_rounds,
                    "fresh_context_retries": fresh_retries,
                    "risk_class": risk_class,
                    "last_failed_sha": verified_sha,
                }
                note = format_meso_comment(
                    esc_state,
                    f"Limite de {MAX_CI_FIX_ATTEMPTS} ciclos CI-fix atingido no PR #{pr_number or '?'} (`{repo}`). "
                    f"Diagnóstico consolidado para decisão do operador:\n\n{consolidated}",
                )
                _block_card(
                    ctx,
                    kb,
                    target_board,
                    task,
                    reason=f"Meso-loop: {MAX_CI_FIX_ATTEMPTS} ciclos CI-fix esgotados em {verified_sha[:12]}. Decisão humana necessária.",
                    note=note,
                    kind="needs_input",
                )
                summary["escalated"].append({
                    "task_id": tid,
                    "repo": repo,
                    "head_sha": verified_sha,
                    "reason": "max_ci_fix_attempts",
                    "ci_fix_attempts": attempts,
                })
            continue

        # ci_status == "success"
        has_spec = cp.has_spec_reference(task.get("title"), task.get("body"))
        gate = pol.evaluate_gates(
            repo,
            risk=risk_class,
            has_spec=has_spec,
            ci_green=True,
            review_approved=False,
            independent_reviewer=False,
        )
        merge_label = (
            "auto-merge protegido (`checks`)"
            if gate.merge_requirement == "checks"
            else "merge manual humano (`human`)"
        )
        next_state = {
            "state": "review_pending",
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": verified_sha,
            "ci_fix_attempts": attempts,
            "review_rounds": review_rounds,
            "fresh_context_retries": fresh_retries,
            "risk_class": gate.risk,
        }
        note = format_meso_comment(
            next_state,
            f"CI verde validado no head SHA `{verified_sha}` (`{repo}` PR #{pr_number or '?'}). "
            f"Encaminhando o mesmo cartão para `review` (`reviewer`). "
            f"Política (`{gate.risk}`): {merge_label}; deploy staging: `{gate.deploy_requirement}`; "
            f"release: `{gate.release_requirement}`.",
        )
        _send_to_review(ctx, kb, target_board, task, note=note)
        summary["sent_to_review"].append({
            "task_id": tid,
            "repo": repo,
            "head_sha": verified_sha,
            "risk_class": gate.risk,
            "merge_requirement": gate.merge_requirement,
            "gate_decision": gate.as_dict(),
        })

    return summary


def _is_turn_budget_exhaustion(task: dict[str, Any], outcome: Any = None, reason: Any = None) -> bool:
    for val in (
        outcome,
        reason,
        task.get("last_run_outcome"),
        task.get("last_failure_error"),
        task.get("blocked_reason"),
        task.get("last_run_summary"),
    ):
        if isinstance(val, str) and _TURN_BUDGET_RE.search(val):
            return True
    return False


def _find_git_repo(candidate: Path) -> Path | None:
    if not candidate.is_dir():
        return None
    if (candidate / ".git").exists():
        return candidate
    for child in sorted(candidate.iterdir()):
        if child.is_dir() and not child.name.startswith(".") and (child / ".git").exists():
            return child
    return None


def _default_checkpoint_checker(
    ctx: Any,
    task: dict[str, Any],
    *,
    workspace_path: str | Path | None = None,
) -> dict[str, Any]:
    candidates: list[Path] = []
    for raw in (workspace_path, task.get("workspace_path")):
        if raw:
            candidates.append(Path(str(raw)))
    tid = str(task.get("id") or "").strip()
    ws_dir = getattr(ctx, "workspaces_dir", None)
    if tid and ws_dir:
        candidates.append(Path(ws_dir) / tid)

    repo_dir = next((found for c in candidates if (found := _find_git_repo(c)) is not None), None)
    if repo_dir is None:
        return {"ok": False, "reason": "workspace git não encontrado"}

    runner = getattr(ctx, "runner", subprocess.run)
    try:
        br = runner(["git", "-C", str(repo_dir), "rev-parse", "--abbrev-ref", "HEAD"], capture_output=True, text=True, timeout=5)
        branch = (br.stdout or "").strip() if br.returncode == 0 else ""
        if not branch or branch in {"HEAD", "main", "master"}:
            return {"ok": False, "reason": f"branch inválida para checkpoint ({branch or 'detached'})"}
        expected_branch = str(task.get("branch_name") or "").strip()
        if expected_branch and branch != expected_branch.removeprefix("origin/"):
            return {"ok": False, "reason": f"branch atual {branch!r} difere da esperada {expected_branch!r}"}

        sha_proc = runner(["git", "-C", str(repo_dir), "rev-parse", "HEAD"], capture_output=True, text=True, timeout=5)
        head_sha = (sha_proc.stdout or "").strip() if sha_proc.returncode == 0 else ""
        if not re.fullmatch(r"[0-9a-f]{40}", head_sha):
            return {"ok": False, "reason": "HEAD sem commit SHA válido"}

        base_ref: str | None = None
        for ref in ("origin/main", "origin/master", "main", "master"):
            chk = runner(["git", "-C", str(repo_dir), "rev-parse", "--verify", "--quiet", ref], capture_output=True, text=True, timeout=5)
            if chk.returncode == 0:
                base_ref = ref
                break
        if base_ref is not None:
            cnt = runner(["git", "-C", str(repo_dir), "rev-list", "--count", f"{base_ref}..HEAD"], capture_output=True, text=True, timeout=5)
            ahead = int((cnt.stdout or "0").strip() or "0") if cnt.returncode == 0 else 0
            if ahead < 1:
                return {"ok": False, "reason": f"nenhum commit de checkpoint à frente de {base_ref}"}

        return {"ok": True, "branch": branch, "sha": head_sha, "repo_dir": str(repo_dir)}
    except Exception as exc:
        return {"ok": False, "reason": guards.redact(str(exc))[:160]}


def _normalize_checkpoint_result(raw: Any) -> dict[str, Any]:
    if isinstance(raw, bool):
        return {"ok": raw}
    if isinstance(raw, dict):
        return {"ok": bool(raw.get("ok")), **raw}
    return {"ok": bool(raw)}


def handle_worker_exit_checkpoint(
    ctx: Any,
    *,
    task_id: str,
    board: str | None = None,
    checkpoint_checker: Callable[..., Any] | None = None,
    outcome: str | None = None,
    reason: str | None = None,
    workspace_path: str | Path | None = None,
    **kwargs: Any,
) -> dict[str, Any]:
    """Allow at most 1 fresh-context retry for a goal-mode card stopped by turn budget with a checkpoint commit."""
    tid = str(task_id or "").strip()
    if not is_enabled():
        return {"enabled": False, "task_id": tid, "requeued": False, "reason": "disabled"}
    if not tid:
        return {"enabled": True, "task_id": "", "requeued": False, "reason": "missing_task_id"}

    kb = cp._kanban(ctx)
    snap = kb.snapshot(board=board)
    target_board = str(snap.get("board") or board or "default")
    if target_board == gb.FACTORY_BOARD:
        return {"enabled": True, "task_id": tid, "requeued": False, "reason": "factory_board"}

    task = next((t for t in snap.get("tasks") or [] if str(t.get("id") or "") == tid), None)
    if task is None:
        return {"enabled": True, "task_id": tid, "requeued": False, "reason": "task_not_found"}
    if not bool(task.get("goal_mode")):
        return {"enabled": True, "task_id": tid, "requeued": False, "reason": "not_goal_mode"}
    status = str(task.get("status") or "").lower()
    if status in {"done", "review", "archived"}:
        return {"enabled": True, "task_id": tid, "requeued": False, "reason": f"status_{status}"}
    if not _is_turn_budget_exhaustion(task, outcome=outcome, reason=reason):
        return {"enabled": True, "task_id": tid, "requeued": False, "reason": "not_turn_exhaustion"}

    comments = _read_card_comments(kb, target_board, task)
    meso = parse_meso_state(comments) or {}
    retries = int(meso.get("fresh_context_retries") or 0)
    if retries >= MAX_FRESH_CONTEXT_RETRIES:
        esc_state = {
            **meso,
            "state": "escalated",
            "fresh_context_retries": retries,
            "repo": meso.get("repo") or _infer_repo(task),
            "risk_class": _resolve_risk_class(ctx, task, meso),
        }
        note = format_meso_comment(
            esc_state,
            f"Retomada fresh-context já utilizada ({retries}/{MAX_FRESH_CONTEXT_RETRIES}). "
            "Cartão mantido bloqueado para decisão do operador.",
        )
        if status != "blocked":
            _block_card(
                ctx,
                kb,
                target_board,
                task,
                reason=f"Meso-loop: orçamento de turnos esgotado após {retries} retomada fresh-context.",
                note=note,
                kind="needs_input",
            )
        else:
            _append_comment(kb, target_board, task, note)
        return {
            "enabled": True,
            "task_id": tid,
            "requeued": False,
            "escalated": True,
            "reason": "max_fresh_context_retries",
            "fresh_context_retries": retries,
        }

    if checkpoint_checker is not None:
        try:
            params = inspect.signature(checkpoint_checker).parameters
            accepts_kw = any(p.kind == inspect.Parameter.VAR_KEYWORD for p in params.values())
            if accepts_kw or "workspace_path" in params:
                raw_ckpt = checkpoint_checker(ctx, task, workspace_path=workspace_path)
            elif len(params) >= 2:
                raw_ckpt = checkpoint_checker(ctx, task)
            else:
                raw_ckpt = checkpoint_checker(task)
        except (TypeError, ValueError):
            raw_ckpt = checkpoint_checker(task)
    else:
        raw_ckpt = _default_checkpoint_checker(ctx, task, workspace_path=workspace_path)

    checkpoint = _normalize_checkpoint_result(raw_ckpt)
    if not checkpoint["ok"]:
        esc_state = {
            **meso,
            "state": "escalated",
            "fresh_context_retries": retries,
            "repo": meso.get("repo") or _infer_repo(task),
            "risk_class": _resolve_risk_class(ctx, task, meso),
        }
        detail = str(checkpoint.get("reason") or "sem commit de checkpoint válido na branch da tarefa")
        note = format_meso_comment(
            esc_state,
            f"Orçamento de turnos esgotado sem commit de checkpoint válido ({detail}). "
            "Sem retomada automática; aguardando intervenção humana.",
        )
        if status != "blocked":
            _block_card(
                ctx,
                kb,
                target_board,
                task,
                reason=f"Meso-loop: orçamento de turnos esgotado sem checkpoint commit ({detail}).",
                note=note,
                kind="needs_input",
            )
        else:
            _append_comment(kb, target_board, task, note)
        return {
            "enabled": True,
            "task_id": tid,
            "requeued": False,
            "escalated": True,
            "reason": "no_checkpoint_commit",
            "fresh_context_retries": retries,
            "checkpoint": checkpoint,
        }

    next_retries = retries + 1
    ckpt_sha = str(checkpoint.get("sha") or "")
    ckpt_branch = str(checkpoint.get("branch") or task.get("branch_name") or "")
    prev_state = meso.get("state")
    next_state_name = prev_state if prev_state in {"ci_pending", "review_pending"} else None
    next_state = {
        **meso,
        "state": next_state_name,
        "repo": meso.get("repo") or _infer_repo(task),
        "head_sha": ckpt_sha or meso.get("head_sha"),
        "fresh_context_retries": next_retries,
        "checkpoint_sha": ckpt_sha or None,
        "risk_class": _resolve_risk_class(ctx, task, meso),
    }
    last_err = guards.redact(str(task.get("last_failure_error") or task.get("blocked_reason") or reason or "")).strip()[:400]
    branch_hint = f" na branch `{ckpt_branch}`" if ckpt_branch else ""
    sha_hint = f" (`{ckpt_sha[:12]}`)" if ckpt_sha else ""
    err_hint = f"\nÚltimo erro/veredito registrado: {last_err}" if last_err else ""
    note = format_meso_comment(
        next_state,
        f"Retomada em sessão limpa (fresh-context {next_retries}/{MAX_FRESH_CONTEXT_RETRIES}) autorizada: "
        f"commit de checkpoint confirmado{branch_hint}{sha_hint}. "
        f"Na próxima sessão: releia a spec em `.spec/`, inspecione `git diff` do checkpoint e o último erro antes de prosseguir."
        f"{err_hint}",
    )
    _requeue_to_engineer(ctx, kb, target_board, task, note=note)
    return {
        "enabled": True,
        "task_id": tid,
        "requeued": True,
        "escalated": False,
        "fresh_context_retries": next_retries,
        "checkpoint": checkpoint,
    }
