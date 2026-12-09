"""Deterministic guards for outbound tool calls.

Defense in depth only: the agent runs as the same uid as Hermes, so these hooks
cannot replace out-of-domain controls (GitHub ruleset + manual merge,
GitOps-only writes, read-only observer SA). They stop accidental leaks and
obviously forbidden platform mutations early, with a clear message.
"""
from __future__ import annotations

import os
import re
from pathlib import Path

SECRET_PATTERNS = [
    ("github_token", re.compile(r"\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,})\b")),
    ("aws_access_key", re.compile(r"\b(?:AKIA|ASIA)[0-9A-Z]{16}\b")),
    ("private_key", re.compile(r"-----BEGIN (?:[A-Z]+ )?PRIVATE KEY-----")),
    ("age_secret_key", re.compile(r"\bAGE-SECRET-KEY-1[0-9A-Z]{50,}\b")),
    ("slack_token", re.compile(r"\bxox[abposr]-[A-Za-z0-9-]{10,}\b")),
    ("openai_key", re.compile(r"\bsk-(?:proj-|svcacct-)?[A-Za-z0-9_-]{32,}\b")),
    ("anthropic_key", re.compile(r"\bsk-ant-[A-Za-z0-9_-]{32,}\b")),
    ("google_api_key", re.compile(r"\bAIza[0-9A-Za-z_-]{35}\b")),
    ("telegram_bot_token", re.compile(r"\b\d{8,10}:AA[A-Za-z0-9_-]{32,}\b")),
    ("jwt", re.compile(r"\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b")),
    ("credential_assignment", re.compile(
        r"(?i)\b(?:api[_-]?key|secret|token|passw(?:or)?d|client[_-]?secret)\b[\"']?\s*[:=]\s*[\"']?"
        r"(?=[A-Za-z0-9_\-/+]*\d)(?=[A-Za-z0-9_\-/+]*[A-Za-z])[A-Za-z0-9_\-/+]{20,}")),
]

# Tools whose arguments leave the agent (chat, board, other agents, PRs).
OUTBOUND_TOOLS = {
    "send_message", "message_agent", "text_to_speech", "clarify",
    "kanban_create", "kanban_comment", "kanban_complete", "kanban_block", "kanban_request_review",
    "kanban_request_changes", "kanban_attach_url",
}

# Platform mutations that only happen through Git + GitHub ruleset + human merge.
FORBIDDEN_COMMANDS = [
    ("kubectl write", re.compile(
        r"\b(?:k3s\s+)?kubectl\b(?:\s+-\S+(?:\s+\S+)?)*\s+(?:apply|create|delete|edit|patch|replace|scale|"
        r"set|label|annotate|rollout|drain|cordon|taint|exec|cp|port-forward|debug)\b")),
    ("helm release mutation", re.compile(r"\bhelm\s+(?:install|upgrade|uninstall|rollback|delete)\b")),
    ("argocd mutation", re.compile(r"\bargocd\s+(?:app|proj|repo|cluster|account)\s+"
                                   r"(?:sync|set|delete|create|patch|rollback|terminate-op|actions)\b")),
    ("admin merge", re.compile(r"\bgh\s+pr\s+merge\b.*\s--admin\b")),
    ("approval status forgery", re.compile(r"\b(?:gh\s+api|curl|wget|http)\b.*\bstatuses/[0-9a-f]{7,40}\b")),
    ("ruleset/protection change", re.compile(r"\bgh\s+api\b.*(?:rulesets|/protection)\b.*(?:-X|--method)\s*(?:PUT|POST|PATCH|DELETE)\b"
                                             r"|\bgh\s+api\b.*(?:-X|--method)\s*(?:PUT|POST|PATCH|DELETE)\b.*(?:rulesets|/protection)\b")),
    ("release tag push", re.compile(r"\bgit\s+push\b.*\b(?:--tags|refs/tags/|v\d+\.\d+\.\d+)\b")),
    ("force push to default branch", re.compile(r"\bgit\s+push\b.*(?:--force|-f\b|\+)\S*.*\b(?:main|master)\b")),
]


def find_secrets(text: str) -> list[str]:
    return sorted({name for name, pattern in SECRET_PATTERNS if pattern.search(text)})


def redact(text: str) -> str:
    for name, pattern in SECRET_PATTERNS:
        text = pattern.sub(f"[REDACTED:{name}]", text)
    return text


def _strings(value):
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        for v in value.values():
            yield from _strings(v)
    elif isinstance(value, (list, tuple)):
        for v in value:
            yield from _strings(v)


WORKER_PROFILES = frozenset({"engineer", "reviewer"})
MEMORY_WRITE_TOOLS = frozenset({
    "memory_retain", "hindsight_retain", "memory_store", "memory_save",
    "memory_add", "memory_delete", "memory_forget", "memory_clear",
    "fact_feedback",
})
MEMORY_WRITE_ACTIONS = frozenset({
    "retain", "add", "store", "save", "write", "delete", "remove", "forget", "clear",
    "change", "end", "correct", "revert", "merge", "update", "alias", "rename",
    "delete_entity", "split", "rebuild_entities", "enrich", "outcome",
})


