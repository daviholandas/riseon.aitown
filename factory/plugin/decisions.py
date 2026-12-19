"""Human decisions for the AI Town Factory: attention queue, decision requests and gate actions.

Real decisions only (merge/spec approvals, loop-cap escalations, factory defects owned by operator, blocked cards);
recovery, policy gates and factory defect routing delegate to `gates_and_blockers` and `policy.engine`.
"""
from __future__ import annotations

import datetime as dt
import time
from typing import Any

try:
    from . import budgets
    from . import factory_platform as fp
    from . import gates_and_blockers as gb
    from . import housekeeper_client
    from . import project_contract as pc
    from .policy import engine as policy_engine
    from .panel_core import (
        BOARD_SLUG_RE, FactoryContext, _normalize_actor, _with_platform_env,
    )
    from .boards import (
        _kanban, card_devsecops_state, enrich_task_queue_state, transition_card,
    )
except ImportError:  # loaded outside package context (control_panel.py imported by path)
    import budgets  # type: ignore
    import factory_platform as fp  # type: ignore
    import gates_and_blockers as gb  # type: ignore
    import housekeeper_client  # type: ignore
    import project_contract as pc  # type: ignore
    from policy import engine as policy_engine  # type: ignore
    from panel_core import (  # type: ignore
        BOARD_SLUG_RE, FactoryContext, _normalize_actor, _with_platform_env,
    )
    from boards import (  # type: ignore
        _kanban, card_devsecops_state, enrich_task_queue_state, transition_card,
    )

__all__ = [
    "format_decision_interview_record", "submit_decision_interview", "_factory_board_tasks",
    "_build_decision_requests", "_scoped_tasks", "get_decision_requests", "_age_hours", "_card_age_hours",
    "_defect_card_links", "get_attention", "batch_transition_cards", "approve_policy_gate",
    "auto_advance_routine_cards", "recover_blocked_cards", "route_factory_defects",
    "get_budgets", "clear_budget_halt",
]


def format_decision_interview_record(
    answers: list[dict[str, Any]] | dict[str, Any] | None = None,
    note: str | None = None,
    actor: str = "operator",
) -> str:
    """Structured decision note (`## Ata de Decisão Aprovada [actor=…]`) from explicit answers and an optional note."""
    lines: list[str] = [f"## Ata de Decisão Aprovada [actor={_normalize_actor(actor)}]"]
    if isinstance(answers, list):
        for idx, item in enumerate(answers, start=1):
            if not isinstance(item, dict):
                continue
            q = str(item.get("question") or item.get("topic") or item.get("id") or f"Ponto {idx}").strip()
            a = str(item.get("answer") or item.get("value") or "").strip()
            if a:
                lines.append(f"- **{q}**: {a}")
    elif isinstance(answers, dict):
        for k, v in answers.items():
            a = str(v or "").strip()
            if a:
                lines.append(f"- **{str(k).strip()}**: {a}")
    clean_note = (note or "").strip()
    if clean_note:
        lines.append(f"\nObservação adicional: {clean_note}")
    return "\n".join(lines) if len(lines) > 1 else (clean_note or f"[{_normalize_actor(actor)}] Aprovado via Entrevista de Gate")


def submit_decision_interview(
    ctx: FactoryContext,
    *,
    task_id: str,
    answers: list[dict[str, Any]] | dict[str, Any] | None = None,
    note: str | None = None,
    action: str = "approve_gate",
    board: str | None = None,
    actor: str = "operator",
) -> dict[str, Any]:
    """Compatibility shim for `/workflows/cards/interview`: record a structured decision note, then transition.

    `answers` are written verbatim (no prose parsing) as `## Ata de Decisão Aprovada [actor=…]`; on approval the
    record is also attached to the child cards that depended on the decision.
    """
    actor_clean = _normalize_actor(actor)
    record = format_decision_interview_record(answers=answers, note=note, actor=actor_clean)
    res = transition_card(
        ctx,
        task_id=task_id,
        action=action,
        note=record,
        board=board,
        actor=actor_clean,
    )
    kb = _kanban(ctx)
    if action in {"approve_gate", "complete"} and hasattr(kb, "cards") and isinstance(getattr(kb, "cards", None), list):
        prop_count = 0
        for child in getattr(kb, "cards"):
            if isinstance(child, dict) and task_id in (child.get("parents") or []):
                child.setdefault("comments", []).append({
                    "author": actor_clean,
                    "body": f"## Decisão Incorporada do Gate {task_id}\n\n{record}",
                })
                prop_count += 1
        res["propagated_children"] = prop_count
    res["decision_record"] = record
    return res


