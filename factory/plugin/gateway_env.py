"""Pure-stdlib credential-gateway placeholder sync for multiplexed Hermes profiles.

Under Hermes v1.0+ ``gateway.multiplex_profiles=true``, routed turns and managed
workers scrub container-level LLM and Firecrawl environment variables and read
only from ``<profile>/.env`` (plus managed scope). This module mirrors strictly
validated non-secret gateway placeholders and internal Docker URLs from the
runtime environment into each profile's ``.env`` so every profile resolves its
configured primary, fallback, and Firecrawl routes through ``credential-gateway``.

Keep allowlisted keys aligned with ``internal/secrets/gateway.go::gatewayBindings``
for LLM and Firecrawl routes. Platform credentials such as ``TELEGRAM_BOT_TOKEN``
and ``AITOWN_WOODPECKER_TOKEN`` are intentionally excluded.
"""
from __future__ import annotations

import os
import re
import tempfile
from collections.abc import Mapping, Sequence
from pathlib import Path

GATEWAY_PLACEHOLDER = "aitown-credential-gateway"
GATEWAY_URL_PREFIX = "http://aitown-credential-gateway:8080/"
FIRECRAWL_GATEWAY_URL = "http://aitown-firecrawl:8080"

GATEWAY_KEY_VARS: tuple[str, ...] = (
    "ANTHROPIC_API_KEY",
    "OPENAI_API_KEY",
    "KILOCODE_API_KEY",
    "MINIMAX_API_KEY",
    "ZAI_API_KEY",
    "GLM_API_KEY",
    "GOOGLE_API_KEY",
    "GEMINI_API_KEY",
    "FIRECRAWL_API_KEY",
)

GATEWAY_URL_VARS: tuple[str, ...] = (
    "ANTHROPIC_BASE_URL",
    "OPENAI_BASE_URL",
    "KILOCODE_BASE_URL",
    "MINIMAX_BASE_URL",
    "GLM_BASE_URL",
    "GEMINI_BASE_URL",
    "FIRECRAWL_API_URL",
)

GATEWAY_ALL_VARS: tuple[str, ...] = GATEWAY_KEY_VARS + GATEWAY_URL_VARS

DEFAULT_PROFILES: tuple[str, ...] = (
    "default",
    "architect-lead",
    "engineer",
    "reviewer",
)

GATEWAY_PROVIDER_ENV_MAP: dict[str, tuple[str, ...]] = {
    "anthropic": ("ANTHROPIC_API_KEY",),
    "openai": ("OPENAI_API_KEY",),
    "kilocode": ("KILOCODE_API_KEY",),
    "minimax": ("MINIMAX_API_KEY",),
    "zai": ("GLM_API_KEY", "ZAI_API_KEY"),
    "google": ("GOOGLE_API_KEY", "GEMINI_API_KEY"),
}

_ENV_KEY_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")
_KEY_VAR_SET = frozenset(GATEWAY_KEY_VARS)
_URL_VAR_SET = frozenset(GATEWAY_URL_VARS)


def is_gateway_placeholder_value(key: str, value: str) -> bool:
    """Return True only when *key*/*value* is an exact allowlisted gateway placeholder or internal URL."""
    if not isinstance(key, str) or not isinstance(value, str) or not value:
        return False
    if any(ch.isspace() for ch in value):
        return False
    if key in _KEY_VAR_SET:
        return value == GATEWAY_PLACEHOLDER
    if key == "FIRECRAWL_API_URL":
        return value == FIRECRAWL_GATEWAY_URL
    if key in _URL_VAR_SET:
        return value.startswith(GATEWAY_URL_PREFIX) and len(value) > len(GATEWAY_URL_PREFIX)
    return False


def extract_gateway_env(environ: Mapping[str, str] | None = None) -> dict[str, str]:
    """Return allowlisted LLM/Firecrawl gateway placeholders and internal URLs from *environ*."""
    env = os.environ if environ is None else environ
    out: dict[str, str] = {}
    for key in GATEWAY_ALL_VARS:
        val = env.get(key)
        if isinstance(val, str) and is_gateway_placeholder_value(key, val):
            out[key] = val
    return out


def is_gateway_runtime(environ: Mapping[str, str] | None = None) -> bool:
    """Return True when running inside the credential-gateway-backed Hermes runtime container."""
    env = os.environ if environ is None else environ
    if extract_gateway_env(env):
        return True
    if env.get("AITOWN_SKIP_FACTORY_BOOTSTRAP") != "1":
        return False
    wp_url = str(env.get("AITOWN_WOODPECKER_URL") or "")
    tg_url = str(env.get("AITOWN_TELEGRAM_BOT_API_URL") or "")
    return wp_url.startswith(GATEWAY_URL_PREFIX) or tg_url.startswith(GATEWAY_URL_PREFIX)


def _profile_dir(hermes_root: Path, name: str) -> Path:
    return hermes_root if name == "default" else hermes_root / "profiles" / name


