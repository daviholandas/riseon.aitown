"""Remote import and Kanban handoff through the Architect Lead tool."""
from __future__ import annotations

import json

import pytest

from plugin import boards, tools
from plugin.forge import onboarding


class ImportForge:
    origin = "https://github.com/owner/project.git"
    repo = "riseon/project"

    def __init__(self):
        self.repository = None
        self.protection = None
        self.calls = []
        self.engineer_can_push = True

    def request(self, method, url, headers, *, payload, timeout, follow_redirects):
        assert not follow_redirects
        path = url.removeprefix("https://forge.example.test/api/v1")
        self.calls.append((method, path))
        if method == "POST" and path == "/repos/migrate":
            assert payload == {
                "clone_addr": self.origin,
                "repo_owner": "riseon",
                "repo_name": "project",
                "service": "git",
                "private": True,
                "mirror": False,
            }
            self.repository = dict(original_url=self.origin, empty=False, private=True, mirror=False, default_branch="trunk")
            return 201, self.repository
        if path.endswith("/branch_protections"):
            if method == "POST":
                self.protection = payload
                return 201, payload
            return 200, [self.protection] if self.protection else []
        assert method == "GET" and path == f"/repos/{self.repo}"
        if not self.repository:
            return 404, {}
        token = headers["Authorization"].removeprefix("token ")
        return 200, {**self.repository, "permissions": {"pull": True, "push": token != "engineer" or self.engineer_can_push}}


class OnboardingBoard:
    def __init__(self):
        self.cards = {}

    def list_boards(self):
        return "default", [{"slug": "default"}]

    def create_card(self, *, title, body, board, assignee, priority, parents, repo, idempotency_key):
        return self.cards.setdefault(idempotency_key, {
            "id": "onboarding-card", "title": title, "body": body, "assignee": assignee,
            "board": board, "completion_contract": repo,
        })


@pytest.fixture
def launch(monkeypatch, tmp_path):
    forge = ImportForge()
    kb = OnboardingBoard()
    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "forgejo")
    monkeypatch.setenv("AITOWN_FORGEJO_URL", "https://forge.example.test")
    monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_ORG", "riseon")
    monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_TOKEN", "importer")
    monkeypatch.delenv("AITOWN_FORGEJO_IMPORT_HOSTS", raising=False)
    monkeypatch.setattr(onboarding, "current_role", lambda: "architect-lead")
    monkeypatch.setattr(onboarding, "resolve_forgejo_token", lambda role: (role, ""))
    monkeypatch.setattr(onboarding, "http_json", forge.request)
    monkeypatch.setattr(tools, "is_lead_profile", lambda: True)
    monkeypatch.setattr(tools, "_panel_ctx", lambda _: boards.FactoryContext(hermes_root=tmp_path, kanban_backend=kb))

    def request(repo, **kwargs):
        return json.loads(tools.factory_launch_workflow(dict(
            template_id="repo-onboarding", repo=repo, auto_dispatch=False, **kwargs,
        )))

    return request, forge, kb


def test_onboarding_imports_protects_and_reuses_the_card(launch):
    request, forge, kb = launch
    first = request("https://github.com/owner/project/")
    repeated = request(forge.origin)
    assert first["repository"]["imported"] is True
    assert repeated["repository"]["imported"] is False
    assert first["cards"] == repeated["cards"]
    card = first["cards"][0]
    assert card["completion_contract"] == forge.repo
    assert card["assignee"] == "engineer"
    assert "Draft PR" in card["body"]
    assert forge.protection["rule_name"] == "trunk"
    assert forge.protection["enable_push"] is False
    assert forge.protection["required_approvals"] == 1
    assert forge.calls.count(("POST", "/repos/migrate")) == 1
    assert list(kb.cards) == ["repo-onboarding:riseon/project:onboard"]


def test_onboarding_retries_after_permissions_are_fixed_and_rejects_collisions(launch):
    request, forge, kb = launch
    forge.engineer_can_push = False
    assert "engineer" in request(forge.origin)["error"]
    assert not kb.cards
    forge.engineer_can_push = True
    assert request(forge.origin)["cards"]
    assert "different source" in request("https://github.com/other/project")["error"]
    assert forge.calls.count(("POST", "/repos/migrate")) == 1


@pytest.mark.parametrize("url", [
    "http://github.com/owner/project",
    "https://untrusted.example.test/owner/project",
    "https://github.com:443/owner/project",
    "https://user:qp_secret@github.com/owner/project",
    "https://github.com/owner/project?token=qp_secret",
    "https://github.com/owner/project/tree/main",
    "https://gitlab.com/group/project/-/tree/main",
    "https://github.com/owner/%2e%2e",
])
def test_onboarding_rejects_invalid_sources_before_network_access(launch, url):
    request, forge, kb = launch
    result = request(url)
    assert "error" in result
    assert "qp_secret" not in result["error"]
    assert not forge.calls
    assert not kb.cards


def test_onboarding_checks_board_before_import(launch):
    request, forge, kb = launch
    assert "not found" in request(forge.origin, board="unknown")["error"]
    assert not forge.calls
    assert not kb.cards
