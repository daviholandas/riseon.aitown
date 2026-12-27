"""Structured Decision Requests, blocker taxonomy, active SHA-bound gates, and flow metrics."""
from __future__ import annotations

import datetime as dt
import hashlib
import json
import logging
import re
import statistics
import threading
import time
from typing import Any, Callable

try:
    from . import factory_platform as fp
    from . import guards
    from . import instruction_guard as ig
    from . import project_contract as pc
    from .policy import engine as policy_engine
except ImportError:
    import factory_platform as fp  # type: ignore
    import guards  # type: ignore
    import instruction_guard as ig  # type: ignore
    import project_contract as pc  # type: ignore
    from policy import engine as policy_engine  # type: ignore

logger = logging.getLogger(__name__)

BLOCKER_CATEGORIES = (
    "needs_decision",
    "needs_credential",
    "needs_capability",
    "transient",
    "product_defect",
    "worker_failure",
    "policy_conflict",
)
# Defeitos da factory consomem a atenção do operador uma vez por causa (cartão DF), nunca por cartão de produto.
FACTORY_SCOPE_CATEGORIES = frozenset({"needs_capability", "needs_credential", "worker_failure", "transient", "policy_conflict"})
PRODUCT_SCOPE_CATEGORIES = frozenset({"needs_decision", "product_defect"})
FACTORY_BOARD = "factory"
DEFECT_TITLE_PREFIX = "DF — "
DEFECT_ASSIGNEE = "architect-lead"
DEFECT_KEY_PREFIX = "factory-defect:"
DEFECT_MARKER_PREFIX = "[factory-defect="
RECOVERY_MARKER_PREFIX = "[factory-recovery="
# Falhas transitórias só viram defeito quando reincidem com a mesma causa.
TRANSIENT_ROUTING_RECURRENCES = 2
_PR_URL_RE = fp.PR_URL_RE
_SHA_RE = re.compile(r"\b([0-9a-f]{40})\b")
_SCOPE_WORD_RE = re.compile(r"(?<![^\W_])(?:scopes?|escopos?)(?![^\W_])", re.IGNORECASE)


_CREDENTIAL_CAUSES: tuple[tuple[str, tuple[str, ...]], ...] = (
    ("forge_auth", ("forge_auth", "forge_write", "aitown-git-credential")),
    ("checks_read", ("checks:read", "github_checks_read")),
    (
        "github_workflows_write",
        (
            "github_workflows_write",
            "workflows:write",
            "without `workflow` permission",
            "refusing to allow a github app to create or update workflow",
        ),
    ),
    ("github_write", ("github_write",)),
    ("network_github", ("network_github",)),
    ("llm_provider_auth", ("providernotconfigurederror", "no usable credentials", "no credentials were found", "init-time provider resolution failed")),
    ("credential", ("credential",)),
)
_TRANSIENT_CAUSES: tuple[tuple[str, tuple[str, ...]], ...] = (
    ("stale_lock", ("stale_lock=",)),
    ("reclaimed", ("reclaimed ",)),
    ("rate_limit", ("rate limit",)),
    ("timeout", ("timed out", "timeout")),
    ("unreachable", ("unreachable",)),
)
# 5xx só como status HTTP explícito: números soltos (PIDs, "Line 502") não contam.
_HTTP_5XX_RE = re.compile(r"http\s*50[23](?!\d)|bad gateway|service unavailable")
# 401/403/404 só com contexto GitHub: "expects HTTP 404" numa asserção de teste é defeito de produto.
_GITHUB_CONTEXT_RE = re.compile(r"api\.github\.com|github|\bgh\b")
_FORGEJO_CONTEXT_RE = re.compile(r"forgejo|aitown-git-credential|aitown_forge_token|\bgitea\b|\btea\b.*no available login")
_FORGEJO_AUTH_PHRASE_RE = re.compile(r"could not read username|no available login|credential|authentication|40[13]")
_EXPLICIT_GITHUB_REMOTE_RE = re.compile(r"api\.github\.com|github\.com|github app")
_AUTH_STATUS_RE = re.compile(r"(?<!\d)40[134](?!\d)")
_GITHUB_AUTH_PHRASE_RE = re.compile(r"resource not accessible|gh has no login|authentication|oauth")
_TOOLCHAIN_REQ_RE = re.compile(r"toolchain:([a-z0-9_.+-]+)@([a-z0-9_.+*^~<>=-]+)")
# Runtime de contêiner nunca é capacidade do executor nem da CI restrita (`project_contract.py`: zero `docker.sock`,
# zero DinD). Um bloqueio que pede `toolchain:docker@…` é um aceite que nenhuma correção de plataforma entrega: vira
# decisão do operador sobre como produzir a evidência, nunca um defeito `needs_capability` que ficaria aberto para sempre.
_CONTAINER_RUNTIME_TOOLCHAINS = frozenset({"docker", "podman", "dind", "testcontainers"})
_CAPABILITY_CAUSES: tuple[tuple[str, tuple[str, ...]], ...] = (
    ("ci_repo_not_activated", ("ci_repo_not_activated", "woodpecker_repo_not_activated")),
    ("unsafe_control_permissions", ("unsafe_control_permissions",)),
    ("publication_journal", ("cannot recover dependency publication", "publication.json", "hermes pm repair")),
    ("docker", ("docker.sock", "dockerunavailableexception", "cannot connect to the docker daemon")),
    ("writable_workspace", ("writable_workspace",)),
    ("enosys", ("enosys", "function not implemented")),
    ("netsdk", ("netsdk",)),
    ("read_only_fs", ("read-only file system",)),
    ("pr_acceptance_infra", ("pr acceptance infra",)),
    ("pr_acceptance_contract", ("pr acceptance missing", "supply metadata.published_pr")),
    ("busy_resource", ("device or resource busy",)),
)
_POLICY_CAUSES: tuple[tuple[str, tuple[str, ...]], ...] = (
    ("approval_expired", ("aprovação expirou", "aprovacao expirou", "approval expired")),
    ("protection_control", ("controle de proteção", "controle de protecao", "protection control")),
)
# `protected` solto aparece em erros de compilação de produto (CS1540 "protected member"): exige contexto de ref/branch/recurso.
_PROTECTED_RE = re.compile(
    r"(?<![a-z_])protected[\s_-]+(?:branch|ref|tag|path|file|resource|control)"
    r"|(?<![a-z_])(?:branch|ref|resource|file|path)\s+(?:is\s+)?protected(?![a-z])"
    r"|branch protection"
)
# `aspire` e `testcontainers` em dúvidas ou dependências de produto não são falha do sandbox; exigir contexto de home/permissão/daemon.
_ASPIRE_HOME_RE = re.compile(
    r"aspire_home"
    r"|(?:~|/home/[^/\s]+|/)?\.aspire(?:/|\b)"
    r"|\baspire\b.{0,40}\b(?:home|not writable|unwritable|read-only|permission denied|eacces|erofs)\b"
    r"|\b(?:not writable|unwritable|read-only|permission denied|eacces|erofs)\b.{0,40}\baspire\b"
)
_TESTCONTAINERS_DOCKER_RE = re.compile(
    r"\btestcontainers\b.{0,80}\b(?:docker|daemon|socket|unavailable|could not find|failed to connect|not found|not running)\b"
    r"|\b(?:docker|daemon|socket)\b.{0,80}\btestcontainers\b"
)
_GOAL_JUDGE_UNACHIEVABLE_RE = re.compile(
    r"goal-mode\s+judge\s+ruled\s+the\s+goal\s+unachievable\s*:",
    re.IGNORECASE,
)
_GOAL_JUDGE_FALSE_CAPABILITY_RE = re.compile(
    r"(?:lack(?:s|ing)?|no|without|missing|aus[êe]ncia\s+de|sem)\s+"
    r"(?:access\s+to\s+|acesso\s+(?:a|ao|às)\s+)?"
    r"(?:the\s+)?"
    r"(?:kanban\s+tools?|repository|repo\b|ferramentas?\s+(?:de\s+)?kanban|reposit[óo]rio)",
    re.IGNORECASE,
)
_GOAL_JUDGE_NEEDS_INPUT_RE = re.compile(
    r"(?:needs?\s+(?:user|human)\s+(?:input|decision|approval)|awaiting\s+(?:user|human)|"
    r"decis[ãa]o\s+(?:necess[áa]ria|humana)|aguardando\s+(?:decis[ãa]o|aprova[çc][ãa]o|confirma[çc][ãa]o)|"
    r"autoriza[çc][ãa]o|aprova[çc][ãa]o)",
    re.IGNORECASE,
)
_WORKER_CONTRADICTS_JUDGE_RE = re.compile(
    r"(?:"
    r"corre[çc][ãa]o\s+do\s+bloqueio\s+autom[áa]tico"
    r"|alega[çc][ãa]o\s+de\s+falta\s+de\s+acesso.{0,60}incorret"
    r"|kanban_block.{0,40}recusad"
    r"|juiz\s+j[áa]\s+havia\s+bloqueado"
    r"|goal[- ]mode\s+judge.{0,60}(?:false|incorrect|wrong|contradict)"
    r")",
    re.IGNORECASE,
)

_PATH_RE = re.compile(r"(?:/[\w.@%+=:,~-]+)+/?")
_HEX_RE = re.compile(r"\b[0-9a-f]{7,64}\b")
_URL_RE = re.compile(r"https?://\S+")


def _match_cause(err_l: str, table: tuple[tuple[str, tuple[str, ...]], ...]) -> str | None:
    for cause, tokens in table:
        if any(tok in err_l for tok in tokens):
            return cause
    return None


def _credential_cause(err_l: str, hold: str) -> str | None:
    if (
        _FORGEJO_CONTEXT_RE.search(err_l)
        and not _EXPLICIT_GITHUB_REMOTE_RE.search(err_l)
        and _FORGEJO_AUTH_PHRASE_RE.search(err_l)
    ):
        return "forge_auth"
    cause = _match_cause(err_l, _CREDENTIAL_CAUSES)
    if cause:
        return cause
    if _GITHUB_AUTH_PHRASE_RE.search(err_l) or (_GITHUB_CONTEXT_RE.search(err_l) and _AUTH_STATUS_RE.search(err_l)):
        return "github_auth"
    return "github_auth" if "blocker_auth" in hold else None