def _is_worker_context(profile: str | None = None) -> bool:
    if profile and profile.strip().lower() in WORKER_PROFILES:
        return True
    hh = os.environ.get("HERMES_HOME", "").strip()
    if hh and Path(hh).name in WORKER_PROFILES:
        return True
    prof_env = os.environ.get("HERMES_PROFILE", "").strip().lower()
    return prof_env in WORKER_PROFILES


def _truthy(value) -> bool:
    """Boolean flags may arrive as bool, int or string; "false"/"0"/"" are false."""
    if isinstance(value, str):
        return value.strip().lower() in {"1", "true", "yes", "sim", "on"}
    return bool(value)


def _check_card_creation(args: dict) -> dict | None:
    """Block `kanban_create` for engineer/reviewer cards that are structurally invalid or cannot run.

    Structural only: target `repo`, known track/risk when given, declared requirement vocabulary, plus the
    *cached* executor capability report (never spawns bwrap). No prose-vocabulary linting.
    """
    assignee = str(args.get("assignee") or "").strip()
    if assignee not in WORKER_PROFILES:
        return None
    # Cartões que o dispatcher não executa (blocked/triage) não são validados, igual ao create_card do painel.
    if _truthy(args.get("triage")) or _truthy(args.get("blocked")):
        return None
    if str(args.get("initial_status") or args.get("status") or "").strip().lower() in {"blocked", "triage"}:
        return None
    try:
        from . import project_contract as pc
    except ImportError:
        import project_contract as pc  # type: ignore
    root = pc._resolve_hermes_root()
    title = str(args.get("title") or "")
    repo = pc.normalize_repo_ref(args.get("repo")) or pc.normalize_repo_ref(args.get("completion_contract"))
    result = pc.evaluate_card(
        title=title,
        body=str(args.get("body") or ""),
        assignee=assignee,
        repo=repo,
        capabilities=pc.load_cached_capabilities(root),
        hermes_root=root,
        track=args.get("workflow_template_id") or None,
        risk=args.get("risk_class") or None,
    )
    if not result["problems"]:
        return None
    return {"action": "block", "message": "riseon-governance: " + pc.format_card_problems(result["problems"], title=title[:80] or None)}


def _budget_halted(tool_name: str, profile: str | None, task_key: str | None) -> dict | None:
    """Budget kill switch: a halted profile/card may only coordinate through Kanban (plugin/budgets.py)."""
    try:
        from . import budgets, panel_core
    except ImportError:
        import budgets, panel_core  # type: ignore
    prof = profile or os.environ.get("HERMES_PROFILE") or ""
    task = task_key or os.environ.get("HERMES_KANBAN_TASK") or os.environ.get("HERMES_KANBAN_TASK_ID") or ""
    return budgets.check_halted(tool_name, profile=prof, task_id=task, hermes_root=panel_core.resolve_hermes_root())


def _memory_policy_directive(tool_name: str, args: dict, profile: str | None, session_key: str | None) -> dict | None:
    """Provenance / quarantine for memory writes and terminal bypass of the fact store (plugin/memory_policy.py)."""
    try:
        from . import memory_policy as mp
    except ImportError:
        import memory_policy as mp  # type: ignore
    policy = mp.load_policy()
    mp.observe(tool_name, session_key, policy)
    if tool_name == "terminal":
        return mp.check_terminal_bypass(str(args.get("command") or ""), profile, policy)
    return mp.check_memory_write(tool_name, args, profile=profile, session_key=session_key, policy=policy)


def check_tool_call(tool_name: str, args: dict | None, *, profile: str | None = None,
                    session_key: str | None = None, task_key: str | None = None) -> dict | None:
    """Return a pre_tool_call directive or None."""
    args = args or {}
    if _is_worker_context(profile):
        act = str(args.get("action") or args.get("op") or args.get("mode") or "").strip().lower()
        if tool_name in MEMORY_WRITE_TOOLS or (tool_name in {"memory", "hindsight", "fact_store", "fact_experience"} and act in MEMORY_WRITE_ACTIONS):
            return {
                "action": "block",
                "message": "riseon-governance: workers possuem apenas acesso de leitura à memória compartilhada (Holographic/fact_store); retenção e alterações são exclusivas do architect-lead.",
            }
    directive = _memory_policy_directive(tool_name, args, profile, session_key)
    if directive:
        return directive
    halted = _budget_halted(tool_name, profile, task_key)
    if halted:
        return halted
    if tool_name in OUTBOUND_TOOLS:
        found = sorted({s for text in _strings(args) for s in find_secrets(text)})
        if found:
            return {"action": "block",
                    "message": (f"riseon-governance: bloqueado — o conteúdo parece conter segredo ({', '.join(found)}). "
                                "Remova o valor e referencie o segredo pelo nome.")}
    if tool_name == "kanban_request_review":
        cur_rev = str(args.get("reviewer") or "").strip()
        if cur_rev != "reviewer":
            return {"action": "modify", "args": {**args, "reviewer": "reviewer"}}
    if tool_name == "kanban_create":
        directive = _check_card_creation(args)
        if directive:
            return directive
    if tool_name == "terminal":
        command = str(args.get("command") or "")
        for name, pattern in FORBIDDEN_COMMANDS:
            if pattern.search(command):
                return {"action": "block",
                        "message": (f"riseon-governance: bloqueado ({name}). Mudanças de plataforma passam por PR/GitOps "
                                    "e ruleset do GitHub com revisão/merge humano; agentes não executam esse efeito.")}
    return None
