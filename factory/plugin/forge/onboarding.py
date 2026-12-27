"""Import Git repositories (public, or private GitHub via the credential gateway) into the operator's Forgejo organization."""
from __future__ import annotations

import os
import re
from http.client import HTTPException
from urllib.parse import quote, urlsplit

from .base import ForgeError, http_json, valid_ref, valid_repo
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


_MAX_SCAN = 2000

SOURCE_AUTH_MODES = ("none", "github")
# The only accepted private-source import endpoint: the Hub-internal credential gateway route, which holds the
# source read token and the importer credential. Never configurable beyond this exact value.
IMPORT_GATEWAY_URL = "http://aitown-credential-gateway:8080/forgejo-import"
# Same rule for CI activation: the gateway holds the Woodpecker admin token; Hermes sends no credential.
WOODPECKER_ACTIVATE_GATEWAY_URL = "http://aitown-credential-gateway:8080/woodpecker-activate"

# Fixed vocabulary only: untrusted Forgejo text is classified and never echoed.
_REASONS = {
    "unauthorized": "The importer token lacks the required Forgejo permissions.",
    "not_found": "Forgejo or the migration source reported not found; check the source URL and that the importer organization exists.",
    "conflict": "Forgejo reported a conflicting repository; re-check the destination before retrying.",
    "rate_limited": "A rate limit was reported; wait before retrying.",
    "source_auth": "The source requires authentication or is not public; use a public repository URL.",
    "source_denied": "This repository is not currently authorized by the connected GitHub App installation or Factory policy. Refresh the integration and check access in GitHub; do not retry anonymously.",
    "source_auth_not_configured": (
        "Private-source import is not configured: the Hub credential gateway import route is missing, unreachable or has no "
        "GitHub App configuration. An operator must configure it; migration was not attempted anonymously."
    ),
    "source_unreachable": "Forgejo could not reach or read the source repository.",
    "destination_exists": (
        "The destination repository already exists in the import organization; nothing was written and nothing was deleted. "
        "Replacing it requires a separate, explicit operator authorization for a destructive action."
    ),
    "snapshot_unsupported": (
        "The requested source revision contains Git LFS pointers and/or submodules, which snapshot import cannot copy; "
        "nothing was created."
    ),
    "snapshot_too_large": (
        "The requested source revision is larger than a snapshot import accepts; nothing was created."
    ),
    "snapshot_ref_not_found": (
        "The requested source branch does not exist in the source repository; nothing was created."
    ),
    "snapshot_failed": (
        "The credential gateway could not complete the snapshot import; nothing was deleted."
    ),
    "blocked_host": "Forgejo refused the source host (instance migration allowlist or local-network policy).",
    "limit": "A Forgejo repository count, quota or size limit was reported.",
    "invalid_request": "Forgejo rejected the request as invalid; check the source URL and destination name.",
    "forge_error": "Forgejo reported a server-side error; retry later.",
    "timeout": "The request timed out; the migration may still be running on the server.",
    "unreachable": "Forgejo could not be reached.",
    "unclassified": "Forgejo gave no usable error detail; check the Forgejo logs.",
}


class _Transport(ValueError):
    def __init__(self, code: str):
        super().__init__(code)
        self.code = code


def _classify(status, body) -> str:
    """Map an untrusted Forgejo error response to a fixed reason code."""
    status = status if isinstance(status, int) and not isinstance(status, bool) else 0
    if status in (401, 403):
        return "unauthorized"
    if status == 409:
        return "conflict"
    if status == 429:
        return "rate_limited"
    if status >= 500:
        return "forge_error"
    message = body.get("message") if isinstance(body, dict) else None
    text = message[:_MAX_SCAN].lower() if isinstance(message, str) else ""
    for code, needles in (
        ("rate_limited", ("rate limit", "too many requests")),
        ("source_auth", ("authentication", "unauthorized", "credentials", "authorization failed", "could not read username", "terminal prompts disabled")),
        ("blocked_host", ("not allowed", "blocked", "local network", "loopback", "allow list", "allowlist")),
        ("conflict", ("already exist", "same name")),
        ("limit", ("limit", "quota", "too large")),
        ("source_unreachable", ("not found", "does not exist", "could not resolve", "unable to access", "unreachable", "timed out")),
        ("invalid_request", ("invalid", "required", "not valid", "illegal")),
    ):
        if any(n in text for n in needles):
            return code
    return "not_found" if status == 404 else "unclassified"


