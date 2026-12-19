"""Redaction for everything the runner writes outside the container (comments, commits, PRs, logs)."""
from __future__ import annotations

import re
from collections.abc import Iterable

# Mirrors factory/plugin/guards.SECRET_PATTERNS (the runner image ships without the Hermes plugin) plus the forms
# that show up in git/HTTP output: Authorization headers and URL userinfo.
SECRET_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("github_token", re.compile(r"\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,})\b")),
    ("aws_access_key", re.compile(r"\b(?:AKIA|ASIA)[0-9A-Z]{16}\b")),
    ("private_key", re.compile(r"-----BEGIN (?:[A-Z]+ )?PRIVATE KEY-----")),
    ("age_secret_key", re.compile(r"\bAGE-SECRET-KEY-1[0-9A-Z]{50,}\b")),
    ("slack_token", re.compile(r"\bxox[abposr]-[A-Za-z0-9-]{10,}\b")),
    ("anthropic_key", re.compile(r"\bsk-ant-[A-Za-z0-9_-]{32,}\b")),
    ("openai_key", re.compile(r"\bsk-(?:proj-|svcacct-)?[A-Za-z0-9_-]{32,}\b")),
    ("google_api_key", re.compile(r"\bAIza[0-9A-Za-z_-]{35}\b")),
    ("telegram_bot_token", re.compile(r"\b\d{8,10}:AA[A-Za-z0-9_-]{32,}\b")),
    ("jwt", re.compile(r"\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b")),
    (
        "authorization_header",
        re.compile(r"(?i)\bauthorization\s*[:=]\s*(?:bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{8,}"),
    ),
    ("url_userinfo", re.compile(r"(?i)\b(https?://)[^\s/@:]+:[^\s/@]+@")),
    (
        "credential_assignment",
        re.compile(
            r"(?i)\b(?:api[_-]?key|secret|token|passw(?:or)?d|client[_-]?secret)\b[\"']?\s*[:=]\s*[\"']?"
            r"(?=[A-Za-z0-9_\-/+]*\d)(?=[A-Za-z0-9_\-/+]*[A-Za-z])[A-Za-z0-9_\-/+]{20,}"
        ),
    ),
)
_CONTROL = re.compile(r"[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]")
_MIN_EXACT = 6


def _exact(values: Iterable[str]) -> list[str]:
    # Longest first so a secret that contains another one is replaced whole.
    return sorted({v for v in values if v and len(v) >= _MIN_EXACT}, key=len, reverse=True)


def redact(text: str, secrets: Iterable[str] = ()) -> str:
    """Replace known secret shapes and the exact runtime secret values; strip control characters."""
    text = _CONTROL.sub("", text)
    for value in _exact(secrets):
        text = text.replace(value, "[REDACTED:runtime_secret]")
    for name, pattern in SECRET_PATTERNS:
        if name == "url_userinfo":
            text = pattern.sub(r"\1[REDACTED:url_userinfo]@", text)
        else:
            text = pattern.sub(f"[REDACTED:{name}]", text)
    return text


def find_secrets(text: str, secrets: Iterable[str] = ()) -> list[str]:
    """Names of the secret shapes (or `runtime_secret`) present in `text`."""
    found = {name for name, pattern in SECRET_PATTERNS if pattern.search(text)}
    if any(v in text for v in _exact(secrets)):
        found.add("runtime_secret")
    return sorted(found)


def truncate(text: str, limit: int) -> str:
    if len(text) <= limit:
        return text
    return text[: max(limit - 15, 0)] + "\n…[truncated]"


def scrub_value(value, secrets: Iterable[str] = ()):
    """Recursively redact every string in a JSON-like value."""
    secrets = tuple(secrets)
    if isinstance(value, str):
        return redact(value, secrets)
    if isinstance(value, dict):
        return {redact(str(k), secrets): scrub_value(v, secrets) for k, v in value.items()}
    if isinstance(value, (list, tuple)):
        return [scrub_value(v, secrets) for v in value]
    return value
