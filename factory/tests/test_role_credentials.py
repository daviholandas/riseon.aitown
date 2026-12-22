"""Per-role forge identities and least-privilege sandbox secrets (separation of duties at credential level)."""
from __future__ import annotations

import logging
import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

from plugin.forge import credentials as cred  # noqa: E402
from plugin.forge import ForgejoClient  # noqa: E402
from test_sandbox_backend import _load_v0236_sandbox_module  # noqa: E402

ALL_SECRETS = {
    "OPENAI_API_KEY": "sk-proj-" + "a" * 40,
    "ANTHROPIC_API_KEY": "sk-ant-" + "b" * 40,
    "GOOGLE_API_KEY": "AIza" + "c" * 35,
    "GEMINI_API_KEY": "gemini-test-only",
    "KILOCODE_API_KEY": "kilocode-test-only",
    "FIRECRAWL_API_KEY": "firecrawl-test-only",
    "TELEGRAM_BOT_TOKEN": "123456789:AA" + "d" * 33,
    "HERMES_DASHBOARD_PASSWORD": "dash-pass",
    "AITOWN_WOODPECKER_TOKEN": "wp-token",
    "AITOWN_GITHUB_APP_TOKEN": "ghs_app",
    "AITOWN_GITHUB_TOKEN": "ghp_legacy_write",
    "AITOWN_FORGEJO_TOKEN": "fj-legacy-shared",
    "AITOWN_FORGEJO_LEAD_TOKEN": "fj-lead",
    "AITOWN_FORGEJO_ENGINEER_TOKEN": "fj-engineer-write",
    "AITOWN_FORGEJO_REVIEWER_TOKEN": "fj-reviewer-read",
    "AITOWN_GITHUB_ENGINEER_TOKEN": "gh-engineer-write",
    "AITOWN_GITHUB_REVIEWER_TOKEN": "gh-reviewer-read",
    "AITOWN_GITHUB_LEAD_TOKEN": "gh-lead",
    "AITOWN_FORGE_PROVIDER": "forgejo",
    "AITOWN_FORGEJO_URL": "https://forge.example.com",
}


@pytest.fixture(autouse=True)
def _reset_warnings():
    cred._WARNED.clear()
    yield
    cred._WARNED.clear()


# ------------------------------------------------------------------ plugin: token per acting profile
@pytest.mark.parametrize("role,expected", [
    ("architect-lead", "fj-lead"), ("engineer", "fj-engineer-write"), ("reviewer", "fj-reviewer-read"),
])
def test_plugin_picks_the_acting_roles_forgejo_token(role, expected):
    tok, var = cred.resolve_forgejo_token(role, ALL_SECRETS)
    assert tok == expected and var == cred.FORGEJO_ROLE_TOKEN_ENV[role]


def test_current_role_from_launcher_pin_and_hermes_home_and_unknown_defaults_to_lead():
    assert cred.current_role({"HERMES_PROFILE_NAME": "Reviewer"}) == "reviewer"
    assert cred.current_role({"HERMES_PROFILE": "engineer"}) == "engineer"
    assert cred.current_role({"HERMES_HOME": "/var/lib/aitown/hermes-home/profiles/engineer"}) == "engineer"
    # Unknown/default profiles act as the read-mostly lead identity, never as a writer.
    assert cred.current_role({"HERMES_PROFILE_NAME": "default"}) == "architect-lead"
    assert cred.current_role({}) == "architect-lead"


def test_forgejo_client_uses_profile_token_and_explicit_token_wins(monkeypatch):
    for k, v in ALL_SECRETS.items():
        monkeypatch.setenv(k, v)
    monkeypatch.setenv("HERMES_PROFILE_NAME", "reviewer")
    seen = []

    def req(method, url, headers=None, payload=None, timeout=20):
        seen.append(headers["Authorization"])
        return 200, []

    client = ForgejoClient(requester=req)
    assert client.pr_files("example-org/app", 1) == []
    assert seen[-1] == "token fj-reviewer-read"
    monkeypatch.setenv("HERMES_PROFILE_NAME", "engineer")
    client.pr_files("example-org/app", 1)
    assert seen[-1] == "token fj-engineer-write"  # resolved per call, multiplex-safe
    client.pr_files("example-org/app", 1, token="explicit")
    assert seen[-1] == "token explicit"
    # In the Hub this value is the gateway placeholder, independent of the acting role.
    assert client._effective_wp_token() == "wp-token"