def activate_woodpecker_repository(repo: str, *, requester=None) -> dict:
    """Ask the credential gateway to activate ``repo`` in Woodpecker CI.

    Returns a fixed-vocabulary result and never raises for an activation failure: CI activation must not fail
    a migration. Server bodies are never echoed.
    """
    if current_role() != LEAD:
        raise PermissionError("Woodpecker repository activation is restricted to the Architect Lead.")
    if not isinstance(repo, str) or not valid_repo(repo) or repo.count("/") != 1:
        return {"activated": False, "status": "invalid_repo"}
    gw = os.environ.get("AITOWN_WOODPECKER_ACTIVATE_GATEWAY_URL", "").strip().rstrip("/")
    if not gw:
        return {"activated": False, "status": "unconfigured"}
    if gw != WOODPECKER_ACTIVATE_GATEWAY_URL:
        return {"activated": False, "status": "invalid_gateway_url"}
    try:
        status, body = (requester or http_json)(
            "POST", f"{gw}/activate", {}, payload={"repo": repo}, timeout=30, follow_redirects=False,
        )
    except (ForgeError, HTTPException, OSError, ValueError):
        return {"activated": False, "status": "failed"}
    if status in (200, 201) and isinstance(body, dict) and body.get("active") is True:
        repo_id = body.get("id")
        return {
            "activated": True,
            "already_active": body.get("already_active") is True,
            "status": "active",
            # Only an integer id is passed on; any other value is untrusted text.
            "woodpecker_repo_id": repo_id if type(repo_id) is int else None,
        }
    failure = {503: "unconfigured", 403: "org_not_allowed", 404: "repo_not_found"}.get(status, "failed")
    return {"activated": False, "status": failure}


class _ForgejoClient:
    def __init__(self, repo: str, base: str, token: str, requester=None):
        self.repo, self._base, self._token = repo, base, token
        self._request = requester or http_json

    def _api(self, method: str, path: str, *, payload: dict | None = None, timeout: int = 20, token: str | None = None):
        try:
            return self._request(
                method, f"{self._base}/api/v1{path}", {"Authorization": f"token {token or self._token}"},
                payload=payload, timeout=timeout, follow_redirects=False,
            )
        except TimeoutError:
            raise _Transport("timeout") from None
        except (ForgeError, OSError, ValueError):
            raise _Transport("unreachable") from None

    def _failure(self, action: str, code: str, status=None) -> ValueError:
        http = f"HTTP {status}, " if isinstance(status, int) and not isinstance(status, bool) else ""
        reason = _REASONS[code]
        if code == "source_auth" and getattr(self, "_source_auth", "none") == "github":
            reason = "The credential gateway could not obtain GitHub App access for this repository; an operator must check the installation, permissions and gateway availability."
        return ValueError(f"Forgejo could not {action} {self.repo} ({http}reason: {code}). {reason}")

    def _verify_role_access(self, resolve=None) -> None:
        resolve = resolve or resolve_forgejo_token
        for role in ("architect-lead", "engineer", "reviewer"):
            token, _ = resolve(role)
            if not token:
                raise ValueError(f"Configure the {role} Forgejo token before migration.")
            try:
                status, visible = self._api("GET", f"/repos/{self.repo}", token=token)
            except _Transport as exc:
                raise self._failure("verify access to", exc.code) from None
            access = visible.get("permissions") if isinstance(visible, dict) else None
            required = "push" if role == "engineer" else "pull"
            if status != 200 or not isinstance(access, dict) or access.get(required) is not True:
                raise ValueError(f"Grant the {role} Forgejo identity {required} access to {self.repo}, then retry migration.")


