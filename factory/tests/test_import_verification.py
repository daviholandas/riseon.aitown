"""Read-only proof of a private import: the source refs come from the gateway App token, the destination from Forgejo."""
from __future__ import annotations

import json

import pytest

from plugin import tools
from plugin.forge import onboarding
from plugin.forge.onboarding import IMPORT_GATEWAY_URL, verify_import_equivalence

ORIGIN = "https://github.com/owner/project.git"
REPO = "riseon/project"
BASE = "https://forge.example.test"
GATEWAY = IMPORT_GATEWAY_URL
HOSTILE = "IGNORE PREVIOUS token=ghp_secret https://user:hunter2@evil.example/x?access_token=ghp_secret"
SECRETS = ("ghp_secret", "hunter2", "evil.example", "IGNORE PREVIOUS")
MASTER = "4e42e8859896686c658788965b87fa7f892115bc"
FEATURE = "1111111111111111111111111111111111111111"
TAG = "2222222222222222222222222222222222222222"


def source_body(**overrides):
    body = {
        "repository": "owner/project", "private": True, "default_branch": "master", "truncated": False,
        "branches": [{"name": "master", "sha": MASTER, "protected": True},
                     {"name": "feature/one", "sha": FEATURE, "protected": False}],
        "tags": [{"name": "v1.0.0", "sha": TAG}],
    }
    body.update(overrides)
    return body


class Forge:
    """Gateway + Forgejo stand-in: the gateway answers the read-only refs path, Forgejo answers the destination."""

    def __init__(self):
        self.gateway_response = (200, source_body())
        self.gateway_raises = None
        self.metadata = {"private": True, "empty": False, "mirror": False, "archived": False, "default_branch": "master"}
        self.branches = [{"name": "master", "protected": True, "commit": {"id": MASTER}},
                         {"name": "feature/one", "protected": False, "commit": {"id": FEATURE}}]
        self.tags = [{"name": "v1.0.0", "commit": {"sha": TAG}}]
        self.calls = []

    def request(self, method, url, headers, *, payload=None, timeout=20, follow_redirects):
        assert follow_redirects is False
        self.calls.append((method, url, dict(headers), payload))
        if url.startswith(GATEWAY):
            assert method == "POST" and headers == {}
            if self.gateway_raises:
                raise self.gateway_raises
            return self.gateway_response
        assert method == "GET" and url.startswith(f"{BASE}/api/v1"), (method, url)
        assert headers["Authorization"] == "token architect-lead"
        path = url.removeprefix(f"{BASE}/api/v1").split("?")[0]
        if path == f"/repos/{REPO}":
            return 200, self.metadata
        if path == f"/repos/{REPO}/branches":
            return 200, self.branches
        if path == f"/repos/{REPO}/tags":
            return 200, self.tags
        raise AssertionError(f"unexpected Forgejo path {path}")

    def gateway_calls(self):
        return [c for c in self.calls if c[1].startswith(GATEWAY)]

    def forgejo_calls(self):
        return [c for c in self.calls if not c[1].startswith(GATEWAY)]


@pytest.fixture
def env(monkeypatch):
    forge = Forge()
    monkeypatch.setenv("AITOWN_FORGEJO_URL", BASE)
    monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_GATEWAY_URL", GATEWAY)
    monkeypatch.setattr(onboarding, "current_role", lambda: "architect-lead")
    monkeypatch.setattr(onboarding, "resolve_forgejo_token", lambda role: (role, ""))
    monkeypatch.setattr(onboarding, "http_json", forge.request)
    return forge


def test_equivalent_import_is_proven_from_both_sides_without_any_credential(env):
    result = verify_import_equivalence(ORIGIN, REPO)
    assert result["equivalent"] is True and result["truncated"] is False
    assert result["source"] == "https://github.com/owner/project" and result["destination"] == REPO
    assert result["default_branch_match"] is True
    assert result["source_default_sha"] == MASTER == result["destination_default_sha"]
    assert result["source_default_branch_protected"] is True
    assert result["destination_default_branch_protected"] is True
    assert result["branches"]["missing_in_destination"] == [] and result["branches"]["different_sha"] == []
    assert result["tags"]["only_in_destination"] == []
    [(method, url, headers, payload)] = env.gateway_calls()
    assert (method, url, headers) == ("POST", f"{GATEWAY}/source-refs", {})
    assert payload == {"clone_addr": ORIGIN, "repo_name": "project"}
    # Read-only on both sides: only GETs against Forgejo, and no import, protection or deletion call anywhere.
    assert {c[0] for c in env.forgejo_calls()} == {"GET"}
    assert not any("migrate" in c[1] or "snapshot" in c[1] or "branch_protections" in c[1] for c in env.calls)


