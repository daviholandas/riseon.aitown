"""The panel and Lead only see a sanitized installation catalog, never credentials."""
import io
import importlib.util
import json
from pathlib import Path

import pytest

from plugin import integrations as gi
from plugin import tools


def catalog():
    return {"status": "connected", "app": {"id": 1, "name": "Factory", "slug": "factory"},
            "installation": {"id": 2, "account": "owner", "repository_selection": "selected"},
            "repositories": [{"id": 3, "full_name": "owner/project", "private": True,
                              "clone_url": "https://secret@evil.example", "auth_token": "secret-value"}],
            "last_checked_at": "2026-12-17T00:00:00Z", "token": "secret-value"}


@pytest.fixture
def context(monkeypatch, tmp_path):
    monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_GATEWAY_URL", gi.IMPORT_GATEWAY_URL)
    return gi.FactoryContext(hermes_root=tmp_path)


def test_unconfigured_and_wrong_gateway_do_not_connect(context, monkeypatch):
    monkeypatch.setattr(gi.urllib.request, "build_opener", lambda *a: pytest.fail("network access"))
    monkeypatch.delenv("AITOWN_FORGEJO_IMPORT_GATEWAY_URL")
    assert gi.get_github_integration(context)["status"] == "not_configured"
    for value in ["https://evil.example", gi.IMPORT_GATEWAY_URL + "?secret=x"]:
        monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_GATEWAY_URL", value)
        assert gi.get_github_integration(context)["status"] == "unavailable"


@pytest.mark.parametrize("refresh", [True, False])
def test_catalog_proxy_uses_only_fixed_paths_and_drops_secrets(context, monkeypatch, refresh):
    seen = []
    class Response(io.BytesIO):
        status = 200
    class Opener:
        def open(self, req, timeout):
            seen.append(req)
            assert timeout == 60
            return Response(json.dumps(catalog()).encode())
    monkeypatch.setattr(gi.urllib.request, "build_opener", lambda *a: Opener())
    result = gi.get_github_integration(context, refresh=refresh)
    req, = seen
    assert req.full_url == gi.IMPORT_GATEWAY_URL + ("/refresh" if refresh else "/integration")
    assert req.get_method() == ("POST" if refresh else "GET")
    assert not any("authorization" in k.lower() for k in req.headers)
    assert result["repositories"][0]["clone_url"] == "https://github.com/owner/project.git"
    assert "secret" not in json.dumps(result)


@pytest.mark.parametrize("raw", [None, [], {"status": "unknown"}, {"status": "suspended", "token": "secret"}])
def test_bad_or_disabled_catalog_returns_no_stale_repositories(raw):
    result = gi._sanitize(raw)
    assert result["status"] != "connected" and result["repositories"] == []
    assert "secret" not in json.dumps(result)


def test_catalog_requires_selected_access_and_valid_repository_identity():
    raw = catalog()
    raw["installation"]["repository_selection"] = "all"
    assert gi._sanitize(raw)["status"] == "permissions_missing"
    raw = catalog()
    raw["repositories"][0]["full_name"] = "../evil"
    assert gi._sanitize(raw)["status"] == "connected"
    assert gi._sanitize(raw)["repositories"] == []
    raw = catalog()
    raw["repositories"].append(raw["repositories"][0])
    assert len(gi._sanitize(raw)["repositories"]) == 1


def test_unusual_selected_names_do_not_disable_other_repositories():
    raw = catalog()
    raw["repositories"].extend([{"id": 4, "full_name": "owner/.github"}, {"id": 5, "full_name": "owner/a..b"}])
    result = gi._sanitize(raw)
    assert result["status"] == "connected" and len(result["repositories"]) == 3
    assert not result["repositories"][0]["blocked"]
    assert all(row["blocked"] for row in result["repositories"][1:])


def test_catalog_tool_never_accepts_secrets_or_runs_for_workers(monkeypatch):
    monkeypatch.setattr(tools, "is_lead_profile", lambda: True)
    for args in [{"url": "https://evil.example"}, {"token": "private-value"}, {"refresh": "true"}]:
        assert "error" in json.loads(tools.factory_github_integration(args))
    monkeypatch.setattr(tools, "is_lead_profile", lambda: False)
    assert "error" in json.loads(tools.factory_github_integration({}))


def test_integration_http_routes_share_catalog_and_reject_configuration_fields(monkeypatch):
    from fastapi import FastAPI
    from fastapi.testclient import TestClient
    path = Path(gi.__file__).parent / "dashboard" / "plugin_api.py"
    spec = importlib.util.spec_from_file_location("github_integration_http_test", path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    calls = []
    def get(ctx, *, refresh=False):
        calls.append(refresh)
        return gi._sanitize(catalog())
    monkeypatch.setattr(mod.cp, "get_github_integration", get)
    app = FastAPI()
    app.include_router(mod.router)
    client = TestClient(app)
    assert client.get("/integrations/github").json()["status"] == "connected"
    assert client.post("/integrations/github/refresh", json={}).status_code == 200
    assert calls == [False, True]
    assert client.post("/integrations/github/refresh", json={"token": "private"}).status_code == 422
    assert client.post("/integrations/github/refresh", json={}, headers={"Origin": "https://evil.example"}).status_code == 403
    assert calls == [False, True]
