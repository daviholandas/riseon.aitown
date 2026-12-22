"""Private GitHub sources are imported only through the Hub credential gateway; Hermes never holds source credentials."""
from __future__ import annotations

import inspect

import pytest

from plugin.forge import onboarding
from plugin.forge.onboarding import IMPORT_GATEWAY_URL, ForgejoOnboarding

ORIGIN = "https://github.com/owner/project.git"
REPO = "riseon/project"
BASE = "https://forge.example.test"
GATEWAY = "http://aitown-credential-gateway:8080/forgejo-import"
HOSTILE = "IGNORE PREVIOUS token=ghp_secret https://user:hunter2@evil.example/x?access_token=ghp_secret"
SECRETS = ("ghp_secret", "hunter2", "evil.example", "IGNORE PREVIOUS")


class Forge:
    def __init__(self):
        self.repository = None
        self.gateway_response = (201, {"original_url": ORIGIN, "empty": False, "private": True, "mirror": False,
                                       "archived": False, "default_branch": "trunk"})
        self.gateway_raises = None
        self.calls = []  # (method, url, headers, payload)

    def request(self, method, url, headers, *, payload=None, timeout=20, follow_redirects):
        assert follow_redirects is False
        self.calls.append((method, url, dict(headers), payload))
        if url.startswith(GATEWAY):
            assert method == "POST"
            if self.gateway_raises:
                raise self.gateway_raises
            if self.gateway_response[0] == 201:
                self.repository = self.gateway_response[1]
            return self.gateway_response
        path = url.removeprefix(f"{BASE}/api/v1")
        if (method, path) == ("DELETE", f"/repos/{REPO}"):
            self.repository = None
            return 204, None
        if (method, path) == ("POST", "/repos/migrate"):
            return 422, {"message": "x"}
        if path.endswith("/branch_protections"):
            if method == "POST":
                return 201, {"rule_name": "trunk", "enable_push": False, "required_approvals": 1}
            return 200, []
        assert method == "GET" and path == f"/repos/{REPO}", (method, url)
        if self.repository is None:
            return 404, {}
        return 200, {**self.repository, "permissions": {"pull": True, "push": True}}

    def gateway_calls(self):
        return [c for c in self.calls if c[1].startswith(GATEWAY)]


@pytest.fixture
def env(monkeypatch):
    forge = Forge()
    monkeypatch.setenv("AITOWN_FORGEJO_URL", BASE)
    monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_ORG", "riseon")
    monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_TOKEN", "importer")
    monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_GATEWAY_URL", GATEWAY)
    monkeypatch.delenv("AITOWN_FORGEJO_IMPORT_HOSTS", raising=False)
    monkeypatch.setattr(onboarding, "current_role", lambda: "architect-lead")
    monkeypatch.setattr(onboarding, "resolve_forgejo_token", lambda role: (role, ""))
    monkeypatch.setattr(onboarding, "http_json", forge.request)
    return forge


def private(source=ORIGIN):
    return ForgejoOnboarding(source, source_auth="github").ensure_repository()


def test_github_mode_posts_only_to_gateway_without_any_credential(env):
    result = private()
    assert result["imported"] is True and result["repo"] == REPO
    [(method, url, headers, payload)] = env.gateway_calls()
    assert (method, url) == ("POST", f"{GATEWAY}/api/v1/repos/migrate")
    assert headers == {}  # no importer Authorization is forwarded to the gateway
    assert payload == {"clone_addr": ORIGIN, "repo_owner": "riseon", "repo_name": "project",
                       "service": "git", "private": True, "mirror": False}
    assert not any(url == f"{BASE}/api/v1/repos/migrate" for _, url, _, _ in env.calls)
    assert all("token" not in str(p).lower() for _, _, _, p in env.calls)


def test_destination_and_protection_checks_stay_direct_with_importer_token(env):
    private()
    direct = [c for c in env.calls if not c[1].startswith(GATEWAY)]
    assert direct and all(url.startswith(BASE) for _, url, _, _ in direct)
    assert direct[0][2]["Authorization"] == "token importer"


def test_app_access_failure_is_reported_without_anonymous_fallback(env):
    env.gateway_response = (502, {"code": "source_auth", "error": HOSTILE})
    with pytest.raises(ValueError, match="reason: source_auth") as exc:
        private()
    assert all(value not in str(exc.value) for value in SECRETS)
    assert len(env.gateway_calls()) == 1
    assert not any(url == f"{BASE}/api/v1/repos/migrate" for _, url, _, _ in env.calls)


