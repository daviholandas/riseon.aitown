"""Unit tests for pluggable Forge adapters (`ForgejoClient` + Woodpecker CI & `GitHubClient`)."""
from __future__ import annotations

import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

from plugin.forge import ForgeError, ForgejoClient, GitHubClient, get_forge_client  # noqa: E402


def test_get_forge_client_selection_defaults_and_overrides(monkeypatch):
    for key in (
        "AITOWN_FORGE_PROVIDER",
        "AITOWN_FORGEJO_URL",
        "AITOWN_FORGEJO_TOKEN",
        "AITOWN_GITHUB_READ_TOKEN",
        "RISEON_GITHUB_READ_TOKEN",
        "GITHUB_TOKEN",
    ):
        monkeypatch.delenv(key, raising=False)

    # Default forge provider is Forgejo when no GitHub token is configured.
    assert isinstance(get_forge_client(), ForgejoClient)
    assert isinstance(get_forge_client("forgejo"), ForgejoClient)
    assert isinstance(get_forge_client("github"), GitHubClient)

    monkeypatch.setenv("AITOWN_GITHUB_READ_TOKEN", "ghp_unitTestReadToken")
    assert isinstance(get_forge_client(), GitHubClient)

    monkeypatch.setenv("AITOWN_FORGEJO_URL", "https://forge.internal.example")
    assert isinstance(get_forge_client(), ForgejoClient)

    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "github")
    assert isinstance(get_forge_client(), GitHubClient)

    with pytest.raises(ForgeError, match="unsupported forge provider"):
        get_forge_client("gitlab")


def test_forgejo_client_pr_files_ci_status_with_woodpecker_and_list_open_prs():
    head_sha = "deadbeef" * 5
    calls: list[tuple[str, str, str]] = []

    def fake_requester(method: str, url: str, headers: dict[str, str]):
        calls.append((method, url, headers.get("Authorization", "")))
        if url.endswith("/api/v1/repos/example-org/app/pulls/12/files?limit=50&page=1"):
            return 200, [
                {"filename": "internal/app.go", "additions": 20, "deletions": 4},
                {"filename": "go.mod", "additions": 2, "deletions": 1, "previous_filename": "go.mod"},
            ]
        if url.endswith("/api/v1/repos/example-org/app/pulls/12"):
            return 200, {
                "number": 12,
                "state": "open",
                "title": "feat: add health endpoint",
                "mergeable": True,
                "head": {"sha": head_sha},
                "base": {"ref": "main"},
            }
        if url.endswith(f"/api/v1/repos/example-org/app/commits/{head_sha}/statuses"):
            return 200, [
                {"context": "ci/unit", "status": "success", "target_url": "https://ci.internal.example/1", "description": "passed"}
            ]
        if url.endswith("/api/repos/lookup/example-org/app"):
            return 200, {"id": 7}
        if url.endswith("/api/repos/7/pipelines?perPage=20"):
            return 200, [
                {"number": 42, "commit": head_sha, "status": "success", "event": "pull_request"},
                {"number": 41, "commit": "0" * 40, "status": "failure", "event": "push"},
            ]
        if url.endswith("/api/v1/repos/example-org/app/branch_protections/main"):
            return 200, {"enable_status_check": True, "status_check_contexts": ["ci/unit", "woodpecker/#42"]}
        if url.endswith("/api/v1/repos/example-org/app/pulls?state=open&limit=10"):
            return 200, [
                {"number": 9, "title": "chore(deps): update go", "user": {"login": "renovate[bot]"}, "head": {"ref": "renovate/go-1.x"}, "html_url": "https://forge.internal.example/9"},
                {"number": 10, "title": "wip feature", "user": {"login": "engineer"}, "head": {"ref": "feat/x"}, "html_url": "https://forge.internal.example/10"},
            ]
        raise AssertionError(f"unexpected URL requested: {method} {url}")

    client = ForgejoClient(
        base_url="https://forge.internal.example",
        token="fj_test_tok",
        woodpecker_url="https://ci.internal.example",
        woodpecker_token="wp_test_tok",
        requester=fake_requester,
    )
    assert client.is_available() is True
    assert client.auth_mode() == "forgejo_token"

    files = client.pr_files("example-org/app", 12)
    assert [f["filename"] for f in files] == ["internal/app.go", "go.mod"]

    ci = client.ci_status("example-org/app", "12")
    assert ci["provider"] == "forgejo"
    assert ci["source"] == "forgejo_woodpecker"
    assert ci["sha"] == head_sha
    assert ci["all_green"] is True
    assert ci["missing_required"] == []
    assert [c["name"] for c in ci["checks"]] == ["ci/unit", "woodpecker/#42"]

    prs = client.list_open_prs("example-org/app", limit=10)
    assert [p["number"] for p in prs] == [9]
    assert any(auth == "token fj_test_tok" for _, _, auth in calls)
    assert any(auth == "Bearer wp_test_tok" for _, _, auth in calls)