def _toolchain_cause(err_l: str) -> str | None:
    m = _TOOLCHAIN_REQ_RE.search(err_l)
    return f"toolchain:{m.group(1)}@{m.group(2)}" if m else None


def _is_container_runtime_cause(cause: str | None) -> bool:
    """True only for a `toolchain:<container runtime>@<version>` cause; the plain `docker` daemon cause keeps its routing."""
    name, sep, version = (cause or "").partition("@")
    return bool(sep and version) and name.removeprefix("toolchain:") in _CONTAINER_RUNTIME_TOOLCHAINS


def _normalize_error(text: str) -> str:
    """Strip PIDs, paths, SHAs, URLs and counters so the same failure fingerprints identically across runs."""
    t = str(text or "").lower()
    t = _URL_RE.sub("<url>", t)
    t = _PATH_RE.sub("<path>", t)
    t = _HEX_RE.sub("<hex>", t)
    t = re.sub(r"\d+", "<n>", t)
    return re.sub(r"\s+", " ", t).strip()[:240]


def _hash_cause(text: str) -> str:
    normalized = _normalize_error(text)
    if not normalized:
        return "unspecified"
    return hashlib.sha1(normalized.encode("utf-8")).hexdigest()[:10]


def _find_worker_judge_correction(task: dict[str, Any], assignee: str) -> str | None:
    """Return corrective worker comment when a worker refuted a goal-mode judge block in the same run."""
    worker_authors = {"engineer", "reviewer"}
    if assignee:
        worker_authors.add(assignee)
    for comment in (*list(task.get("recent_comments") or ()), *list(task.get("comments") or ())):
        if not isinstance(comment, dict):
            continue
        author = str(comment.get("author") or "").strip().lower()
        body = str(comment.get("body") or "").strip()
        if not body or (author and author not in worker_authors):
            continue
        if body.startswith((DEFECT_MARKER_PREFIX, RECOVERY_MARKER_PREFIX)):
            continue
        if _WORKER_CONTRADICTS_JUDGE_RE.search(body):
            return guards.redact(body)[:600]
    return None


def _classify_goal_judge_block(
    err: str,
    assignee: str,
    worker_correction: str | None,
    *,
    is_worker_failure: bool,
) -> dict[str, Any]:
    if worker_correction or _GOAL_JUDGE_FALSE_CAPABILITY_RE.search(err):
        extra = {"worker_correction": worker_correction} if worker_correction else {}
        return _blocked_result(
            "worker_failure",
            owner="platform",
            escalate_to_human=False,
            auto_recoverable=False,
            reason=err,
            next_action="Investigar isolamento/contexto do juiz goal-mode outside-in e corrigir antes de retomar o cartão.",
            cause="goal_judge_false_capability",
            contradicted_by_worker=bool(worker_correction),
            **extra,
        )
    if not is_worker_failure and _GOAL_JUDGE_NEEDS_INPUT_RE.search(err):
        return _blocked_result(
            "needs_decision",
            owner="operator",
            escalate_to_human=True,
            auto_recoverable=False,
            reason=err,
            next_action="Responder decisão pendente e destravar o cartão com direção explícita.",
        )
    return _blocked_result(
        "worker_failure",
        owner=assignee if assignee in {"engineer", "reviewer"} else "platform",
        escalate_to_human=False,
        auto_recoverable=False,
        reason=err,
        next_action="Inspecionar evidência do run e o veredito do juiz goal-mode antes de retomar.",
        cause="goal_judge_unachievable",
    )


def _blocked_result(
    category: str,
    *,
    owner: str,
    escalate_to_human: bool,
    auto_recoverable: bool,
    reason: str,
    next_action: str,
    cause: str | None = None,
    **extra: Any,
) -> dict[str, Any]:
    return {
        "blocked": True,
        "category": category,
        "owner": owner,
        "escalate_to_human": escalate_to_human,
        "auto_recoverable": auto_recoverable,
        "reason": reason,
        "next_action": next_action,
        "scope": "factory" if category in FACTORY_SCOPE_CATEGORIES else "product",
        "cause": cause,
        "fingerprint": f"{category}:{cause}" if cause else None,
        **extra,
    }


def classify_blocker(task: dict[str, Any]) -> dict[str, Any]:
    """Classify a blocked or held card into a canonical blocker category, scope and stable fingerprint."""
    status = str(task.get("status") or "").lower()
    assignee = str(task.get("assignee") or "").lower()
    block_kind = str(task.get("block_kind") or "").lower()
    hold = str(task.get("dispatch_hold_reason") or "").lower()
    err = str(task.get("last_failure_error") or task.get("blocked_reason") or "")
    err_l = err.lower()
    failures = int(task.get("consecutive_failures") or 0)

    block_recurrences = int(task.get("block_recurrences") or 0)
    is_human_gate_card = assignee == "architect-lead" or block_kind == "clarification"
    is_human_card = is_human_gate_card or block_kind == "needs_input"
    is_worker_failure = block_kind == "worker_failure"
    is_triage_blocked = (
        status == "triage"
        and (bool(block_kind) or block_recurrences > 0 or bool(err) or bool(task.get("last_run_summary")))
    )
    is_held_or_blocked = (
        status == "blocked"
        or bool(hold)
        or is_triage_blocked
        or (status in {"ready", "triage"} and (bool(err) or is_human_card))
    )
    if not is_held_or_blocked:
        return {
            "blocked": False,
            "category": None,
            "owner": None,
            "escalate_to_human": False,
            "auto_recoverable": False,
            "scope": None,
            "fingerprint": None,
        }

    # 0. Gates humanos (architect-lead, clarification) são sempre decisão de produto. `needs_input` de worker
    # passa antes pelas tabelas de causa da factory (credencial/capacidade vencem) e só então vira decisão.
    if is_human_gate_card:
        return _blocked_result(
            "needs_decision",
            owner="operator",
            escalate_to_human=True,
            auto_recoverable=False,
            reason=err or "Aguardando decisão estruturada do arquiteto.",
            next_action="Preencher entrevista / confirmar Decision Request e aprovar o gate.",
        )

    is_goal_judge_unachievable = block_kind != "needs_input" and bool(_GOAL_JUDGE_UNACHIEVABLE_RE.search(err))
    worker_correction = _find_worker_judge_correction(task, assignee) if is_goal_judge_unachievable else None
    if is_goal_judge_unachievable and worker_correction:
        return _classify_goal_judge_block(err, assignee, worker_correction, is_worker_failure=is_worker_failure)

    # 1. Credential / Auth
    cred_cause = _credential_cause(err_l, hold)
    if cred_cause:
        if cred_cause == "forge_auth":
            next_action = (
                "Verificar entrega de AITOWN_FORGEJO_URL, token do papel e helper aitown-git-credential "
                "no sandbox Forgejo e concluir o cartão de defeito da factory."
            )
        elif cred_cause == "llm_provider_auth":
            next_action = (
                "Autenticar o provedor LLM do perfil (ex.: ZAI_API_KEY/MINIMAX_API_KEY/KILOCODE_API_KEY em "
                "hub-credential-gateway ou hermes auth add openai-codex) ou configurar fallback com credencial "
                "ativa no Hub e concluir o cartão de defeito da factory."
            )
        else:
            next_action = "Conceder permissão/credencial GitHub exigida e concluir o cartão de defeito da factory."
        return _blocked_result(
            "needs_credential",
            owner="operator",
            escalate_to_human=True,
            auto_recoverable=False,
            reason=err or hold,
            next_action=next_action,
            cause=cred_cause,
        )

    # 2. Transient (stale lock, network, rate limit); a `needs_input` question is never read as a transient failure.
    if not is_worker_failure and block_kind != "needs_input":
        trans_cause = _match_cause(err_l, _TRANSIENT_CAUSES) or ("http_5xx" if _HTTP_5XX_RE.search(err_l) else None)
        if trans_cause:
            backoff_s = min(3600, 60 * (2 ** min(5, max(0, failures))))
            return _blocked_result(
                "transient",
                owner="platform",
                escalate_to_human=False,
                auto_recoverable=True,
                reason=err,
                next_action="Retentativa determinística automática após backoff.",
                cause=trans_cause,
                backoff_seconds=backoff_s,
            )

    # 3. Capability / Sandbox
    cap_cause = (
        _toolchain_cause(err_l)
        or ("aspire_home" if _ASPIRE_HOME_RE.search(err_l) else None)
        or _match_cause(err_l, _CAPABILITY_CAUSES)
        or ("docker" if _TESTCONTAINERS_DOCKER_RE.search(err_l) else None)
    )
    if cap_cause == "ci_repo_not_activated":
        return _blocked_result(
            "needs_capability",
            owner="operator",
            escalate_to_human=True,
            auto_recoverable=False,
            reason=err or block_kind,
            next_action="Ativar o repositório no Woodpecker CI e concluir o cartão de defeito da factory.",
            cause="ci_repo_not_activated",
        )
    if _is_container_runtime_cause(cap_cause):
        return _blocked_result(
            "needs_decision",
            owner="operator",
            escalate_to_human=True,
            auto_recoverable=False,
            reason=err or block_kind,
            next_action=(
                "Runtime de contêiner nunca é capacidade do executor nem da CI restrita (zero DinD). Decidir como "
                "produzir a evidência exigida pelo aceite: reescrever como `ci_integration` com `services:` do "
                "Woodpecker ou executar o smoke em ambiente autorizado, registrar a prova e destravar o cartão."
            ),
            cause="container_runtime",
        )
    if not cap_cause and _HUMAN_MERGE_ACTION_RE.search(err):
        return _blocked_result(
            "needs_decision",
            owner="operator",
            escalate_to_human=True,
            auto_recoverable=False,
            reason=err,
            next_action="Revisar o PR no forge, remover Draft e realizar o merge humano (agentes não aprovam nem mesclam PRs).",
        )
    if block_kind == "capability" or cap_cause:
        return _blocked_result(
            "needs_capability",
            owner="platform",
            escalate_to_human=False,
            auto_recoverable=not is_worker_failure,
            reason=err or block_kind,
            next_action="Revalidar matriz de capacidades do executor e destravar com prova.",
            cause=cap_cause or _hash_cause(err),
        )

    # 3b. Conflito de política (proteção/aprovação expirada): defeito da factory, dono architect-lead.
    policy_cause = _match_cause(err_l, _POLICY_CAUSES) or ("protected_resource" if _PROTECTED_RE.search(err_l) else None)
    if policy_cause:
        return _blocked_result(
            "policy_conflict",
            owner="architect-lead",
            escalate_to_human=False,
            auto_recoverable=True,
            reason=err,
            next_action="Corrigir o conflito de política/proteção outside-in e concluir o cartão de defeito da factory.",
            cause=policy_cause,
        )

    if is_goal_judge_unachievable:
        return _classify_goal_judge_block(err, assignee, worker_correction, is_worker_failure=is_worker_failure)

    if is_worker_failure:
        return _blocked_result(
            "worker_failure",
            owner=assignee if assignee in {"engineer", "reviewer"} else "platform",
            escalate_to_human=False,
            auto_recoverable=False,
            reason=err or "Falha do worker sem causa determinada.",
            next_action="Investigar a falha do worker antes de retomar o cartão.",
            cause=_hash_cause(err),
        )

    # 4. Human Decision
    if (
        block_kind == "needs_input"
        or bool(_SCOPE_WORD_RE.search(err))
        or any(tok in err_l for tok in ("decisão", "autorização", "aprovação"))
    ):
        return _blocked_result(
            "needs_decision",
            owner="operator",
            escalate_to_human=True,
            auto_recoverable=False,
            reason=err or "Aguardando decisão estruturada do arquiteto.",
            next_action="Preencher entrevista / confirmar Decision Request e aprovar o gate.",
        )

    # 5. Product / CI Defect
    return _blocked_result(
        "product_defect",
        owner="engineer",
        escalate_to_human=False,
        auto_recoverable=True,
        reason=err or "Defeito ou falha de validação no produto.",
        next_action="Devolver ao engineer para correção no PR.",
        cause=_hash_cause(err),
    )


