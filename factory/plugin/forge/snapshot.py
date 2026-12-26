"""Snapshot import (no Git history): create a NEW Forgejo repository holding one parentless commit on ``main``.

Snapshot mode never deletes, replaces or writes into an existing repository: it inspects the destination
read-only first, refuses when it already exists, and verifies the created repository before declaring the
import ready. Source credentials stay in the Hub credential gateway; Hermes sends no credential header.
"""
from __future__ import annotations

import os
import re

from . import onboarding as _ob
from .base import ForgeError, valid_ref
from .onboarding import ForgejoOnboarding, _Transport, _classify

# Branch names only: no `refs/` prefix, no traversal, no control characters, at most 100 characters.
_SNAPSHOT_REF_RE = re.compile(r"[A-Za-z0-9._][A-Za-z0-9._/-]{0,99}")
_SHA_RE = re.compile(r"[0-9a-f]{40}")
_SAFE_PATH_RE = re.compile(r"[A-Za-z0-9._][A-Za-z0-9._/ -]{0,119}")
_GATEWAY_TIMEOUT = 300
_MAX_PATHS = 10
_NOT_READY = "The import is NOT ready and onboarding was not started."

# Fixed vocabulary of the gateway's own refusals: neither the stage nor the destination state is ever echoed from
# an untrusted body, and the state is only ever what the gateway read back.
_STAGES = {
    "capture": "The gateway could not capture the source revision.",
    "inspect": "The gateway could not inspect the Forgejo destination.",
    "credential": "The gateway could not resolve the importer credential.",
    "create": "The gateway could not create the destination repository.",
    "pack": "The gateway could not pack the captured snapshot.",
    "push": "The gateway could not push the snapshot.",
    "verify": "The gateway pushed the snapshot but could not verify the destination.",
}
_STATES = {
    "none": "Destination state: none; no destination exists.",
    "created_empty": "Destination state: created_empty; an empty destination exists and nothing was deleted.",
    "created_populated": "Destination state: created_populated; the destination holds content and nothing was deleted.",
    "unknown": "Destination state: unknown; inspect the destination before any retry, nothing was deleted.",
}


def _safe_int(value) -> int:
    return value if isinstance(value, int) and not isinstance(value, bool) and value >= 0 else 0


def _flag(value) -> str:
    return "true" if value is True else "false" if value is False else "unknown"


def _safe_branch(value) -> str:
    text = value if isinstance(value, str) else ""
    return text if valid_ref(text) and len(text) <= 100 else "unusable"


def _safe_path(value) -> str:
    text = value if isinstance(value, str) else ""
    return text if _SAFE_PATH_RE.fullmatch(text) and ".." not in text else ""


def _state(metadata) -> str:
    """Render an untrusted destination metadata object as fixed keys with sanitized values."""
    meta = metadata if isinstance(metadata, dict) else {}
    return (
        f"private={_flag(meta.get('private'))}, mirror={_flag(meta.get('mirror'))}, "
        f"empty={_flag(meta.get('empty'))}, archived={_flag(meta.get('archived'))}, "
        f"default_branch={_safe_branch(meta.get('default_branch'))}"
    )


def _snapshot_ref(raw) -> str:
    if not isinstance(raw, str) or not raw:
        raise ValueError("snapshot_ref is required in snapshot mode: give the source branch name, such as 'master'.")
    if (
        len(raw) > 100
        or not _SNAPSHOT_REF_RE.fullmatch(raw)
        or raw.startswith("refs/")
        or raw.endswith("/")
        or "//" in raw
        or ".." in raw
    ):
        raise ValueError(
            "snapshot_ref must be a plain branch name: no refs/ prefix, no '..', no leading or trailing '/', "
            "no control characters and at most 100 characters."
        )
    return raw