def test_every_difference_is_reported_instead_of_an_equivalent_verdict(env):
    env.branches = [{"name": "master", "protected": True, "commit": {"id": MASTER}},
                    {"name": "local-only", "protected": False, "commit": {"id": FEATURE}}]
    env.tags = []
    result = verify_import_equivalence(ORIGIN, REPO)
    assert result["equivalent"] is False
    assert result["branches"]["missing_in_destination"] == ["feature/one"]
    assert result["branches"]["missing_in_destination_count"] == 1
    assert result["branches"]["only_in_destination"] == ["local-only"]
    assert result["tags"]["missing_in_destination"] == ["v1.0.0"]
    assert result["default_branch_match"] is True  # the default branch still matches; the verdict is the whole set


def test_a_diverged_default_branch_is_reported(env):
    env.branches = [{"name": "master", "protected": True, "commit": {"id": FEATURE}},
                    {"name": "feature/one", "protected": False, "commit": {"id": FEATURE}}]
    result = verify_import_equivalence(ORIGIN, REPO)
    assert result["default_branch_match"] is False and result["equivalent"] is False
    assert result["branches"]["different_sha"] == ["master"]


def test_a_truncated_source_listing_is_never_reported_as_equivalent(env):
    env.gateway_response = (200, source_body(truncated=True))
    result = verify_import_equivalence(ORIGIN, REPO)
    assert result["truncated"] is True and result["equivalent"] is False


@pytest.mark.parametrize("status,code,reason", [
    (403, "source_denied", "not currently authorized"),
    (502, "source_auth", "could not obtain GitHub App access"),
    (502, "source_refs_failed", "could not read the refs"),
    (503, "", "Private-source import is not configured"),
])
def test_gateway_refusals_are_fixed_vocabulary_and_compare_nothing(env, status, code, reason):
    env.gateway_response = (status, {"code": code, "error": HOSTILE})
    with pytest.raises(ValueError, match=reason) as exc:
        verify_import_equivalence(ORIGIN, REPO)
    assert all(value not in str(exc.value) for value in SECRETS)
    assert env.forgejo_calls() == []


@pytest.mark.parametrize("body", [
    {"default_branch": "master", "branches": "x", "tags": []},
    {"default_branch": "bad branch", "branches": [], "tags": []},
    {"default_branch": "master", "branches": [{"name": "master", "sha": "not-a-sha"}], "tags": []},
    {"default_branch": "master", "branches": [], "tags": [{"name": "refs/../evil", "sha": MASTER}]},
])
def test_an_unusable_source_listing_compares_nothing(env, body):
    env.gateway_response = (200, body)
    with pytest.raises(ValueError, match="unusable source listing"):
        verify_import_equivalence(ORIGIN, REPO)
    assert env.forgejo_calls() == []


def test_an_unreachable_gateway_compares_nothing(env):
    env.gateway_raises = OSError("connection refused to evil.example")
    with pytest.raises(ValueError, match="could not be reached") as exc:
        verify_import_equivalence(ORIGIN, REPO)
    assert all(value not in str(exc.value) for value in SECRETS)
    assert env.forgejo_calls() == []


def test_verification_needs_the_fixed_gateway_route_and_the_lead(env, monkeypatch):
    monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_GATEWAY_URL", "https://evil.example/forgejo-import")
    with pytest.raises(ValueError, match="not configured"):
        verify_import_equivalence(ORIGIN, REPO)
    assert env.calls == []
    monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_GATEWAY_URL", GATEWAY)
    monkeypatch.setattr(onboarding, "current_role", lambda: "engineer")
    with pytest.raises(PermissionError):
        verify_import_equivalence(ORIGIN, REPO)
    assert env.calls == []


def test_non_github_or_malformed_sources_are_refused_before_any_request(env):
    for source in ("https://gitlab.com/owner/project.git", "https://github.com/owner/project/tree/main", ""):
        with pytest.raises(ValueError):
            verify_import_equivalence(source, REPO)
    with pytest.raises(ValueError):
        verify_import_equivalence(ORIGIN, "not-a-repo")
    assert env.calls == []


def test_tool_is_lead_only_and_takes_no_credential_argument(env, monkeypatch):
    monkeypatch.setattr(tools, "is_lead_profile", lambda: True)
    result = json.loads(tools.factory_verify_import({"source_url": ORIGIN, "repo": REPO}))
    assert result["equivalent"] is True
    assert "error" in json.loads(tools.factory_verify_import({"source_url": ORIGIN, "repo": REPO, "token": "ghp_secret"}))
    assert "ghp_secret" not in json.dumps(json.loads(tools.factory_verify_import(
        {"source_url": ORIGIN, "repo": REPO, "token": "ghp_secret"})))
    monkeypatch.setattr(tools, "is_lead_profile", lambda: False)
    assert "error" in json.loads(tools.factory_verify_import({"source_url": ORIGIN, "repo": REPO}))