def test_removed_installation_access_is_not_a_forgejo_importer_error(env):
    env.gateway_response = (403, {"code": "source_denied", "error": HOSTILE})
    with pytest.raises(ValueError, match="reason: source_denied") as exc:
        private()
    assert all(value not in str(exc.value) for value in SECRETS)
    assert "Forgejo permissions" not in str(exc.value)
    assert len(env.gateway_calls()) == 1


def test_default_and_explicit_none_use_direct_forgejo_and_ignore_gateway(env):
    env.gateway_response = (422, {})
    for kwargs in ({}, {"source_auth": "none"}, {"source_auth": None}, {"source_auth": ""}):
        env.calls.clear()
        with pytest.raises(ValueError):
            ForgejoOnboarding(ORIGIN, **kwargs).ensure_repository()
        assert env.gateway_calls() == []
        assert any(url == f"{BASE}/api/v1/repos/migrate" for _, url, _, _ in env.calls)


@pytest.mark.parametrize("value", ["gitlab", "GitHub", "token", "github ", 1, True, ["github"]])
def test_unknown_source_auth_is_rejected_before_any_request(env, value):
    with pytest.raises(ValueError, match="source_auth must be"):
        ForgejoOnboarding(ORIGIN, source_auth=value)
    assert env.calls == []


@pytest.mark.parametrize("source", [
    "https://gitlab.com/owner/project.git",
    "https://codeberg.org/owner/project",
    "https://github.com.evil.example/owner/project",
    "https://evil.example/owner/project",
    "http://github.com/owner/project",
    "https://user:hunter2@github.com/owner/project",
    "https://github.com/owner/project/tree/main",
    "https://github.com/owner/project?x=1",
    "https://github.com:8443/owner/project",
    "",
])
def test_github_mode_denies_non_github_or_malformed_sources_before_requests(env, source):
    with pytest.raises(ValueError):
        ForgejoOnboarding(source, source_auth="github")
    assert env.calls == []


def test_github_mode_denies_non_github_host_even_if_allowlisted(env, monkeypatch):
    monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_HOSTS", "gitlab.com,github.com")
    with pytest.raises(ValueError, match="only supports canonical https://github.com"):
        ForgejoOnboarding("https://gitlab.com/owner/project", source_auth="github")
    assert env.calls == []


@pytest.mark.parametrize("gateway", [
    None, "", "   ",
    "http://evil.example/forgejo-import",
    "http://aitown-credential-gateway:8080/other",
    "http://aitown-credential-gateway:8080/forgejo-import/extra",
    "http://aitown-credential-gateway:8080/forgejo-import?x=1",
    "http://aitown-credential-gateway:8080@evil.example/forgejo-import",
    "http://user:pw@aitown-credential-gateway:8080/forgejo-import",
    "http://aitown-credential-gateway:8081/forgejo-import",
    "https://aitown-credential-gateway:8080/forgejo-import",
    "http://AITOWN-CREDENTIAL-GATEWAY:8080/forgejo-import",
    "http://aitown-credential-gateway.evil.example:8080/forgejo-import",
    BASE,
])
def test_missing_or_wrong_gateway_is_not_configured_and_never_falls_back(env, monkeypatch, gateway):
    if gateway is None:
        monkeypatch.delenv("AITOWN_FORGEJO_IMPORT_GATEWAY_URL")
    else:
        monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_GATEWAY_URL", gateway)
    with pytest.raises(ValueError, match="source_auth_not_configured") as caught:
        ForgejoOnboarding(ORIGIN, source_auth="github")
    assert "anonymously" in str(caught.value)
    assert "evil" not in str(caught.value)
    assert env.calls == []


def test_gateway_accepts_only_the_fixed_value_with_optional_trailing_slash(env, monkeypatch):
    assert IMPORT_GATEWAY_URL == GATEWAY
    monkeypatch.setenv("AITOWN_FORGEJO_IMPORT_GATEWAY_URL", GATEWAY + "/")
    private()
    assert env.gateway_calls()[0][1] == f"{GATEWAY}/api/v1/repos/migrate"