def _extract_head_sha(task: dict[str, Any]) -> str | None:
    for field in (
        task.get("head_sha"),
        task.get("last_run_summary"),
        task.get("blocked_reason"),
        task.get("body"),
        *(c.get("body") or "" for c in (task.get("recent_comments") or [])),
    ):
        if isinstance(field, str):
            m = _SHA_RE.search(field)
            if m:
                return m.group(1)
    return None


_DEFECT_CAUSE_RE = re.compile(r"^Causa:\s*(.+?)\s*$", re.MULTILINE)
_DEFECT_FINGERPRINT_RE = re.compile(r"^Fingerprint:\s*`?([^\s`]+)`?\s*$", re.MULTILINE)


def is_factory_defect_card(task: dict[str, Any]) -> bool:
    """True for the per-cause defect cards (`DF — …`) owned by architect-lead on the factory board."""
    return (
        str(task.get("title") or "").startswith(DEFECT_TITLE_PREFIX)
        and str(task.get("assignee") or "").lower() == DEFECT_ASSIGNEE
    )


def _defect_cause(task: dict[str, Any]) -> str:
    m = _DEFECT_CAUSE_RE.search(str(task.get("body") or ""))
    if m:
        return m.group(1)
    return str(task.get("title") or "").removeprefix(DEFECT_TITLE_PREFIX).strip() or "causa não identificada"


_DEFECT_CATEGORY_RE = re.compile(r"^Categoria:\s*(.+?)\s*$", re.MULTILINE)
_DEFECT_OWNER_RE = re.compile(r"^Respons[aá]vel:\s*(.+?)\s*$", re.MULTILINE)
_DEFECT_AFFECTED_LINE_RE = re.compile(r"^-\s+`([^`]*)`\s+#(\S+)", re.MULTILINE)
DEFECT_MARKER_RE = re.compile(r"\[factory-defect=([^\]\s]+)\]")


def parse_factory_defect(task: dict[str, Any]) -> dict[str, Any]:
    """Fields of a defect card written by `_defect_body` (fingerprint, category, cause, owner, `affected` = (board, id) pairs in the body)."""
    body = str(task.get("body") or "")
    fp_match = _DEFECT_FINGERPRINT_RE.search(body)
    cat_match = _DEFECT_CATEGORY_RE.search(body)
    owner_match = _DEFECT_OWNER_RE.search(body)
    return {
        "fingerprint": fp_match.group(1) if fp_match else None,
        "category": cat_match.group(1) if cat_match else None,
        "cause": _defect_cause(task),
        "owner": (owner_match.group(1) if owner_match else str(task.get("assignee") or DEFECT_ASSIGNEE)).strip().lower(),
        "affected": _DEFECT_AFFECTED_LINE_RE.findall(body),
    }


_REPO_SHAPE_RE = re.compile(r"[A-Za-z0-9._-]+/[A-Za-z0-9._-]+")
_REPO_LINE_RE = re.compile(r"(?im)^[\s>*_-]*repo\s*:\s*`?([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)`?")
_FOLLOWUP_LABEL_RE = re.compile(
    r"(?im)^[ \t>*_-]*(?:primeira\s+tarefa\s+de\s+produto\s+ap[óo]s\s+(?:o\s+)?onboarding|"
    r"pr[óo]ximo\s+objetivo|next\s+product\s+objective)[*_]*[ \t]*:[*_]*[ \t]*"
)
_FOLLOWUP_HEADING_RE = re.compile(r"(?im)^##[ \t]+(?:next\s+product\s+objective|pr[óo]ximo\s+objetivo)[ \t]*:?[ \t]*$")
# A inline label ends at the first blank line, heading or numbered step; a heading section at the next `## `.
# Both stop before the text `launch_workflow` appends to the onboarding description.
_FOLLOWUP_INLINE_END_RE = re.compile(r"\n[ \t]*(?:\n|#|\d+\.[ \t]|Treat repository files)")
_FOLLOWUP_SECTION_END_RE = re.compile(r"(?m)^(?:##[ \t]|Treat repository files)")
_FOLLOWUP_BOILERPLATE_RE = re.compile(r"(?i)registrar\s+(?:o\s+)?pr[óo]ximo\s+objetivo\s+sem\s+iniciar\s+trabalho\s+paralelo\.?")
# Control tags read from card bodies must not be smuggled in by the objective text (e.g. to downgrade risk).
_FOLLOWUP_TAG_RE = re.compile(r"(?i)\[(?:risk|followup-of|followup-launched)=[^\]]*\]")


_HUMAN_MERGE_ACTION_RE = re.compile(
    r"(?:"
    r"(?:aprova[çc][ãa]o|merge|mescl\w*|remover\s+draft|tirar\s+(?:de\s+)?draft|mark\s+ready)"
    r".{0,60}(?:exig\w*\s+a[çc][ãa]o\s+humana|merge\s+humano|human\s+(?:merge|action|approval|operator)|apenas\s+humano|somente\s+humano)"
    r"|(?:perfil\s+)?(?:engineer|reviewer|agente|worker)\s+(?:n[ãa]o\s+pode|cannot|can't|must\s+not)"
    r".{0,50}(?:aprovar|mesclar|merge|remover\s+draft|approve|mark\s+ready)"
    r"|(?:human\s+merge\s+(?:required|only)|merge\s+humano\s+obrigat[óo]rio)"
    r")",
    re.IGNORECASE | re.DOTALL,
)
KNOWN_WORKFLOW_TEMPLATES = frozenset({
    "routine-fix",
    "feature-slice",
    "architecture-initiative",
    "repo-onboarding",
    "baseline-remediation",
})
_TRACK_LINE_RE = re.compile(
    r"(?im)^[\s>*_-]*(?:track|trilha)\s*:\s*`?(repo-onboarding|baseline-remediation|routine-fix|feature-slice|architecture-initiative)`?(?=$|[\s.,;:|)\]])"
)
_TRACK_TAG_RE = re.compile(
    r"(?i)\[track=(repo-onboarding|baseline-remediation|routine-fix|feature-slice|architecture-initiative)\]"
)
_ONBOARDING_TITLE_RE = re.compile(r"(?i)^(?:onboarding|repo-onboarding)\s*:")
_REMEDIATION_TITLE_RE = re.compile(r"(?i)^baseline[\s_-]+remediation\s*:")
_BASELINE_RED_TEMPLATES = frozenset({"repo-onboarding", "baseline-remediation"})
_WORKER_CREATORS = frozenset({"engineer", "reviewer"})


def resolve_workflow_template_id(
    task: dict[str, Any] | None = None,
    *,
    workflow_template_id: Any = None,
    title: Any = None,
    body: Any = None,
    created_by: Any = None,
) -> str | None:
    """Resolve the canonical workflow template ID without trusting worker-created cards or comments."""
    src = task if isinstance(task, dict) else {}
    raw_tid = workflow_template_id if workflow_template_id is not None else src.get("workflow_template_id")
    explicit = str(raw_tid or "").strip().lower()
    if explicit:
        return explicit

    raw_creator = created_by if created_by is not None else src.get("created_by")
    if str(raw_creator or "").strip().lower() in _WORKER_CREATORS:
        return None

    raw_body = body if body is not None else src.get("body")
    body_text = str(raw_body or "")
    for pattern in (_TRACK_LINE_RE, _TRACK_TAG_RE):
        match = pattern.search(body_text)
        if match:
            return match.group(1).lower()

    raw_title = title if title is not None else src.get("title")
    title_text = str(raw_title or "").strip()
    if _ONBOARDING_TITLE_RE.search(title_text):
        return "repo-onboarding"
    if _REMEDIATION_TITLE_RE.search(title_text):
        return "baseline-remediation"
    return None
_BASELINE_RED_SIGNAL_RE = re.compile(
    r"baseline-red|onboarding-baseline\.md|NU190[234]|pre-existing cve|"
    r"vulnerabilidades pré-existentes|advisories no base",
    re.IGNORECASE,
)
# The `repo-onboarding` instructions rendered into every card body name those signals; they are not evidence.
_ONBOARDING_STEPS_RE = re.compile(
    r"(?m)^\d\. (?:Leia o contrato executável|Gere `AGENTS\.md`|Execute `mise run verify`).*$"
)
_SECRET_SCAN_RE = re.compile(r"secret-scan|gitleaks", re.IGNORECASE)
_PASSING_CONCLUSIONS = frozenset({"", "success", "skipped", "neutral", "pending"})


