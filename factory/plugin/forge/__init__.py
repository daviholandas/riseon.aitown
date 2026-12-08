"""Pluggable Git Forge adapter factory (`forgejo` default on-prem, `github` optional)."""
from __future__ import annotations

import os

from .base import ForgeClient, ForgeError
from .forgejo import ForgejoClient
from .github import GitHubClient


def get_forge_client(provider: str | None = None) -> ForgeClient:
    """Resolve the active Forge client from argument or AITOWN_FORGE_PROVIDER env."""
    chosen = (provider or os.environ.get("AITOWN_FORGE_PROVIDER", "")).strip().lower()
    if not chosen:
        # Auto-select GitHub when only GitHub tokens are present and Forgejo URL is unset,
        # otherwise default to Forgejo.
        if not os.environ.get("AITOWN_FORGEJO_URL", "").strip() and (
            os.environ.get("AITOWN_GITHUB_READ_TOKEN", "").strip()
            or os.environ.get("RISEON_GITHUB_READ_TOKEN", "").strip()
            or os.environ.get("GITHUB_TOKEN", "").strip()
        ):
            chosen = "github"
        else:
            chosen = "forgejo"
    if chosen == "forgejo":
        return ForgejoClient()
    if chosen == "github":
        return GitHubClient()
    raise ForgeError(f"unsupported forge provider: {chosen!r}")


__all__ = ["ForgeClient", "ForgeError", "ForgejoClient", "GitHubClient", "get_forge_client"]
