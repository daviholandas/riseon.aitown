"""Deterministic, card-scoped write guard for agent instruction files (ADR-0014).

Replaces Hermes's unanswerable 300s interactive ``security.protected_instruction_files``
prompt on headless ``engineer`` Kanban workers with a fail-closed ``pre_tool_call`` guard
backed by read-only Kanban SQLite verification and out-of-domain Draft PR + independent
reviewer audit + Forgejo branch protection + human merge.
"""
from __future__ import annotations

import contextlib
import logging
import os
import posixpath
import re
import sqlite3
import unicodedata
from pathlib import Path
from typing import Any, Mapping

logger = logging.getLogger(__name__)

WORKER_PROFILES = frozenset({"engineer", "reviewer"})

# Control/instruction files that workers may NEVER modify, regardless of workflow template or marker.
UNCONDITIONAL_FORBIDDEN_BASENAMES = frozenset({"soul.md", "skill.md", "hermes.md", ".hermes.md"})
UNCONDITIONAL_FORBIDDEN_SUFFIXES = (".prompt.md",)
UNCONDITIONAL_FORBIDDEN_DIRS = frozenset({".hermes", "prompts", ".factory"})

# Product-repository instruction files: fail-closed by default; writable by `engineer` ONLY inside
# the card's own workspace AND when backed by verifiable server-persisted card authorization.
SCOPED_REPO_INSTRUCTION_BASENAMES = frozenset({"agents.md", "claude.md", "gemini.md", ".cursorrules"})
SCOPED_REPO_INSTRUCTION_DIRS = frozenset({".cursor", ".claude", ".agents"})

# `repo-onboarding` authorizes strictly AGENTS.md (not CLAUDE.md, .cursorrules, etc.).
ONBOARDING_ALLOWED_BASENAMES = frozenset({"agents.md"})

ALLOW_MARKER_RE = re.compile(r"\[allow-instruction-write=([A-Za-z0-9._/-]{1,64})\]", re.IGNORECASE)

# Hermes V4A patch header forms (tools/file_tools.py).
_V4A_SINGLE_HEADER_RE = re.compile(r"^\*\*\*\s*(?:Update|Add|Delete)\s+File:\s*(.+)$", re.MULTILINE)
_V4A_MOVE_HEADER_RE = re.compile(r"^\*\*\*\s*Move\s+File:\s*(.+?)\s*->\s*(.+)$", re.MULTILINE)

# Server-persisted authors trusted to authorize scoped repo-instruction edits (never comment text).
_TRUSTED_EXACT_AUTHORS = frozenset({
    "operator",
    "architect-lead",
    "factory-control-panel",
    "control-panel",
    "dashboard",
    "desktop",
    "default",
})
_TRUSTED_OPERATOR_PREFIXES = ("operator ", "operator:", "operator/")

# Fast pre-filter for terminal commands mentioning protected/scoped instruction files or directories.
_TERMINAL_PREFILTER_RE = re.compile(
    r"(?:"
    r"agent[sſ]\.md|claude\.md|gemini\.md|soul\.md|skill\.md|\.hermes\.md|hermes\.md"
    r"|\.cursorrules|\.prompt\.md"
    r"|(?<![A-Za-z0-9_-])\.(?:hermes|factory|cursor|claude|agents)(?:/|$|[\s'\"`()\[\]{},;=<>|:])"
    r"|(?<![A-Za-z0-9_-])prompts(?:/|$|[\s'\"`()\[\]{},;=<>|:])"
    r"|factory[/\\]profiles"
    r")",
    re.IGNORECASE,
)