class ForgejoSnapshotImport(ForgejoOnboarding):
    """Snapshot import through the Hub credential gateway; history migration stays in ``ForgejoOnboarding``."""

    def __init__(self, source: str, *, requester=None, mode: str = "snapshot", source_auth: str = "github",
                 clean: bool = False, snapshot_ref: str = ""):
        if _ob.current_role() != _ob.LEAD:
            raise PermissionError("Remote repository snapshot import is restricted to the Architect Lead.")
        if not isinstance(mode, str) or mode != "snapshot":
            raise ValueError("mode must be 'snapshot' for the snapshot importer; history migration uses ForgejoOnboarding.")
        if not isinstance(source_auth, str) or source_auth != "github":
            raise ValueError(
                "Snapshot import requires source_auth 'github': the Hub credential gateway resolves the source "
                "revision itself. Never supply credentials in arguments."
            )
        if not isinstance(clean, bool):
            raise ValueError("clean must be a boolean.")
        if clean:
            raise ValueError(
                "clean is rejected in snapshot mode: snapshot import never deletes or replaces a repository, "
                "so clean has no meaning here."
            )
        self._snapshot_ref = _snapshot_ref(snapshot_ref)
        # Reuses the migration env, source-URL and gateway validation (no network call happens here).
        super().__init__(source, requester=requester, source_auth="github", clean=False)

    # ---- fixed diagnostics -------------------------------------------------------
    def _refusal(self, action: str, code: str, status=None, extra: str = "") -> ValueError:
        return ValueError(f"{self._failure(action, code, status)}{extra} {_NOT_READY}")

    def _not_ready(self, detail: str) -> ValueError:
        return ValueError(f"Snapshot import of {self.repo} is not usable: {detail} {_NOT_READY}")

    def _read(self, path: str):
        try:
            return self._api("GET", path)
        except _Transport as exc:
            raise self._refusal("verify", exc.code) from None

    # ---- gateway -----------------------------------------------------------------
    def _snapshot(self):
        payload = {
            "clone_addr": self.source,
            "repo_name": self.repo.split("/", 1)[1],
            "ref": self._snapshot_ref,
            "private": True,
            "mirror": False,
        }
        try:
            # The gateway authenticates to GitHub and Forgejo itself; Hermes never sends or holds either secret.
            return self._request("POST", f"{self._gateway}/api/v1/repos/snapshot", {}, payload=payload,
                                 timeout=_GATEWAY_TIMEOUT, follow_redirects=False)
        except TimeoutError:
            raise _Transport("timeout") from None
        except (ForgeError, OSError, ValueError):
            raise _Transport("unreachable") from None

    def _unsupported_detail(self, body: dict) -> str:
        paths = body.get("paths")
        paths = paths if isinstance(paths, list) else []
        shown = [p for p in (_safe_path(x) for x in paths[:_MAX_PATHS]) if p]
        listed = f"; paths: {', '.join(shown)}" if shown else ""
        return (
            f" Reported Git LFS pointers: {_safe_int(body.get('lfs_files'))}; "
            f"submodules: {_safe_int(body.get('submodules'))}{listed}. Nothing was created."
        )

    def _gateway_failure(self, status, body) -> ValueError:
        code = body.get("code") if isinstance(body, dict) else None
        code = code if isinstance(code, str) else ""
        action = "import a snapshot of"
        if status == 400:
            return self._refusal(action, "invalid_request", status)
        if status == 403 and code == "source_denied":
            return self._refusal(action, "source_denied", status)
        if status == 409:
            destination = body.get("destination") if isinstance(body, dict) else None
            return self._refusal(
                action, "destination_exists", status,
                f" Reported destination: {_state(destination)}. Nothing was written and nothing was deleted.",
            )
        if status == 422 and code == "snapshot_unsupported":
            return self._refusal(action, "snapshot_unsupported", status, self._unsupported_detail(body))
        if status == 422 and code == "snapshot_too_large":
            return self._refusal(action, "snapshot_too_large", status, " Nothing was created.")
        if status == 404 and code == "snapshot_ref_not_found":
            return self._refusal(action, "snapshot_ref_not_found", status, " Nothing was created.")
        if status == 502 and code == "source_auth":
            return self._refusal(action, "source_auth", status)
        if status == 502 and code == "snapshot_failed":
            stage = body.get("stage") if isinstance(body, dict) else None
            stage = stage if stage in _STAGES else ""
            state = body.get("destination_state") if isinstance(body, dict) else None
            state = state if state in _STATES else "unknown"
            return self._refusal(
                action, "snapshot_failed", status,
                f" {_STAGES.get(stage, 'The gateway reported no usable stage.')} {_STATES[state]}",
            )
        if status in (501, 503):
            return self._refusal(action, "source_auth_not_configured", status)
        return self._refusal(action, _classify(status, body), status)

    # ---- verification of the created destination (read-only) ----------------------
    def _verify_created(self, commit: str) -> None:
        path = f"/repos/{self.repo}"
        status, metadata = self._read(path)
        if status != 200 or not isinstance(metadata, dict):
            raise self._refusal("verify", _classify(status, metadata), status)
        if (
            metadata.get("private") is not True or metadata.get("mirror") is not False
            or metadata.get("empty") is not False or metadata.get("archived") is not False
        ):
            raise self._not_ready(
                f"the destination must be private, not a mirror, not empty and not archived ({_state(metadata)})."
            )
        if metadata.get("default_branch") != "main":
            raise self._not_ready("the default branch must be main.")
        status, branches = self._read(f"{path}/branches")
        names = [b.get("name") for b in branches] if isinstance(branches, list) and all(isinstance(b, dict) for b in branches) else None
        if status != 200 or names != ["main"]:
            found = len(names) if names is not None else "unusable"
            raise self._not_ready(f"expected exactly one branch named main, found {found}.")
        status, tags = self._read(f"{path}/tags")
        if status != 200 or not isinstance(tags, list) or tags:
            raise self._not_ready("expected no tags.")
        status, pulls = self._read(f"{path}/pulls?state=all&limit=1")
        if status != 200 or not isinstance(pulls, list) or pulls:
            raise self._not_ready("expected no pull requests.")
        status, info = self._read(f"{path}/git/commits/{commit}")
        if status != 200 or not isinstance(info, dict):
            raise self._refusal("verify", _classify(status, info), status)
        parents = info.get("parents")
        if parents != []:
            found = len(parents) if isinstance(parents, list) else "unusable"
            raise self._not_ready(f"expected a single commit without parents, found {found} parent(s).")
        sha = info.get("sha")
        if isinstance(sha, str) and sha.lower() != commit:
            raise self._not_ready("the created commit does not match the reported revision.")

    # ---- entry point -------------------------------------------------------------
    def ensure_snapshot(self) -> dict:
        # The gateway inspects the destination read-only before anything is written and never writes to, replaces
        # or deletes an existing repository: it refuses a destination that is not this snapshot (409) and resumes
        # one that already holds exactly this snapshot. Nothing here decides that from a local read.
        try:
            status, body = self._snapshot()
        except _Transport as exc:
            raise self._refusal("import a snapshot of", exc.code) from None
        if status != 201 or not isinstance(body, dict):
            raise self._gateway_failure(status, body)
        commit = body.get("commit")
        commit = commit.lower() if isinstance(commit, str) else ""
        source_commit = body.get("source_commit")
        source_commit = source_commit.lower() if isinstance(source_commit, str) else ""
        if not _SHA_RE.fullmatch(commit) or not _SHA_RE.fullmatch(source_commit):
            raise self._not_ready("the gateway reported an unusable commit revision.")
        resumed = body.get("resumed") is True
        self._verify_created(commit)
        try:
            self._protect_branch(f"/repos/{self.repo}/branch_protections", "main")
            self._verify_role_access()
        except _Transport as exc:
            raise self._refusal("protect and verify", exc.code) from None
        except ValueError as exc:
            raise ValueError(f"{exc} {_NOT_READY}") from None
        result = {
            "mode": "snapshot",
            "repo": self.repo,
            "source": self.source.removesuffix(".git"),
            "source_ref": self._snapshot_ref,
            "source_commit": source_commit,
            "commit": commit,
            "branch": "main",
            "files": _safe_int(body.get("files")),
            "bytes": _safe_int(body.get("bytes")),
            "url": f"{self._base}/{self.repo}",
            "imported": True,
            "recreated": False,
            "resumed": resumed,
        }
        if os.environ.get("AITOWN_WOODPECKER_ACTIVATE_GATEWAY_URL", "").strip():
            result["woodpecker"] = _ob.activate_woodpecker_repository(self.repo, requester=self._request)
        return result
