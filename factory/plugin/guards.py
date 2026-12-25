"""Deterministic guards for outbound tool calls.

Defense in depth only: the agent runs as the same uid as Hermes, so these hooks
cannot replace out-of-domain controls (Forgejo branch protection / GitHub ruleset + manual merge,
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

# --- Forgejo / Woodpecker (default forge) command forms ------------------------------------------------------
# A forge/CI API write is "HTTP client + protected endpoint + write intent". Plain reads (GET) of the same
# endpoints stay allowed so agents can still inspect protection, statuses and pipelines.
_HTTP_CLIENT = r"\b(?:curl|wget|xh|https?)\b|\btea\s+api\b|\bgh\s+api\b"
_WRITE_INTENT = (
    r"(?:(?:^|\s)(?:-X\s*|--request[=\s]\s*|--method[=\s]\s*)['\"]?(?:POST|PUT|PATCH|DELETE)\b"
    r"|(?:^|\s)-(?:d|F|T)(?![A-Za-z-])"                    # curl -d/-F/-T (data implies POST); never bare -f (fail)
    r"|\s--(?:data(?:-raw|-binary|-urlencode|-ascii)?|json|form|upload-file|post-data|post-file|field|input)\b"
    r"|\b(?:xh|https?)\s+(?:-\S+\s+)*(?:POST|PUT|PATCH|DELETE)\b"
    r"|\bgh\s+api\b[^\n]*?\s-f(?![A-Za-z-]))"                # `gh api -f k=v` implies POST (curl's -f is "fail")
)
_FORGEJO_PROTECTION = r"(?<![\w.-])/?repos/[^\s'\"]+/(?:branch_protections|protected_branches)\b|(?<![\w.-])/?repos/[^\s'\"]+/branches/[^\s'\"]+/protection\b"
_FORGEJO_STATUS = r"(?<![\w.-])/?repos/[^\s'\"]+/statuses/[^\s'\"]+"
_FORGEJO_MERGE = r"(?<![\w.-])/?repos/[^\s'\"]+/pulls/\d+/merge\b"
_FORGEJO_ADMIN = r"/api/v1/(?:admin|user/(?:applications|keys|gpg_keys)|repos/[^\s'\"]+/(?:hooks|keys|collaborators|actions/secrets|settings|transfer))\b"
_WOODPECKER_API = (
    r"/api/repos/[^\s'\"]+/pipelines(?:/[^\s'\"]+)?"            # create / restart / approve / decline / cancel
    r"|/api/(?:repos|orgs)/[^\s'\"]+/(?:secrets|registry|registries|cron|crons)\b"
    r"|/api/(?:secrets|registries|agents|users|orgs)\b"
)


def _api_write(target: str) -> re.Pattern:
    """Command that drives an HTTP client at `target` with write intent (any order, multi-line safe)."""
    return re.compile(rf"(?s)^(?=.*(?:{_HTTP_CLIENT}))(?=.*(?:{target}))(?=.*{_WRITE_INTENT})")


# Platform mutations that only happen through Git + forge branch protection + human merge.
FORBIDDEN_COMMANDS = [
    ("kubectl write", re.compile(
        r"\b(?:k3s\s+)?kubectl\b(?:\s+-\S+(?:\s+\S+)?)*\s+(?:apply|create|delete|edit|patch|replace|scale|"
        r"set|label|annotate|rollout|drain|cordon|taint|exec|cp|port-forward|debug)\b")),
    ("helm release mutation", re.compile(r"\bhelm\s+(?:install|upgrade|uninstall|rollback|delete)\b")),
    ("argocd mutation", re.compile(r"\bargocd\s+(?:app|proj|repo|cluster|account)\s+"
                                   r"(?:sync|set|delete|create|patch|rollback|terminate-op|actions)\b")),
    ("admin merge", re.compile(r"\bgh\s+pr\s+merge\b.*\s--admin\b")),
    # Agents never merge or approve, whatever their forge token could do: humans merge (branch protection
    # whitelists enforce the same at the forge). Applies to every profile.
    ("PR merge", re.compile(r"\bgh\s+pr\s+merge\b")),
    ("PR approval", re.compile(r"\bgh\s+pr\s+review\b[^\n]*(?:--approve\b|\s-a\b)|\btea\s+(?:pulls?|prs?)\s+(?:approve|reject)\b")),
    ("PR approval (API)", re.compile(r"(?s)^(?=.*(?:" + _HTTP_CLIENT + r"))(?=.*(?<![\w.-])/?repos/[^\s'\"]+/pulls/\d+/reviews\b)"
                                     r"(?=.*\bAPPROVE)(?=.*" + _WRITE_INTENT + ")")),
    ("approval status forgery", re.compile(r"\b(?:gh\s+api|curl|wget|http)\b.*\bstatuses/[0-9a-f]{7,40}\b")),
    ("ruleset/protection change", re.compile(r"\bgh\s+api\b.*(?:rulesets|/protection)\b.*(?:-X|--method)\s*(?:PUT|POST|PATCH|DELETE)\b"
                                             r"|\bgh\s+api\b.*(?:-X|--method)\s*(?:PUT|POST|PATCH|DELETE)\b.*(?:rulesets|/protection)\b")),
    # --- Forgejo (tea / REST) ---
    ("forge PR merge", re.compile(r"\btea\s+(?:pulls?|prs?)\s+(?:merge|m)\b")),
    ("forge admin/protection (tea)", re.compile(r"\btea\s+(?:admin\b|branches?\s+(?:protect|unprotect)\b|(?:repos?|repositories)\s+(?:delete|edit|transfer)\b)")),
    ("forge PR merge (API)", _api_write(_FORGEJO_MERGE)),
    ("forge branch protection change (API)", _api_write(_FORGEJO_PROTECTION)),
    ("forge commit status write (API)", _api_write(_FORGEJO_STATUS)),
    ("forge admin/settings change (API)", _api_write(_FORGEJO_ADMIN)),
    # --- Woodpecker CI (CLI / REST) ---
    ("CI pipeline/secret mutation (woodpecker-cli)", re.compile(
        r"\bwoodpecker(?:-cli)?\s+(?:pipeline\s+(?:approve|decline|restart|create|start|stop|kill|queue)"
        r"|secret\s+(?:add|update|rm|remove)|registry\s+(?:add|update|rm|remove)|cron\s+(?:add|update|rm|remove)"
        r"|repo\s+(?:add|rm|remove|repair|chown|update|sync)|admin\b|user\s+(?:add|rm|remove)|exec\b)")),
    ("CI pipeline/secret mutation (Woodpecker API)", _api_write(_WOODPECKER_API)),
    ("release tag push", re.compile(r"\bgit\s+push\b.*\b(?:--tags|refs/tags/|v\d+\.\d+\.\d+)\b")),
    ("force push to default branch", re.compile(r"\bgit\s+push\b.*(?:--force|-f\b|\+)\S*.*\b(?:main|master)\b")),
    ("push to default branch", re.compile(r"\bgit\s+push\b[^\n;&|]*(?:^|[\s:])(?:refs/heads/)?(?:main|master)(?=\s|$)")),
]


# --- Per-profile command guards -----------------------------------------------------------------------------
# The acting profile is known the same way `_is_worker_context` knows it: the hook's `profile` argument, then
# the basename of HERMES_HOME, then HERMES_PROFILE(_NAME). Reviewer: strictly read-only (no commit/push/tag, no
# forge write other than comments). Engineer/lead: no extra verbs beyond the global merge/approval/protection
# guards above (the engineer legitimately commits, pushes feature branches and opens PRs).
_CMD_POS = r"(?:^|[;&|(`'\"\n]|\$\()\s*(?:(?:env\s+(?:\w+=\S+\s+)*|sudo\s+|time\s+|exec\s+)*)"
_GIT = _CMD_POS + r"git\b(?:\s+(?:-[A-Za-z]\s+\S+|--[\w-]+(?:=\S+)?))*\s+"
_GH = _CMD_POS + r"gh\s+"
_TEA = _CMD_POS + r"tea\s+"
_FORGE_API_TARGET = r"/api/v1/|api\.github\.com|(?<![\w.-])/?repos/[^\s'\"]+/(?:pulls|issues|contents|git|branches|releases|labels|milestones)\b"
_READ_ONLY_COMMENTS = r"(?!.*/(?:issues|pulls)/\d+/comments\b)"


def _reviewer_api_write() -> re.Pattern:
    return re.compile(rf"(?s)^(?=.*(?:{_HTTP_CLIENT}))(?=.*(?:{_FORGE_API_TARGET})){_READ_ONLY_COMMENTS}(?=.*{_WRITE_INTENT})")


PROFILE_FORBIDDEN_COMMANDS: dict[str, list[tuple[str, re.Pattern]]] = {
    "reviewer": [
        ("reviewer: git commit/push/tag", re.compile(
            _GIT + r"(?:commit|push|merge|rebase|cherry-pick|revert|am|tag(?![^\n;&|]*\s(?:-l|--list)\b))\b")),
        ("reviewer: forge write (gh)", re.compile(
            _GH + r"(?:(?:pr|issue)\s+(?:create|edit|close|reopen|ready|lock|unlock|update-branch|delete|transfer|pin|unpin|develop)"
            r"|pr\s+review\b(?![^\n]*--comment)|(?:release|repo|label|secret|variable|gist|ssh-key|gpg-key|workflow|run|cache|project)\s+"
            r"(?:create|edit|delete|rename|fork|set|remove|run|rerun|cancel|enable|disable|upload|add|sync|archive))\b")),
        ("reviewer: forge write (tea)", re.compile(
            _TEA + r"(?:pulls?|prs?|issues?|i|labels?|milestones?|releases?|repos?|branches?|webhooks?|actions?)\s+"
            r"(?:create|c|edit|e|close|reopen|merge|m|approve|reject|delete|rm|clean|protect|unprotect|add|remove|set|transfer|fork|migrate|rename|lock|unlock|enable|disable|upload)\b")),
        ("reviewer: forge write (API)", _reviewer_api_write()),
    ],
}


def _acting_profile(profile: str | None = None) -> str:
    """Lower-case acting profile: hook argument, then HERMES_HOME basename, then HERMES_PROFILE(_NAME)."""
    if profile and profile.strip():
        return profile.strip().lower()
    hh = os.environ.get("HERMES_HOME", "").strip()
    if hh and Path(hh).name.lower() in {"architect-lead", *WORKER_PROFILES}:
        return Path(hh).name.lower()
    for var in ("HERMES_PROFILE_NAME", "HERMES_PROFILE"):
        val = os.environ.get(var, "").strip().lower()
        if val:
            return val
    return ""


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
# Long-term memory tools a worker must never call (ADR-0009): the built-in `memory` and `session_search` toolsets,
# Holographic (`fact_store`, `fact_feedback`, `fact_experience`) and the tool families of other memory providers,
# matched by prefix so a provider swap cannot silently hand workers a memory.
MEMORY_TOOLS = frozenset({"memory", "session_search", "fact_store", "fact_feedback", "fact_experience"})
MEMORY_TOOL_PREFIXES = ("memory_", "fact_", "hindsight", "brv_", "retaindb_", "lcm_", "mem0_", "honcho_",
                        "graphiti_", "qdrant_memory_", "supermemory", "openviking")


def _is_memory_tool(tool_name: str) -> bool:
    name = (tool_name or "").strip().lower()
    return name in MEMORY_TOOLS or name.startswith(MEMORY_TOOL_PREFIXES)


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
    if _is_worker_context(profile) and _is_memory_tool(tool_name):
        # Workers run without long-term memory (ADR-0009); the profile config already removes the provider and the
        # built-in memory toolset, so this is defense in depth for reads as well as writes.
        return {
            "action": "block",
            "message": "riseon-governance: workers (engineer/reviewer) não têm memória de longo prazo; a memória "
                       "(Holographic/fact_store) é exclusiva do architect-lead. Use o card, AGENTS.md, .spec/ e ADRs "
                       "e registre aprendizados duráveis no card para o Lead curar.",
        }
    directive = _memory_policy_directive(tool_name, args, profile, session_key)
    if directive:
        return directive
    halted = _budget_halted(tool_name, profile, task_key)
    if halted:
        return halted
    acting = _acting_profile(profile)
    if acting in WORKER_PROFILES and tool_name in {"write_file", "patch", "terminal"}:
        try:
            from . import instruction_guard
        except ImportError:
            import instruction_guard  # type: ignore
        directive = instruction_guard.check_instruction_file_write(
            tool_name, args, profile=acting, task_key=task_key
        )
        if directive:
            return directive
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
                                    "e proteção de branch/ruleset do forge (Forgejo ou GitHub) com revisão/merge humano; "
                                    "agentes não executam esse efeito.")}
        for name, pattern in PROFILE_FORBIDDEN_COMMANDS.get(_acting_profile(profile), ()):
            if pattern.search(command):
                return {"action": "block",
                        "message": (f"riseon-governance: bloqueado ({name}). O perfil {_acting_profile(profile)} é somente leitura "
                                    "no repositório e no forge: veredito e achados vão pelo cartão do Kanban, "
                                    "nunca por commit, push ou escrita no forge.")}
    return None