def test_legacy_token_fallback_warns_once(monkeypatch, caplog):
    env = {"AITOWN_FORGEJO_TOKEN": "fj-legacy-shared"}
    with caplog.at_level(logging.WARNING, logger=cred.LOG.name):
        assert cred.resolve_forgejo_token("engineer", env) == ("fj-legacy-shared", "AITOWN_FORGEJO_TOKEN")
        assert cred.resolve_forgejo_token("engineer", env)[0] == "fj-legacy-shared"
    warnings = [r for r in caplog.records if "deprecated" in r.getMessage()]
    assert len(warnings) == 1
    assert "AITOWN_FORGEJO_ENGINEER_TOKEN" in warnings[0].getMessage()
    # A role token always wins over the legacy one.
    assert cred.resolve_forgejo_token("engineer", {**env, "AITOWN_FORGEJO_ENGINEER_TOKEN": "new"}) == (
        "new", "AITOWN_FORGEJO_ENGINEER_TOKEN")
    assert cred.resolve_forgejo_token("reviewer", {}) == ("", "")


def test_github_role_token_precedes_legacy_chain(monkeypatch):
    from plugin.forge import github

    for k in ("AITOWN_GITHUB_APP_TOKEN_FILE", "RISEON_GITHUB_APP_TOKEN_FILE"):
        monkeypatch.delenv(k, raising=False)
    monkeypatch.setenv("AITOWN_GITHUB_READ_TOKEN", "legacy-read")
    monkeypatch.setenv("AITOWN_GITHUB_REVIEWER_TOKEN", "gh-reviewer-read")
    monkeypatch.setenv("HERMES_PROFILE_NAME", "reviewer")
    assert github.resolve_github_token_with_source() == ("gh-reviewer-read", "env:AITOWN_GITHUB_REVIEWER_TOKEN")
    monkeypatch.setenv("HERMES_PROFILE_NAME", "engineer")  # no engineer token set -> legacy chain
    assert github.resolve_github_token_with_source()[0] == "legacy-read"


# ------------------------------------------------------------------ sandbox: what each role may receive
def test_sandbox_and_plugin_role_tables_agree(monkeypatch):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    assert mod.ROLES == cred.ROLES and mod.LEAD_ROLE == cred.LEAD
    for role in ("engineer", "reviewer"):
        assert mod.ROLE_SANDBOX_TOKEN_SOURCES[role]["AITOWN_FORGE_TOKEN"] == cred.FORGEJO_ROLE_TOKEN_ENV[role]
        assert mod.ROLE_SANDBOX_TOKEN_SOURCES[role]["GITHUB_TOKEN"] == cred.GITHUB_ROLE_TOKEN_ENV[role]
    assert mod.ROLE_SANDBOX_TOKEN_SOURCES[cred.LEAD] == {}


def test_each_sandbox_gets_only_its_own_forge_token(monkeypatch):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    eng = mod.build_sandbox_env("engineer", ALL_SECRETS)
    rev = mod.build_sandbox_env("reviewer", ALL_SECRETS)
    lead = mod.build_sandbox_env("architect-lead", ALL_SECRETS)
    assert eng == {
        "GIT_TERMINAL_PROMPT": "0",
        "AITOWN_FORGE_PROVIDER": "forgejo", "AITOWN_FORGEJO_URL": "https://forge.example.com",
        "AITOWN_FORGE_TOKEN": "fj-engineer-write", "GITHUB_TOKEN": "gh-engineer-write",
    }
    assert rev == {
        "GIT_TERMINAL_PROMPT": "0",
        "AITOWN_FORGE_PROVIDER": "forgejo", "AITOWN_FORGEJO_URL": "https://forge.example.com",
        "AITOWN_FORGE_TOKEN": "fj-reviewer-read", "GITHUB_TOKEN": "gh-reviewer-read",
    }
    # The orchestrator's scratch sandbox is credential-free; unknown callers fail closed the same way.
    assert lead == {
        "GIT_TERMINAL_PROMPT": "0",
        "AITOWN_FORGE_PROVIDER": "forgejo", "AITOWN_FORGEJO_URL": "https://forge.example.com",
    }
    assert mod.build_sandbox_env("", ALL_SECRETS) == lead
    assert mod.build_sandbox_env("nope", ALL_SECRETS) == lead


