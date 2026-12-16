"""Import public Git repositories into the operator's Forgejo organization."""
from __future__ import annotations

import os
import re
from urllib.parse import urlsplit

from .base import ForgeError, http_json, valid_ref
from .credentials import LEAD, current_role, resolve_forgejo_token

_HOST_RE = re.compile(r"(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z](?:[a-z0-9-]*[a-z0-9])?")
_PATH_PART_RE = re.compile(r"[A-Za-z0-9_-][A-Za-z0-9_.-]{0,99}")
_OWNER_RE = re.compile(r"[A-Za-z0-9-]{1,40}")


def _source_url(raw: str, allowed_hosts: set[str]) -> tuple[str, str]:
    if len(raw) > 500 or re.search(r"[\s\x00-\x1f\x7f?#]", raw):
        raise ValueError("Use a plain HTTPS Git repository URL without credentials, query or fragment.")
    try:
        url = urlsplit(raw)
    except ValueError:
        raise ValueError("Invalid HTTPS Git repository URL.") from None
    host = url.netloc.lower()
    if url.scheme != "https" or not _HOST_RE.fullmatch(host):
        raise ValueError("Use an HTTPS Git repository URL without credentials or a custom port.")
    if host not in allowed_hosts:
        raise ValueError("The Git host is outside AITOWN_FORGEJO_IMPORT_HOSTS.")
    parts = url.path.removesuffix("/").removesuffix(".git").removeprefix("/").split("/")
    if len(parts) < 2 or not all(_PATH_PART_RE.fullmatch(p) and p != "-" and ".." not in p for p in parts):
        raise ValueError("Use the repository root URL, such as https://github.com/example/project.")
    if host in {"github.com", "codeberg.org"} and len(parts) != 2:
        raise ValueError("Use the repository root URL, without a branch or file path.")
    return f"https://{host}/{'/'.join(parts)}.git", parts[-1]


class ForgejoOnboarding:
    def __init__(self, source: str, *, requester=None):
        if current_role() != LEAD:
            raise PermissionError("Remote repository onboarding is restricted to the Architect Lead.")
        self._hosts = {
            host.strip().lower()
            for host in os.environ.get("AITOWN_FORGEJO_IMPORT_HOSTS", "github.com,gitlab.com,codeberg.org").split(",")
            if host.strip()
        }
        self.source, name = _source_url(source, self._hosts)
        self._owner = os.environ.get("AITOWN_FORGEJO_IMPORT_ORG", "").strip()
        self._token = os.environ.get("AITOWN_FORGEJO_IMPORT_TOKEN", "").strip()
        self._base = os.environ.get("AITOWN_FORGEJO_URL", "").strip().rstrip("/")
        if not _OWNER_RE.fullmatch(self._owner) or not self._token or not self._base.startswith("https://"):
            raise ValueError("Configure AITOWN_FORGEJO_URL, AITOWN_FORGEJO_IMPORT_ORG and AITOWN_FORGEJO_IMPORT_TOKEN on the Hub.")
        self.repo = f"{self._owner}/{name}"
        self._request = requester or http_json

    def _api(self, method: str, path: str, *, payload: dict | None = None, timeout: int = 20, token: str | None = None):
        try:
            return self._request(
                method, f"{self._base}/api/v1{path}", {"Authorization": f"token {token or self._token}"},
                payload=payload, timeout=timeout, follow_redirects=False,
            )
        except (ForgeError, OSError, ValueError):
            raise ValueError(f"Forgejo request failed for {self.repo}. Retry to resume onboarding.") from None

    def _verify_source(self, metadata: dict) -> None:
        try:
            original, _ = _source_url(str(metadata.get("original_url") or ""), self._hosts)
        except ValueError:
            original = ""
        if original != self.source or metadata.get("private") is not True or metadata.get("mirror") is not False:
            raise ValueError(f"Forgejo destination {self.repo} already exists with a different source or settings.")

    def _protect_branch(self, path: str, branch: str) -> None:
        status, rules = self._api("GET", path)
        if status != 200 or not isinstance(rules, list):
            raise ValueError(f"Could not read branch protection for {self.repo} (Forgejo {status}).")
        rule = next((r for r in rules if r.get("rule_name") == branch), None)
        if rule is None:
            status, rule = self._api("POST", path, payload={
                "rule_name": branch,
                "enable_push": False,
                "apply_to_admins": True,
                "required_approvals": 1,
                "dismiss_stale_approvals": True,
                "block_on_rejected_reviews": True,
            })
            if status != 201:
                raise ValueError(f"Could not protect {self.repo} branch {branch} (Forgejo {status}). Retry onboarding.")
        if rule.get("enable_push") is not False or not rule.get("required_approvals"):
            raise ValueError(f"Protect the {self.repo} default branch against direct pushes and require a review before onboarding.")

    def ensure_repository(self) -> dict:
        path = f"/repos/{self.repo}"
        status, metadata = self._api("GET", path)
        imported = status == 404
        if imported:
            status, metadata = self._api("POST", "/repos/migrate", payload={
                "clone_addr": self.source,
                "repo_owner": self._owner,
                "repo_name": self.repo.split("/", 1)[1],
                "service": "git",
                "private": True,
                "mirror": False,
            }, timeout=90)
        if status != (201 if imported else 200) or not isinstance(metadata, dict):
            raise ValueError(f"Forgejo could not import or read {self.repo} (HTTP {status}). Check the source and import permissions, then retry.")
        self._verify_source(metadata)
        branch = str(metadata.get("default_branch") or "")
        if metadata.get("archived") or metadata.get("empty") is not False or not valid_ref(branch):
            raise ValueError(f"{self.repo} has no available default branch. Confirm Forgejo finished importing, then retry.")
        self._protect_branch(path + "/branch_protections", branch)
        for role in ("architect-lead", "engineer", "reviewer"):
            token, _ = resolve_forgejo_token(role)
            if not token:
                raise ValueError(f"Configure the {role} Forgejo token before onboarding.")
            status, visible = self._api("GET", path, token=token)
            access = visible.get("permissions") if isinstance(visible, dict) else None
            required = "push" if role == "engineer" else "pull"
            if status != 200 or not isinstance(access, dict) or access.get(required) is not True:
                raise ValueError(f"Grant the {role} Forgejo identity {required} access to {self.repo}, then retry onboarding.")
        return {"repo": self.repo, "source": self.source, "url": f"{self._base}/{self.repo}", "imported": imported}