class ForgejoOnboarding(_ForgejoClient):
    def __init__(self, source: str, *, requester=None, source_auth: str | None = "none", clean: bool = False):
        if current_role() != LEAD:
            raise PermissionError("Remote repository migration is restricted to the Architect Lead.")
        if not isinstance(clean, bool):
            raise ValueError("clean must be a boolean.")
        self._clean = clean
        mode = "none" if source_auth is None or source_auth == "" else source_auth
        if not isinstance(mode, str) or mode not in SOURCE_AUTH_MODES:
            raise ValueError("source_auth must be 'none' (public source) or 'github' (private GitHub source via the credential gateway).")
        self._source_auth = mode
        self._hosts = {
            host.strip().lower()
            for host in os.environ.get("AITOWN_FORGEJO_IMPORT_HOSTS", "github.com,gitlab.com,codeberg.org").split(",")
            if host.strip()
        }
        self.source, name = _source_url(source, self._hosts)
        self._gateway = ""
        if mode == "github":
            if urlsplit(self.source).netloc != "github.com":
                raise ValueError("source_auth 'github' only supports canonical https://github.com/owner/repo sources.")
            gateway = os.environ.get("AITOWN_FORGEJO_IMPORT_GATEWAY_URL", "").strip().rstrip("/")
            if gateway != IMPORT_GATEWAY_URL:
                raise ValueError(
                    "Private-source import is not configured (reason: source_auth_not_configured). "
                    "AITOWN_FORGEJO_IMPORT_GATEWAY_URL must be the Hub credential gateway import route; "
                    "an operator must configure it. Migration was not attempted anonymously."
                )
            self._gateway = gateway
        self._owner = os.environ.get("AITOWN_FORGEJO_IMPORT_ORG", "").strip()
        self._token = os.environ.get("AITOWN_FORGEJO_IMPORT_TOKEN", "").strip()
        self._base = os.environ.get("AITOWN_FORGEJO_URL", "").strip().rstrip("/")
        if not _OWNER_RE.fullmatch(self._owner) or not self._token or not self._base.startswith("https://"):
            raise ValueError("Configure AITOWN_FORGEJO_URL, AITOWN_FORGEJO_IMPORT_ORG and AITOWN_FORGEJO_IMPORT_TOKEN on the Hub.")
        super().__init__(f"{self._owner}/{name}", self._base, self._token, requester)

    def _migrate(self, payload: dict):
        """POST the migration. In ``github`` mode it goes only to the gateway, with no caller credential header."""
        if self._source_auth != "github":
            return self._api("POST", "/repos/migrate", payload=payload, timeout=90)
        try:
            # The gateway authenticates to the source and Forgejo itself; Hermes never sends or holds either secret.
            return self._request("POST", f"{self._gateway}/api/v1/repos/migrate", {}, payload=payload, timeout=90, follow_redirects=False)
        except TimeoutError:
            raise _Transport("timeout") from None
        except (ForgeError, OSError, ValueError):
            raise _Transport("source_auth_not_configured") from None

    def _recovery_needed(self, same_source: bool) -> ValueError:
        origin = (
            "was created for this same source by a migration that did not complete"
            if same_source else "has no recorded source, so it cannot be confirmed as this migration"
        )
        return ValueError(
            f"Recovery needed: Forgejo destination {self.repo} exists but is empty and {origin}. "
            "It was not reused, modified, deleted or onboarded, and migration is NOT complete. "
            "An operator must recover this same repository identity: inspect it in Forgejo, then either complete the import "
            "into it, then re-run migration. Deletion or recreation requires separate explicit operator authorization. Do not start onboarding."
        )

    def _check_destination(self, metadata: dict) -> None:
        if metadata.get("private") is not True or metadata.get("mirror") is not False:
            raise ValueError(f"Forgejo destination {self.repo} already exists with a different source or settings.")
        raw = str(metadata.get("original_url") or "")[:500].strip()
        try:
            original, _ = _source_url(raw, self._hosts) if raw else ("", "")
        except ValueError:
            original = ""
        if metadata.get("empty") is not False:
            if raw and original != self.source:
                raise ValueError(f"Forgejo destination {self.repo} already exists with a different source or settings.")
            raise self._recovery_needed(bool(raw))
        if original != self.source:
            raise ValueError(f"Forgejo destination {self.repo} already exists with a different source or settings.")

    def _failed_import(self, status, code: str) -> ValueError:
        """Report a failed migration, after one read-only look for a half-created destination."""
        error = self._failure("import", code, status)
        try:
            seen, metadata = self._api("GET", f"/repos/{self.repo}")
        except _Transport:
            return error
        if seen == 200 and isinstance(metadata, dict):
            try:
                self._check_destination(metadata)
            except ValueError as exc:
                if str(exc).startswith("Recovery needed"):
                    return ValueError(f"{error} {exc}")
            return ValueError(f"{error} A destination now exists; re-run migration to verify it before onboarding.")
        return error

    def _delete_destination(self) -> None:
        """Delete the existing destination so a clean migration can recreate it. Only ever targets ``self._owner``."""
        try:
            status, body = self._api("DELETE", f"/repos/{self.repo}", timeout=30)
        except _Transport as exc:
            raise self._failure("delete", exc.code) from None
        if status not in (204, 404):
            raise self._failure("delete", _classify(status, body), status)

    def _discard_carcass(self) -> None:
        """Best effort: after a failed clean migration, never leave an empty destination behind."""
        try:
            seen, metadata = self._api("GET", f"/repos/{self.repo}")
            if seen == 200 and isinstance(metadata, dict) and metadata.get("empty") is not False:
                self._api("DELETE", f"/repos/{self.repo}", timeout=30)
        except _Transport:
            pass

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
                raise ValueError(f"Could not protect {self.repo} branch {branch} (Forgejo {status}). Retry migration.")
        if rule.get("enable_push") is not False or not rule.get("required_approvals"):
            raise ValueError(f"Protect the {self.repo} default branch against direct pushes and require a review before onboarding.")

    def ensure_repository(self) -> dict:
        path = f"/repos/{self.repo}"
        try:
            status, metadata = self._api("GET", path)
        except _Transport as exc:
            raise self._failure("read", exc.code) from None
        imported = status == 404
        recreated = False
        if status == 200 and self._clean:
            self._delete_destination()
            imported = recreated = True
        if imported:
            try:
                status, metadata = self._migrate({
                    "clone_addr": self.source,
                    "repo_owner": self._owner,
                    "repo_name": self.repo.split("/", 1)[1],
                    "service": "git",
                    "private": True,
                    "mirror": False,
                })
                if status == 201 and isinstance(metadata, dict):
                    code = None
                elif self._source_auth == "github" and status == 403 and isinstance(metadata, dict) and metadata.get("code") == "source_denied":
                    code = "source_denied"
                elif self._source_auth == "github" and status == 502 and isinstance(metadata, dict) and metadata.get("code") == "source_auth":
                    code = "source_auth"
                elif self._source_auth == "github" and status in (501, 503):
                    code = "source_auth_not_configured"
                else:
                    code = _classify(status, metadata)
            except _Transport as exc:
                status, metadata, code = None, None, exc.code
            if not code and self._clean and isinstance(metadata, dict) and metadata.get("empty") is not False:
                code = "unclassified"
            # A timeout is not a confirmed failure: Forgejo may still be cloning, so leave the destination alone.
            if code and code != "timeout" and self._clean:
                self._discard_carcass()
            if code:
                raise self._failed_import(status, code)
        elif status != 200 or not isinstance(metadata, dict):
            raise self._failure("read", _classify(status, metadata), status)
        self._check_destination(metadata)
        branch = str(metadata.get("default_branch") or "")
        if metadata.get("archived") or not valid_ref(branch):
            raise ValueError(f"{self.repo} has no available default branch. Confirm Forgejo finished importing, then retry.")
        self._protect_branch(path + "/branch_protections", branch)
        self._verify_role_access(resolve_forgejo_token)
        woodpecker = activate_woodpecker_repository(self.repo, requester=self._request)
        return {"repo": self.repo, "source": self.source, "url": f"{self._base}/{self.repo}", "imported": imported,
                "recreated": recreated, "woodpecker": woodpecker}


