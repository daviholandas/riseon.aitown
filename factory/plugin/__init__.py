"""aitown-governance: AI Town factory governance for Hermes.

Advisory risk policy, read-only platform observation (Forgejo/GitHub + K8s),
and outbound DLP/platform guards. Authoritative delivery gates live outside the
agent domain (Forge branch protections, required CI, and human merge).
"""
from __future__ import annotations

import logging
import os
from pathlib import Path
import threading
import time

from . import control_panel as cp
from . import factory_platform as fp
from . import gates_and_blockers as gb
from . import budgets, gateway_env, guards, instruction_guard, meso_loop, schemas, telegram_ui, tools, monitor_loop
from .guards import check_tool_call

logger = logging.getLogger(__name__)
TOOLSET = "aitown_governance"


def _pre_tool_call(tool_name: str = "", args: dict | None = None, task_id: str = "", **kwargs):
    try:
        directive = check_tool_call(
            tool_name, args, profile=kwargs.get("profile"),
            session_key=str(kwargs.get("session_id") or task_id or "") or None, task_key=str(task_id or "") or None)
    except Exception:  # never break the agent loop on a guard bug, but log it
        logger.exception("riseon-governance guard failed for %s", tool_name)
        return None
    if directive:
        logger.warning("riseon-governance blocked %s (task %s)", tool_name, task_id)
    return directive


def _resolve_post_tool_board(args: dict | None) -> str | None:
    explicit = str((args or {}).get("board") or "").strip()
    if explicit:
        return explicit
    env_board = os.environ.get("HERMES_KANBAN_BOARD", "").strip()
    if env_board:
        return env_board
    env_db = os.environ.get("HERMES_KANBAN_DB", "").strip()
    if env_db:
        p = Path(env_db)
        return p.parent.name if p.parent.parent.name == "boards" else "default"
    return None


def _post_tool_call(
    tool_name: str = "",
    args: dict | None = None,
    result=None,
    task_id: str = "",
    status: str | None = None,
    **kwargs,
):
    """Observer (cannot veto): close the ci_pending dispatch race and backfill task tracks on creation."""
    try:
        if str(status or "").strip().lower() == "error":
            return None
        if tool_name == "kanban_request_review":
            tid = str((args or {}).get("task_id") or "").strip() or instruction_guard._effective_task_id(
                str(task_id or "") or None, os.environ
            )
            board = _resolve_post_tool_board(args)
            if tid and board != gb.FACTORY_BOARD:
                ctx = cp.FactoryContext(hermes_root=cp.resolve_hermes_root())
                meso_loop.enter_ci_pending_if_needed(ctx, task_id=str(tid), board=board)
        elif tool_name == "kanban_create" and not guards._is_worker_context():
            board = _resolve_post_tool_board(args)
            if board != gb.FACTORY_BOARD:
                ctx = cp.FactoryContext(hermes_root=cp.resolve_hermes_root())
                kb = cp._kanban(ctx)
                if hasattr(kb, "normalize_task_tracks"):
                    kb.normalize_task_tracks(board=board)
    except Exception:
        logger.exception("riseon-governance: post_tool_call falhou (%s)", tool_name)
    return None


def _on_kanban_worker_exited(task_id: str = "", board: str | None = None, **kwargs):
    """Observer (cannot veto): handle fresh-context checkpointing and route factory-scope stops right away.

    Best-effort and cheap: no exception ever reaches the Hermes dispatcher.
    """
    try:
        slug = str(board or "").strip() or None
        if not task_id or slug == gb.FACTORY_BOARD:
            return None
        ctx = cp.FactoryContext(hermes_root=cp.resolve_hermes_root())
        try:
            meso_loop.handle_worker_exit_checkpoint(ctx, task_id=str(task_id), board=slug, **kwargs)
        except Exception:
            logger.exception("riseon-governance: checkpoint do meso-loop falhou (task %s)", task_id)
        try:
            meso_loop.enter_ci_pending_if_needed(ctx, task_id=str(task_id), board=slug)
        except Exception:
            logger.exception("riseon-governance: entrada ci_pending do meso-loop falhou (task %s)", task_id)
        cp.route_factory_defects(ctx, board=slug, task_ids=[str(task_id)])
        try:
            cp.alert_parked_queue_cards(ctx, board=slug, task_ids=[str(task_id)])
        except Exception:
            logger.exception("riseon-governance: alerta de fila parada falhou (task %s)", task_id)
        try:
            telegram_ui.notify_pending_actions(ctx, board=slug)
        except Exception:
            logger.exception("riseon-governance: action card telegram falhou (task %s)", task_id)
    except Exception:
        logger.exception("riseon-governance: roteamento de defeito da factory falhou (task %s)", task_id)
    return None