def _parse_dotenv_lines(path: Path) -> dict[str, str]:
    parsed: dict[str, str] = {}
    if not path.is_file():
        return parsed
    for line in path.read_text(encoding="utf-8", errors="replace").splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#") or "=" not in stripped:
            continue
        raw_k, raw_v = stripped.split("=", 1)
        key = raw_k.strip()
        if key.startswith("export "):
            key = key[7:].strip()
        val = raw_v.strip()
        if len(val) >= 2 and val[0] == val[-1] and val[0] in {"'", '"'}:
            val = val[1:-1]
        if _ENV_KEY_RE.fullmatch(key) and val:
            parsed[key] = val
    return parsed


def _line_env_key(line: str) -> str | None:
    stripped = line.strip()
    if not stripped or stripped.startswith("#") or "=" not in stripped:
        return None
    raw_k = stripped.split("=", 1)[0].strip()
    if raw_k.startswith("export "):
        raw_k = raw_k[7:].strip()
    return raw_k if _ENV_KEY_RE.fullmatch(raw_k) else None


def _rewrite_dotenv(env_path: Path, updates: Mapping[str, str], removals: set[str]) -> None:
    """Atomically rewrite *env_path* with mode 0600, preserving comments and untouched lines."""
    prior = env_path.read_text(encoding="utf-8", errors="replace") if env_path.is_file() else "# Per-profile secrets\n"
    out_lines: list[str] = []
    written: set[str] = set()
    for line in prior.splitlines():
        key = _line_env_key(line)
        if key in removals:
            continue
        if key is not None and key in updates:
            if key not in written:
                out_lines.append(f"{key}={updates[key]}")
                written.add(key)
            continue
        out_lines.append(line)
    for key in sorted(updates):
        if key not in written:
            out_lines.append(f"{key}={updates[key]}")
            written.add(key)
    payload = "\n".join(out_lines) + "\n"

    fd, tmp_name = tempfile.mkstemp(prefix=".env.tmp.", dir=str(env_path.parent))
    tmp_path = Path(tmp_name)
    try:
        try:
            os.fchmod(fd, 0o600)
        except OSError:
            os.chmod(tmp_path, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(payload)
            fh.flush()
        os.chmod(tmp_path, 0o600)
        os.replace(tmp_path, env_path)
    except Exception:
        try:
            tmp_path.unlink(missing_ok=True)
        except OSError:
            pass
        raise


def sync_gateway_env_to_profiles(
    hermes_root: Path,
    *,
    environ: Mapping[str, str] | None = None,
    profiles: Sequence[str] = DEFAULT_PROFILES,
    prune: bool | None = None,
) -> list[str]:
    """Mirror validated LLM/Firecrawl gateway placeholders into existing profile ``.env`` files."""
    env = os.environ if environ is None else environ
    desired = extract_gateway_env(env)
    do_prune = is_gateway_runtime(env) if prune is None else bool(prune)
    if not desired and not do_prune:
        return []

    changes: list[str] = []
    for name in profiles:
        pdir = _profile_dir(hermes_root, name)
        if not pdir.is_dir():
            continue
        env_path = pdir / ".env"
        existing = _parse_dotenv_lines(env_path)
        to_set = {k: desired[k] for k in sorted(desired) if existing.get(k) != desired[k]}
        to_remove = {
            k
            for k in GATEWAY_ALL_VARS
            if do_prune and k in existing and k not in desired and is_gateway_placeholder_value(k, existing[k])
        }
        if not to_set and not to_remove:
            continue
        _rewrite_dotenv(env_path, to_set, to_remove)
        parts: list[str] = []
        if to_set:
            parts.append(f"set {', '.join(sorted(to_set))}")
        if to_remove:
            parts.append(f"removed stale {', '.join(sorted(to_remove))}")
        changes.append(f"{name}: synced gateway env ({'; '.join(parts)})")

    if changes:
        try:
            from agent.secret_scope import invalidate_env_file_cache

            invalidate_env_file_cache()
        except Exception:
            pass
    return changes


def gateway_env_drift(
    hermes_root: Path,
    *,
    environ: Mapping[str, str] | None = None,
    profiles: Sequence[str] = DEFAULT_PROFILES,
) -> list[str]:
    """Report missing, mismatched, or stale gateway placeholders in profile ``.env`` files."""
    env = os.environ if environ is None else environ
    if not is_gateway_runtime(env):
        return []
    desired = extract_gateway_env(env)
    drift: list[str] = []
    for name in profiles:
        pdir = _profile_dir(hermes_root, name)
        if not pdir.is_dir():
            continue
        existing = _parse_dotenv_lines(pdir / ".env")
        missing_or_mismatch = [k for k in sorted(desired) if existing.get(k) != desired[k]]
        stale = [
            k
            for k in GATEWAY_ALL_VARS
            if k in existing and k not in desired and is_gateway_placeholder_value(k, existing[k])
        ]
        if missing_or_mismatch:
            drift.append(f"{name}: gateway env missing/mismatched key(s): {', '.join(missing_or_mismatch)}")
        if stale:
            drift.append(f"{name}: gateway env has stale key(s): {', '.join(stale)}")
    return drift