def test_forgejo_client_fails_closed_on_missing_creds_or_bad_repo():
    client = ForgejoClient(base_url="", token="", woodpecker_url="", woodpecker_token="")
    assert client.is_available() is False
    assert client.auth_mode() == "unconfigured"
    with pytest.raises(ForgeError, match="AITOWN_FORGEJO_URL"):
        client.ci_status("example-org/app", "main")
    with pytest.raises(ForgeError, match="invalid repo"):
        client.pr_files("../bad", 1)


def test_github_client_direct_requester_and_auth_modes(monkeypatch):
    for key in (
        "AITOWN_GITHUB_APP_TOKEN_FILE",
        "AITOWN_GITHUB_APP_TOKEN",
        "AITOWN_GITHUB_APP_ID",
        "AITOWN_GITHUB_APP_INSTALLATION_ID",
        "AITOWN_GITHUB_APP_PRIVATE_KEY_PATH",
        "AITOWN_GITHUB_READ_TOKEN",
        "AITOWN_GITHUB_TOKEN",
        "RISEON_GITHUB_APP_TOKEN_FILE",
        "RISEON_GITHUB_APP_TOKEN",
        "RISEON_GITHUB_READ_TOKEN",
        "RISEON_GITHUB_TOKEN",
        "GITHUB_TOKEN",
        "HERMES_HOME",
    ):
        monkeypatch.delenv(key, raising=False)

    monkeypatch.setenv("AITOWN_GITHUB_READ_TOKEN", "github_pat_unit_test_123")
    head_sha = "cafebabe" * 5

    def fake_requester(method: str, url: str, headers: dict[str, str]):
        assert headers["Authorization"] == "Bearer github_pat_unit_test_123"
        if url.endswith(f"/repos/example-org/app/commits/{head_sha}/check-runs?per_page=100"):
            return 200, {"check_runs": [{"name": "verify", "status": "completed", "conclusion": "success", "html_url": "https://github.com/check/1"}]}
        if url.endswith(f"/repos/example-org/app/commits/{head_sha}/status"):
            return 200, {"statuses": []}
        raise AssertionError(f"unexpected URL: {url}")

    gh = GitHubClient(requester=fake_requester)
    assert gh.is_available() is True
    assert gh.auth_mode() == "fine_grained_pat"
    ci = gh.ci_status("example-org/app", head_sha)
    assert ci["provider"] == "github"
    assert ci["all_green"] is True
    assert ci["failing"] == []


def _forgejo(requester, **overrides):
    kwargs = {
        "base_url": "https://forge.internal.example",
        "token": "fj_test_tok",
        "woodpecker_url": "https://ci.internal.example",
        "woodpecker_token": "wp_test_tok",
        **overrides,
    }
    return ForgejoClient(requester=requester, **kwargs)