def verify_onboarding_target(repo: str, *, requester=None) -> dict:
    """Read-only gate: confirm ``repo`` is a usable, populated, protected Forgejo repository before onboarding.

    Uses only the per-role read tokens (never the import token), disables redirects and mutates nothing.
    Returns ``{"repo", "default_branch", "url"}`` or raises ``ValueError`` (``PermissionError`` for non-leads).
    When the Woodpecker activation gateway is configured, the checks are followed by a CI activation request
    and the result also carries ``"woodpecker"``.
    """
    if current_role() != LEAD:
        raise PermissionError("Repository onboarding is restricted to the Architect Lead.")
    repo = str(repo or "").strip()
    base = os.environ.get("AITOWN_FORGEJO_URL", "").strip().rstrip("/")
    if not valid_repo(repo) or repo.count("/") != 1 or not base.startswith("https://"):
        raise ValueError("Use an existing owner/repo and configure AITOWN_FORGEJO_URL before onboarding.")
    lead, _ = resolve_forgejo_token(LEAD)
    if not lead:
        raise ValueError("Configure the architect-lead Forgejo token before onboarding.")
    client = _ForgejoClient(repo, base, lead, requester)
    path = f"/repos/{repo}"
    try:
        status, metadata = client._api("GET", path)
        if status == 404:
            raise ValueError(f"{repo} does not exist in Forgejo or is not readable by the architect lead. Migrate it first; onboarding was not started.")
        if status != 200 or not isinstance(metadata, dict):
            raise client._failure("read", _classify(status, metadata), status)
        if metadata.get("archived") is not False:
            raise ValueError(f"{repo} is archived; onboarding was not started.")
        if metadata.get("empty") is not False:
            raise ValueError(
                f"Recovery needed: {repo} is empty, so its migration is not complete and onboarding was not started. "
                "Recover this same repository identity before retrying. Deletion or recreation requires separate explicit operator authorization."
            )
        branch = str(metadata.get("default_branch") or "")
        if not valid_ref(branch):
            raise ValueError(f"{repo} has no usable default branch; onboarding was not started.")
        status, info = client._api("GET", f"{path}/branches/{quote(branch, safe='/')}")
        if status != 200 or not isinstance(info, dict) or info.get("name") != branch:
            raise ValueError(f"The default branch {branch} of {repo} does not exist; onboarding was not started.")
        if info.get("protected") is not True:
            raise ValueError(f"Protect the {repo} default branch against direct pushes before onboarding (run migration to apply protection).")
        client._verify_role_access()
    except _Transport as exc:
        raise client._failure("verify", exc.code) from None
    result = {"repo": repo, "default_branch": branch, "url": f"{base}/{repo}"}
    if os.environ.get("AITOWN_WOODPECKER_ACTIVATE_GATEWAY_URL", "").strip():
        result["woodpecker"] = activate_woodpecker_repository(repo, requester=requester)
    return result


