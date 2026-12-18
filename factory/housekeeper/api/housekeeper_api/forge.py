"""Out-of-band merge verification through the GitHub REST API with a read-only credential held by the API itself.

Fail closed everywhere: any doubt (missing credential, network error, unexpected payload) is "not verified".
"""
from __future__ import annotations

import json
import re
import urllib.error
import urllib.request
from collections.abc import Callable
from dataclasses import dataclass, field
from typing import Any, Protocol
from urllib.parse import quote

_PR_URL = re.compile(r"\Ahttps://github\.com/([A-Za-z0-9_.\-]+/[A-Za-z0-9_.\-]+)/pull/(\d+)/?\Z")
_GOOD_CONCLUSIONS = frozenset({"success", "neutral", "skipped"})
_FILES_LIMIT = 300  # GitHub lists at most 300 files per commit; more means the file list is incomplete.


@dataclass(frozen=True)
class MergeVerification:
    ok: bool
    reason: str = ""
    changed_files: tuple[str, ...] = field(default_factory=tuple)


class ForgeVerifier(Protocol):
    def verify_merge(self, pr_url: str, merge_sha: str) -> MergeVerification: ...


Fetch = Callable[[str], tuple[int, Any]]


def _urllib_fetch(token: str, timeout: float = 10.0) -> Fetch:
    def fetch(path: str) -> tuple[int, Any]:
        req = urllib.request.Request(
            "https://api.github.com" + path,
            headers={
                "Authorization": f"Bearer {token}",
                "Accept": "application/vnd.github+json",
                "X-GitHub-Api-Version": "2022-11-28",
                "User-Agent": "aitown-housekeeper-api",
            },
        )
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:  # noqa: S310 - fixed https host
                return resp.status, json.loads(resp.read(4_000_000))
        except urllib.error.HTTPError as exc:
            return exc.code, None
        except (urllib.error.URLError, TimeoutError, OSError, ValueError) as exc:
            raise ConnectionError(type(exc).__name__) from None

    return fetch


class GitHubForge:
    """Verifies that a PR is merged into the default branch at `merge_sha` and that checks on that commit passed."""

    def __init__(self, repo: str, token: str, *, fetch: Fetch | None = None) -> None:
        if not repo or not token:
            raise ValueError("repo and token are required")
        self.repo = repo
        self._fetch = fetch or _urllib_fetch(token)

    def _get(self, path: str) -> Any:
        status, payload = self._fetch(path)
        if status != 200 or payload is None:
            raise LookupError(f"forge answered {status} for {path.split('?')[0].rsplit('/', 1)[-1]}")
        return payload

    def verify_merge(self, pr_url: str, merge_sha: str) -> MergeVerification:
        match = _PR_URL.match(pr_url or "")
        if not match or match.group(1).lower() != self.repo.lower():
            return MergeVerification(False, "pr_url does not belong to the configured repository")
        number = match.group(2)
        base = f"/repos/{self.repo}"
        try:
            repo = self._get(base)
            pull = self._get(f"{base}/pulls/{number}")
            if pull.get("merged") is not True or str(pull.get("merge_commit_sha") or "").lower() != merge_sha.lower():
                return MergeVerification(False, "pull request is not merged at the claimed merge_sha")
            default_branch = str(repo.get("default_branch") or "")
            if not default_branch or (pull.get("base") or {}).get("ref") != default_branch:
                return MergeVerification(False, "pull request was not merged into the default branch")
            commit = self._get(f"{base}/commits/{merge_sha}")
            files = commit.get("files") or []
            if len(files) >= _FILES_LIMIT:
                return MergeVerification(False, "changed-file list is incomplete")
            compare = self._get(f"{base}/compare/{merge_sha}...{quote(default_branch, safe='')}")
            if compare.get("status") not in ("identical", "ahead"):
                # `compare/<sha>...<default>`: the default branch is `ahead` of (or equal to) an ancestor commit.
                return MergeVerification(False, "merge_sha is not reachable from the default branch")
            status = self._get(f"{base}/commits/{merge_sha}/status")
            runs = self._get(f"{base}/commits/{merge_sha}/check-runs")
        except LookupError as exc:
            return MergeVerification(False, str(exc))
        except ConnectionError:
            return MergeVerification(False, "forge unreachable")
        except (AttributeError, TypeError):
            return MergeVerification(False, "unexpected forge payload")

        check_runs = runs.get("check_runs") or []
        statuses = status.get("statuses") or []
        if not check_runs and not statuses:
            return MergeVerification(False, "no checks ran on the merge commit")
        if statuses and status.get("state") != "success":
            return MergeVerification(False, "commit status is not success")
        if any(str(r.get("status")) != "completed" or str(r.get("conclusion")) not in _GOOD_CONCLUSIONS for r in check_runs):
            return MergeVerification(False, "a check run did not succeed")
        return MergeVerification(True, "", tuple(str(f.get("filename") or "") for f in files))
