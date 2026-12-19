"""Forge REST client (GitHub): open a pull request and read its state with the branch-push + PR token.

This client has no merge call by design (ADR-0013 §1: the operator merges). With a machine account the token cannot
merge; in single-owner mode the token's account could, so the absence of a merge call here is what keeps the merge manual.
"""
from __future__ import annotations

import json
import re
import urllib.error
import urllib.request
from dataclasses import dataclass
from urllib.parse import quote, urlsplit

from .redact import redact, truncate

_SHA = re.compile(r"^[0-9a-f]{40}$")


class ForgeError(Exception):
    def __init__(self, status: int, message: str):
        super().__init__(f"forge HTTP {status}: {message}")
        self.status = status
        self.message = message


@dataclass(frozen=True)
class PullRequest:
    number: int
    url: str
    state: str  # open | merged | closed
    draft: bool
    merge_sha: str | None
    head_sha: str | None


def _to_pr(raw: dict) -> PullRequest:
    merged = bool(raw.get("merged") or raw.get("merged_at"))
    state = "merged" if merged else ("open" if raw.get("state") == "open" else "closed")
    merge_sha = raw.get("merge_commit_sha") if merged else None
    return PullRequest(
        number=int(raw["number"]),
        url=str(raw["html_url"]),
        state=state,
        draft=bool(raw.get("draft")),
        merge_sha=merge_sha if isinstance(merge_sha, str) and _SHA.match(merge_sha) else None,
        head_sha=(raw.get("head") or {}).get("sha"),
    )


class ForgeClient:
    def __init__(self, api_url: str, repo: str, token: str, *, timeout_s: float = 30.0):
        self.api_url = api_url.rstrip("/")
        self.repo = repo
        self._token = token
        self._timeout = timeout_s
        host = urlsplit(self.api_url).hostname or ""
        # The web host PR URLs point at: api.github.com -> github.com; other forges keep their own host.
        self.web_host = "github.com" if host == "api.github.com" else host

    def _request(self, method: str, path: str, body: dict | None = None):
        data = None if body is None else json.dumps(body).encode()
        request = urllib.request.Request(f"{self.api_url}/repos/{self.repo}{path}", data=data, method=method)
        request.add_header("Authorization", "Bearer " + self._token)
        request.add_header("Accept", "application/vnd.github+json")
        request.add_header("X-GitHub-Api-Version", "2022-11-28")
        if data is not None:
            request.add_header("Content-Type", "application/json")
        try:
            with urllib.request.urlopen(request, timeout=self._timeout) as resp:  # noqa: S310 - fixed forge URL
                return json.loads(resp.read() or b"null")
        except urllib.error.HTTPError as exc:
            text = exc.read().decode("utf-8", "replace")
            raise ForgeError(exc.code, redact(truncate(text, 400), (self._token,))) from None
        except (urllib.error.URLError, TimeoutError, ConnectionError, json.JSONDecodeError) as exc:
            raise ForgeError(0, type(exc).__name__) from None

    def pr_number(self, url: str) -> int | None:
        """The PR number when `url` is a pull request URL of this repository on this forge, else None."""
        match = re.fullmatch(rf"https://{re.escape(self.web_host)}/{re.escape(self.repo)}/pull/(\d+)", url.strip())
        return int(match.group(1)) if match else None

    def get_pr(self, number: int) -> PullRequest:
        return _to_pr(self._request("GET", f"/pulls/{number}"))

    def find_pr(self, branch: str) -> PullRequest | None:
        """The newest PR whose head is `branch`, open or not."""
        owner = self.repo.split("/", 1)[0]
        head = quote(f"{owner}:{branch}", safe="")
        found = self._request("GET", f"/pulls?head={head}&state=all&sort=created&direction=desc&per_page=1")
        return _to_pr(found[0]) if found else None

    def open_pr(self, *, title: str, body: str, branch: str, base: str, draft: bool) -> PullRequest:
        try:
            return _to_pr(self._request("POST", "/pulls", {"title": title, "body": body, "head": branch,
                                                          "base": base, "draft": draft}))
        except ForgeError as exc:
            if exc.status == 422:  # a PR for this head already exists: reuse it instead of failing the run
                existing = self.find_pr(branch)
                if existing and existing.state == "open":
                    return existing
            raise