def _has_secret_scan_failure(ci_res: dict[str, Any]) -> bool:
    """True when the secret scan failed, or when a red security workflow has no step detail to clear it."""
    failing = [str(x) for x in (ci_res.get("failing") or []) if x]
    steps = [s for s in (ci_res.get("failed_steps") or []) if isinstance(s, dict)]
    names = list(failing)
    for item in steps:
        names += [str(item.get(k) or "") for k in ("workflow", "step", "name")]
    for key in ("checks", "jobs"):
        for item in ci_res.get(key) or []:
            if not isinstance(item, dict):
                continue
            conclusion = str(item.get("conclusion") or item.get("state") or "").lower()
            if conclusion not in _PASSING_CONCLUSIONS:
                names += [str(item.get(k) or "") for k in ("name", "workflow", "step")]
    if any(_SECRET_SCAN_RE.search(name) for name in names):
        return True
    detailed = {str(s.get("workflow") or "").lower() for s in steps}
    for name in failing:
        if name.rsplit("/", 1)[-1].split(" ")[0].lower() == "security" and "security" not in detailed:
            return True
        if name.startswith("woodpecker/#") and not steps:
            return True
    return False


def _followup_text(text: str) -> str:
    heading = _FOLLOWUP_HEADING_RE.search(text)
    if heading:
        rest = text[heading.end():].lstrip("\n")
        end = _FOLLOWUP_SECTION_END_RE.search(rest)
    else:
        label = _FOLLOWUP_LABEL_RE.search(text)
        if not label:
            return ""
        rest = text[label.end():].lstrip()
        end = _FOLLOWUP_INLINE_END_RE.search(rest)
    raw = rest[: end.start()] if end else rest
    clean = _FOLLOWUP_TAG_RE.sub("", _FOLLOWUP_BOILERPLATE_RE.sub("", guards.redact(raw)))
    return clean.strip()


def extract_post_onboarding_followup(task: dict[str, Any]) -> dict[str, str] | None:
    """Next objective declared on a `repo-onboarding` card, to launch as `feature-slice` or `baseline-remediation`."""
    if resolve_workflow_template_id(task) != "repo-onboarding":
        return None

    repo = ""
    for field in ("completion_contract", "repo"):
        candidate = str(task.get(field) or "").strip()
        if _REPO_SHAPE_RE.fullmatch(candidate):
            repo = candidate
            break
    if not repo:
        match = _PR_URL_RE.search(str(task.get("pr_url") or "")) or _REPO_LINE_RE.search(str(task.get("body") or ""))
        repo = match.group(1) if match else ""
    if not _REPO_SHAPE_RE.fullmatch(repo):
        return None

    comments = task.get("recent_comments") or task.get("comments") or ()
    sources = [
        task.get("body"),
        task.get("last_run_summary"),
        *(c.get("body") for c in comments if isinstance(c, dict)),
    ]
    for source in sources:
        description = _followup_text(str(source or ""))[:800].rstrip()
        if len(description) < 8:
            continue
        summary = " ".join(description.split("\n", 1)[0].lstrip("-*#> ").split()).rstrip(".")
        if len(summary) > 90:
            summary = summary[:89].rstrip() + "…"
        if not summary:
            continue
        evidence = [_ONBOARDING_STEPS_RE.sub("", str(sources[0] or "")), *(str(s or "") for s in sources[1:])]
        red = any(_BASELINE_RED_SIGNAL_RE.search(text) for text in evidence)
        template_id = "baseline-remediation" if red else "feature-slice"
        return {"template_id": template_id, "repo": repo, "summary": summary, "description": description}
    return None


def build_decision_request(
    task: dict[str, Any],
    *,
    ci_info: dict[str, Any] | None = None,
    policy_info: dict[str, Any] | None = None,
) -> dict[str, Any] | None:
    """Build a structured Decision Request for a real human decision.

    Real decisions are: merge approval of a card in `review`, spec/plan approval of an `architect-lead` card,
    escalation after a meso-loop cap (`Meso-loop: …` block reason), open factory defect cards, and blocked
    cards whose blocker escalates to operator. No prose heuristics: the question is the recorded block reason.
    """
    status = str(task.get("status") or "").lower()
    assignee = str(task.get("assignee") or "").lower()
    blocker = classify_blocker(task)
    is_defect_card = is_factory_defect_card(task)
    # Bloqueios de causa factory são representados pelo cartão DF; nunca viram decisão por cartão de produto.
    if blocker.get("scope") == "factory" and not is_defect_card:
        return None
    title = str(task.get("title") or task.get("id") or "")
    reason_text = str(task.get("blocked_reason") or task.get("last_failure_error") or "")
    is_loop_escalation = reason_text.lower().startswith("meso-loop")
    can_request_review = bool(
        (resolve_workflow_template_id(task) or "") in _BASELINE_RED_TEMPLATES
        and status in {"blocked", "triage"}
        and task.get("pr_url")
    )
    is_human_gate = (
        status == "review"
        or can_request_review
        or blocker.get("escalate_to_human")
        or assignee == "architect-lead"
        or is_loop_escalation
    )
    if not is_human_gate or status in {"done", "archived", "todo", "running"}:
        return None

    tid = str(task.get("id") or "")
    title = title or tid
    pr_url = task.get("pr_url")
    head_sha = (ci_info or {}).get("sha") or _extract_head_sha(task)
    blocks_children = list(task.get("children") or [])

    requested_instruction_targets: list[str] = []
    primary_instruction_target: str | None = None
    if status == "review":
        decision_kind = "merge_approval"
        question = f"Aprovar conclusão técnica e avançar entrega de '{title}'?"
        rec_action = "approve_gate"
        rec_label = "Aprovar e concluir"
    elif is_defect_card:
        decision_kind = "factory_defect"
        question = f"Defeito da factory: {_defect_cause(task)}. Concluir após correção outside-in?"
        rec_action = "approve_gate"
        rec_label = "Concluir após correção"
    elif status == "triage" and title.startswith("MT — "):
        decision_kind = "monitor_triage"
        bullet_lines = [
            line.strip()
            for line in str(task.get("body") or "").splitlines()
            if line.strip().startswith("- ")
        ]
        question = "\n".join(bullet_lines[:3]) if bullet_lines else "Sinais consolidados do Monitor aguardando triagem."
        rec_action = "approve_gate"
        rec_label = "Concluir triagem"
    elif is_loop_escalation:
        decision_kind = "loop_escalation"
        question = reason_text.strip()[:600]
        rec_action = "unblock"
        rec_label = "Decidir e retomar o loop"
    else:
        raw_reason = str(blocker.get("reason") or "").strip()
        if assignee != "architect-lead":
            requested_instruction_targets = ig.extract_requested_instruction_targets(reason_text or raw_reason)
        if requested_instruction_targets:
            decision_kind = "instruction_write_approval"
            primary_instruction_target = (
                requested_instruction_targets[0] if len(requested_instruction_targets) == 1 else "repo-instructions"
            )
            question = raw_reason if raw_reason and not raw_reason.lower().startswith("aguardando decisão") else f"Decisão necessária para '{title}'."
            rec_action = "unblock"
            rec_label = (
                f"Autorizar {primary_instruction_target} & retomar"
                if primary_instruction_target != "repo-instructions"
                else "Autorizar instruções & retomar"
            )
        else:
            decision_kind = "spec_approval" if assignee == "architect-lead" else "blocked"
            question = raw_reason if raw_reason and not raw_reason.lower().startswith("aguardando decisão") else f"Decisão necessária para '{title}'."
            rec_action = "approve_gate" if assignee == "architect-lead" else "unblock"
            rec_label = "Aprovar plano/spec" if rec_action == "approve_gate" else "Responder & destravar cartão"

    options = [
        {"id": "approve_gate", "label": "Aprovar / Concluir Gate", "command": f"/factory approve {tid}"},
        {"id": "unblock", "label": "Destravar / Retomar", "command": f"/factory unblock {tid}"},
        {"id": "request_changes", "label": "Solicitar Ajustes", "command": f"/factory changes {tid} Ajustar conforme revisão"},
    ]

    recommendation: dict[str, Any] = {"action": rec_action, "label": rec_label}
    commands: dict[str, str] = {
        "approve": f"/factory approve {tid}",
        "unblock": f"/factory unblock {tid}",
        "changes": f"/factory changes {tid} <motivo>",
        "archive": f"/factory archive {tid}",
    }
    if requested_instruction_targets and primary_instruction_target:
        recommendation["allow_instruction_write"] = requested_instruction_targets
        commands["authorize_instruction"] = f"/factory unblock {tid} --allow-instruction {primary_instruction_target}"

    request = {
        "task_id": tid,
        "title": title,
        "status": status,
        "assignee": task.get("assignee"),
        "category": blocker.get("category") or ("review_ready" if status == "review" else "needs_decision"),
        "owner": "operator",
        "risk": (policy_info or {}).get("risk") or ("human_gate" if assignee == "architect-lead" else "feature"),
        "decision_kind": decision_kind,
        "question": question,
        "requested_instruction_targets": requested_instruction_targets,
        "blocks_children": blocks_children,
        "options": options,
        "recommendation": recommendation,
        "evidence": {
            "pr_url": pr_url,
            "head_sha": head_sha,
            "ci_all_green": (ci_info or {}).get("all_green"),
            "ci_source": (ci_info or {}).get("source"),
            "degraded_check_runs": (ci_info or {}).get("degraded_check_runs"),
            "last_run_summary": task.get("last_run_summary"),
        },
        "commands": commands,
        "telegram_inline_keyboard": [[
            {"text": "✅ Aprovar", "callback_data": f"factory:approve:{tid}"},
            {"text": "🔓 Destravar", "callback_data": f"factory:unblock:{tid}"},
            {"text": "✏️ Ajustes", "callback_data": f"factory:changes:{tid}"},
        ]],
    }

    if can_request_review:
        commands["request_review"] = f"/factory review {tid}"
        request["can_request_review"] = True

    if followup := extract_post_onboarding_followup(task):
        request["followup_objective"] = followup

    if is_defect_card:
        fp_match = _DEFECT_FINGERPRINT_RE.search(str(task.get("body") or ""))
        request["factory_defect"] = True
        request["board"] = FACTORY_BOARD
        request["fingerprint"] = fp_match.group(1) if fp_match else None
    return request