# Harmless fd duplication and /dev/null redirections stripped before checking mutation intent.
_BENIGN_REDIR_RE = re.compile(r"(?:\d*>&\d+|\d*>>?\s*/dev/null(?=$|[\s;|&)]))")
_OUTPUT_REDIR_RE = re.compile(r"(?:>>?|>\||<>)")
_MUTATION_CMD_RE = re.compile(
    r"(?:"
    r"\btee\b"
    r"|\bsed\b[^\n;|&]*\s-(?:[a-zA-Z]*i|--in-place)\b"
    r"|\bperl\b[^\n;|&]*\s-(?:[a-zA-Z]*i[a-zA-Z]*)\b"
    r"|\b(?:cp|mv|rm|unlink|ln|truncate|touch|install|dd|patch)\b"
    r"|\bgit\s+(?:-[A-Za-z]\s+\S+\s+|--[\w-]+(?:=\S+)?\s+)*apply\b"
    r"|\bpython[0-9.]*\s+[^\n;|&]*-c\b"
    r"|\bnode\s+[^\n;|&]*-e\b"
    r"|\bruby\s+[^\n;|&]*-e\b"
    r"|\bawk\b[^\n;|&]*\s-i\b"
    r"|\b(?:ba|da|z|k)?sh\s+[^\n;|&]*-[a-z]*c\b"
    r")",
    re.IGNORECASE,
)
_TOKEN_SPLIT_RE = re.compile(r"[\s'\"`()\[\]{},;=<>|:]+")


def _name_key(name: str) -> str:
    """Fold Unicode names identically to APFS/case-insensitive guards (e.g. `AGENTſ.md` -> `agents.md`)."""
    return unicodedata.normalize("NFC", unicodedata.normalize("NFC", name).casefold())


def _sanitize_task_id(task_id: str) -> str:
    """Match `factory/sandbox/__init__.py:_sanitize_task_id`."""
    slug = re.sub(r"[^a-z0-9_-]+", "-", str(task_id or "task").lower()).strip("-_")[:64]
    if not slug or not slug[0].isalnum():
        slug = "t-" + (slug or "default")
    return slug[:64]


def _effective_task_id(task_key: str | None, env: Mapping[str, str]) -> str:
    """Prefer `HERMES_KANBAN_TASK` over hook `task_key` (Hermes may pass a session id or `'default'`)."""
    env_tid = str(env.get("HERMES_KANBAN_TASK") or "").strip()
    if env_tid:
        return env_tid
    return str(task_key or "").strip()


def _is_trusted_author(author: str | None) -> bool:
    """Trust only server-persisted SQLite author/creator values, never `[actor=...]` text in bodies."""
    who = str(author or "").strip().lower()
    if not who:
        return False
    return who in _TRUSTED_EXACT_AUTHORS or who.startswith(_TRUSTED_OPERATOR_PREFIXES)


def classify_instruction_path(raw_path: str) -> tuple[str | None, str | None]:
    """Return `(tier, canonical_target)` where tier is `'unconditional'`, `'scoped'`, or `None`."""
    if not isinstance(raw_path, str):
        return None, None
    cleaned = raw_path.strip()
    if not cleaned:
        return None, None
    slash = cleaned.replace("\\", "/")
    segments = [seg for seg in slash.split("/") if seg and seg != "."]
    if not segments:
        return None, None
    folded = [_name_key(seg) for seg in segments]
    base_key = folded[-1]
    dir_keys = folded[:-1]

    for i in range(len(folded) - 1):
        if folded[i] == "factory" and folded[i + 1] == "profiles":
            return "unconditional", "factory/profiles"
    for seg in dir_keys:
        if seg in UNCONDITIONAL_FORBIDDEN_DIRS:
            return "unconditional", seg
    if base_key in UNCONDITIONAL_FORBIDDEN_DIRS:
        return "unconditional", base_key
    if base_key in UNCONDITIONAL_FORBIDDEN_BASENAMES:
        return "unconditional", base_key
    if any(base_key.endswith(suffix) for suffix in UNCONDITIONAL_FORBIDDEN_SUFFIXES):
        return "unconditional", base_key

    for seg in dir_keys:
        if seg in SCOPED_REPO_INSTRUCTION_DIRS:
            return "scoped", seg
    if base_key in SCOPED_REPO_INSTRUCTION_DIRS:
        return "scoped", base_key
    if base_key in SCOPED_REPO_INSTRUCTION_BASENAMES:
        return "scoped", base_key
    return None, None