@pytest.mark.parametrize("merged", [True, False])
def test_forgejo_client_pr_info(merged):
    head_sha = "a" * 40
    merge_sha = "b" * 40 if merged else None

    def requester(method, url, headers):
        assert url.endswith("/api/v1/repos/example-org/app/pulls/5")
        return 200, {
            "state": "closed",
            "merged": merged,
            "merged_at": "2026-12-01T00:00:00Z" if merged else None,
            "merged_commit_sha": merge_sha,
            "title": "feat: x",
            "html_url": "https://forge.internal.example/example-org/app/pulls/5",
            "head": {"sha": head_sha},
            "base": {"ref": "main"},
        }

    info = _forgejo(requester).pr_info("example-org/app", 5)
    assert info["provider"] == "forgejo"
    assert (info["number"], info["merged"], info["merged_commit_sha"]) == (5, merged, merge_sha)
    assert (info["head_sha"], info["base_ref"], info["draft"]) == (head_sha, "main", False)


def test_forgejo_client_pr_info_rejects_invalid_repo():
    with pytest.raises(ForgeError, match="invalid repo"):
        _forgejo(lambda *_a: pytest.fail("no request expected")).pr_info("../bad", 1)


@pytest.mark.parametrize(
    ("status", "body", "expected"),
    [
        (200, {"id": 7, "active": True}, True),
        (200, {"id": 7, "active": False}, False),
        (200, {"id": 7}, True),
        (404, None, False),
        (401, None, None),
        (503, None, None),
    ],
)
def test_forgejo_client_woodpecker_repo_active(status, body, expected):
    client = _forgejo(lambda *_a: (status, body))
    assert client.woodpecker_repo_active("example-org/app") is expected


def test_forgejo_client_woodpecker_repo_active_unknown_cases(monkeypatch):
    monkeypatch.delenv("AITOWN_WOODPECKER_URL", raising=False)
    monkeypatch.delenv("AITOWN_WOODPECKER_TOKEN", raising=False)

    def boom(*_a):
        raise OSError("connection refused")

    assert _forgejo(boom).woodpecker_repo_active("example-org/app") is None
    assert _forgejo(boom).woodpecker_repo_active("../bad") is None
    unconfigured = _forgejo(boom, woodpecker_url="", woodpecker_token="")
    assert unconfigured.woodpecker_repo_active("example-org/app") is None


def test_forgejo_client_ci_status_reports_merge_fields_and_inactive_woodpecker():
    head_sha = "c" * 40

    def requester(method, url, headers):
        if url.endswith("/api/v1/repos/example-org/app/pulls/8"):
            return 200, {
                "state": "closed",
                "merged": True,
                "merged_commit_sha": "d" * 40,
                "draft": False,
                "head": {"sha": head_sha},
                "base": {},
            }
        if url.endswith(f"/commits/{head_sha}/statuses"):
            return 200, []
        if url.endswith("/api/repos/lookup/example-org/app"):
            return 404, None
        raise AssertionError(f"unexpected URL requested: {method} {url}")

    ci = _forgejo(requester).ci_status("example-org/app", "8")
    assert ci["pr"]["merged"] is True
    assert ci["pr"]["merged_commit_sha"] == "d" * 40
    assert ci["pr"]["draft"] is False
    assert ci["checks"] == []
    assert ci["woodpecker_active"] is False


def test_github_client_pr_info_and_ci_status_expose_merge_fields(monkeypatch):
    monkeypatch.setenv("AITOWN_GITHUB_READ_TOKEN", "github_pat_unit_test_123")
    head_sha = "e" * 40

    def requester(method, url, headers):
        if url.endswith("/repos/example-org/app/pulls/3"):
            return 200, {
                "state": "closed",
                "title": "feat: y",
                "merged_at": "2026-12-01T00:00:00Z",
                "merge_commit_sha": "f" * 40,
                "draft": True,
                "head": {"sha": head_sha},
                "base": {},
            }
        if url.endswith(f"/commits/{head_sha}/check-runs?per_page=100"):
            return 200, {"check_runs": []}
        if url.endswith(f"/commits/{head_sha}/status"):
            return 200, {"statuses": []}
        raise AssertionError(f"unexpected URL: {url}")

    gh = GitHubClient(requester=requester)
    info = gh.pr_info("example-org/app", 3)
    ci = gh.ci_status("example-org/app", "3")
    for data in (info, ci["pr"]):
        assert data["merged"] is True
        assert data["merged_commit_sha"] == "f" * 40
        assert data["draft"] is True
    assert info["provider"] == "github"
    assert info["head_sha"] == head_sha
