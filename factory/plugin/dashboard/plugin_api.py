"""FastAPI routes for the AI Town Factory Control Panel (`/api/plugins/aitown-governance/`).

Loaded dynamically via Hermes's `import_user_code`, so no package-relative
imports (`from .. import ...`) are used here.
"""
from __future__ import annotations

import functools
import importlib
import importlib.machinery
import os
import re
import sys
import types
from pathlib import Path
from typing import Any, Literal, Optional
from urllib.parse import urlparse

from fastapi import APIRouter, Depends, HTTPException, Query, Request
from pydantic import BaseModel, ConfigDict, Field, StrictBool

_PLUGIN_ROOT = Path(__file__).resolve().parent.parent


def _load_control_panel():
    pkg_name = "_riseon_governance_pkg"
    mod_name = f"{pkg_name}.control_panel"
    if mod_name in sys.modules:
        return sys.modules[mod_name]
    if pkg_name not in sys.modules:
        pkg_spec = importlib.machinery.ModuleSpec(pkg_name, loader=None, is_package=True)
        pkg_spec.submodule_search_locations = [str(_PLUGIN_ROOT)]
        pkg = types.ModuleType(pkg_name)
        pkg.__spec__ = pkg_spec
        pkg.__path__ = [str(_PLUGIN_ROOT)]
        pkg.__package__ = pkg_name
        pkg.__file__ = str(_PLUGIN_ROOT / "__init__.py")
        sys.modules[pkg_name] = pkg
    return importlib.import_module(mod_name)


_LOCAL_HOSTS = frozenset({"127.0.0.1", "localhost", "::1"})
_HOST_RE = re.compile(r"^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$")


def _allowed_origins_hosts() -> frozenset[str]:
    domain = os.environ.get("AITOWN_INTERNAL_DOMAIN", "").strip().lower()
    if domain and ".." not in domain and _HOST_RE.fullmatch(domain):
        return _LOCAL_HOSTS | {f"hermes.{domain}"}
    return _LOCAL_HOSTS


def _verify_same_origin(request: Request) -> None:
    if request.method not in {"POST", "PUT", "PATCH", "DELETE"}:
        return
    allowed_hosts = _allowed_origins_hosts()
    for header in ("origin", "referer"):
        val = (request.headers.get(header) or "").strip()
        if not val:
            continue
        parsed = urlparse(val)
        host = (parsed.hostname or "").lower()
        if host not in allowed_hosts:
            raise HTTPException(status_code=403, detail=f"CSRF check failed: untrusted {header}")


cp = _load_control_panel()
router = APIRouter(dependencies=[Depends(_verify_same_origin)])


def _ctx():
    return cp.FactoryContext()


def _guarded(fn):
    @functools.wraps(fn)
    def wrapper(*args, **kwargs):
        try:
            return fn(*args, **kwargs)
        except PermissionError as exc:
            raise HTTPException(status_code=403, detail=str(exc)) from exc
        except (KeyError, FileNotFoundError) as exc:
            raise HTTPException(status_code=404, detail=str(exc)) from exc
        except ValueError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

    return wrapper


# --- Request schemas -------------------------------------------------------

class DispatcherPatchBody(BaseModel):
    model_config = ConfigDict(extra="forbid")
    dispatch_in_gateway: StrictBool


class AuxiliaryRouteBody(BaseModel):
    model_config = ConfigDict(extra="forbid")
    provider: str
    model: str


class AuxiliaryConfigPatchBody(BaseModel):
    model_config = ConfigDict(extra="forbid")
    task: str = "triage_specifier"
    provider: str
    model: str = ""
    timeout: int = Field(default=120, ge=10, le=600)
    fallback_chain: list[AuxiliaryRouteBody] = Field(default_factory=list, max_length=8)


class LaunchFollowupBody(BaseModel):
    model_config = ConfigDict(extra="forbid")
    board: Optional[str] = None
    auto_dispatch: StrictBool = True


class DispatchNudgeBody(BaseModel):
    board: Optional[str] = None
    dry_run: bool = False

class MonitorRunBody(BaseModel):
    board: Optional[str] = None
    dry_run: bool = False

