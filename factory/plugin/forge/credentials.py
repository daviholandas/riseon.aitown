"""Per-role forge identities: which token the acting factory profile uses (least privilege).

Every factory profile acts on the forge with its OWN identity so that separation of duties holds at the
credential level, not only in prompts:

* ``architect-lead``: read, issues/labels, CI status (never writes code, never merges).
* ``engineer``: pushes non-protected branches and opens PRs (no merge, no admin, no approvals counted).
* ``reviewer``: read plus review comments (no code write).

The role is the Hermes profile name of the process the plugin runs in. Resolution order for the profile:
``hermes_cli.profiles.current_profile_name()`` (override-aware, multiplex-safe), then the launcher pins
``HERMES_PROFILE_NAME`` / ``HERMES_PROFILE``, then the basename of ``HERMES_HOME``. Anything that is not a
worker profile (``default``, ``custom``, unknown) acts as ``architect-lead``, the read-mostly identity.

The legacy single ``AITOWN_FORGEJO_TOKEN`` remains a backward-compatible fallback and logs a deprecation
warning once per process: it cannot separate duties.

NOTE: ``factory/sandbox/__init__.py`` carries a deliberate copy of the role tables (it is a standalone
Hermes plugin that cannot import this package); ``tests/test_role_credentials.py`` asserts they match.
"""
from __future__ import annotations

import logging
import os
from pathlib import Path
from typing import Mapping

LOG = logging.getLogger(__name__)

LEAD = "architect-lead"
ENGINEER = "engineer"
REVIEWER = "reviewer"
ROLES = (LEAD, ENGINEER, REVIEWER)

FORGEJO_ROLE_TOKEN_ENV: dict[str, str] = {
    LEAD: "AITOWN_FORGEJO_LEAD_TOKEN",
    ENGINEER: "AITOWN_FORGEJO_ENGINEER_TOKEN",
    REVIEWER: "AITOWN_FORGEJO_REVIEWER_TOKEN",
}
GITHUB_ROLE_TOKEN_ENV: dict[str, str] = {
    LEAD: "AITOWN_GITHUB_LEAD_TOKEN",
    ENGINEER: "AITOWN_GITHUB_ENGINEER_TOKEN",
    REVIEWER: "AITOWN_GITHUB_REVIEWER_TOKEN",
}
LEGACY_FORGEJO_TOKEN_ENV = "AITOWN_FORGEJO_TOKEN"

_WARNED: set[str] = set()


def _warn_once(key: str, message: str) -> None:
    if key in _WARNED:
        return
    _WARNED.add(key)
    LOG.warning(message)


def current_role(env: Mapping[str, str] | None = None) -> str:
    """Return the acting factory role (``architect-lead`` | ``engineer`` | ``reviewer``)."""
    source = os.environ if env is None else env
    name = ""
    if env is None:
        try:
            from hermes_cli.profiles import current_profile_name  # type: ignore

            name = str(current_profile_name() or "").strip().lower()
        except Exception:
            name = ""
    if name not in ROLES:
        for var in ("HERMES_PROFILE_NAME", "HERMES_PROFILE"):
            cand = str(source.get(var) or "").strip().lower()
            if cand in ROLES:
                return cand
        home = str(source.get("HERMES_HOME") or "").strip()
        if home and Path(home).name.lower() in ROLES:
            return Path(home).name.lower()
        return LEAD
    return name


def resolve_forgejo_token(role: str | None = None, env: Mapping[str, str] | None = None) -> tuple[str, str]:
    """Return ``(token, source_env_var)`` for the acting role, or ``("", "")``.

    Falls back to the legacy shared ``AITOWN_FORGEJO_TOKEN`` with a deprecation warning.
    """
    source = os.environ if env is None else env
    acting = role if role in ROLES else current_role(env)
    var = FORGEJO_ROLE_TOKEN_ENV[acting]
    tok = str(source.get(var) or "").strip()
    if tok:
        return tok, var
    legacy = str(source.get(LEGACY_FORGEJO_TOKEN_ENV) or "").strip()
    if legacy:
        _warn_once(
            f"forgejo-legacy:{acting}",
            f"{LEGACY_FORGEJO_TOKEN_ENV} is deprecated and cannot separate duties: set {var} "
            f"(per-role Forgejo token) for the {acting} profile",
        )
        return legacy, LEGACY_FORGEJO_TOKEN_ENV
    return "", ""


def resolve_github_role_token(role: str | None = None, env: Mapping[str, str] | None = None) -> tuple[str, str]:
    """Return ``(token, source_env_var)`` from the per-role GitHub variable only (no legacy chain)."""
    source = os.environ if env is None else env
    acting = role if role in ROLES else current_role(env)
    var = GITHUB_ROLE_TOKEN_ENV[acting]
    tok = str(source.get(var) or "").strip()
    return (tok, var) if tok else ("", "")
