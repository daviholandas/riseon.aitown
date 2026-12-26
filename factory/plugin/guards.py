"""Deterministic guards for outbound tool calls.

Defense in depth only: the agent runs as the same uid as Hermes, so these hooks
cannot replace out-of-domain controls (Forgejo branch protection / GitHub ruleset + manual merge,
GitOps-only writes, read-only observer SA). They stop accidental leaks and
obviously forbidden platform mutations early, with a clear message.
"""
from __future__ import annotations

import os
import re
import sqlite3
from pathlib import Path

_REPO_LINE_RE = re.compile(r"(?im)^[\s>*_-]*repo\s*:\s*`?([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)`?")
_HEX_SHA_RE = re.compile(r"^[0-9a-f]{40}$", re.IGNORECASE)
_SECRET_SCAN_NAME_RE = re.compile(r"secret-scan|gitleaks", re.IGNORECASE)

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


def _rewrite_forgejo_create_contract(args: dict) -> dict | None:
    """On Forgejo, keep `Repo: owner/repo` in body and store `local-only` in Hermes's GitHub-only completion_contract."""
    try:
        from . import factory_platform as fp
        from . import project_contract as pc
    except ImportError:
        import factory_platform as fp  # type: ignore
        import project_contract as pc  # type: ignore
    if not fp.is_forgejo_runtime():
        return None
    cc = args.get("completion_contract")
    if cc is None or not str(cc).strip() or str(cc).strip().lower() == "local-only":
        return None
    repo = pc.normalize_repo_ref(args.get("repo")) or pc.normalize_repo_ref(cc)
    body = str(args.get("body") or "")
    if repo and not _REPO_LINE_RE.search(body):
        body = f"Repo: {repo}\n{body}" if body else f"Repo: {repo}"
    return {"action": "modify", "args": {**args, "body": body, "completion_contract": "local-only"}}


def _secret_scan_confirmed_green(ci_res: dict) -> bool:
    for key in ("checks", "jobs"):
        for item in ci_res.get(key) or ():
            if not isinstance(item, dict):
                continue
            names = [str(item.get(k) or "") for k in ("name", "workflow", "step")]
            state = str(item.get("conclusion") or item.get("state") or "").lower()
            if state == "success" and any(_SECRET_SCAN_NAME_RE.search(n) for n in names):
                return True
            for wf in item.get("workflows") or ():
                if not isinstance(wf, dict):
                    continue
                for step in wf.get("steps") or ():
                    if not isinstance(step, dict):
                        continue
                    step_name = str(step.get("name") or "")
                    step_state = str(step.get("state") or "").lower()
                    if step_state == "success" and _SECRET_SCAN_NAME_RE.search(step_name):
                        return True
    return False


def _extract_matching_pr(texts, repo: str, pr_url_re: re.Pattern) -> tuple[str, int] | None:
    target = repo.lower()
    for text in texts:
        if not isinstance(text, str) or not text:
            continue
        for match in pr_url_re.finditer(text):
            if match.group(1).lower() == target:
                return repo, int(match.group(2))
    return None