def _within_task_workspace(raw_path: str, task_id: str | None, env: Mapping[str, str]) -> bool:
    """Confine edits strictly inside this task's workspace; reject NUL, `~`, `..`, and foreign roots."""
    if not isinstance(raw_path, str):
        return False
    raw = raw_path.strip()
    if not raw or "\x00" in raw:
        return False
    slash = raw.replace("\\", "/")
    if slash.startswith("~"):
        return False
    if ".." in slash.split("/"):
        return False
    if not slash.startswith("/"):
        return True

    norm = posixpath.normpath(slash)
    roots: list[str] = []
    tid = str(task_id or "").strip()
    if tid:
        roots.append(f"/workspaces/{_sanitize_task_id(tid)}")
    ws_env = str(env.get("HERMES_KANBAN_WORKSPACE") or "").strip().replace("\\", "/")
    if ws_env.startswith("/"):
        ws_norm = posixpath.normpath(ws_env).rstrip("/")
        if ws_norm:
            roots.append(ws_norm)
    if not roots:
        return False
    return any(norm.startswith(root + "/") for root in roots)


def _expand_marker_tokens(text: str) -> set[str]:
    allowed: set[str] = set()
    for m in ALLOW_MARKER_RE.finditer(str(text or "")):
        tok = _name_key(m.group(1).strip().strip("/"))
        if tok == "repo-instructions":
            allowed.update(SCOPED_REPO_INSTRUCTION_BASENAMES)
            allowed.update(SCOPED_REPO_INSTRUCTION_DIRS)
        elif tok in SCOPED_REPO_INSTRUCTION_BASENAMES or tok in SCOPED_REPO_INSTRUCTION_DIRS:
            allowed.add(tok)
    return allowed


def load_authorized_targets(
    task_id: str | None,
    *,
    env: Mapping[str, str] | None = None,
    db_path: str | Path | None = None,
) -> frozenset[str]:
    """Read-only lookup of scoped repo-instruction targets authorized on this Kanban card."""
    env_source = os.environ if env is None else env
    tid = _effective_task_id(task_id, env_source)
    raw_db = str(db_path) if db_path is not None else str(env_source.get("HERMES_KANBAN_DB") or "").strip()
    if not tid or not raw_db:
        return frozenset()
    db = Path(raw_db)
    if not db.is_file():
        return frozenset()

    try:
        uri = f"{db.resolve().as_uri()}?mode=ro"
        with contextlib.closing(sqlite3.connect(uri, uri=True, timeout=2.0)) as conn:
            row = conn.execute(
                "SELECT id, body, assignee, created_by, workflow_template_id FROM tasks WHERE id = ?",
                (tid,),
            ).fetchone()
            if not row:
                return frozenset()
            _id, body, assignee, created_by, workflow_template_id = row
            if assignee is not None and str(assignee).strip() and str(assignee).strip().lower() != "engineer":
                return frozenset()

            allowed: set[str] = set()
            if _is_trusted_author(created_by):
                if str(workflow_template_id or "").strip().lower() == "repo-onboarding":
                    allowed.update(ONBOARDING_ALLOWED_BASENAMES)
                allowed.update(_expand_marker_tokens(str(body or "")))

            comment_rows = conn.execute(
                "SELECT author, body FROM task_comments WHERE task_id = ?",
                (tid,),
            ).fetchall()
            for author, cbody in comment_rows:
                if _is_trusted_author(author):
                    allowed.update(_expand_marker_tokens(str(cbody or "")))
            return frozenset(allowed)
    except (sqlite3.Error, OSError, ValueError) as exc:
        logger.warning("instruction_guard: failed reading kanban DB fail-closed (%s)", exc)
        return frozenset()