def batch_transition_cards(
    ctx: Any,
    *,
    task_ids: list[str],
    action: str,
    note: str | None = None,
    board: str | None = None,
    actor: str = "operator",
    transition_fn: Callable[..., dict[str, Any]],
) -> dict[str, Any]:
    """Execute a card transition across multiple task IDs and aggregate outcomes."""
    cleaned_ids = [str(tid).strip() for tid in task_ids if str(tid).strip()]
    if not cleaned_ids:
        raise ValueError("informe ao menos um task_id para ação em lote")
    results: list[dict[str, Any]] = []
    succeeded = 0
    failed = 0
    promoted_total = 0
    for tid in cleaned_ids:
        try:
            res = transition_fn(ctx, task_id=tid, action=action, note=note, board=board, actor=actor)
            succeeded += 1
            promoted_total += int(res.get("promoted_dependents") or 0)
            results.append({"task_id": tid, "ok": True, "card": res.get("card"), "promoted_dependents": res.get("promoted_dependents", 0)})
        except Exception as exc:
            failed += 1
            results.append({"task_id": tid, "ok": False, "error": str(exc)})
    return {
        "action": action,
        "actor": actor,
        "requested": len(cleaned_ids),
        "succeeded": succeeded,
        "failed": failed,
        "promoted_dependents": promoted_total,
        "results": results,
    }


def evaluate_and_apply_policy_gate(
    ctx: Any,
    *,
    task_id: str,
    action: str = "approve_gate",
    note: str | None = None,
    board: str | None = None,
    actor: str = "operator",
    verify_ci: bool = True,
    snapshot_fn: Callable[..., dict[str, Any]],
    transition_fn: Callable[..., dict[str, Any]],
) -> dict[str, Any]:
    """Bind gate approval to verified PR head SHA and policy digest."""
    snap = snapshot_fn(ctx, board=board)
    effective_board = board
    task = next((t for t in (snap.get("tasks") or []) if t.get("id") == task_id), None)
    if task is None and board != FACTORY_BOARD:
        try:
            fac_snap = snapshot_fn(ctx, board=FACTORY_BOARD)
            task = next((t for t in (fac_snap.get("tasks") or []) if t.get("id") == task_id), None)
            if task is not None:
                effective_board = FACTORY_BOARD
        except (KeyError, FileNotFoundError):
            task = None
    if task is None:
        raise KeyError(f"cartão {task_id!r} não encontrado")

    pol = policy_engine.Policy.load(ctx.policy_dir)
    pr_url = str(task.get("pr_url") or "")
    m = _PR_URL_RE.match(pr_url)
    bound_sha = _extract_head_sha(task)
    ci_res: dict[str, Any] | None = None
    baseline_accepted = False

    if m and verify_ci and fp.github_available():
        repo, pr_num = m.group(1), m.group(2)
        ci_res = fp.ci_status(repo, pr_num)
        bound_sha = ci_res.get("sha") or bound_sha
        red = action in {"approve_gate", "complete"} and not ci_res.get("all_green")
        # Only a finished red run can be accepted: pending or absent checks prove nothing about the secret scan.
        baseline_accepted = bool(
            red
            and (resolve_workflow_template_id(task) or "") in _BASELINE_RED_TEMPLATES
            and ci_res.get("failing")
            and not ci_res.get("pending")
            and not _has_secret_scan_failure(ci_res)
        )
        if red and not baseline_accepted:
            raise ValueError(
                f"CI não está verde no head SHA {bound_sha or '?'} do PR #{pr_num} "
                f"(failing={ci_res.get('failing')}, pending={ci_res.get('pending')}, missing_required={ci_res.get('missing_required')})"
            )

    parts = [f"[actor={actor}]", f"[policy={pol.digest[:12]}]"]
    if bound_sha:
        parts.append(f"[sha={bound_sha}]")
    if baseline_accepted:
        parts.append("[baseline-red-accepted]")
    base_note = (note or "").strip()
    audit_note = f"{base_note} {' '.join(parts)}".strip() if base_note else " ".join(parts)

    out = transition_fn(ctx, task_id=task_id, action=action, note=audit_note, board=effective_board, actor=actor)
    out["policy_digest"] = pol.digest
    out["bound_sha"] = bound_sha
    if ci_res is not None:
        out["ci"] = ci_res
    return out


def auto_advance_routine_cards(
    ctx: Any,
    *,
    board: str | None = None,
    snapshot_fn: Callable[..., dict[str, Any]],
    transition_fn: Callable[..., dict[str, Any]],
) -> dict[str, Any]:
    """Automatically complete review cards classified as `routine` when CI is green at exact head SHA."""
    snap = snapshot_fn(ctx, board=board)
    pol = policy_engine.Policy.load(ctx.policy_dir)
    advanced: list[dict[str, Any]] = []
    skipped: list[dict[str, Any]] = []

    for task in snap.get("tasks") or []:
        if task.get("status") != "review":
            continue
        tid = str(task.get("id") or "")
        pr_url = str(task.get("pr_url") or "")
        m = _PR_URL_RE.match(pr_url)
        if not m or not fp.github_available():
            skipped.append({"task_id": tid, "reason": "sem PR ou GitHub indisponível"})
            continue
        repo, pr_num = m.group(1), int(m.group(2))
        raw_files = fp.pr_files(repo, pr_num)
        changes = [
            policy_engine.FileChange(
                path=f["filename"],
                additions=int(f.get("additions", 0)),
                deletions=int(f.get("deletions", 0)),
                previous_path=f.get("previous_filename"),
            )
            for f in raw_files
        ]
        klass = pol.classify(repo, changes)
        if klass.risk != "routine":
            skipped.append({"task_id": tid, "reason": f"risk={klass.risk} exige gate humano"})
            continue
        ci = fp.ci_status(repo, str(pr_num))
        if not ci.get("all_green"):
            skipped.append({"task_id": tid, "reason": "CI não está verde"})
            continue
        note = f"Autoaprovado por política routine [sha={ci.get('sha')}] [policy={pol.digest[:12]}]"
        res = transition_fn(ctx, task_id=tid, action="complete", note=note, board=board, actor="policy-engine (routine)")
        advanced.append({"task_id": tid, "repo": repo, "pr": pr_num, "sha": ci.get("sha"), "card": res.get("card")})

    return {"advanced": advanced, "skipped": skipped}


_ROUTE_LOCK = threading.Lock()


def _defect_key(fingerprint: str, generation: int) -> str:
    return f"{DEFECT_KEY_PREFIX}{fingerprint}" + ("" if generation <= 1 else f":r{generation}")


def _one_line(text: Any, limit: int) -> str:
    return re.sub(r"\s+", " ", guards.redact(str(text or ""))).strip()[:limit]


def _transient_recurrences(task: dict[str, Any], blocker: dict[str, Any], kanban: Any, board: str) -> int:
    """Hermes resets `block_recurrences` on our unblock, so earlier recovery-engine unblocks of the same fingerprint count too."""
    n = int(task.get("block_recurrences") or 0)
    counter = getattr(kanban, "count_comments", None)
    fingerprint = blocker.get("fingerprint")
    if counter is not None and fingerprint:
        try:
            prior = sum(
                int(counter(board=board, task_id=str(task.get("id") or ""), contains=f"{RECOVERY_MARKER_PREFIX}{fingerprint}{suffix}"))
                for suffix in ("]", "@")
            )
            n = max(n, prior)
        except Exception:
            pass
    return n


def _factory_scope_cards(
    tasks: list[dict[str, Any]],
    only_task_ids: set[str] | None,
    kanban: Any,
    board: str,
    recurrences: dict[str, int],
) -> list[tuple[dict[str, Any], dict[str, Any]]]:
    """Blocked product cards whose cause belongs to the factory and must be represented by a defect card."""
    out: list[tuple[dict[str, Any], dict[str, Any]]] = []
    for task in tasks:
        tid = str(task.get("id") or "")
        if only_task_ids is not None and tid not in only_task_ids:
            continue
        if is_factory_defect_card(task):
            continue
        blocker = classify_blocker(task)
        if not (blocker.get("blocked") and blocker.get("scope") == "factory" and blocker.get("fingerprint")):
            continue
        # Falha transitória isolada é retentada com backoff; só reincidência com a mesma causa vira defeito.
        if blocker.get("category") == "transient":
            recurrences[tid] = _transient_recurrences(task, blocker, kanban, board)
            if recurrences[tid] < TRANSIENT_ROUTING_RECURRENCES:
                continue
        out.append((task, blocker))
    return out


def _ensure_factory_board(kanban: Any) -> None:
    def _exists() -> bool:
        _, boards = kanban.list_boards()
        return any(str(b.get("slug") or "") == FACTORY_BOARD for b in boards)

    if _exists():
        return
    try:
        kanban.create_board(FACTORY_BOARD, name="Factory", description="Defeitos da factory: um cartão DF por causa, nunca por cartão de produto", switch=False)
    except Exception:
        if not _exists():  # outra chamada concorrente pode ter criado o board primeiro
            raise


def _defect_body(fingerprint: str, blocker: dict[str, Any], product_board: str, cards: list[dict[str, Any]]) -> str:
    affected = "\n".join(
        f"- `{product_board}` #{c.get('id')} — {_one_line(c.get('title'), 120)}" for c in cards
    )
    return (
        f"Fingerprint: {fingerprint}\n"
        f"Categoria: {blocker.get('category')}\n"
        f"Causa: {blocker.get('cause')}\n"
        f"Responsável: {blocker.get('owner')}\n"
        f"Próxima ação: {blocker.get('next_action')}\n"
        f"Board de origem: {product_board}\n\n"
        "## Evidência (redigida)\n"
        f"{_one_line(blocker.get('reason'), 500) or '(sem mensagem de erro)'}\n\n"
        "## Cartões afetados\n"
        f"{affected}\n\n"
        "## Como concluir\n"
        "Corrija a causa fora do sandbox (outside-in), valide e conclua este cartão. "
        "Os cartões afetados são retomados automaticamente pela recuperação, com prova, depois que este cartão estiver concluído."
    )


def _load_factory_defect_cards(kanban: Any) -> list[dict[str, Any]]:
    """Load non-archived `DF — …` cards from the `factory` board ordered newest-first."""
    snap_fn = getattr(kanban, "snapshot", None)
    if not callable(snap_fn):
        return []
    try:
        snap = snap_fn(board=FACTORY_BOARD)
    except (FileNotFoundError, KeyError):
        return []
    if not isinstance(snap, dict) or snap.get("kanban_unavailable"):
        return []
    filtered = [
        t
        for t in (snap.get("tasks") or ())
        if isinstance(t, dict)
        and str(t.get("status") or "").lower() != "archived"
        and is_factory_defect_card(t)
    ]
    indexed = list(enumerate(filtered))
    indexed.sort(key=lambda pair: (parse_epoch(pair[1].get("created_at")) or 0.0, pair[0]), reverse=True)
    return [t for _, t in indexed]