def _check_forgejo_pr_acceptance(args: dict, *, profile: str, task_key: str | None) -> dict | None:
    """Deterministic Forgejo/Woodpecker PR acceptance gate for worker `kanban_complete` calls."""
    try:
        from . import factory_platform as fp
        from . import gates_and_blockers as gb
        from . import instruction_guard
        from . import project_contract as pc
    except ImportError:
        import factory_platform as fp  # type: ignore
        import gates_and_blockers as gb  # type: ignore
        import instruction_guard  # type: ignore
        import project_contract as pc  # type: ignore
    if not fp.is_forgejo_runtime() or profile not in WORKER_PROFILES:
        return None
    db_path = os.environ.get("HERMES_KANBAN_DB", "").strip()
    tid = str(args.get("task_id") or "").strip() or instruction_guard._effective_task_id(task_key, os.environ)
    if not db_path or not tid:
        return None
    db_file = Path(db_path)
    if not db_file.is_file() or db_file.parent.name == "factory":
        return None

    comment_bodies: list[str] = []
    run_texts: list[str] = []
    try:
        conn = sqlite3.connect(f"{db_file.resolve().as_uri()}?mode=ro", uri=True, timeout=2.0)
        try:
            conn.row_factory = sqlite3.Row
            task_row = conn.execute(
                "SELECT id, body, workflow_template_id, completion_contract, status, assignee FROM tasks WHERE id = ?",
                (tid,),
            ).fetchone()
            if task_row is None:
                return None
            try:
                for row in conn.execute(
                    "SELECT body FROM task_comments WHERE task_id = ? ORDER BY created_at DESC, id DESC LIMIT 100",
                    (tid,),
                ).fetchall():
                    if row["body"]:
                        comment_bodies.append(str(row["body"]))
            except sqlite3.Error:
                pass
            try:
                for row in conn.execute(
                    "SELECT summary, metadata FROM task_runs WHERE task_id = ? ORDER BY id DESC LIMIT 30",
                    (tid,),
                ).fetchall():
                    if row["summary"]:
                        run_texts.append(str(row["summary"]))
                    if row["metadata"]:
                        run_texts.append(str(row["metadata"]))
            except sqlite3.Error:
                pass
        finally:
            conn.close()
    except sqlite3.Error:
        return None

    repo = pc.normalize_repo_ref(task_row["completion_contract"])
    if not repo:
        m_repo = _REPO_LINE_RE.search(str(task_row["body"] or ""))
        if m_repo:
            repo = pc.normalize_repo_ref(m_repo.group(1))
    if not repo:
        return None

    meta = args.get("metadata") if isinstance(args.get("metadata"), dict) else {}
    candidate_texts = [
        meta.get("published_pr"),
        args.get("summary"),
        args.get("result"),
        task_row["body"],
        *comment_bodies,
        *run_texts,
    ]
    found_pr = _extract_matching_pr(candidate_texts, repo, fp.PR_URL_RE)
    if found_pr is None:
        return {
            "action": "block",
            "message": (
                f"riseon-governance (Forgejo PR acceptance): nenhum PR publicado encontrado para {repo}. "
                "Publique o PR no Forgejo e informe a URL em summary ou metadata.published_pr antes de concluir."
            ),
        }
    pr_repo, pr_number = found_pr
    try:
        pr = fp.pr_info(pr_repo, pr_number)
    except Exception as exc:
        return {
            "action": "block",
            "message": (
                f"riseon-governance (pr acceptance infra): falha ao consultar PR #{pr_number} de {pr_repo} "
                f"no Forgejo ({redact(str(exc))[:160]}). Use kanban_block para preservar o cartão e o workspace."
            ),
        }
    if bool(pr.get("merged")):
        return None
    if str(pr.get("state") or "").lower() != "open":
        return {
            "action": "block",
            "message": f"riseon-governance (Forgejo PR acceptance): PR #{pr_number} ({pr_repo}) está fechado sem merge.",
        }
    head_sha = str(pr.get("head_sha") or "").strip()
    if not _HEX_SHA_RE.fullmatch(head_sha):
        return {
            "action": "block",
            "message": (
                f"riseon-governance (pr acceptance infra): head SHA ausente ou inválido no PR #{pr_number} "
                f"de {pr_repo}. Use kanban_block para preservar o cartão e o workspace."
            ),
        }
    try:
        ci = fp.ci_status(pr_repo, head_sha, include_logs=True)
    except Exception as exc:
        return {
            "action": "block",
            "message": (
                f"riseon-governance (pr acceptance infra): falha ao consultar CI do head SHA {head_sha[:12]} "
                f"do PR #{pr_number} ({pr_repo}): {redact(str(exc))[:160]}. "
                "Use kanban_block para preservar o cartão e o workspace."
            ),
        }
    if gb._has_secret_scan_failure(ci):
        return {
            "action": "block",
            "message": (
                f"riseon-governance (Forgejo PR acceptance): secret-scan/gitleaks falhou ou não pôde ser "
                f"comprovado no head SHA {head_sha[:12]} do PR #{pr_number} ({pr_repo}). "
                "Nunca concluir com falha de secret-scan."
            ),
        }
    template_id = str(task_row["workflow_template_id"] or "").strip().lower()
    is_baseline_track = template_id in gb._BASELINE_RED_TEMPLATES
    if is_baseline_track:
        if ci.get("pending") and not _secret_scan_confirmed_green(ci):
            pending_list = ", ".join(str(x) for x in ci.get("pending") or () if x)
            return {
                "action": "block",
                "message": (
                    f"riseon-governance (Forgejo PR acceptance): checks ainda pendentes no head SHA "
                    f"{head_sha[:12]} do PR #{pr_number} ({pr_repo}) (secret-scan ainda não concluído): "
                    f"{pending_list}."
                ),
            }
        if not (ci.get("checks") or []):
            if ci.get("woodpecker_active") is False:
                return {
                    "action": "block",
                    "message": (
                        f"riseon-governance (Forgejo PR acceptance): repositório {pr_repo} não está ativado "
                        f"no Woodpecker CI (ci_repo_not_activated); nenhum check reportado em {head_sha[:12]}."
                    ),
                }
            return {
                "action": "block",
                "message": (
                    f"riseon-governance (Forgejo PR acceptance): nenhum check de CI reportado para o head SHA "
                    f"{head_sha[:12]} do PR #{pr_number} ({pr_repo})."
                ),
            }
        return None
    if ci.get("all_green"):
        return None
    if ci.get("pending"):
        pending_list = ", ".join(str(x) for x in ci.get("pending") or () if x)
        return {
            "action": "block",
            "message": (
                f"riseon-governance (Forgejo PR acceptance): checks pendentes no head SHA {head_sha[:12]} "
                f"do PR #{pr_number} ({pr_repo}): {pending_list}."
            ),
        }
    if ci.get("failing"):
        failing_list = ", ".join(str(x) for x in ci.get("failing") or () if x)
        return {
            "action": "block",
            "message": (
                f"riseon-governance (Forgejo PR acceptance): checks falhando no head SHA {head_sha[:12]} "
                f"do PR #{pr_number} ({pr_repo}): {failing_list}."
            ),
        }
    if ci.get("woodpecker_active") is False:
        return {
            "action": "block",
            "message": (
                f"riseon-governance (Forgejo PR acceptance): repositório {pr_repo} não está ativado "
                f"no Woodpecker CI (ci_repo_not_activated); nenhum check reportado em {head_sha[:12]}."
            ),
        }
    return {
        "action": "block",
        "message": (
            f"riseon-governance (Forgejo PR acceptance): evidência de CI verde ausente no head SHA "
            f"{head_sha[:12]} do PR #{pr_number} ({pr_repo})."
        ),
    }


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
        rewrite = _rewrite_forgejo_create_contract(args)
        if rewrite:
            return rewrite
    if tool_name == "kanban_complete":
        directive = _check_forgejo_pr_acceptance(args, profile=acting, task_key=task_key)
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