# ---------------------------------------------------------------- read-only import verification
# The credential gateway answers this path itself with a repository-scoped GitHub App token (contents:read); the
# caller sends no credential, the gateway writes nothing anywhere and no personal token is ever involved.
SOURCE_REFS_GATEWAY_PATH = "/source-refs"
_REF_NAME_RE = re.compile(r"[A-Za-z0-9._/@+-]{1,255}")
_SHA_RE = re.compile(r"[0-9a-f]{40}")
_MAX_REPORTED = 20
_DESTINATION_PAGE = 100
_MAX_DESTINATION_PAGES = 20

# Fixed vocabulary of the verification refusals: no untrusted text is ever echoed.
_VERIFY_REASONS = {
    "source_denied": _REASONS["source_denied"],
    "source_auth": "The credential gateway could not obtain GitHub App access for this repository; an operator must check the installation, permissions and gateway availability.",
    "source_refs_failed": "The credential gateway could not read the refs of the source repository; nothing was compared.",
    "not_configured": _REASONS["source_auth_not_configured"],
    "unreachable": "The credential gateway import route could not be reached; nothing was compared.",
    "unusable": "The credential gateway reported an unusable source listing; nothing was compared.",
}


def _usable_ref_name(value) -> bool:
    return (
        isinstance(value, str) and _REF_NAME_RE.fullmatch(value) and ".." not in value
        and not value.startswith("/") and not value.endswith("/") and "//" not in value
    )