class CreateBoardBody(BaseModel):
    slug: str
    name: Optional[str] = None
    description: Optional[str] = None
    switch: bool = False


class SwitchBoardBody(BaseModel):
    slug: str


class CreateCardBody(BaseModel):
    title: str
    body: Optional[str] = None
    assignee: Optional[str] = None
    priority: int = 1
    triage: bool = False
    blocked: bool = False
    board: Optional[str] = None
    repo: Optional[str] = None
    goal_mode: Optional[bool] = None
    goal_max_turns: Optional[int] = None
    workflow_template_id: Optional[str] = None
    current_step_key: Optional[str] = None


class CardActionBody(BaseModel):
    task_id: str
    action: str
    note: Optional[str] = None
    board: Optional[str] = None
    actor: Optional[str] = None
    answers: Optional[Any] = None
    assignee: Optional[str] = None
    unlink_parents: bool = False
    auto_dispatch: bool = False
    allow_instruction_write: Optional[list[str]] = None


class CardSpecifyBody(BaseModel):
    task_id: str
    board: Optional[str] = None
    assignee: Optional[str] = None
    actor: Optional[str] = None


class BatchCardActionBody(BaseModel):
    task_ids: list[str] = Field(min_length=1)
    action: str
    note: Optional[str] = None
    board: Optional[str] = None
    actor: Optional[str] = None


class RecoverBody(BaseModel):
    board: Optional[str] = None
    dry_run: bool = False


class ProjectInspectBody(BaseModel):
    workspace: str




class MigrateRepositoryBody(BaseModel):
    model_config = ConfigDict(extra="forbid")
    source_url: str
    source_auth: Literal["none", "github"] = "none"
    clean: StrictBool = False
    mode: Literal["history", "snapshot"] = "history"
    snapshot_ref: str = ""


class IntegrationRefreshBody(BaseModel):
    model_config = ConfigDict(extra="forbid")


class LaunchWorkflowBody(BaseModel):
    template_id: str
    summary: str = ""
    repo: str = ""
    description: str = ""
    board: Optional[str] = None
    auto_dispatch: bool = True



class ClassifyBody(BaseModel):
    repo: str
    paths: list[str] = Field(default_factory=list)
    additions: int = 0
    deletions: int = 0
    requested_risk: Optional[str] = None


class ClearBudgetHaltBody(BaseModel):
    model_config = ConfigDict(extra="forbid")
    scope: str
    subject: str
    board: Optional[str] = None
    unblock: bool = False
    note: Optional[str] = None
    actor: Optional[str] = None




# --- Routes ----------------------------------------------------------------

@router.get("/monitor")
@_guarded
def monitor_signals():
    return cp.get_monitor_signals(_ctx())

@router.post("/monitor/run")
@_guarded
def monitor_run(payload: MonitorRunBody):
    return cp.run_monitor_triage(_ctx(), board=payload.board, dry_run=payload.dry_run)

@router.get("/overview")
@_guarded
def overview(board: Optional[str] = Query(None)):
    return cp.get_overview(_ctx(), board=board)


@router.get("/workflows")
@_guarded
def workflows(board: Optional[str] = Query(None)):
    return cp.get_workflows(_ctx(), board=board)


@router.put("/workflows/dispatcher")
@_guarded
def update_dispatcher(payload: DispatcherPatchBody):
    return cp.set_dispatcher_paused(_ctx(), paused=not payload.dispatch_in_gateway)


@router.get("/workflows/auxiliary")
@_guarded
def auxiliary_config():
    return cp.get_auxiliary_config(_ctx())


@router.put("/workflows/auxiliary")
@_guarded
def update_auxiliary_config(payload: AuxiliaryConfigPatchBody):
    return cp.set_auxiliary_config(
        _ctx(),
        task=payload.task,
        provider=payload.provider,
        model=payload.model,
        timeout=payload.timeout,
        fallback_chain=[item.model_dump() for item in payload.fallback_chain],
    )


@router.post("/workflows/dispatch")
@_guarded
def dispatch_nudge(payload: DispatchNudgeBody):
    return cp.nudge_dispatcher(_ctx(), board=payload.board, dry_run=payload.dry_run)