def test_reviewer_sandbox_never_receives_a_write_token(monkeypatch):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    writers = {ALL_SECRETS[k] for k in (
        "AITOWN_FORGEJO_ENGINEER_TOKEN", "AITOWN_GITHUB_ENGINEER_TOKEN", "AITOWN_GITHUB_TOKEN",
        "AITOWN_FORGEJO_TOKEN", "AITOWN_GITHUB_APP_TOKEN", "AITOWN_FORGEJO_LEAD_TOKEN")}
    # Even with only write-capable credentials present, the reviewer gets nothing.
    only_writers = {k: v for k, v in ALL_SECRETS.items() if "REVIEWER" not in k}
    env = mod.build_sandbox_env("reviewer", only_writers)
    assert not (set(env.values()) & writers)
    assert "AITOWN_FORGE_TOKEN" not in env and "GITHUB_TOKEN" not in env
    # Tampering with the table to point the reviewer at a write credential is refused.
    monkeypatch.setitem(mod.ROLE_SANDBOX_TOKEN_SOURCES["reviewer"], "AITOWN_FORGE_TOKEN", "AITOWN_FORGEJO_ENGINEER_TOKEN")
    with pytest.raises(RuntimeError, match="write-capable"):
        mod.build_sandbox_env("reviewer", ALL_SECRETS)


@pytest.mark.parametrize("role", ["architect-lead", "engineer", "reviewer", "", "unknown"])
def test_no_sandbox_receives_gateway_dashboard_or_app_secrets(monkeypatch, role):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    env = mod.build_sandbox_env(role, ALL_SECRETS)
    forbidden_values = {ALL_SECRETS[k] for k in (
        "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GOOGLE_API_KEY", "TELEGRAM_BOT_TOKEN",
        "GEMINI_API_KEY", "KILOCODE_API_KEY", "FIRECRAWL_API_KEY",
        "HERMES_DASHBOARD_PASSWORD", "AITOWN_WOODPECKER_TOKEN", "AITOWN_GITHUB_APP_TOKEN")}
    assert not (set(env.values()) & forbidden_values)
    assert set(env) <= mod.ALLOWED_SANDBOX_ENV_NAMES
    assert not any(n for n in env if "WOODPECKER" in n or "API_KEY" in n or "TELEGRAM" in n)


def test_forwarding_sources_never_match_the_secret_denylist(monkeypatch):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    for mapping in mod.ROLE_SANDBOX_TOKEN_SOURCES.values():
        for host_name in mapping.values():
            assert not mod._NEVER_FORWARD_SOURCES.search(host_name), host_name


@pytest.mark.parametrize("source", [
    "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GOOGLE_API_KEY", "GEMINI_API_KEY", "KILOCODE_API_KEY",
    "TELEGRAM_BOT_TOKEN", "AITOWN_WOODPECKER_TOKEN", "FIRECRAWL_API_KEY",
])
def test_gateway_secret_cannot_be_remapped_as_a_forge_token(monkeypatch, source):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    monkeypatch.setitem(mod.ROLE_SANDBOX_TOKEN_SOURCES["engineer"], "AITOWN_FORGE_TOKEN", source)
    with pytest.raises(RuntimeError, match="refusing to forward"):
        mod.build_sandbox_env("engineer", ALL_SECRETS)


def test_exec_sends_role_env_through_broker_exec_request_only(monkeypatch):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    calls = []

    class FakeBroker:
        def is_available(self):
            return True

        def request(self, method, path, payload=None, timeout=60.0):
            calls.append((method, path, payload))
            if path == "/v1/sandboxes":
                return 201, {"id": "sbx-1"}
            return 200, {"stdout": "", "stderr": "", "exit_code": 0}

    env = mod.DockerGVisorEnvironment("/workspaces", 60, task_id="card-1", broker=FakeBroker(), env=ALL_SECRETS, role="reviewer")
    env.execute("git fetch")
    create = next(p for m, path, p in calls if path == "/v1/sandboxes")
    assert "env" not in create, "credentials must not be baked into the container at creation"
    exec_payload = calls[-1][2]
    assert exec_payload["env"]["AITOWN_FORGE_TOKEN"] == "fj-reviewer-read"
    assert "fj-engineer-write" not in str(calls)
    assert "sk-proj-" not in str(calls) and "wp-token" not in str(calls)

    calls.clear()
    lead = mod.DockerGVisorEnvironment("/workspaces", 60, task_id="x", broker=FakeBroker(), env=ALL_SECRETS, role="architect-lead")
    lead.execute("ls")
    assert "AITOWN_FORGE_TOKEN" not in calls[-1][2]["env"]


