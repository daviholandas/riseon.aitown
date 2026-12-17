"""Migration is independent from the later Architect Lead onboarding action."""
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
            self.repository = dict(original_url=self.origin, empty=False, archived=False, private=True, mirror=False, default_branch="trunk")
            return 201, self.repository
        if path.endswith("/branch_protections"):
            if method == "POST":
                self.protection = payload
                return 201, payload
            return 200, [self.protection] if self.protection else []
        if path.startswith(f"/repos/{self.repo}/branches/"):
            name = path.rsplit("/", 1)[1]
            return 200, {"name": name, "protected": bool(self.protection)}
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
        return json.loads(tools.factory_migrate_repository(dict(source_url=repo, **kwargs)))

    return request, forge, kb


def test_migration_imports_protects_and_reuses_without_cards(launch):
    request, forge, kb = launch
    first = request("https://github.com/owner/project/")
    repeated = request(forge.origin)
    assert first["imported"] is True
    assert repeated["imported"] is False
    assert first["repo"] == forge.repo
    assert not kb.cards
    assert forge.protection["rule_name"] == "trunk"
    assert forge.protection["enable_push"] is False
    assert forge.protection["required_approvals"] == 1
    assert forge.calls.count(("POST", "/repos/migrate")) == 1


def test_onboarding_is_explicit_after_migration_and_never_imports(launch):
    request, forge, kb = launch
    rejected = json.loads(tools.factory_launch_workflow({
        "template_id": "repo-onboarding", "repo": forge.origin,
        "summary": "Prepare project", "auto_dispatch": False,
    }))
    assert "Migrate external URLs separately" in rejected["error"]
    assert not forge.calls and not kb.cards
    request(forge.origin)
    calls_before = list(forge.calls)
    result = json.loads(tools.factory_launch_workflow({
        "template_id": "repo-onboarding", "repo": forge.repo,
        "summary": "Prepare project", "auto_dispatch": False,
    }))
    assert result["cards"][0]["completion_contract"] == forge.repo
    assert "Draft PR" in result["cards"][0]["body"]
    assert forge.calls[:len(calls_before)] == calls_before
    assert {method for method, _ in forge.calls[len(calls_before):]} == {"GET"}  # verification is read-only
    assert len(kb.cards) == 1


def test_onboarding_retries_after_permissions_are_fixed_and_rejects_collisions(launch):
    request, forge, kb = launch
    forge.engineer_can_push = False
    assert "engineer" in request(forge.origin)["error"]
    assert not kb.cards
    forge.engineer_can_push = True
    assert request(forge.origin)["repo"] == forge.repo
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


def test_migration_is_lead_only(launch, monkeypatch):
    request, forge, kb = launch
    monkeypatch.setattr(tools, "is_lead_profile", lambda: False)
    assert "restrita" in request(forge.origin)["error"]
    assert not forge.calls and not kb.cards


def test_migration_cannot_be_run_by_worker_directly(launch, monkeypatch):
    request, forge, kb = launch
    monkeypatch.setattr(onboarding, "current_role", lambda: "engineer")
    with pytest.raises(PermissionError):
        boards.migrate_repository(boards.FactoryContext(), source_url=forge.origin)
    assert not forge.calls and not kb.cards


def test_migration_http_route_and_csrf(launch, monkeypatch):
    import importlib.util
    from pathlib import Path
    from fastapi import FastAPI
    from fastapi.testclient import TestClient

    request, forge, kb = launch
    spec = importlib.util.spec_from_file_location("test_migration_api", Path(__file__).resolve().parents[1] / "plugin/dashboard/plugin_api.py")
    api = importlib.util.module_from_spec(spec)
    import sys
    monkeypatch.setitem(sys.modules, spec.name, api)
    spec.loader.exec_module(api)
    monkeypatch.setattr(api, "cp", tools.cp)
    monkeypatch.setattr(api, "_ctx", lambda: tools._panel_ctx(None))
    app = FastAPI()
    app.include_router(api.router)
    with TestClient(app) as client:
        denied = client.post("/workflows/migrate", json={"source_url": forge.origin}, headers={"Origin": "https://attacker.example"})
        assert denied.status_code == 403 and not forge.calls
        result = client.post("/workflows/migrate", json={"source_url": forge.origin})
        assert result.status_code == 200 and result.json()["repo"] == forge.repo
        assert not kb.cards
        rejected = client.post("/workflows/launch", json={"template_id": "repo-onboarding", "repo": forge.origin, "summary": "Onboard"})
        assert rejected.status_code == 400 and not kb.cards


def test_migration_does_not_require_kanban_or_dispatch(launch, monkeypatch):
    request, forge, kb = launch
    def forbidden(*args, **kwargs):
        raise AssertionError("Migration must not access Kanban or the dispatcher")
    monkeypatch.setattr(boards, "_kanban", forbidden)
    monkeypatch.setattr(boards, "_read_dispatcher_config", forbidden)
    assert request(forge.origin)["imported"] is True
    assert not kb.cards


def test_migration_rejects_non_forgejo_adapter(launch, monkeypatch):
    request, forge, kb = launch
    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "github")
    assert "Forgejo adapter" in request(forge.origin)["error"]
    assert not forge.calls and not kb.cards