@router.post("/workflows/boards")
@_guarded
def create_board(payload: CreateBoardBody):
    return cp.create_board(_ctx(), slug=payload.slug, name=payload.name, description=payload.description, switch=payload.switch)


@router.post("/workflows/boards/switch")
@_guarded
def switch_board(payload: SwitchBoardBody):
    return cp.switch_board(_ctx(), payload.slug)


@router.post("/workflows/cards")
@_guarded
def create_card(payload: CreateCardBody):
    return cp.create_card(
        _ctx(),
        title=payload.title,
        body=payload.body,
        assignee=payload.assignee,
        priority=payload.priority,
        triage=payload.triage,
        blocked=payload.blocked,
        board=payload.board,
        repo=payload.repo,
        goal_mode=payload.goal_mode,
        goal_max_turns=payload.goal_max_turns,
        workflow_template_id=payload.workflow_template_id,
        current_step_key=payload.current_step_key,
    )


@router.post("/workflows/cards/action")
@_guarded
def card_action(payload: CardActionBody, request: Request):
    actor = (payload.actor or request.headers.get("X-Aitown-Actor") or "operator").strip() or "operator"
    if payload.answers is not None:
        return cp.submit_decision_interview(
            _ctx(),
            task_id=payload.task_id,
            answers=payload.answers,
            note=payload.note,
            action=payload.action,
            board=payload.board,
            actor=actor,
        )
    return cp.transition_card(
        _ctx(),
        task_id=payload.task_id,
        action=payload.action,
        note=payload.note,
        board=payload.board,
        actor=actor,
        assignee=payload.assignee,
        unlink_parents=payload.unlink_parents,
        auto_dispatch=payload.auto_dispatch,
        allow_instruction_write=payload.allow_instruction_write,
    )


@router.post("/workflows/cards/specify")
@_guarded
def card_specify(payload: CardSpecifyBody, request: Request):
    actor = (payload.actor or request.headers.get("X-Aitown-Actor") or "operator").strip() or "operator"
    return cp.specify_card(
        _ctx(),
        task_id=payload.task_id,
        board=payload.board,
        assignee=payload.assignee,
        actor=actor,
    )


@router.post("/workflows/cards/interview")
@_guarded
def card_interview(payload: CardActionBody, request: Request):
    actor = (payload.actor or request.headers.get("X-Aitown-Actor") or "operator").strip() or "operator"
    return cp.submit_decision_interview(
        _ctx(),
        task_id=payload.task_id,
        answers=payload.answers,
        note=payload.note,
        action=payload.action,
        board=payload.board,
        actor=actor,
    )




@router.post("/workflows/migrate")
@_guarded
def migrate_repository(payload: MigrateRepositoryBody):
    return cp.migrate_repository(
        _ctx(), source_url=payload.source_url, source_auth=payload.source_auth, clean=payload.clean,
        mode=payload.mode, snapshot_ref=payload.snapshot_ref,
    )


@router.get("/integrations/github")
@_guarded
def github_integration():
    return cp.get_github_integration(_ctx())


@router.post("/integrations/github/refresh")
@_guarded
def github_integration_refresh(payload: IntegrationRefreshBody | None = None):
    return cp.get_github_integration(_ctx(), refresh=True)


@router.post("/workflows/launch")
@_guarded
def launch_workflow(payload: LaunchWorkflowBody):
    return cp.launch_workflow(
        _ctx(),
        template_id=payload.template_id,
        summary=payload.summary,
        repo=payload.repo,
        description=payload.description,
        board=payload.board,
        auto_dispatch=payload.auto_dispatch,
    )


@router.get("/agents")
@_guarded
def agents():
    return cp.get_agents(_ctx())




@router.post("/agents/probe")
@_guarded
def probe_agents():
    return cp.run_probes(_ctx())


@router.get("/governance")
@_guarded
def governance():
    return cp.get_governance(_ctx())




@router.post("/governance/classify")
@_guarded
def classify(payload: ClassifyBody):
    return cp.simulate_classify(
        _ctx(),
        repo=payload.repo,
        paths=payload.paths,
        additions=payload.additions,
        deletions=payload.deletions,
        requested_risk=payload.requested_risk,
    )


