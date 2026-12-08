"""Base Forge adapter protocol and shared HTTP helpers."""
from __future__ import annotations

import json
import re
import urllib.error
import urllib.request
from typing import Protocol, runtime_checkable

REPO_RE = re.compile(r"^[A-Za-z0-9_-][A-Za-z0-9_.-]*/[A-Za-z0-9_-][A-Za-z0-9._-]*$")
REF_RE = re.compile(r"^[A-Za-z0-9._/-]{1,200}$")


def valid_repo(repo: str) -> bool:
    return bool(repo and ".." not in repo and REPO_RE.match(repo))


def valid_ref(ref: str) -> bool:
    return bool(ref and ".." not in ref and REF_RE.match(ref))


class ForgeError(RuntimeError):
    """Raised when a Forge or CI API request fails or configuration is missing."""


def http_json(method: str, url: str, headers: dict[str, str] | None = None, payload: dict | None = None, timeout: int = 20):
    data = json.dumps(payload).encode("utf-8") if payload is not None else None
    req_headers = {"Accept": "application/json", "User-Agent": "aitown-governance"}
    if headers:
        req_headers.update(headers)
    if data is not None:
        req_headers.setdefault("Content-Type", "application/json")
    req = urllib.request.Request(url, data=data, method=method, headers=req_headers)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read()
            return resp.status, json.loads(raw) if raw else None
    except urllib.error.HTTPError as exc:
        raw = exc.read()
        try:
            return exc.code, json.loads(raw)
        except ValueError:
            return exc.code, {"message": raw[:200].decode(errors="replace")}
    except urllib.error.URLError as exc:
        raise ForgeError(f"unreachable: {exc.reason}") from exc


@runtime_checkable
class ForgeClient(Protocol):
    """Pluggable Git Forge & CI read-only client contract."""

    provider_name: str

    def is_available(self) -> bool: ...

    def auth_mode(self) -> str: ...

    def pr_files(self, repo: str, pr: int, *, token: str | None = None) -> list[dict]: ...

    def ci_status(self, repo: str, ref: str, *, token: str | None = None) -> dict: ...

    def list_open_prs(self, repo: str, *, author_filter=..., limit: int = 30, token: str | None = None) -> list[dict]: ...