TICK_ROUTE_MIN_INTERVAL_S = 60.0
_monotonic = time.monotonic
_tick_lock = threading.Lock()
_last_tick_route: dict[str, float] = {}
MONITOR_TICK_MIN_INTERVAL_S = 300.0
_last_monitor_tick: dict[str, float] = {}


def _on_kanban_dispatch_tick(board: str | None = None, dry_run: bool = False, outcome: str = "", **kwargs):
    """Observer in the dispatcher process: sweep a board for factory-scope stops and async meso-loop transitions.

    Covers clean `kanban_block` stops and async `ci_pending` / review-round checks, at most once per minute per board.
    Skips dry-run ticks, ticks that lost the dispatch lock, the `factory` board itself and worker processes. Never raises.
    """
    try:
        slug = str(board or "").strip() or None
        if dry_run or outcome == "skipped_locked" or slug == gb.FACTORY_BOARD or guards._is_worker_context():
            return None
        now = _monotonic()
        with _tick_lock:
            last = _last_tick_route.get(slug or "")
            if last is not None and now - last < TICK_ROUTE_MIN_INTERVAL_S:
                return None
            _last_tick_route[slug or ""] = now
        ctx = cp.FactoryContext(hermes_root=cp.resolve_hermes_root())
        try:
            cp.route_factory_defects(ctx, board=slug)
        except Exception:
            logger.exception("riseon-governance: varredura de defeitos da factory falhou (board %s)", board)
        try:
            budgets.enforce(ctx, cp._kanban(ctx), board=slug)
        except Exception:
            logger.exception("riseon-governance: budget enforcement failed (board %s)", board)
        if fp.is_forgejo_runtime() and slug != gb.FACTORY_BOARD:
            try:
                kb = cp._kanban(ctx)
                if hasattr(kb, "normalize_forgejo_contracts"):
                    kb.normalize_forgejo_contracts(board=slug)
            except Exception:
                logger.exception("riseon-governance: normalização de completion_contract Forgejo falhou (board %s)", board)
        if slug != gb.FACTORY_BOARD:
            try:
                kb = cp._kanban(ctx)
                if hasattr(kb, "normalize_task_tracks"):
                    kb.normalize_task_tracks(board=slug)
            except Exception:
                logger.exception("riseon-governance: normalização de workflow_template_id falhou (board %s)", board)
        try:
            meso_loop.process_meso_loop(ctx, board=slug)
        except Exception:
            logger.exception("riseon-governance: processamento do meso-loop falhou (board %s)", board)
        if slug and slug != "default" and os.environ.get("RISEON_MONITOR_LOOP_ENABLED", "1").lower() not in {"0", "false"}:
            with _tick_lock:
                last_monitor = _last_monitor_tick.get(slug or "")
                should_run = last_monitor is None or now - last_monitor >= MONITOR_TICK_MIN_INTERVAL_S
                if should_run: _last_monitor_tick[slug or ""] = now
            if should_run:
                try: monitor_loop.run_monitor_cycle(ctx, board=slug)
                except Exception: logger.exception("riseon-governance: monitor loop failed (board %s)", board)
        try:
            cp.alert_parked_queue_cards(ctx, board=slug)
        except Exception:
            logger.exception("riseon-governance: alerta de fila parada falhou (board %s)", board)
        try:
            telegram_ui.notify_pending_actions(ctx, board=slug)
        except Exception:
            logger.exception("riseon-governance: action card telegram falhou (board %s)", board)
    except Exception:
        logger.exception("riseon-governance: varredura do dispatch tick falhou (board %s)", board)
    return None


_gateway_env_lock = threading.Lock()
_gateway_env_synced = False