def _defect_card_tracks_product_card(
    card: dict[str, Any],
    *,
    product_board: str,
    task_id: str,
    kanban: Any,
) -> bool:
    """True when a defect card already tracks `(product_board, task_id)` via marker or body reference."""
    cid = str(card.get("id") or "")
    if cid and kanban.has_comment(board=product_board, task_id=task_id, contains=f"{DEFECT_MARKER_PREFIX}{cid}]"):
        return True
    if (product_board, task_id) in (parse_factory_defect(card).get("affected") or ()):
        return True
    if product_board and task_id:
        pattern = rf"(?<![A-Za-z0-9_:-]){re.escape(product_board)}:{re.escape(task_id)}(?![A-Za-z0-9_-])"
        if re.search(pattern, str(card.get("body") or "")):
            return True
    return False


def route_factory_defects(
    ctx: Any,
    *,
    board: str | None = None,
    dry_run: bool = False,
    snapshot_fn: Callable[..., dict[str, Any]],
    kanban: Any,
    only_task_ids: list[str] | None = None,
) -> dict[str, Any]:
    """Upsert one defect card per factory-scope fingerprint on the `factory` board and link affected product cards once.

    Idempotent: defect cards are keyed by `factory-defect:<fingerprint>` (with fallback lookup by body `Fingerprint:`
    on existing `DF — …` cards so manual defect cards are deduplicated) and each product card receives a single
    `[factory-defect=<id>]` marker comment. A defect already `done` whose recovery marker is on a still-blocked card
    is a recurrence and opens the next generation (`…:r2`) instead of silently reusing the closed defect.
    """
    snap = snapshot_fn(ctx, board=board)
    product_board = str(snap.get("board") or board or "default")
    result: dict[str, Any] = {
        "board": product_board,
        "dry_run": bool(dry_run),
        "created": [],
        "linked": [],
        "existing": [],
        "errors": [],
        "defects": {},
        "recurrences": {},
    }
    if product_board == FACTORY_BOARD:
        return result
    only = {str(t) for t in only_task_ids} if only_task_ids is not None else None
    recurrences: dict[str, int] = result["recurrences"]
    candidates = _factory_scope_cards(list(snap.get("tasks") or []), only, kanban, product_board, recurrences)
    if not candidates:
        return result

    lookups: dict[str, Any] = {}

    def _find(key: str) -> dict[str, Any] | None:
        if key not in lookups:
            lookups[key] = kanban.find_card_by_key(board=FACTORY_BOARD, idempotency_key=key)
        return lookups[key]

    with _ROUTE_LOCK:
        factory_cards_cache: list[dict[str, Any]] | None = None

        def _factory_cards() -> list[dict[str, Any]]:
            nonlocal factory_cards_cache
            if factory_cards_cache is None:
                factory_cards_cache = _load_factory_defect_cards(kanban)
            return factory_cards_cache

        def _find_by_fingerprint(fingerprint: str, tid: str, *, allow_done: bool) -> dict[str, Any] | None:
            matching = [c for c in _factory_cards() if parse_factory_defect(c).get("fingerprint") == fingerprint]
            for card in matching:
                cid = str(card.get("id") or "")
                if not cid:
                    continue
                if str(card.get("status") or "").lower() != "done":
                    return {"id": cid, "title": card.get("title"), "status": card.get("status"), "board": FACTORY_BOARD}
            if allow_done:
                for card in matching:
                    cid = str(card.get("id") or "")
                    if not cid:
                        continue
                    if kanban.has_comment(
                        board=product_board,
                        task_id=tid,
                        contains=f"{RECOVERY_MARKER_PREFIX}{fingerprint}@{cid}]",
                    ):
                        continue
                    if _defect_card_tracks_product_card(card, product_board=product_board, task_id=tid, kanban=kanban):
                        return {"id": cid, "title": card.get("title"), "status": card.get("status"), "board": FACTORY_BOARD}
            return None

        # 1. Resolve the defect generation each blocked card belongs to.
        by_key: dict[str, dict[str, Any]] = {}
        for task, blocker in candidates:
            tid = str(task.get("id") or "")
            fingerprint = str(blocker["fingerprint"])
            matched_by_fingerprint = False
            try:
                generation = 1
                while True:
                    key = _defect_key(fingerprint, generation)
                    found = _find(key)
                    if (
                        found is not None
                        and generation < 20
                        and str(found.get("status") or "") == "done"
                        and kanban.has_comment(
                            board=product_board,
                            task_id=tid,
                            contains=f"{RECOVERY_MARKER_PREFIX}{fingerprint}@{found.get('id')}]",
                        )
                    ):
                        generation += 1
                        continue
                    break
                if found is None:
                    found = _find_by_fingerprint(fingerprint, tid, allow_done=(generation == 1))
                    if found is not None:
                        matched_by_fingerprint = True
            except Exception as exc:
                result["errors"].append({"task_id": tid, "error": _one_line(exc, 200)})
                continue
            group_key = f"id:{found['id']}" if (matched_by_fingerprint and found is not None) else key
            group = by_key.setdefault(
                group_key,
                {"key": key, "fingerprint": fingerprint, "blocker": blocker, "cards": [], "found": found},
            )
            group["cards"].append(task)

        # 2. Create missing defect cards (one per key) and link every affected card once.
        for group in by_key.values():
            key = group["key"]
            fingerprint = group["fingerprint"]
            blocker = group["blocker"]
            cards = group["cards"]
            task_ids = [str(c.get("id") or "") for c in cards]
            found = group["found"]
            created_now = False
            if found is None:
                if dry_run:
                    result["created"].append({"fingerprint": fingerprint, "key": key, "defect_id": None, "category": blocker.get("category"), "cause": blocker.get("cause"), "task_ids": task_ids, "dry_run": True})
                    for tid in task_ids:
                        result["defects"][tid] = {"defect_id": None, "status": "would_create", "fingerprint": fingerprint, "key": key}
                    continue
                try:
                    _ensure_factory_board(kanban)
                    found = kanban.create_idempotent_card(
                        board=FACTORY_BOARD,
                        idempotency_key=key,
                        title=f"{DEFECT_TITLE_PREFIX}{blocker.get('cause')} ({blocker.get('category')})",
                        body=_defect_body(fingerprint, blocker, product_board, cards),
                        assignee=DEFECT_ASSIGNEE,
                        priority=2,
                        triage=True,
                    )
                except Exception as exc:
                    logger.warning("riseon-governance: falha ao criar defeito %s: %s", key, _one_line(exc, 200))
                    result["errors"].append({"fingerprint": fingerprint, "error": _one_line(exc, 200)})
                    continue
                created_now = bool(found.get("created", True))
                lookups[key] = found
            defect_id = str(found.get("id") or "")
            status = str(found.get("status") or "")
            entry = {"fingerprint": fingerprint, "key": key, "defect_id": defect_id, "category": blocker.get("category"), "cause": blocker.get("cause"), "task_ids": task_ids}
            if created_now:
                result["created"].append(entry)
                if blocker.get("owner") == "operator" and hasattr(kanban, "emit_queue_wake_alert"):
                    try:
                        kanban.emit_queue_wake_alert(
                            board=FACTORY_BOARD,
                            task_id=defect_id,
                            alert_key=f"factory-defect:{defect_id}",
                            queue_status="triage",
                            reason=f"Defeito da factory ({blocker.get('cause')}) exige ação do operador",
                        )
                    except Exception:
                        pass
            else:
                result["existing"].append({**entry, "status": status})

            for task in cards:
                tid = str(task.get("id") or "")
                result["defects"][tid] = {"defect_id": defect_id, "status": status, "fingerprint": fingerprint, "key": key}
                if dry_run:
                    continue
                try:
                    added = kanban.add_comment_once(
                        board=product_board,
                        task_id=tid,
                        marker=f"{DEFECT_MARKER_PREFIX}{defect_id}]",
                        body=(
                            f"{DEFECT_MARKER_PREFIX}{defect_id}] Bloqueio classificado como defeito da factory "
                            f"({blocker.get('category')}: {blocker.get('cause')}). Cartão de defeito #{defect_id} no board `{FACTORY_BOARD}`; "
                            "este cartão não exige ação de produto e é retomado após a correção."
                        ),
                        author="factory-routing",
                    )
                    if added:
                        result["linked"].append({"task_id": tid, "defect_id": defect_id})
                    if not created_now:
                        kanban.add_comment_once(
                            board=FACTORY_BOARD,
                            task_id=defect_id,
                            marker=f"[afetado={product_board}:{tid}]",
                            body=f"[afetado={product_board}:{tid}] Novo cartão afetado: #{tid} — {_one_line(task.get('title'), 120)}",
                            author="factory-routing",
                        )
                except Exception as exc:
                    result["errors"].append({"task_id": tid, "error": _one_line(exc, 200)})
    return result


def _readiness_missing(
    ctx: Any, task: dict[str, Any], caps: dict[str, Any] | None, evaluate_fn: Callable[..., dict[str, Any]]
) -> list[str]:
    """Requirements from the card body/repo that the executor still cannot prove (live repo probe included)."""
    root = getattr(ctx, "hermes_root", None)
    assignee = str(task.get("assignee") or "")
    cc = str(task.get("completion_contract") or "").strip()
    resolved_repo = (cc if _REPO_SHAPE_RE.fullmatch(cc) else "") or str(task.get("repo") or "").strip() or None
    res = evaluate_fn(
        title=task.get("title"),
        body=task.get("body"),
        assignee=assignee,
        repo=resolved_repo,
        profile_config=pc.load_profile_config(assignee, root),
        capabilities=caps if caps is not None else pc.load_cached_capabilities(root),
        hermes_root=root,
        probe_repo=True,
    )
    return [f"{m.get('requirement')}: {m.get('reason')}" for m in ((res.get("readiness") or {}).get("missing") or [])]