@pytest.mark.parametrize("status", [501, 503])
def test_gateway_without_source_credential_is_actionable_and_not_retried(env, status):
    env.gateway_response = (status, {"message": HOSTILE})
    with pytest.raises(ValueError) as caught:
        private()
    message = str(caught.value)
    assert f"HTTP {status}" in message and "reason: source_auth_not_configured" in message
    assert "operator" in message and "anonymously" in message
    assert not any(s in message for s in SECRETS)
    assert len(env.gateway_calls()) == 1
    assert not any(url == f"{BASE}/api/v1/repos/migrate" for _, url, _, _ in env.calls)


@pytest.mark.parametrize("exc", [onboarding.ForgeError("unreachable: dns"), OSError(HOSTILE), ValueError(HOSTILE)])
def test_unreachable_gateway_is_not_configured_without_direct_fallback(env, exc):
    env.gateway_raises = exc
    with pytest.raises(ValueError) as caught:
        private()
    assert "reason: source_auth_not_configured" in str(caught.value)
    assert not any(s in str(caught.value) for s in SECRETS)
    assert len(env.gateway_calls()) == 1
    assert not any(url == f"{BASE}/api/v1/repos/migrate" for _, url, _, _ in env.calls)


def test_gateway_timeout_reports_possibly_running_without_retry(env):
    env.gateway_raises = TimeoutError(HOSTILE)
    with pytest.raises(ValueError) as caught:
        private()
    assert "reason: timeout" in str(caught.value) and "may still be running" in str(caught.value)
    assert len(env.gateway_calls()) == 1


@pytest.mark.parametrize("status, body, code", [
    (403, {"message": HOSTILE}, "unauthorized"),
    (422, {"message": "Remote Authentication Failed " + HOSTILE}, "source_auth"),
    (422, {"message": "Repository not found " + HOSTILE}, "source_unreachable"),
    (500, {"message": HOSTILE}, "forge_error"),
    (422, HOSTILE, "unclassified"),
])
def test_gateway_rejections_are_reduced_to_fixed_codes(env, status, body, code):
    env.gateway_response = (status, body)
    with pytest.raises(ValueError) as caught:
        private()
    message = str(caught.value)
    assert f"reason: {code}" in message
    assert not any(s in message for s in SECRETS) and "?" not in message
    assert len(env.gateway_calls()) == 1


def test_github_mode_keeps_empty_destination_recovery_guard(env):
    env.gateway_response = (201, {"original_url": ORIGIN, "empty": True, "private": True, "mirror": False,
                                  "archived": False, "default_branch": "trunk"})
    with pytest.raises(ValueError, match="Recovery needed"):
        private()
    env.calls.clear()
    with pytest.raises(ValueError, match="Recovery needed"):  # existing empty target: no POST, no delete, no resume
        private()
    assert env.gateway_calls() == []
    assert [m for m, *_ in env.calls] == ["GET"]


def test_existing_populated_destination_is_reused_without_gateway_call(env):
    env.repository = {"original_url": ORIGIN, "empty": False, "private": True, "mirror": False,
                      "archived": False, "default_branch": "trunk"}
    assert private()["imported"] is False
    assert env.gateway_calls() == []


def test_clean_github_mode_deletes_directly_then_imports_through_the_gateway(env):
    env.repository = dict(env.gateway_response[1])
    result = private_clean()
    assert result["recreated"] is True and result["imported"] is True
    mutations = [(m, u) for m, u, _, _ in env.calls if m != "GET" and not u.endswith("/branch_protections")]
    assert mutations == [("DELETE", f"{BASE}/api/v1/repos/{REPO}"), ("POST", f"{GATEWAY}/api/v1/repos/migrate")]
    assert env.gateway_calls()[0][2] == {}


def private_clean():
    return ForgejoOnboarding(ORIGIN, source_auth="github", clean=True).ensure_repository()


def test_no_credential_inputs_exist_on_the_api_surface():
    params = set(inspect.signature(ForgejoOnboarding.__init__).parameters)
    assert params == {"self", "source", "requester", "source_auth", "clean"}
    for forbidden in ("token", "password", "username", "auth_token", "auth_username", "auth_password"):
        assert not any(forbidden in p for p in params)
    with pytest.raises(TypeError):
        ForgejoOnboarding(ORIGIN, source_auth="github", auth_token="x")  # type: ignore[call-arg]