@router.get("/delivery")
@_guarded
def delivery(ref: str = Query("main")):
    return cp.get_delivery(_ctx(), ref=ref)




@router.get("/delivery/ci")
@_guarded
def ci_status(repo: str = Query(...), ref: str = Query("main")):
    return cp.get_ci_status(_ctx(), repo=repo, ref=ref)


@router.get("/workspaces")
@_guarded
def workspaces():
    return cp.get_workspaces(_ctx())


@router.get("/metrics")
@_guarded
def metrics(board: Optional[str] = Query(None)):
    return cp.get_metrics(_ctx(), board=board)


@router.get("/attention")
@_guarded
def attention(board: Optional[str] = Query(None)):
    return cp.get_attention(_ctx(), board=board)


@router.get("/queue")
@_guarded
def queue(board: Optional[str] = Query(None), all_boards: bool = Query(False)):
    return cp.get_queue(_ctx(), board=board, all_boards=all_boards)


@router.get("/decision-requests")
@_guarded
def decision_requests(board: Optional[str] = Query(None), include_ci: bool = Query(False)):
    return cp.get_decision_requests(_ctx(), board=board, include_ci=include_ci)


@router.post("/workflows/cards/batch-action")
@_guarded
def batch_card_action(payload: BatchCardActionBody, request: Request):
    actor = (payload.actor or request.headers.get("X-Aitown-Actor") or "operator").strip() or "operator"
    return cp.batch_transition_cards(
        _ctx(),
        task_ids=payload.task_ids,
        action=payload.action,
        note=payload.note,
        board=payload.board,
        actor=actor,
    )


@router.get("/workflows/cards/{task_id}")
@_guarded
def card_detail(
    task_id: str,
    board: Optional[str] = Query(None),
    include_ci: bool = Query(False),
):
    return cp.get_card_detail(_ctx(), task_id=task_id, board=board, include_ci=include_ci)


@router.post("/workflows/cards/{task_id}/launch-followup")
@_guarded
def launch_followup(task_id: str, request: Request, payload: Optional[LaunchFollowupBody] = None):
    body = payload or LaunchFollowupBody()
    actor = (request.headers.get("X-Aitown-Actor") or "operator").strip() or "operator"
    return cp.boards.launch_post_onboarding_followup(
        _ctx(), task_id=task_id, board=body.board, actor=actor, auto_dispatch=body.auto_dispatch
    )


@router.post("/workflows/recover")
@_guarded
def recover_board(payload: RecoverBody):
    return cp.recover_blocked_cards(_ctx(), board=payload.board, dry_run=payload.dry_run)


@router.get("/capabilities")
@_guarded
def capabilities():
    return cp.get_executor_capabilities(_ctx())


@router.post("/project/inspect")
@_guarded
def inspect_project(payload: ProjectInspectBody):
    return cp.inspect_project_contract(_ctx(), workspace=payload.workspace)


@router.get("/sandboxes")
@_guarded
def sandboxes():
    return cp.get_sandboxes(_ctx())


@router.delete("/sandboxes/{sandbox_id}")
@_guarded
def terminate_sandbox(
    sandbox_id: str,
    request: Request,
    note: Optional[str] = Query(None),
):
    actor = (request.headers.get("X-Aitown-Actor") or "operator").strip() or "operator"
    return cp.terminate_sandbox(_ctx(), sandbox_id=sandbox_id, actor=actor, note=note)


@router.get("/budgets")
@_guarded
def budgets(board: Optional[str] = Query(None)):
    return cp.get_budgets(_ctx(), board=board)


@router.post("/budgets/clear")
@_guarded
def clear_budget_halt(payload: ClearBudgetHaltBody, request: Request):
    actor = (payload.actor or request.headers.get("X-Aitown-Actor") or "operator").strip() or "operator"
    return cp.clear_budget_halt(
        _ctx(),
        scope=payload.scope,
        subject=payload.subject,
        board=payload.board,
        unblock=payload.unblock,
        actor=actor,
        note=payload.note,
    )