def test_role_is_detected_from_the_profile_environment(monkeypatch):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    assert mod.resolve_sandbox_role({"HERMES_PROFILE_NAME": "reviewer"}) == "reviewer"
    assert mod.resolve_sandbox_role({"HERMES_HOME": "/x/profiles/engineer"}) == "engineer"
    assert mod.resolve_sandbox_role({"HERMES_PROFILE": "architect-lead"}) == "architect-lead"
    assert mod.resolve_sandbox_role({}) == ""


def test_lead_gets_its_own_sandbox_namespace(monkeypatch):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    cfg = {"sandbox_mode": "docker-gvisor"}
    assert mod.resolve_sandbox_route("default", env={}, execution_cfg=cfg, role="architect-lead")["task_id"] == "architect-lead"
    assert mod.resolve_sandbox_route("sess-9", env={}, execution_cfg=cfg, role="architect-lead")["task_id"] == "lead-sess-9"
    # Idempotent across the aitown-sandbox -> docker-gvisor provider chain.
    again = mod.resolve_sandbox_route("lead-sess-9", env={}, execution_cfg=cfg, role="architect-lead")["task_id"]
    assert again == "lead-sess-9"
    # Workers keep their card ids untouched.
    assert mod.resolve_sandbox_route("card-9", env={}, execution_cfg=cfg, role="engineer")["task_id"] == "card-9"


def test_sandbox_env_strips_trailing_slash_from_forgejo_url(monkeypatch):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    env = mod.build_sandbox_env("engineer", {"AITOWN_FORGEJO_URL": "https://forge.example.test//"})
    assert env["AITOWN_FORGEJO_URL"] == "https://forge.example.test"


@pytest.mark.parametrize("status", [200, 403])
def test_forge_probe_checks_sandbox_role_tokens(tmp_path, monkeypatch, status):
    from plugin import control_panel as cp
    from test_control_panel import _make_ctx

    monkeypatch.setenv("AITOWN_FORGEJO_URL", "https://forge.example.test")
    for role in ("LEAD", "ENGINEER", "REVIEWER"):
        monkeypatch.setenv(f"AITOWN_FORGEJO_{role}_TOKEN", f"tok-{role.lower()}")
    monkeypatch.setattr(cp.fp, "observer_available", lambda: False)
    seen = []

    def fake(method, url, token, payload=None, timeout=20):
        seen.append((url.rsplit("/api/v1", 1)[1], token))
        return (status if token == "tok-reviewer" and url.endswith("/user") else 200), {}

    monkeypatch.setattr(cp.fp, "_http_json", fake)
    forge = cp.run_probes(_make_ctx(tmp_path))["probes"]["forge"]
    assert ("/user", "tok-engineer") in seen and ("/user", "tok-reviewer") in seen
    assert forge["ok"] is (status == 200)
    if status == 403:
        assert "read:organization" in forge["detail"] and "bootstrap-forgejo" in forge["detail"]
        assert "tok-reviewer" not in forge["detail"]


def test_missing_forgejo_url_with_forge_token_logs_warning_without_token(monkeypatch, caplog):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    with caplog.at_level(logging.WARNING, logger=mod.logger.name):
        env = mod.build_sandbox_env("engineer", {"AITOWN_FORGEJO_ENGINEER_TOKEN": "fj-eng"})
    assert env == {"GIT_TERMINAL_PROMPT": "0", "AITOWN_FORGE_TOKEN": "fj-eng"}
    assert any("AITOWN_FORGEJO_URL is missing" in r.getMessage() for r in caplog.records)
    assert all("fj-eng" not in r.getMessage() for r in caplog.records)