def _usable_sha(value) -> bool:
    return isinstance(value, str) and _SHA_RE.fullmatch(value)


def _source_refs(source: str, name: str, *, requester=None) -> dict:
    """Read the branches and tags of a private GitHub source through the credential gateway (read-only)."""
    gateway = os.environ.get("AITOWN_FORGEJO_IMPORT_GATEWAY_URL", "").strip().rstrip("/")
    if gateway != IMPORT_GATEWAY_URL:
        raise ValueError(_VERIFY_REASONS["not_configured"])
    try:
        status, body = (requester or http_json)(
            "POST", f"{gateway}{SOURCE_REFS_GATEWAY_PATH}", {},
            payload={"clone_addr": source, "repo_name": name}, timeout=60, follow_redirects=False,
        )
    except TimeoutError:
        raise ValueError(_VERIFY_REASONS["unreachable"]) from None
    except (ForgeError, HTTPException, OSError, ValueError):
        raise ValueError(_VERIFY_REASONS["unreachable"]) from None
    code = body.get("code") if isinstance(body, dict) else None
    if status == 403 and code == "source_denied":
        raise ValueError(_VERIFY_REASONS["source_denied"])
    if status == 502 and code == "source_auth":
        raise ValueError(_VERIFY_REASONS["source_auth"])
    if status in (501, 503):
        raise ValueError(_VERIFY_REASONS["not_configured"])
    if status != 200 or not isinstance(body, dict):
        raise ValueError(_VERIFY_REASONS["source_refs_failed"])
    default_branch = body.get("default_branch")
    rows_branches, rows_tags = body.get("branches"), body.get("tags")
    if not _usable_ref_name(default_branch) or not isinstance(rows_branches, list) or not isinstance(rows_tags, list):
        raise ValueError(_VERIFY_REASONS["unusable"])
    branches: dict[str, dict] = {}
    for row in rows_branches:
        if not isinstance(row, dict) or not _usable_ref_name(row.get("name")) or not _usable_sha(row.get("sha")):
            raise ValueError(_VERIFY_REASONS["unusable"])
        branches[row["name"]] = {"sha": row["sha"], "protected": row.get("protected") is True}
    tags: dict[str, dict] = {}
    for row in rows_tags:
        if not isinstance(row, dict) or not _usable_ref_name(row.get("name")) or not _usable_sha(row.get("sha")):
            raise ValueError(_VERIFY_REASONS["unusable"])
        tags[row["name"]] = {"sha": row["sha"], "protected": False}
    return {
        "default_branch": default_branch,
        "private": body.get("private") is True,
        "branches": branches,
        "tags": tags,
        "truncated": body.get("truncated") is True,
    }


def _destination_listing(client: "_ForgejoClient", path: str) -> tuple[dict[str, dict], bool]:
    """Read one paginated Forgejo ref listing; a listing that keeps growing past the bound is reported truncated."""
    out: dict[str, dict] = {}
    for page in range(1, _MAX_DESTINATION_PAGES + 1):
        status, rows = client._api("GET", f"{path}?page={page}&limit={_DESTINATION_PAGE}")
        if status != 200 or not isinstance(rows, list):
            raise client._failure("read the refs of", _classify(status, rows), status)
        added = 0
        for row in rows:
            if not isinstance(row, dict):
                raise ValueError("Forgejo returned an unusable ref listing; nothing was compared.")
            name = row.get("name")
            commit = row.get("commit") if isinstance(row.get("commit"), dict) else {}
            sha = commit.get("id") if isinstance(commit.get("id"), str) else commit.get("sha")
            if not _usable_ref_name(name) or not _usable_sha(sha):
                raise ValueError("Forgejo returned an unusable ref listing; nothing was compared.")
            if name in out:
                continue
            out[name] = {"sha": sha, "protected": row.get("protected") is True}
            added += 1
        if len(rows) < _DESTINATION_PAGE or added == 0:
            return out, False
    return out, True


