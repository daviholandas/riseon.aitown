"""Base Forge adapter protocol and shared HTTP helpers."""
from __future__ import annotations

import json
import re
import urllib.error
import urllib.request
from typing import Any, Iterable, Protocol, runtime_checkable

REPO_RE = re.compile(r"^[A-Za-z0-9_-][A-Za-z0-9_.-]*/[A-Za-z0-9_-][A-Za-z0-9._-]*$")
REF_RE = re.compile(r"^[A-Za-z0-9._/-]{1,200}$")
PR_URL_RE = re.compile(
    r"https?://[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?(?::[0-9]{1,5})?/"
    r"([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pulls?/([1-9][0-9]*)"
)


def valid_repo(repo: str) -> bool:
    return bool(repo and ".." not in repo and REPO_RE.match(repo))


def valid_ref(ref: str) -> bool:
    return bool(ref and ".." not in ref and REF_RE.match(ref))


def parse_pr_url(text: str | None) -> tuple[str, str, str] | None:
    """Extract `(url, owner/repo, pr_number)` from a GitHub or Forgejo PR URL."""
    if not text:
        return None
    m = PR_URL_RE.search(str(text))
    if not m:
        return None
    repo, pr_num = m.group(1), m.group(2)
    if not valid_repo(repo):
        return None
    return m.group(0).rstrip(".,;:)"), repo, pr_num


def extract_valid_repos(rows: Iterable[Any] | None) -> list[str]:
    """Extract deduplicated, validated `owner/repo` strings preserving API order."""
    if not isinstance(rows, Iterable) or isinstance(rows, (str, bytes, dict)):
        return []
    out: list[str] = []
    seen: set[str] = set()
    for item in rows:
        if not isinstance(item, dict):
            continue
        name = str(item.get("full_name") or "").strip()
        if not valid_repo(name):
            continue
        key = name.lower()
        if key in seen:
            continue
        seen.add(key)
        out.append(name)
    return out


class ForgeError(RuntimeError):
    """Raised when a Forge or CI API request fails or configuration is missing."""


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def http_json(method: str, url: str, headers: dict[str, str] | None = None, payload: dict | None = None, timeout: int = 20, *, follow_redirects: bool = True):
    data = json.dumps(payload).encode("utf-8") if payload is not None else None
    req_headers = {"Accept": "application/json", "User-Agent": "aitown-governance"}
    if headers:
        req_headers.update(headers)
    if data is not None:
        req_headers.setdefault("Content-Type", "application/json")
    req = urllib.request.Request(url, data=data, method=method, headers=req_headers)
    open_request = urllib.request.urlopen if follow_redirects else urllib.request.build_opener(_NoRedirect()).open
    try:
        with open_request(req, timeout=timeout) as resp:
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

    def list_repos(self, *, limit: int = 50, token: str | None = None) -> list[str]: ...