def _factory_board_tasks(kb: Any, primary_board: str) -> list[dict[str, Any]]:
    """Cards of the `factory` board (DF defect cards) unless it is already the board in view; [] when it does not exist."""
    if primary_board == gb.FACTORY_BOARD:
        return []
    try:
        return list(kb.snapshot(board=gb.FACTORY_BOARD).get("tasks") or [])
    except Exception:
        return []


def _build_decision_requests(
    ctx: FactoryContext,
    scoped_tasks: list[tuple[str, dict[str, Any]]],
    *,
    include_ci: bool = False,
) -> list[dict[str, Any]]:
    pol = policy_engine.Policy.load(ctx.policy_dir)
    items: list[dict[str, Any]] = []
    with _with_platform_env(ctx):
        gh_ok = include_ci and fp.github_available()
        for task_board, t in scoped_tasks:
            ci_info = None
            pr_url = str(t.get("pr_url") or "")
            if gh_ok and pr_url:
                m = gb._PR_URL_RE.match(pr_url)
                if m:
                    try:
                        ci_info = fp.ci_status(m.group(1), m.group(2))
                    except Exception:
                        ci_info = None
            dr = gb.build_decision_request(t, ci_info=ci_info, policy_info={"policy_digest": pol.digest[:12]})
            if dr is not None:
                dr.setdefault("board", task_board)
                items.append(dr)
    return items


def _scoped_tasks(
    kb: Any, snap: dict[str, Any]
) -> tuple[str, list[dict[str, Any]], list[dict[str, Any]], list[tuple[str, dict[str, Any]]]]:
    """(board in view, its cards, factory-board cards, every (board, card) pair feeding the decision requests)."""
    primary_board = str(snap.get("board", "default"))
    primary_tasks = list(snap.get("tasks") or [])
    scoped: list[tuple[str, dict[str, Any]]] = [(primary_board, t) for t in primary_tasks]
    if primary_board == gb.FACTORY_BOARD:
        return primary_board, primary_tasks, primary_tasks, scoped
    factory_tasks = _factory_board_tasks(kb, primary_board)
    scoped += [(gb.FACTORY_BOARD, t) for t in factory_tasks]
    return primary_board, primary_tasks, factory_tasks, scoped


def get_decision_requests(ctx: FactoryContext, *, board: str | None = None, include_ci: bool = False) -> dict[str, Any]:
    if board and not BOARD_SLUG_RE.match(board):
        raise ValueError(f"board slug inválido: {board!r}")
    kb = _kanban(ctx)
    snap = kb.snapshot(board=board)
    primary_board, _, _, scoped_tasks = _scoped_tasks(kb, snap)
    items = _build_decision_requests(ctx, scoped_tasks, include_ci=include_ci)
    return {
        "board": primary_board,
        "count": len(items),
        "decision_requests": items,
    }


def _age_hours(ts: Any, now: float) -> float | None:
    epoch = gb.parse_epoch(ts)
    return None if epoch is None else round(max(0.0, now - epoch) / 3600.0, 1)


def _card_age_hours(card: dict[str, Any], now: float) -> float | None:
    """Hours since the card's last event (Hermes has no `updated_at`), else its update/creation time."""
    return _age_hours(card.get("last_event_at") or card.get("updated_at") or card.get("created_at"), now)


