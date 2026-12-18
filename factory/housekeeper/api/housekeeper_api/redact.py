"""Local redaction and untrusted-text sanitising for everything the API stores, returns or queues as an intent.

Deliberately self-contained (no import from factory/plugin): the API is a separate service with its own image.
"""
from __future__ import annotations

import re
from typing import Any

REDACTED = "[REDACTED]"

# Control characters other than \n and \t, C1 controls, zero-width and bidi override characters.
_STRIP = re.compile("[\x00-\x08\x0b-\x1f\x7f-\x9f\u200b-\u200f\u2028\u2029\u202a-\u202e\u2060-\u2069\ufeff]")

_PEM = re.compile(r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|\Z)", re.S)
_BEARER = re.compile(r"(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=\-]{6,}")
_URL_USERINFO = re.compile(r"(?i)(\b[a-z][a-z0-9+.\-]*://)[^\s/@:]+:[^\s/@]+@")
_ASSIGNMENT = re.compile(
    r"(?i)\b([A-Za-z0-9_.\-]*(?:token|secret|passw(?:or)?d|passwd|api[_\-]?key|private[_\-]?key|credential|authorization)"
    r"[A-Za-z0-9_.\-]*)(\s*[:=]\s*)(?:\"[^\"\n]*\"|'[^'\n]*'|[^\s,;\"']+)"
)
_PREFIXED = re.compile(
    r"\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_\-]{16,}|sk-[A-Za-z0-9_\-]{16,}"
    r"|xox[abprs]-[A-Za-z0-9\-]{10,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_\-]{30,}|AGE-SECRET-KEY-[A-Z0-9]{20,}"
    r"|\d{6,}:[A-Za-z0-9_\-]{30,}|eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,})"
)
_LONG_TOKEN = re.compile(r"(?<![A-Za-z0-9_\-])[A-Za-z0-9_\-]{40,}(?![A-Za-z0-9_\-])")
_HEX = re.compile(r"\A[0-9a-fA-F]+\Z")


def _key_like(match: re.Match[str]) -> str:
    value = match.group(0)
    if _HEX.match(value):  # git SHAs and sha256 digests are evidence, not secrets
        return value
    if re.search(r"[A-Za-z]", value) and re.search(r"\d", value):
        return REDACTED
    return value


def strip_control(text: str) -> str:
    """Drop control and invisible characters, normalise newlines."""
    return _STRIP.sub("", text.replace("\r\n", "\n").replace("\r", "\n"))


def redact_text(text: str) -> str:
    text = _PEM.sub(REDACTED, strip_control(text))
    text = _BEARER.sub(lambda m: f"{m.group(1)} {REDACTED}", text)
    text = _URL_USERINFO.sub(lambda m: f"{m.group(1)}{REDACTED}@", text)
    text = _ASSIGNMENT.sub(lambda m: f"{m.group(1)}{m.group(2)}{REDACTED}", text)
    text = _PREFIXED.sub(REDACTED, text)
    return _LONG_TOKEN.sub(_key_like, text)


def redact_obj(value: Any) -> Any:
    """Redact every string inside a JSON-like structure; dictionary keys are sanitised but not redacted."""
    if isinstance(value, str):
        return redact_text(value)
    if isinstance(value, list):
        return [redact_obj(v) for v in value]
    if isinstance(value, dict):
        return {strip_control(str(k)): redact_obj(v) for k, v in value.items()}
    return value