def recover_blocked_cards(
    ctx: Any,
    *,
    board: str | None = None,
    dry_run: bool = False,
    snapshot_fn: Callable[..., dict[str, Any]],
    transition_fn: Callable[..., dict[str, Any]],
    probe_fn: Callable[..., dict[str, Any]] = pc.probe_executor_capabilities,
    evaluate_fn: Callable[..., dict[str, Any]] = pc.evaluate_card,
    kanban: Any | None = None,
) -> dict[str, Any]:
    """Route factory-scope blockers to defect cards, then recover only what a closed defect and proof allow.

    Circuit breaker: a factory-scope card is auto-unblocked only after its defect card is `done`; capability and
    policy conflicts additionally need a ready capability probe. Transient failures keep the immediate retry until they
    recur (twice, counting earlier recovery-engine unblocks of the same fingerprint), after which they are routed to a
    defect like any other factory cause. Before ANY unblock the card's own requirements are re-verified with
    `evaluate_fn` (live repo probe); dry-run never probes and reports `would_check`.
    Without `kanban`, no defect can be proven closed, so only first-occurrence transient cards are retried.
    """
    snap = snapshot_fn(ctx, board=board)
    recovered: list[dict[str, Any]] = []
    escalated: list[dict[str, Any]] = []
    retained: list[dict[str, Any]] = []
    caps_cache: dict[str, Any] | None = None
    routed: dict[str, Any] = {"created": [], "linked": [], "existing": [], "errors": []}
    defects: dict[str, dict[str, Any]] = {}
    recurrences: dict[str, int] = {}
    if kanban is not None:
        routing = route_factory_defects(
            ctx, board=board, dry_run=dry_run, snapshot_fn=lambda *_a, **_k: snap, kanban=kanban
        )
        defects = routing.pop("defects")
        recurrences = routing.pop("recurrences")
        routed = {k: routing[k] for k in ("created", "linked", "existing", "errors")}

    for task in snap.get("tasks") or []:
        blocker = classify_blocker(task)
        if not blocker.get("blocked"):
            continue
        tid = str(task.get("id") or "")
        cat = blocker.get("category")
        entry = {
            "task_id": tid,
            "category": cat,
            "owner": blocker.get("owner"),
            "reason": blocker.get("reason"),
            "scope": blocker.get("scope"),
            "fingerprint": blocker.get("fingerprint"),
        }

        if blocker.get("scope") != "factory":
            (escalated if cat == "needs_decision" else retained).append(entry)
            continue

        info = defects.get(tid)
        first_transient = (
            cat == "transient"
            and info is None
            and recurrences.get(tid, int(task.get("block_recurrences") or 0)) < TRANSIENT_ROUTING_RECURRENCES
        )
        if not first_transient:
            entry["defect_id"] = info.get("defect_id") if info else None
            if info is None or info.get("status") != "done":
                entry["hold"] = "defeito_aberto" if info else "sem_defeito_vinculado"
                (escalated if cat == "needs_credential" else retained).append(entry)
                continue

        if cat in {"transient", "needs_capability", "policy_conflict"}:
            publication = pc.reconcile_hermes_publications(getattr(ctx, "hermes_root", None))
            if publication["ok"] and cat != "transient" and caps_cache is None:
                caps_cache = probe_fn(ctx)
                publication = pc.reconcile_hermes_publications(getattr(ctx, "hermes_root", None))
            if not publication["ok"]:
                retained.append({**entry, "reason": publication["detail"], "publication": publication})
                continue
            if cat != "transient" and not (caps_cache or {}).get("all_ready"):
                retained.append({**entry, "reason": "executor ainda sem capacidades prontas", "capabilities": caps_cache})
                continue

        fingerprint = blocker.get("fingerprint")
        if first_transient:
            action_done, action_dry = "unblocked", "would_unblock"
            note = (
                f"Auto-recovery (transient): pré-condição transitória reaberta ({blocker.get('reason')}) "
                f"{RECOVERY_MARKER_PREFIX}{fingerprint}]"
            )
        else:
            marker = f"{RECOVERY_MARKER_PREFIX}{fingerprint}@{info['defect_id']}]"
            if cat in {"needs_capability", "policy_conflict"}:
                action_done, action_dry = "unblocked_with_probe", "would_unblock_with_probe"
                note = (
                    f"Auto-recovery ({cat}): defeito #{info['defect_id']} concluído e probes verificados em "
                    f"{(caps_cache or {}).get('verified_at')} (tar/bwrap/workspaces/toolchains OK) {marker}"
                )
            else:
                action_done, action_dry = "unblocked_after_defect", "would_unblock_after_defect"
                note = f"Auto-recovery ({cat}): defeito #{info['defect_id']} concluído {marker}"

        if dry_run:
            item = {**entry, "action": action_dry, "would_check": "requisitos do cartão (evaluate_card com probe de repo)"}
            if caps_cache is not None and cat in {"needs_capability", "policy_conflict"}:
                item["verified_at"] = caps_cache.get("verified_at")
            recovered.append(item)
            continue

        try:
            missing = _readiness_missing(ctx, task, caps_cache, evaluate_fn)
        except Exception as exc:
            missing = [f"reverificação falhou: {_one_line(exc, 200)}"]
        if missing:
            retained.append({**entry, "reason": "requisitos do cartão ainda não atendidos", "hold": "requisitos_pendentes", "missing": missing})
            continue
        res = transition_fn(ctx, task_id=tid, action="unblock", note=note, board=board, actor="recovery-engine")
        recovered.append({**entry, "action": action_done, "card": res.get("card")})

    return {
        "dry_run": bool(dry_run),
        "recovered": recovered,
        "escalated": escalated,
        "retained": retained,
        "routed": routed,
        "capabilities_checked": caps_cache is not None,
    }


def parse_epoch(ts: Any) -> float | None:
    """Epoch seconds from an int/float, a numeric string or an ISO-8601 string; None when unparseable."""
    if isinstance(ts, bool):
        return None
    if isinstance(ts, (int, float)):
        return float(ts)
    if isinstance(ts, str):
        raw = ts.strip()
        if not raw:
            return None
        try:
            return float(raw)
        except ValueError:
            pass
        try:
            parsed = dt.datetime.fromisoformat(raw.replace("Z", "+00:00"))
        except ValueError:
            return None
        if parsed.tzinfo is None:
            parsed = parsed.replace(tzinfo=dt.timezone.utc)
        return parsed.timestamp()
    return None


def _run_duration_s(rr: dict[str, Any]) -> float | None:
    started = rr.get("started_at")
    ended = rr.get("ended_at")
    if isinstance(started, (int, float)) and isinstance(ended, (int, float)) and ended >= started:
        return float(ended - started)
    return None


def _is_synthetic_run(rr: dict[str, Any], dur: float | None) -> bool:
    """Zero-duration control-panel transitions are bookkeeping rows, never worker attempts."""
    return (dur == 0.0 and rr.get("worker_pid") is None) or "control panel" in str(rr.get("summary") or "").lower()


def compute_flow_metrics(
    tasks: list[dict[str, Any]],
    run_rows: list[dict[str, Any]],
    event_rows: list[dict[str, Any]] | None = None,
) -> dict[str, Any]:
    """Compute real delivery flow metrics excluding zero-duration synthetic transitions."""
    worker_durations: list[float] = []
    synthetic_count = 0
    for rr in run_rows:
        dur = _run_duration_s(rr)
        if _is_synthetic_run(rr, dur):
            synthetic_count += 1
            continue
        if dur is not None and dur > 0.0:
            worker_durations.append(dur)

    blocked_by_cat = {cat: 0 for cat in BLOCKER_CATEGORIES}
    human_gates_pending = 0
    completed_cards = 0
    factory_stops = 0
    product_stops = 0
    for t in tasks:
        if t.get("status") == "done":
            completed_cards += 1
        bl = classify_blocker(t)
        if bl.get("blocked") and bl.get("category") in blocked_by_cat:
            blocked_by_cat[bl["category"]] += 1
        if bl.get("blocked"):
            if bl.get("scope") == "factory":
                factory_stops += 1
            else:
                product_stops += 1
        if bl.get("escalate_to_human") or (t.get("status") == "review"):
            human_gates_pending += 1

    review_requests = 0
    change_requests = 0
    for ev in event_rows or []:
        kind = str(ev.get("kind") or "")
        if kind == "review_requested":
            review_requests += 1
        elif kind in {"changes_requested", "review_reopened"}:
            change_requests += 1

    total_stops = factory_stops + product_stops
    factory_stop_share_pct = round((factory_stops / total_stops) * 100.0, 1) if total_stops else None

    first_pass_pct: float | None = None
    if review_requests > 0:
        clean = max(0, review_requests - change_requests)
        first_pass_pct = round((clean / review_requests) * 100.0, 1)

    return {
        "worker_attempts_count": len(worker_durations),
        "synthetic_transitions_count": synthetic_count,
        "completed_cards_count": completed_cards,
        "total_run_duration_s": round(sum(worker_durations), 1),
        "median_run_duration_s": round(statistics.median(worker_durations), 1) if worker_durations else None,
        "blocked_by_category": blocked_by_cat,
        "human_gates_pending": human_gates_pending,
        "factory_stops": factory_stops,
        "product_stops": product_stops,
        "factory_stop_share_pct": factory_stop_share_pct,
        "first_time_approval_rate_pct": first_pass_pct,
    }


LINE_HEALTH_WINDOW_DAYS = 30
WORKER_PROFILES = frozenset({"engineer", "reviewer"})
# Autores que são o próprio plugin/engine; nunca contam como intervenção humana.
_PLUGIN_AUTHOR_PREFIXES = ("factory-routing", "recovery-engine", "policy-engine", "meso-loop")
# Notas que o plugin/Hermes copiam ou geram em nome do operador: não são uma ação nova dele.
# `## Ata de Decisão Aprovada` é o registro da entrevista de um gate, contado em `gate_decisions`.
_NON_INTERVENTION_COMMENT_PREFIXES = ("Invalidated:", "## Decisão Incorporada do Gate", "## Ata de Decisão Aprovada")
# Autores que o Hermes usa para o humano quando age pelo dashboard/desktop (além de `operator…`).
_HUMAN_SURFACE_AUTHORS = frozenset({"dashboard", "desktop", "default"})
_EVENT_PAYLOAD_KEYS = ("requested_status", "reason", "source", "summary")
_RECOVERY_ATTRIBUTION_WINDOW_S = 5.0