def _block_unconditional(target: str, profile: str) -> dict[str, str]:
    return {
        "action": "block",
        "message": (
            f"riseon-governance: bloqueado — escrita em arquivo de controle/instrução de agente ({target}) "
            f"é proibida para o perfil {profile}."
        ),
    }


def _block_outside_workspace(target: str) -> dict[str, str]:
    return {
        "action": "block",
        "message": (
            f"riseon-governance: bloqueado — escrita em arquivo de instrução ({target}) "
            "fora do workspace do cartão é proibida."
        ),
    }


def _block_unauthorized(target: str) -> dict[str, str]:
    return {
        "action": "block",
        "message": (
            f"riseon-governance: bloqueado — escrita em arquivo de instrução do repositório ({target}) "
            "exige autorização explícita no cartão (trilha repo-onboarding criada por operador/Lead/Control Panel "
            f"ou comentário de operador/Lead com [allow-instruction-write={target}]). "
            "Não contorne via terminal; se o cartão realmente exige editar este arquivo, "
            'chame kanban_block(kind="needs_input") solicitando autorização ao operador.'
        ),
    }


def _extract_patch_paths(args: dict[str, Any]) -> list[str]:
    paths: list[str] = []
    direct = args.get("path")
    if isinstance(direct, str) and direct.strip():
        paths.append(direct)
    patch_text = args.get("patch")
    if isinstance(patch_text, str) and patch_text:
        for m in _V4A_SINGLE_HEADER_RE.finditer(patch_text):
            paths.append(m.group(1).strip())
        for m in _V4A_MOVE_HEADER_RE.finditer(patch_text):
            paths.append(m.group(1).strip())
            paths.append(m.group(2).strip())
    return paths


def _check_paths(
    paths: list[str],
    *,
    profile: str,
    task_id: str,
    env: Mapping[str, str],
    db_path: str | Path | None,
) -> dict[str, str] | None:
    authorized: frozenset[str] | None = None
    for raw_path in paths:
        tier, target = classify_instruction_path(raw_path)
        if tier is None or target is None:
            continue
        if profile == "reviewer" or tier == "unconditional":
            return _block_unconditional(target, profile)
        if not _within_task_workspace(raw_path, task_id, env):
            return _block_outside_workspace(target)
        if authorized is None:
            authorized = load_authorized_targets(task_id, env=env, db_path=db_path)
        if target not in authorized:
            return _block_unauthorized(target)
    return None


def _terminal_has_mutation_intent(command: str) -> bool:
    cleaned = _BENIGN_REDIR_RE.sub(" ", command)
    return bool(_OUTPUT_REDIR_RE.search(cleaned) or _MUTATION_CMD_RE.search(cleaned))


def _extract_terminal_candidates(command: str) -> list[str]:
    return [tok for tok in _TOKEN_SPLIT_RE.split(command) if tok]


def check_instruction_file_write(
    tool_name: str,
    args: dict[str, Any] | None,
    *,
    profile: str,
    task_key: str | None = None,
    env: Mapping[str, str] | None = None,
    db_path: str | Path | None = None,
) -> dict[str, str] | None:
    """Return a block directive when a worker attempts an unauthorized instruction-file write."""
    if profile not in WORKER_PROFILES or tool_name not in {"write_file", "patch", "terminal"}:
        return None
    args = args or {}
    env_source = os.environ if env is None else env
    tid = _effective_task_id(task_key, env_source)

    if tool_name == "write_file":
        path = args.get("path")
        if not isinstance(path, str):
            return None
        return _check_paths([path], profile=profile, task_id=tid, env=env_source, db_path=db_path)

    if tool_name == "patch":
        return _check_paths(_extract_patch_paths(args), profile=profile, task_id=tid, env=env_source, db_path=db_path)

    command = str(args.get("command") or "")
    if not command or not _TERMINAL_PREFILTER_RE.search(command):
        return None
    if not _terminal_has_mutation_intent(command):
        return None
    return _check_paths(
        _extract_terminal_candidates(command),
        profile=profile,
        task_id=tid,
        env=env_source,
        db_path=db_path,
    )