def _ensure_gateway_env_synced() -> None:
    """Mirror validated gateway placeholders into profile .env files once per gateway startup."""
    global _gateway_env_synced
    if guards._is_worker_context():
        return
    with _gateway_env_lock:
        if _gateway_env_synced:
            return
        _gateway_env_synced = True
        try:
            changes = gateway_env.sync_gateway_env_to_profiles(cp.resolve_hermes_root())
            if changes:
                logger.info("riseon-governance: %s", "; ".join(changes))
        except Exception:
            logger.exception("riseon-governance: gateway placeholder sync failed")


def register(ctx):
    _ensure_gateway_env_synced()
    ctx.register_tool(name="governance_classify", toolset=TOOLSET, schema=schemas.GOVERNANCE_CLASSIFY,
                      handler=tools.governance_classify, emoji="⚖️")
    ctx.register_tool(name="factory_ci_status", toolset=TOOLSET, schema=schemas.FACTORY_CI_STATUS,
                      handler=tools.factory_ci_status, check_fn=fp.github_available, emoji="🧪")
    ctx.register_tool(name="factory_pipeline_template", toolset=TOOLSET, schema=schemas.FACTORY_PIPELINE_TEMPLATE,
                      handler=tools.factory_pipeline_template, emoji="🧱")
    ctx.register_tool(name="factory_deploy_status", toolset=TOOLSET, schema=schemas.FACTORY_DEPLOY_STATUS,
                      handler=tools.factory_deploy_status, check_fn=fp.observer_available, emoji="🚀")
    ctx.register_tool(name="factory_runtime_events", toolset=TOOLSET, schema=schemas.FACTORY_RUNTIME_EVENTS,
                      handler=tools.factory_runtime_events, check_fn=fp.observer_available, emoji="📜")
    ctx.register_tool(name="factory_status", toolset=TOOLSET, schema=schemas.FACTORY_STATUS,
                      handler=tools.factory_status, emoji="📊")
    ctx.register_tool(name="factory_monitor_triage", toolset=TOOLSET, schema=schemas.FACTORY_MONITOR_TRIAGE,
                      handler=tools.factory_monitor_triage, check_fn=tools.is_lead_profile, emoji="🔎")
    ctx.register_tool(name="factory_dispatch_control", toolset=TOOLSET, schema=schemas.FACTORY_DISPATCH_CONTROL,
                      handler=tools.factory_dispatch_control, check_fn=tools.is_lead_profile, emoji="⚡")
    ctx.register_tool(name="factory_migrate_repository", toolset=TOOLSET, schema=schemas.FACTORY_MIGRATE_REPOSITORY,
                      handler=tools.factory_migrate_repository, check_fn=tools.is_lead_profile, emoji="📥")
    ctx.register_tool(name="factory_github_integration", toolset=TOOLSET, schema=schemas.FACTORY_GITHUB_INTEGRATION,
                      handler=tools.factory_github_integration, check_fn=tools.is_lead_profile, emoji="🔗")
    ctx.register_tool(name="factory_launch_workflow", toolset=TOOLSET, schema=schemas.FACTORY_LAUNCH_WORKFLOW,
                      handler=tools.factory_launch_workflow, check_fn=tools.is_lead_profile, emoji="🏭")
    if hasattr(ctx, "register_command"):
        for cmd_name, subcmd, desc, args_hint in tools.FACTORY_SLASH_SUBCOMMANDS:
            handler = (
                tools.handle_factory_slash_command
                if not subcmd
                else tools.make_factory_subcommand_handler(subcmd)
            )
            kwargs = {"description": desc}
            if args_hint:
                kwargs["args_hint"] = args_hint
            ctx.register_command(cmd_name, handler, **kwargs)
    if hasattr(ctx, "register_telegram_handler") and tools.is_lead_profile():
        ctx.register_telegram_handler(telegram_ui.install_telegram_handlers)
    ctx.register_hook("pre_tool_call", _pre_tool_call)
    ctx.register_hook("post_tool_call", _post_tool_call)
    ctx.register_hook("on_kanban_worker_exited", _on_kanban_worker_exited)
    ctx.register_hook("on_kanban_dispatch_tick", _on_kanban_dispatch_tick)
