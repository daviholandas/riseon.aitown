"""Read-only GitHub installation catalog through the credential gateway; no credential handling."""
from __future__ import annotations

import json
import os
import re
import urllib.request

try:
    from .panel_core import FactoryContext
    from .forge.onboarding import IMPORT_GATEWAY_URL
    from .forge.base import valid_repo
except ImportError:
    from panel_core import FactoryContext
    from forge.onboarding import IMPORT_GATEWAY_URL
    from forge.base import valid_repo

__all__ = ["get_github_integration"]
_STATUSES = {"connected", "not_configured", "unavailable", "suspended", "permissions_missing"}
_GITHUB_REPO_RE = re.compile(r"[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}")
_ERRORS = {
    "not_configured": "Connect the GitHub App from the workstation with `aitown configure integrations github`.",
    "unavailable": "GitHub integration is unavailable; check the gateway and retry.",
    "suspended": "The GitHub App installation is suspended.",
    "permissions_missing": "The GitHub App needs Contents: read and selected repository access.",
}


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def _unavailable(status="unavailable") -> dict:
    return {"status": status, "app": {}, "installation": {}, "repositories": [],
            "repository_count": 0, "last_checked_at": None, "error": _ERRORS[status]}


def _text(value, limit=120):
    return value[:limit] if isinstance(value, str) else ""


def _sanitize(body) -> dict:
    if not isinstance(body, dict) or not isinstance(body.get("status"), str) or body["status"] not in _STATUSES:
        return _unavailable()
    status = body["status"]
    if status != "connected":
        return _unavailable(status)
    app = body.get("app") if isinstance(body.get("app"), dict) else {}
    inst = body.get("installation") if isinstance(body.get("installation"), dict) else {}
    app_id, inst_id = str(app.get("id", "")), str(inst.get("id", ""))
    if len(app_id) > 20 or len(inst_id) > 20 or not app_id.isascii() or not app_id.isdigit() or not inst_id.isascii() or not inst_id.isdigit() or int(app_id) <= 0 or int(inst_id) <= 0:
        return _unavailable()
    if inst.get("repository_selection") != "selected":
        return _unavailable("permissions_missing")
    slug = _text(app.get("slug"))
    safe_slug = slug if slug and all(c in "abcdefghijklmnopqrstuvwxyz0123456789-" for c in slug) else ""
    account = _text(inst.get("account"))
    settings_url = "https://github.com/settings/installations/" + inst_id
    org_settings = "https://github.com/organizations/" + account + "/settings/installations/" + inst_id
    if account and all(c in "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-" for c in account) and inst.get("settings_url") == org_settings:
        settings_url = org_settings
    rows = body.get("repositories")
    if not isinstance(rows, list) or len(rows) > 10000:
        return _unavailable()
    repos, seen = [], set()
    for row in rows:
        if not isinstance(row, dict):
            continue
        full = _text(row.get("full_name"), 200)
        ident = row.get("id")
        if not _GITHUB_REPO_RE.fullmatch(full) or full.split("/", 1)[1] in {".", ".."} or full.lower() in seen or not isinstance(ident, int) or isinstance(ident, bool) or ident <= 0:
            continue
        seen.add(full.lower())
        supported = valid_repo(full)
        repos.append({"id": ident, "full_name": full, "name": full.split("/", 1)[1],
                      "private": row.get("private") is True, "archived": row.get("archived") is True,
                      "default_branch": _text(row.get("default_branch"), 200),
                      "clone_url": "https://github.com/" + full + ".git",
                      "blocked": row.get("blocked") is True or not supported,
                      "block_reason": ("Factory infrastructure policy" if row.get("blocked") is True else
                                       "Repository name is not supported by Factory onboarding" if not supported else "")})
    return {"status": status, "app": {"id": app_id, "name": _text(app.get("name")), "slug": safe_slug,
            "url": "https://github.com/apps/" + safe_slug if safe_slug else ""},
            "installation": {"id": inst_id, "account": account, "repository_selection": "selected", "settings_url": settings_url},
            "repositories": repos, "repository_count": len(repos), "last_checked_at": _text(body.get("last_checked_at"), 40)}


def get_github_integration(ctx: FactoryContext, *, refresh: bool = False) -> dict:
    """Query one fixed gateway endpoint, allowing no caller URL, headers, token or configuration writes."""
    configured = os.environ.get("AITOWN_FORGEJO_IMPORT_GATEWAY_URL", "").strip().rstrip("/")
    if not configured:
        return _unavailable("not_configured")
    if configured != IMPORT_GATEWAY_URL:
        return _unavailable()
    req = urllib.request.Request(configured + ("/refresh" if refresh else "/integration"),
                                 data=b"{}" if refresh else None, method="POST" if refresh else "GET",
                                 headers={"Accept": "application/json", "Content-Type": "application/json"})
    try:
        with urllib.request.build_opener(urllib.request.ProxyHandler({}), _NoRedirect()).open(req, timeout=60) as resp:
            raw = resp.read((4 << 20) + 1)
            if resp.status != 200 or len(raw) > 4 << 20:
                return _unavailable()
            return _sanitize(json.loads(raw))
    except (OSError, ValueError):
        return _unavailable()