def _defect_card_links(rows: dict[str, Any], product_tasks: list[dict[str, Any]]) -> dict[str, list[str]]:
    """defect card id -> product card ids carrying its `[factory-defect=<id>]` marker (windowed links + card comments)."""
    links: dict[str, list[str]] = {}

    def add(defect_id: str, task_id: str) -> None:
        bucket = links.setdefault(defect_id, [])
        if task_id not in bucket:
            bucket.append(task_id)

    for link in rows.get("defect_links") or ():
        add(str(link.get("defect_id")), str(link.get("task_id")))
    for t in product_tasks:
        for comment in (*(t.get("comments") or ()), *(t.get("recent_comments") or ())):
            marker = gb.DEFECT_MARKER_RE.search(str(comment.get("body") or ""))
            if marker:
                add(marker.group(1), str(t.get("id")))
    return links


def get_attention(ctx: FactoryContext, board: str | None = None) -> dict[str, Any]:
    """Attention-first home: what needs the operator, is the line flowing, what is broken in the factory.

    - `needs_you`: decision requests (product decisions, gates, review-ready cards) plus open `DF — …` defect cards
      owned by `operator` (credentials/permissions). DF cards owned by anyone else are only listed in `factory_defects`.
      Defect cards first, then oldest first. Each item carries the card `status` and a `factory_defect` flag.
    - `line_health`: `gb.compute_line_health` over `kb.line_health_rows` (30-day windowed queries, run only here so
      the hot `snapshot()` stays cheap); definitions in its docstring.
    - `factory_defects`: open cards of board `factory` (none when that board does not exist), `needs_operator` first,
      then by number of affected product cards. `affected_cards` = cards of the board in view carrying the
      `[factory-defect=<id>]` marker, plus the cards of that board listed in the defect body, minus cards already `done`.
    - `age_hours`: hours since the card's last event (creation when it has none).
    - `kanban_unavailable`: the Kanban backend (hermes_cli) is not importable here.
    """
    if board and not BOARD_SLUG_RE.match(board):
        raise ValueError(f"board slug inválido: {board!r}")
    kb = _kanban(ctx)
    snap = kb.snapshot(board=board)
    primary_board, product_tasks, factory_tasks, scoped_tasks = _scoped_tasks(kb, snap)
    rows_fn = getattr(kb, "line_health_rows", None)
    rows: dict[str, Any] = rows_fn(board=primary_board) if rows_fn is not None else {}
    now = time.time()
    product_tasks = enrich_task_queue_state(product_tasks, now=now)
    scoped_tasks = (
        [(primary_board, t) for t in product_tasks]
        if primary_board == gb.FACTORY_BOARD
        else [(primary_board, t) for t in product_tasks] + [(gb.FACTORY_BOARD, t) for t in factory_tasks]
    )
    cards_by_key = {(primary_board, str(t.get("id"))): t for t in product_tasks}
    cards_by_key.update({(gb.FACTORY_BOARD, str(t.get("id"))): t for t in factory_tasks})

    in_view_is_factory = primary_board == gb.FACTORY_BOARD
    # Housekeeper (ADR-0013): defect cards with a live lease are marked `housekeeper: {state, run_id, …}` and
    # consumers render "Being handled by the Housekeeper" instead of approval buttons. The key only exists when the
    # writer client is configured, so the payload is unchanged while the feature is off.
    hk_on = housekeeper_client.enabled()
    hk_index = housekeeper_client.lease_index() if hk_on else {}
    links = _defect_card_links(rows, [] if in_view_is_factory else product_tasks)
    card_status: dict[str, Any] = {}
    if not in_view_is_factory:
        card_status = {str(t.get("id")): t.get("status") for t in product_tasks}
        card_status.update({str(r.get("id")): r.get("status") for r in rows.get("raw_task_rows") or ()})
    factory_defects: list[dict[str, Any]] = []
    for t in factory_tasks:
        if str(t.get("status") or "") in {"done", "archived"}:
            continue
        info = gb.parse_factory_defect(t)
        tid = str(t.get("id"))
        body_ids = [] if in_view_is_factory else [cid for card_board, cid in info["affected"] if card_board == primary_board]
        affected = [cid for cid in dict.fromkeys([*links.get(tid, []), *body_ids]) if card_status.get(cid) != "done"]
        defect_entry = {
            "task_id": tid,
            "title": t.get("title"),
            "category": info["category"],
            "cause": info["cause"],
            "fingerprint": info["fingerprint"],
            "owner": info["owner"],
            "status": t.get("status"),
            "affected_cards": affected,
            "age_hours": _card_age_hours(t, now),
            "needs_operator": info["owner"] == "operator",
        }
        if hk_on:
            defect_entry["housekeeper"] = housekeeper_client.housekeeper_state(tid, index=hk_index)
        factory_defects.append(defect_entry)
    factory_defects.sort(key=lambda d: (not d["needs_operator"], -len(d["affected_cards"])))
    defect_by_id = {d["task_id"]: d for d in factory_defects}

    needs_you: list[dict[str, Any]] = []
    for dr in _build_decision_requests(ctx, scoped_tasks):
        tid = str(dr.get("task_id"))
        task_board = str(dr.get("board") or primary_board)
        is_defect = bool(dr.get("factory_defect"))
        if is_defect and not (defect_by_id.get(tid) or {}).get("needs_operator"):
            continue
        card = cards_by_key.get((task_board, tid)) or {}
        need_entry = {
            "task_id": tid,
            "board": task_board,
            "title": dr.get("title"),
            "status": dr.get("status"),
            "category": dr.get("category"),
            "decision_kind": dr.get("decision_kind"),
            "question": dr.get("question"),
            "recommendation": dr.get("recommendation"),
            "commands": dr.get("commands"),
            "age_hours": _card_age_hours(card, now),
            "factory_defect": is_defect,
            "devsecops": card_devsecops_state(card) if card else None,
        }
        if hk_on and is_defect:
            need_entry["housekeeper"] = housekeeper_client.housekeeper_state(tid, board=task_board, index=hk_index)
        needs_you.append(need_entry)
    needs_you.sort(key=lambda n: (
        not n["factory_defect"],
        -len(defect_by_id[n["task_id"]]["affected_cards"]) if n["factory_defect"] else 0,
        -(n["age_hours"] if n["age_hours"] is not None else -1.0),
    ))

    needs_keys = {(str(n.get("board") or primary_board), str(n.get("task_id"))) for n in needs_you}
    parked_queue: list[dict[str, Any]] = []
    for card in product_tasks:
        tid = str(card.get("id") or "")
        st = str(card.get("status") or "").lower()
        assignee = str(card.get("assignee") or "").strip()
        if (primary_board, tid) in needs_keys or st in {"done", "archived", "running", "review", "blocked"}:
            continue
        if st not in {"triage", "todo"} and not (st == "ready" and assignee not in gb.WORKER_PROFILES):
            continue
        bp = list(card.get("blocking_parents") or [])
        parked_entry = {
            "task_id": tid,
            "board": primary_board,
            "title": card.get("title"),
            "status": st,
            "assignee": card.get("assignee"),
            "age_hours": _card_age_hours(card, now),
            "blocking_parents": bp,
            "parked_reason": card.get("parked_reason"),
            "available_actions": list(card.get("available_actions") or []),
            "commands": {
                "promote": (
                    f"/factory promote {tid} --unlink"
                    if bp
                    else (
                        f"/factory promote {tid} --assignee engineer"
                        if assignee not in gb.WORKER_PROFILES
                        else f"/factory promote {tid}"
                    )
                ),
                "archive": f"/factory archive {tid}",
            },
        }
        if hk_on and in_view_is_factory and gb.is_factory_defect_card(card):
            parked_entry["housekeeper"] = housekeeper_client.housekeeper_state(tid, board=primary_board, index=hk_index)
        parked_queue.append(parked_entry)

    return {
        "checked_at": dt.datetime.fromtimestamp(now, dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "board": primary_board,
        "kanban_unavailable": bool(snap.get("kanban_unavailable")),
        "needs_you": needs_you,
        "parked_queue": parked_queue,
        "line_health": gb.compute_line_health(
            product_tasks,
            rows.get("raw_run_rows") or [],
            rows.get("raw_event_rows") or [],
            rows.get("raw_comment_rows") or [],
            rows.get("raw_task_rows"),
            now=now,
        ),
        "factory_defects": factory_defects,
    }


def batch_transition_cards(
    ctx: FactoryContext,
    *,
    task_ids: list[str],
    action: str,
    note: str | None = None,
    board: str | None = None,
    actor: str = "operator",
) -> dict[str, Any]:
    return gb.batch_transition_cards(
        ctx,
        task_ids=task_ids,
        action=action,
        note=note,
        board=board,
        actor=_normalize_actor(actor),
        transition_fn=transition_card,
    )


def approve_policy_gate(
    ctx: FactoryContext,
    *,
    task_id: str,
    action: str = "approve_gate",
    note: str | None = None,
    board: str | None = None,
    actor: str = "operator",
    verify_ci: bool = True,
) -> dict[str, Any]:
    with _with_platform_env(ctx):
        return gb.evaluate_and_apply_policy_gate(
            ctx,
            task_id=task_id,
            action=action,
            note=note,
            board=board,
            actor=_normalize_actor(actor),
            verify_ci=verify_ci,
            snapshot_fn=lambda c, board=None: _kanban(c).snapshot(board=board),
            transition_fn=transition_card,
        )


def auto_advance_routine_cards(ctx: FactoryContext, *, board: str | None = None) -> dict[str, Any]:
    with _with_platform_env(ctx):
        return gb.auto_advance_routine_cards(
            ctx,
            board=board,
            snapshot_fn=lambda c, board=None: _kanban(c).snapshot(board=board),
            transition_fn=transition_card,
        )


def recover_blocked_cards(ctx: FactoryContext, *, board: str | None = None, dry_run: bool = False) -> dict[str, Any]:
    with _with_platform_env(ctx):
        return gb.recover_blocked_cards(
            ctx,
            board=board,
            dry_run=dry_run,
            snapshot_fn=lambda c, board=None: _kanban(c).snapshot(board=board),
            transition_fn=transition_card,
            probe_fn=pc.probe_executor_capabilities,
            kanban=_kanban(ctx),
        )


def route_factory_defects(
    ctx: FactoryContext,
    *,
    board: str | None = None,
    dry_run: bool = False,
    task_ids: list[str] | None = None,
) -> dict[str, Any]:
    """Upsert one `DF — …` defect card per factory-scope blocker cause and link the affected product cards once."""
    if board and not BOARD_SLUG_RE.match(board):
        raise ValueError(f"board slug inválido: {board!r}")
    res = gb.route_factory_defects(
        ctx,
        board=board,
        dry_run=dry_run,
        snapshot_fn=lambda c, board=None: _kanban(c).snapshot(board=board),
        kanban=_kanban(ctx),
        only_task_ids=task_ids,
    )
    res.pop("defects", None)
    res.pop("recurrences", None)
    return res


def get_budgets(ctx: FactoryContext, *, board: str | None = None) -> dict[str, Any]:
    """Return token/cost budget status, daily caps, and active kill-switches."""
    if board and not BOARD_SLUG_RE.match(board):
        raise ValueError(f"board slug inválido: {board!r}")
    return budgets.get_budget_status(ctx, _kanban(ctx), board=board)


def clear_budget_halt(
    ctx: FactoryContext,
    *,
    scope: str,
    subject: str,
    board: str | None = None,
    unblock: bool = False,
    actor: str = "operator",
    note: str | None = None,
) -> dict[str, Any]:
    """Clear a budget kill-switch halt for a profile or card (optionally unblocking the card)."""
    if board and not BOARD_SLUG_RE.match(board):
        raise ValueError(f"board slug inválido: {board!r}")
    return budgets.clear_halt(
        ctx,
        scope=scope,
        subject=subject,
        board=board,
        unblock=bool(unblock),
        actor=_normalize_actor(actor),
        note=note,
        transition_fn=transition_card,
    )