def is_human_comment(author: Any, body: Any) -> bool:
    """True for a comment written by the human operator.

    Author `operator…` (also `operator (telegram)`), `dashboard`, `desktop` or `default`, or a body containing `[actor=operator…]`.
    Plugin authors, `Invalidated: …` auto-notes, propagated gate decisions (`## Decisão Incorporada do Gate …`) and gate
    interview records (`## Ata de Decisão Aprovada …`) never count.
    """
    who = str(author or "").strip().lower()
    text = str(body or "").lstrip()
    if who.startswith(_PLUGIN_AUTHOR_PREFIXES) or text.startswith(_NON_INTERVENTION_COMMENT_PREFIXES):
        return False
    return who.startswith("operator") or who in _HUMAN_SURFACE_AUTHORS or "[actor=operator" in text.lower()


def slim_event_payload(payload: Any) -> dict[str, Any]:
    """The few payload keys the line-health counters read (`requested_status`, `reason`, `source`, `summary`)."""
    if isinstance(payload, str):
        try:
            payload = json.loads(payload)
        except ValueError:
            return {}
    if not isinstance(payload, dict):
        return {}
    return {k: payload[k] for k in _EVENT_PAYLOAD_KEYS if k in payload}


def _human_activity(
    event_rows: list[dict[str, Any]],
    comment_rows: list[dict[str, Any]],
    gate_task_ids: set[str],
    cutoff: float,
) -> tuple[int, int]:
    """(human interventions, gate decisions) in the window; see `compute_line_health` for the rules."""
    recovery_at: dict[str, list[float]] = {}
    interventions = 0
    for cr in comment_rows:
        at = parse_epoch(cr.get("created_at"))
        if at is None or at < cutoff:
            continue
        if str(cr.get("author") or "").strip().lower().startswith("recovery-engine"):
            recovery_at.setdefault(str(cr.get("task_id")), []).append(at)
        elif is_human_comment(cr.get("author"), cr.get("body")):
            interventions += 1

    gate_decisions = 0
    for ev in event_rows:
        at = parse_epoch(ev.get("created_at"))
        if at is None or at < cutoff:
            continue
        kind = str(ev.get("kind") or "")
        task_id = str(ev.get("task_id"))
        payload = slim_event_payload(ev.get("payload"))
        if kind == "unblocked":
            if not any(abs(at - ts) <= _RECOVERY_ATTRIBUTION_WINDOW_S for ts in recovery_at.get(task_id, ())):
                interventions += 1
        elif kind == "review_reopened":
            interventions += payload.get("source") == "control_panel_unblock"
        elif kind == "status":
            interventions += "requested_status" in payload and "reason" not in payload
        elif kind == "completed" and task_id in gate_task_ids:
            summary = str(payload.get("summary") or "")
            gate_decisions += "Control Panel" in summary or "Ata de Decisão Aprovada" in summary
    return interventions, gate_decisions


def run_block_kind(metadata: Any) -> str | None:
    """`block_kind`/`kind` recorded in a run's metadata (JSON text or dict), if any."""
    if isinstance(metadata, str):
        try:
            metadata = json.loads(metadata)
        except ValueError:
            return None
    if isinstance(metadata, dict):
        kind = metadata.get("block_kind") or metadata.get("kind")
        return str(kind) if kind else None
    return None


def _run_stop_scope(rr: dict[str, Any], assignee: str, title: str) -> str | None:
    """'factory' / 'product' when the run is a stop (blocked, crashed, or reclaimed with a non-stale-lock error), else None."""
    outcome = str(rr.get("outcome") or "")
    error = str(rr.get("error") or "")
    if outcome == "reclaimed":
        if not error.strip() or "stale_lock=" in error:
            return None
    elif outcome not in {"blocked", "crashed"}:
        return None
    verdict = classify_blocker({
        "status": "blocked",
        "assignee": assignee,
        "title": title,
        "block_kind": rr.get("block_kind") or run_block_kind(rr.get("metadata")),
        "last_failure_error": error or str(rr.get("summary") or ""),
    })
    return "factory" if verdict.get("scope") == "factory" else "product"


def compute_line_health(
    tasks: list[dict[str, Any]],
    run_rows: list[dict[str, Any]],
    event_rows: list[dict[str, Any]] | None = None,
    comment_rows: list[dict[str, Any]] | None = None,
    task_rows: list[dict[str, Any]] | None = None,
    *,
    now: float | None = None,
    window_days: int = LINE_HEALTH_WINDOW_DAYS,
) -> dict[str, Any]:
    """Is the line flowing? Delivery-health numbers over the last `window_days` (default 30) of Kanban data.

    Definitions (a "worker card" is a card whose assignee is `engineer` or `reviewer`):
    - `delivered_cards`: worker cards with status `done` and `completed_at` inside the window.
    - `runs_per_delivered_card`: worker runs (profile engineer/reviewer, synthetic control-panel rows excluded)
      on those delivered cards / `delivered_cards`; None when nothing was delivered.
    - `human_interventions`: actions of the human on any card of the board, inside the window, summed from:
      (a) `unblocked` events, except those with a `recovery-engine` comment on the same card within ±5s;
      (b) `review_reopened` events whose payload `source` is `control_panel_unblock`;
      (c) `status` events whose payload has `requested_status` and no `reason` (manual moves; automatic ones carry `reason`);
      (d) comments authored by `operator…`/`dashboard`/`desktop`/`default` (see `is_human_comment`: `Invalidated:` notes,
      propagated `## Decisão Incorporada do Gate` notes and `## Ata de Decisão Aprovada` records are excluded).
      `…_per_delivered_card` divides by the delivered worker cards and is None when nothing was delivered.
    - `gate_decisions`: `completed` events on human-gate cards (assignee `architect-lead` or title `G<n>`) whose
      summary says "Aprovado via … Control Panel" or is an `## Ata de Decisão Aprovada`; decisions, not interventions.
    - `factory_stops` / `product_stops` / `factory_stop_share_pct`: stops in the window, one per worker run (non-synthetic)
      ending `blocked`, `crashed`, or `reclaimed` with a non-stale-lock error. Each is classified with `classify_blocker`
      on a pseudo-card (status blocked, the run's assignee/title, `block_kind` from run metadata, error = run error or
      summary) and counted by scope. The share is None when there were no stops.
    - `median_lead_time_hours`: median of `completed_at - created_at` of the delivered cards; None when none.
    - `first_time_approval_rate_pct`: from `compute_flow_metrics` over the window's events (reviews requested
      that were not followed by a change request); None when no review was requested.
    - `lost_minutes`: run time wasted in the window — `stale_lock` = runs with outcome `reclaimed` whose error
      contains `stale_lock=`; `crashed` = runs with outcome `crashed`.

    `task_rows` (id, title, assignee, status, created_at, completed_at) falls back to `tasks` when the snapshot has no raw rows.
    Event rows are (task_id, kind, created_at, payload); payload is a dict or JSON text.
    """
    now_ts = float(now) if now is not None else time.time()
    cutoff = now_ts - window_days * 86400.0
    card_rows = task_rows if task_rows is not None else tasks

    assignee_by_id: dict[str, str] = {}
    title_by_id: dict[str, str] = {}
    for row in (*tasks, *card_rows):
        assignee_by_id[str(row.get("id"))] = str(row.get("assignee") or "").lower()
        if row.get("title"):
            title_by_id[str(row.get("id"))] = str(row["title"])

    delivered: dict[str, dict[str, Any]] = {}
    lead_times_h: list[float] = []
    for row in card_rows:
        if row.get("status") != "done" or str(row.get("assignee") or "").lower() not in WORKER_PROFILES:
            continue
        completed = parse_epoch(row.get("completed_at"))
        if completed is None or completed < cutoff:
            continue
        delivered[str(row.get("id"))] = row
        created = parse_epoch(row.get("created_at"))
        if created is not None and completed >= created:
            lead_times_h.append((completed - created) / 3600.0)
    n_delivered = len(delivered)

    delivered_runs = 0
    lost_stale_s = 0.0
    lost_crashed_s = 0.0
    stops = {"factory": 0, "product": 0}
    for rr in run_rows:
        dur = _run_duration_s(rr)
        profile = str(rr.get("profile") or "").lower()
        is_worker_run = profile in WORKER_PROFILES and not _is_synthetic_run(rr, dur)
        if str(rr.get("task_id")) in delivered and is_worker_run:
            delivered_runs += 1
        started = parse_epoch(rr.get("started_at"))
        if started is None or started < cutoff:
            continue
        if is_worker_run:
            scope = _run_stop_scope(rr, profile, title_by_id.get(str(rr.get("task_id")), ""))
            if scope:
                stops[scope] += 1
        if dur is None:
            continue
        outcome = str(rr.get("outcome") or "")
        if outcome == "reclaimed" and "stale_lock=" in str(rr.get("error") or ""):
            lost_stale_s += dur
        elif outcome == "crashed":
            lost_crashed_s += dur

    gate_task_ids = {
        tid for tid, assignee in assignee_by_id.items()
        if assignee == DEFECT_ASSIGNEE
    }
    interventions, gate_decisions = _human_activity(list(event_rows or ()), list(comment_rows or ()), gate_task_ids, cutoff)

    window_events = [ev for ev in (event_rows or ()) if (parse_epoch(ev.get("created_at")) or 0.0) >= cutoff]
    flow = compute_flow_metrics([], (), window_events)
    total_stops = stops["factory"] + stops["product"]

    return {
        "window_days": window_days,
        "delivered_cards": n_delivered,
        "runs_per_delivered_card": round(delivered_runs / n_delivered, 2) if n_delivered else None,
        "human_interventions": interventions,
        "human_interventions_per_delivered_card": round(interventions / n_delivered, 2) if n_delivered else None,
        "gate_decisions": gate_decisions,
        "factory_stops": stops["factory"],
        "product_stops": stops["product"],
        "factory_stop_share_pct": round(stops["factory"] / total_stops * 100.0, 1) if total_stops else None,
        "median_lead_time_hours": round(statistics.median(lead_times_h), 1) if lead_times_h else None,
        "first_time_approval_rate_pct": flow["first_time_approval_rate_pct"],
        "lost_minutes": {
            "stale_lock": round(lost_stale_s / 60.0, 1),
            "crashed": round(lost_crashed_s / 60.0, 1),
        },
    }