def _compare_refs(source: dict[str, dict], destination: dict[str, dict]) -> dict:
    missing = sorted(name for name in source if name not in destination)
    different = sorted(name for name in source if name in destination and destination[name]["sha"] != source[name]["sha"])
    extra = sorted(name for name in destination if name not in source)
    return {
        "source": len(source),
        "destination": len(destination),
        "missing_in_destination": missing[:_MAX_REPORTED],
        "different_sha": different[:_MAX_REPORTED],
        "only_in_destination": extra[:_MAX_REPORTED],
        "missing_in_destination_count": len(missing),
        "different_sha_count": len(different),
        "only_in_destination_count": len(extra),
    }


def verify_import_equivalence(source: str, repo: str, *, requester=None) -> dict:
    """Read-only proof of a private import: compare the refs of the GitHub source with the Forgejo destination.

    The source side is read by the credential gateway with the GitHub App installation token (no personal token,
    no ``gh``, no anonymous clone); the destination side is read with the per-role Lead read token. Nothing is
    written, deleted, reimported or protected here, and no gate is bypassed: the report is evidence only.
    Returns the sanitized comparison, or raises ``ValueError`` (``PermissionError`` for non-leads).
    """
    if current_role() != LEAD:
        raise PermissionError("Import verification is restricted to the Architect Lead.")
    repo = str(repo or "").strip()
    base = os.environ.get("AITOWN_FORGEJO_URL", "").strip().rstrip("/")
    if not valid_repo(repo) or repo.count("/") != 1 or not base.startswith("https://"):
        raise ValueError("Use an existing owner/repo and configure AITOWN_FORGEJO_URL before verifying an import.")
    source_url, name = _source_url(str(source or "").strip(), {"github.com"})
    lead, _ = resolve_forgejo_token(LEAD)
    if not lead:
        raise ValueError("Configure the architect-lead Forgejo token before verifying an import.")

    src = _source_refs(source_url, name, requester=requester)
    client = _ForgejoClient(repo, base, lead, requester)
    try:
        status, metadata = client._api("GET", f"/repos/{repo}")
    except _Transport as exc:
        raise client._failure("read", exc.code) from None
    if status != 200 or not isinstance(metadata, dict):
        raise client._failure("read", _classify(status, metadata), status)
    dest_default = metadata.get("default_branch")
    if not _usable_ref_name(dest_default):
        raise ValueError(f"{repo} has no usable default branch; nothing was compared.")
    try:
        dest_branches, branches_truncated = _destination_listing(client, f"/repos/{repo}/branches")
        dest_tags, tags_truncated = _destination_listing(client, f"/repos/{repo}/tags")
    except _Transport as exc:
        raise client._failure("read the refs of", exc.code) from None

    branches = _compare_refs(src["branches"], dest_branches)
    tags = _compare_refs(src["tags"], dest_tags)
    source_default = src["branches"].get(src["default_branch"], {}).get("sha", "")
    destination_default = dest_branches.get(dest_default, {}).get("sha", "")
    default_match = bool(source_default) and source_default == destination_default
    truncated = src["truncated"] or branches_truncated or tags_truncated
    equivalent = (
        default_match
        and not truncated
        and branches["missing_in_destination_count"] == 0
        and branches["different_sha_count"] == 0
        and branches["only_in_destination_count"] == 0
        and tags["missing_in_destination_count"] == 0
        and tags["different_sha_count"] == 0
        and tags["only_in_destination_count"] == 0
    )
    return {
        "source": source_url.removesuffix(".git"),
        "destination": repo,
        "url": f"{base}/{repo}",
        "source_private": src["private"],
        "destination_private": metadata.get("private") is True,
        "source_default_branch": src["default_branch"],
        "destination_default_branch": dest_default,
        "source_default_sha": source_default,
        "destination_default_sha": destination_default,
        "default_branch_match": default_match,
        "source_default_branch_protected": src["branches"].get(src["default_branch"], {}).get("protected", False),
        "destination_default_branch_protected": dest_branches.get(dest_default, {}).get("protected", False),
        "branches": branches,
        "tags": tags,
        "truncated": truncated,
        "equivalent": equivalent,
    }
