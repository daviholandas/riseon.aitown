"""Tests for credential-gateway placeholder sync, runtime check, and credential_pool OAuth detection."""
from __future__ import annotations

import importlib.util
import json
import stat
import subprocess
import sys
import types
from pathlib import Path

import pytest
import yaml

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

from plugin import gateway_env  # noqa: E402
from plugin import panel_core  # noqa: E402

_SCRIPTS_DIR = REPO / "scripts"
if str(_SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(_SCRIPTS_DIR))
import install_profiles as installer  # noqa: E402


def _full_gateway_env() -> dict[str, str]:
    ph = gateway_env.GATEWAY_PLACEHOLDER
    base = gateway_env.GATEWAY_URL_PREFIX
    return {
        "ANTHROPIC_API_KEY": ph,
        "ANTHROPIC_BASE_URL": f"{base}anthropic",
        "OPENAI_API_KEY": ph,
        "OPENAI_BASE_URL": f"{base}openai/v1",
        "KILOCODE_API_KEY": ph,
        "KILOCODE_BASE_URL": f"{base}kilocode",
        "MINIMAX_API_KEY": ph,
        "MINIMAX_BASE_URL": f"{base}minimax/anthropic",
        "ZAI_API_KEY": ph,
        "GLM_API_KEY": ph,
        "GLM_BASE_URL": f"{base}zai/api/coding/paas/v4",
        "GOOGLE_API_KEY": ph,
        "GEMINI_API_KEY": ph,
        "GEMINI_BASE_URL": f"{base}google",
        "FIRECRAWL_API_KEY": ph,
        "FIRECRAWL_API_URL": gateway_env.FIRECRAWL_GATEWAY_URL,
    }


def _make_home(tmp_path: Path) -> Path:
    home = tmp_path / "hermes-home"
    home.mkdir()
    for name in ("architect-lead", "engineer", "reviewer"):
        pdir = home / "profiles" / name
        pdir.mkdir(parents=True)
    return home


def test_is_gateway_placeholder_value_and_extract_strictness():
    valid = _full_gateway_env()
    assert len(valid) == len(gateway_env.GATEWAY_ALL_VARS)
    extracted = gateway_env.extract_gateway_env(valid)
    assert extracted == valid

    invalid_cases = [
        ("OPENAI_API_KEY", "sk-real-secret-value"),
        ("ANTHROPIC_API_KEY", "Bearer real-token"),
        ("GLM_API_KEY", "aitown-credential-gateway\nEVIL=1"),
        ("ZAI_API_KEY", " aitown-credential-gateway"),
        ("MINIMAX_BASE_URL", "https://api.minimax.io/anthropic"),
        ("GLM_BASE_URL", "http://aitown-credential-gateway:8080/"),
        ("KILOCODE_BASE_URL", "http://aitown-credential-gateway:8080/kilocode\nX=1"),
        ("FIRECRAWL_API_URL", "http://aitown-credential-gateway:8080/firecrawl"),
        ("FIRECRAWL_API_URL", "https://api.firecrawl.dev"),
        ("TELEGRAM_BOT_TOKEN", "0:aitown-credential-gateway"),
        ("AITOWN_WOODPECKER_TOKEN", "aitown-credential-gateway"),
        ("UNKNOWN_API_KEY", "aitown-credential-gateway"),
    ]
    for key, val in invalid_cases:
        assert not gateway_env.is_gateway_placeholder_value(key, val), f"should reject {key}={val!r}"
    assert gateway_env.extract_gateway_env(dict(invalid_cases)) == {}


def test_is_gateway_runtime_distinguishes_bootstrap_and_runtime():
    assert not gateway_env.is_gateway_runtime({})
    assert not gateway_env.is_gateway_runtime({
        "AITOWN_TELEGRAM_BOT_API_URL": "http://aitown-credential-gateway:8080/telegram",
    })
    assert gateway_env.is_gateway_runtime({
        "AITOWN_SKIP_FACTORY_BOOTSTRAP": "1",
        "AITOWN_WOODPECKER_URL": "http://aitown-credential-gateway:8080/woodpecker",
    })
    assert gateway_env.is_gateway_runtime({
        "AITOWN_SKIP_FACTORY_BOOTSTRAP": "1",
        "AITOWN_TELEGRAM_BOT_API_URL": "http://aitown-credential-gateway:8080/telegram",
    })
    assert gateway_env.is_gateway_runtime({
        "GLM_API_KEY": "aitown-credential-gateway",
    })


def test_sync_gateway_env_to_profiles_preserves_comments_mode_and_is_idempotent(tmp_path):
    home = _make_home(tmp_path)
    (home / ".env").write_text(
        "# root settings\nTELEGRAM_ALLOWED_USERS=123456\nexport TELEGRAM_HOME_CHANNEL=654321\n",
        encoding="utf-8",
    )
    (home / "profiles" / "engineer" / ".env").write_text(
        "# sandbox mode\nAITOWN_SANDBOX_MODE=docker-gvisor\n",
        encoding="utf-8",
    )
    (home / "profiles" / "reviewer" / ".env").write_text(
        "AITOWN_SANDBOX_MODE=docker-gvisor\n",
        encoding="utf-8",
    )
    env = {
        "GLM_API_KEY": "aitown-credential-gateway",
        "GLM_BASE_URL": "http://aitown-credential-gateway:8080/zai/api/coding/paas/v4",
        "ZAI_API_KEY": "aitown-credential-gateway",
        "MINIMAX_API_KEY": "aitown-credential-gateway",
        "MINIMAX_BASE_URL": "http://aitown-credential-gateway:8080/minimax/anthropic",
        "KILOCODE_API_KEY": "aitown-credential-gateway",
        "KILOCODE_BASE_URL": "http://aitown-credential-gateway:8080/kilocode",
        "FIRECRAWL_API_KEY": "aitown-credential-gateway",
        "FIRECRAWL_API_URL": "http://aitown-firecrawl:8080",
        "TELEGRAM_BOT_TOKEN": "0:aitown-credential-gateway",
        "OPENAI_API_KEY": "sk-should-never-be-copied",
    }

    changes = gateway_env.sync_gateway_env_to_profiles(home, environ=env)
    assert len(changes) == 4
    # Must never echo values
    joined = "\n".join(changes)
    assert "sk-should-never-be-copied" not in joined
    assert "http://" not in joined

    for pdir in (home, home / "profiles" / "architect-lead", home / "profiles" / "engineer", home / "profiles" / "reviewer"):
        env_file = pdir / ".env"
        assert env_file.is_file()
        assert stat.S_IMODE(env_file.stat().st_mode) == 0o600
        text = env_file.read_text(encoding="utf-8")
        assert "GLM_API_KEY=aitown-credential-gateway" in text
        assert "GLM_BASE_URL=http://aitown-credential-gateway:8080/zai/api/coding/paas/v4" in text
        assert "FIRECRAWL_API_URL=http://aitown-firecrawl:8080" in text
        assert "TELEGRAM_BOT_TOKEN" not in text
        assert "OPENAI_API_KEY" not in text

    root_text = (home / ".env").read_text(encoding="utf-8")
    assert "# root settings" in root_text
    assert "TELEGRAM_ALLOWED_USERS=123456" in root_text
    assert "export TELEGRAM_HOME_CHANNEL=654321" in root_text
    assert "AITOWN_SANDBOX_MODE=docker-gvisor" in (home / "profiles" / "engineer" / ".env").read_text(encoding="utf-8")

    # Idempotent second pass and clean drift report
    assert gateway_env.sync_gateway_env_to_profiles(home, environ=env) == []
    assert gateway_env.gateway_env_drift(home, environ=env) == []


def test_sync_prunes_only_stale_gateway_placeholders_and_skips_bootstrap(tmp_path):
    home = _make_home(tmp_path)
    rev_env = home / "profiles" / "reviewer" / ".env"
    rev_env.write_text(
        "\n".join([
            "AITOWN_SANDBOX_MODE=docker-gvisor",
            "MINIMAX_API_KEY=aitown-credential-gateway",
            "MINIMAX_BASE_URL=http://aitown-credential-gateway:8080/minimax/anthropic",
            "OPENAI_API_KEY=sk-operator-custom-value",
            "GLM_API_KEY=aitown-credential-gateway",
            "GLM_BASE_URL=http://aitown-credential-gateway:8080/zai/api/coding/paas/v4",
        ]) + "\n",
        encoding="utf-8",
    )

    # Bootstrap env (not a gateway runtime): strict no-op, must not prune anything
    assert gateway_env.sync_gateway_env_to_profiles(home, environ={}) == []
    assert gateway_env.gateway_env_drift(home, environ={}) == []
    assert "MINIMAX_API_KEY=aitown-credential-gateway" in rev_env.read_text(encoding="utf-8")

    # Runtime env with MINIMAX removed -> drift detected, then stale gateway placeholders pruned
    runtime_env = {
        "AITOWN_SKIP_FACTORY_BOOTSTRAP": "1",
        "AITOWN_WOODPECKER_URL": "http://aitown-credential-gateway:8080/woodpecker",
        "GLM_API_KEY": "aitown-credential-gateway",
        "GLM_BASE_URL": "http://aitown-credential-gateway:8080/zai/api/coding/paas/v4",
    }
    drift = gateway_env.gateway_env_drift(home, environ=runtime_env)
    assert any("reviewer: gateway env has stale key(s): MINIMAX_API_KEY, MINIMAX_BASE_URL" in d for d in drift)
    assert any("engineer: gateway env missing/mismatched key(s): GLM_API_KEY, GLM_BASE_URL" in d for d in drift)

    gateway_env.sync_gateway_env_to_profiles(home, environ=runtime_env)
    after = rev_env.read_text(encoding="utf-8")
    assert "MINIMAX_API_KEY" not in after
    assert "MINIMAX_BASE_URL" not in after
    assert "OPENAI_API_KEY=sk-operator-custom-value" in after
    assert "AITOWN_SANDBOX_MODE=docker-gvisor" in after
    assert gateway_env.gateway_env_drift(home, environ=runtime_env) == []


def test_sync_all_removed_in_gateway_runtime_prunes_stale_entries(tmp_path):
    home = _make_home(tmp_path)
    (home / "profiles" / "reviewer" / ".env").write_text(
        "GLM_API_KEY=aitown-credential-gateway\nGLM_BASE_URL=http://aitown-credential-gateway:8080/zai/api/coding/paas/v4\n",
        encoding="utf-8",
    )
    runtime_env = {
        "AITOWN_SKIP_FACTORY_BOOTSTRAP": "1",
        "AITOWN_WOODPECKER_URL": "http://aitown-credential-gateway:8080/woodpecker",
    }
    assert gateway_env.gateway_env_drift(home, environ=runtime_env)
    changes = gateway_env.sync_gateway_env_to_profiles(home, environ=runtime_env)
    assert any("reviewer:" in c and "removed stale GLM_API_KEY, GLM_BASE_URL" in c for c in changes)
    assert gateway_env.gateway_env_drift(home, environ=runtime_env) == []


def test_plugin_register_syncs_once_and_skips_worker_context(tmp_path, monkeypatch):
    import plugin as plugin_init

    home = _make_home(tmp_path)
    monkeypatch.setenv("HERMES_HOME", str(home))
    monkeypatch.setenv("GLM_API_KEY", "aitown-credential-gateway")
    monkeypatch.setenv("GLM_BASE_URL", "http://aitown-credential-gateway:8080/zai/api/coding/paas/v4")
    monkeypatch.delenv("HERMES_KANBAN_TASK_ID", raising=False)
    monkeypatch.setattr(plugin_init, "_gateway_env_synced", False)

    class _DummyCtx:
        def register_tool(self, **kwargs):
            pass

        def register_hook(self, *args, **kwargs):
            pass

    # Worker context (HERMES_PROFILE or worker HERMES_HOME) must skip sync
    monkeypatch.setenv("HERMES_PROFILE", "reviewer")
    plugin_init._ensure_gateway_env_synced()
    assert not (home / "profiles" / "reviewer" / ".env").exists()
    monkeypatch.delenv("HERMES_PROFILE", raising=False)
    monkeypatch.setenv("HERMES_HOME", str(home / "profiles" / "engineer"))
    plugin_init._ensure_gateway_env_synced()
    assert not (home / "profiles" / "reviewer" / ".env").exists()

    # Non-worker startup syncs once
    monkeypatch.setenv("HERMES_HOME", str(home))
    plugin_init.register(_DummyCtx())
    assert "GLM_API_KEY=aitown-credential-gateway" in (home / "profiles" / "reviewer" / ".env").read_text(encoding="utf-8")
    assert plugin_init._gateway_env_synced is True

    # Mutating file without resetting one-shot flag does not re-run inside same process
    (home / "profiles" / "reviewer" / ".env").write_text("", encoding="utf-8")
    plugin_init._ensure_gateway_env_synced()
    assert (home / "profiles" / "reviewer" / ".env").read_text(encoding="utf-8") == ""


def test_install_profiles_cli_sync_gateway_env_and_check_runtime(tmp_path, monkeypatch):
    home = _make_home(tmp_path)
    for name in ("architect-lead", "engineer", "reviewer"):
        (home / "profiles" / name / "config.yaml").write_text(
            "model:\n  provider: zai\n  default: glm-5.3\n",
            encoding="utf-8",
        )
    # engineer and reviewer must route through disjoint model families (check_runtime enforces it).
    (home / "profiles" / "engineer" / "config.yaml").write_text(
        "model:\n  provider: openai-codex\n  default: gpt-6.1-terra\n",
        encoding="utf-8",
    )
    env = {
        "PATH": "/usr/bin:/bin",
        "GLM_API_KEY": "aitown-credential-gateway",
        "GLM_BASE_URL": "http://aitown-credential-gateway:8080/zai/api/coding/paas/v4",
    }
    # Before sync: check-runtime fails due to gateway env drift
    pre = subprocess.run(
        [sys.executable, str(REPO / "scripts" / "install_profiles.py"), "check-runtime", "--hermes-home", str(home), "--json"],
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )
    assert pre.returncode == 1
    pre_data = json.loads(pre.stdout)
    assert pre_data["ok"] is False
    assert pre_data["runtime_probe"] == "skipped_no_hermes_runtime"
    assert pre_data["gateway_env_drift"]

    # sync-gateway-env converges
    sync = subprocess.run(
        [sys.executable, str(REPO / "scripts" / "install_profiles.py"), "sync-gateway-env", "--hermes-home", str(home), "--json"],
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )
    assert sync.returncode == 0
    sync_data = json.loads(sync.stdout)
    assert sync_data["ok"] is True
    assert len(sync_data["changes"]) == 4

    # After sync: check-runtime passes
    post = subprocess.run(
        [sys.executable, str(REPO / "scripts" / "install_profiles.py"), "check-runtime", "--hermes-home", str(home), "--json"],
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )
    assert post.returncode == 0
    post_data = json.loads(post.stdout)
    assert post_data["ok"] is True
    assert post_data["gateway_env_drift"] == []


def test_check_runtime_with_mocked_hermes_multiplex_scope(tmp_path, monkeypatch):
    home = _make_home(tmp_path)
    (home / "auth.json").write_text(
        json.dumps({"credential_pool": {"openai-codex": [{"auth_type": "oauth", "access_token": "tok"}]}}),
        encoding="utf-8",
    )
    (home / "profiles" / "architect-lead" / "config.yaml").write_text(
        "model:\n  provider: openai-codex\n  default: gpt-6.1-sol\n"
        "fallback_providers:\n  - provider: minimax\n    model: MiniMax-M4\n",
        encoding="utf-8",
    )
    (home / "profiles" / "engineer" / "config.yaml").write_text(
        "model:\n  provider: openai-codex\n  default: gpt-6.1-terra\n"
        "fallback_providers:\n  - provider: minimax\n    model: MiniMax-M4\n",
        encoding="utf-8",
    )
    (home / "profiles" / "reviewer" / "config.yaml").write_text(
        "model:\n  provider: zai\n  default: glm-5.4\n"
        "fallback_providers:\n  - provider: kilocode\n    model: qwen/qwen3.8-flash\n",
        encoding="utf-8",
    )

    monkeypatch.setenv("GLM_API_KEY", "aitown-credential-gateway")
    monkeypatch.setenv("GLM_BASE_URL", "http://aitown-credential-gateway:8080/zai/api/coding/paas/v4")
    monkeypatch.setenv("MINIMAX_API_KEY", "aitown-credential-gateway")
    monkeypatch.setenv("MINIMAX_BASE_URL", "http://aitown-credential-gateway:8080/minimax/anthropic")
    monkeypatch.setenv("KILOCODE_API_KEY", "aitown-credential-gateway")
    monkeypatch.setenv("KILOCODE_BASE_URL", "http://aitown-credential-gateway:8080/kilocode")
    monkeypatch.setenv("FIRECRAWL_API_KEY", "aitown-credential-gateway")
    monkeypatch.setenv("FIRECRAWL_API_URL", "http://aitown-firecrawl:8080")
    gateway_env.sync_gateway_env_to_profiles(home)

    state = {"multiplex": False, "scope": {}}

    fake_secret_scope = types.ModuleType("agent.secret_scope")
    fake_secret_scope.is_multiplex_active = lambda: state["multiplex"]
    fake_secret_scope.set_multiplex_active = lambda flag: state.__setitem__("multiplex", bool(flag))
    fake_secret_scope.build_profile_secret_scope = lambda pdir: gateway_env._parse_dotenv_lines(Path(pdir) / ".env")
    fake_secret_scope.set_secret_scope = lambda sc, profile_home=None: state.__setitem__("scope", dict(sc)) or "tok"
    fake_secret_scope.reset_secret_scope = lambda _tok: state.__setitem__("scope", {})
    fake_secret_scope.get_secret = lambda k: state["scope"].get(k)

    fake_agent = types.ModuleType("agent")
    fake_agent.secret_scope = fake_secret_scope

    def _resolve(requested=None, target_model=None):
        sc = state["scope"]
        if requested == "openai-codex":
            return {"base_url": "https://chatgpt.com/backend-api/codex"}
        if requested == "zai" and sc.get("GLM_API_KEY") == "aitown-credential-gateway":
            return {"base_url": sc["GLM_BASE_URL"]}
        if requested == "minimax" and sc.get("MINIMAX_API_KEY") == "aitown-credential-gateway":
            return {"base_url": sc["MINIMAX_BASE_URL"]}
        if requested == "kilocode" and sc.get("KILOCODE_API_KEY") == "aitown-credential-gateway":
            return {"base_url": sc["KILOCODE_BASE_URL"]}
        raise RuntimeError(f"missing creds for {requested} secret-value-must-not-leak")

    fake_rp = types.ModuleType("hermes_cli.runtime_provider")
    fake_rp.resolve_runtime_provider = _resolve
    fake_hcli = types.ModuleType("hermes_cli")
    fake_hcli.runtime_provider = fake_rp

    monkeypatch.setitem(sys.modules, "agent", fake_agent)
    monkeypatch.setitem(sys.modules, "agent.secret_scope", fake_secret_scope)
    monkeypatch.setitem(sys.modules, "hermes_cli", fake_hcli)
    monkeypatch.setitem(sys.modules, "hermes_cli.runtime_provider", fake_rp)

    ok_report = installer.check_runtime(home, ["architect-lead", "engineer", "reviewer"])
    assert ok_report["ok"] is True
    assert ok_report["runtime_probe"] == "multiplex"
    assert ok_report["model_family_independence"]["ok"] is True
    assert all(p["ok"] and p["firecrawl_ok"] is True for p in ok_report["profiles"])

    # Removing GLM_API_KEY from reviewer/.env must fail check_runtime without leaking error text
    rev_text = (home / "profiles" / "reviewer" / ".env").read_text(encoding="utf-8")
    (home / "profiles" / "reviewer" / ".env").write_text(
        "\n".join(line for line in rev_text.splitlines() if not line.startswith("GLM_API_KEY=")) + "\n",
        encoding="utf-8",
    )
    bad_report = installer.check_runtime(home, ["architect-lead", "engineer", "reviewer"])
    assert bad_report["ok"] is False
    assert "secret-value-must-not-leak" not in json.dumps(bad_report)
    rev_result = next(p for p in bad_report["profiles"] if p["name"] == "reviewer")
    assert rev_result["ok"] is False
    assert rev_result["routes"][0]["error_type"] == "RuntimeError"


def test_gateway_env_imports_without_pyyaml():
    code = (
        "import sys; sys.modules['yaml'] = None; "
        f"sys.path.insert(0, {str(REPO)!r}); "
        "from plugin import gateway_env; "
        "assert gateway_env.is_gateway_placeholder_value('GLM_API_KEY', 'aitown-credential-gateway')"
    )
    proc = subprocess.run([sys.executable, "-c", code], capture_output=True, text=True, check=False)
    assert proc.returncode == 0, proc.stderr


def test_auth_providers_detects_credential_pool_oauth_only(tmp_path):
    af = tmp_path / "auth.json"
    af.write_text(
        json.dumps({
            "version": 1,
            "providers": {},
            "credential_pool": {
                "openai-codex": [
                    {
                        "id": "bc0f38",
                        "auth_type": "oauth",
                        "access_token": "dummy-access",
                        "refresh_token": "dummy-refresh",
                    }
                ],
                "kilocode": [
                    {
                        "id": "50a5e4",
                        "auth_type": "api_key",
                        "source": "env:KILOCODE_API_KEY",
                    }
                ],
                "zai": [
                    {
                        "id": "997da8",
                        "auth_type": "api_key",
                        "source": "env:GLM_API_KEY",
                    }
                ],
            },
            "updated_at": "2026-12-26T23:35:01+00:00",
            "active_provider": "openai-codex",
        }),
        encoding="utf-8",
    )
    assert panel_core._auth_providers(af) == ["openai-codex"]


def test_check_runtime_verifies_required_skills(tmp_path, monkeypatch):
    home = _make_home(tmp_path)
    (home / "auth.json").write_text(
        json.dumps({"credential_pool": {"openai-codex": [{"auth_type": "oauth", "access_token": "tok"}]}}),
        encoding="utf-8",
    )
    (home / "profiles" / "architect-lead" / "config.yaml").write_text(
        "model:\n  provider: openai-codex\n  default: gpt-6.1-sol\n"
        "skills:\n  auto_load: [factory-architect-lead]\n",
        encoding="utf-8",
    )
    (home / "profiles" / "engineer" / "config.yaml").write_text(
        "model:\n  provider: openai-codex\n  default: gpt-6.1-terra\n"
        "skills:\n  auto_load: [factory-engineer]\n",
        encoding="utf-8",
    )
    (home / "profiles" / "reviewer" / "config.yaml").write_text(
        "model:\n  provider: zai\n  default: glm-5.4\n"
        "skills:\n  auto_load: [factory-reviewer]\n",
        encoding="utf-8",
    )
    monkeypatch.setenv("GLM_API_KEY", "aitown-credential-gateway")
    monkeypatch.setenv("GLM_BASE_URL", "http://aitown-credential-gateway:8080/zai/api/coding/paas/v4")
    gateway_env.sync_gateway_env_to_profiles(home)

    state = {"multiplex": False, "scope": {}, "skills": {}}
    fake_secret_scope = types.ModuleType("agent.secret_scope")
    fake_secret_scope.is_multiplex_active = lambda: state["multiplex"]
    fake_secret_scope.set_multiplex_active = lambda flag: state.__setitem__("multiplex", bool(flag))
    fake_secret_scope.build_profile_secret_scope = lambda pdir: gateway_env._parse_dotenv_lines(Path(pdir) / ".env")
    fake_secret_scope.set_secret_scope = lambda sc, profile_home=None: state.__setitem__("scope", dict(sc)) or "tok"
    fake_secret_scope.reset_secret_scope = lambda _tok: state.__setitem__("scope", {})
    fake_secret_scope.get_secret = lambda k: state["scope"].get(k)

    def _preload(names, task_id=None):
        prof = Path(installer.os.environ["HERMES_HOME"]).name
        avail = set(state["skills"].get(prof, ()))
        loaded = [n for n in names if n in avail]
        missing = [n for n in names if n not in avail]
        return "", loaded, missing

    fake_skill_commands = types.ModuleType("agent.skill_commands")
    fake_skill_commands.reload_skills = lambda: {}
    fake_skill_commands.build_preloaded_skills_prompt = _preload

    fake_agent = types.ModuleType("agent")
    fake_agent.secret_scope = fake_secret_scope
    fake_agent.skill_commands = fake_skill_commands

    fake_rp = types.ModuleType("hermes_cli.runtime_provider")
    fake_rp.resolve_runtime_provider = lambda requested=None, target_model=None: {"base_url": "http://ok"}
    fake_hcli = types.ModuleType("hermes_cli")
    fake_hcli.runtime_provider = fake_rp

    monkeypatch.setitem(sys.modules, "agent", fake_agent)
    monkeypatch.setitem(sys.modules, "agent.secret_scope", fake_secret_scope)
    monkeypatch.setitem(sys.modules, "agent.skill_commands", fake_skill_commands)
    monkeypatch.setitem(sys.modules, "hermes_cli", fake_hcli)
    monkeypatch.setitem(sys.modules, "hermes_cli.runtime_provider", fake_rp)

    # All required skills present (including sdlc-review on reviewer)
    state["skills"] = {
        "architect-lead": ["factory-architect-lead"],
        "engineer": ["factory-engineer"],
        "reviewer": ["factory-reviewer", "sdlc-review"],
    }
    ok_report = installer.check_runtime(home, ["architect-lead", "engineer", "reviewer"])
    assert ok_report["ok"] is True
    assert all(p["ok"] and p["skills_ok"] is True and p["missing_skills"] == [] for p in ok_report["profiles"])

    # Missing sdlc-review on reviewer must fail check_runtime
    state["skills"]["reviewer"] = ["factory-reviewer"]
    bad_report = installer.check_runtime(home, ["architect-lead", "engineer", "reviewer"])
    assert bad_report["ok"] is False
    rev = next(p for p in bad_report["profiles"] if p["name"] == "reviewer")
    assert rev["ok"] is False
    assert rev["skills_ok"] is False
    assert rev["missing_skills"] == ["sdlc-review"]
    assert rev["error"] == "missing_required_skills"


# ------------------------------------------------------------------ deterministic model-family independence

class _StubGatewayEnv:
    """No gateway drift and no active gateway providers, so only the family report decides `ok`."""

    GATEWAY_PROVIDER_ENV_MAP: dict = {}
    GATEWAY_PLACEHOLDER = "aitown-credential-gateway"
    FIRECRAWL_GATEWAY_URL = "http://aitown-firecrawl:8080"

    @staticmethod
    def gateway_env_drift(home, environ=None, profiles=None):
        return []

    @staticmethod
    def extract_gateway_env(environ):
        return {}


def _force_skipped_runtime(monkeypatch) -> None:
    """Make `from agent import secret_scope` fail so check_runtime takes the deterministic no-Hermes path."""
    monkeypatch.setattr(installer, "_load_gateway_env", lambda: _StubGatewayEnv())
    monkeypatch.setitem(sys.modules, "agent", None)


def _write_family_configs(home: Path, engineer: str, reviewer: str) -> None:
    for name, body in (("architect-lead", "model:\n  provider: openai-codex\n  default: gpt-6.1-sol\n"),
                       ("engineer", engineer),
                       ("reviewer", reviewer)):
        (home / "profiles" / name).mkdir(parents=True, exist_ok=True)
        (home / "profiles" / name / "config.yaml").write_text(body, encoding="utf-8")


DISJOINT_ENGINEER = (
    "model:\n  provider: openai-codex\n  default: gpt-6.1-terra\n"
    "fallback_providers:\n  - provider: minimax\n    model: MiniMax-M4\n"
)
DISJOINT_REVIEWER = (
    "model:\n  provider: zai\n  default: glm-5.4\n"
    "fallback_providers:\n  - provider: kilocode\n    model: qwen/qwen3.8-flash\n"
    "delegation:\n  backends:\n    model_map:\n      options:\n"
    "        - provider: zai\n          model: glm-5.4-air\n"
)


def test_model_family_map_matches_contracts_yaml():
    contracts_yaml = yaml.safe_load((REPO / "evals" / "contracts.yaml").read_text(encoding="utf-8"))
    assert installer.MODEL_FAMILY_PREFIXES == contracts_yaml["model_families"]


def test_model_family_independence_disjoint_configs_pass(tmp_path, monkeypatch):
    home = _make_home(tmp_path)
    _write_family_configs(home, DISJOINT_ENGINEER, DISJOINT_REVIEWER)
    _force_skipped_runtime(monkeypatch)

    report = installer.check_runtime(home, ["architect-lead", "engineer", "reviewer"])
    mfi = report["model_family_independence"]
    assert mfi["ok"] is True and mfi["skipped"] is False
    assert mfi["engineer_families"] == ["minimax", "openai"]
    assert mfi["reviewer_families"] == ["qwen", "zhipu"]
    assert mfi["shared_families"] == []
    assert mfi["unknown_models"] == []
    assert report["runtime_probe"] == "skipped_no_hermes_runtime"
    assert report["ok"] is True


@pytest.mark.parametrize(
    "engineer_extra",
    [
        "fallback_providers:\n  - provider: zai\n    model: glm-5.4\n",
        "delegation:\n  backends:\n    model_map:\n      options:\n        - provider: zai\n          model: glm-5.4\n",
        "auxiliary:\n  compressor:\n    provider: zai\n    model: glm-5.4\n",
        "auxiliary:\n  vision:\n    provider: openai\n    model: gpt-5\n    fallback_chain:\n      - provider: zai\n        model: glm-5.4\n",
    ],
)
def test_model_family_independence_fails_on_shared_family(tmp_path, monkeypatch, engineer_extra):
    home = _make_home(tmp_path)
    engineer = "model:\n  provider: openai-codex\n  default: gpt-6.1-terra\n" + engineer_extra
    _write_family_configs(home, engineer, DISJOINT_REVIEWER)
    _force_skipped_runtime(monkeypatch)

    report = installer.check_runtime(home, ["architect-lead", "engineer", "reviewer"])
    mfi = report["model_family_independence"]
    assert mfi["ok"] is False
    assert mfi["shared_families"] == ["zhipu"]
    assert report["ok"] is False


def test_model_family_independence_fails_on_unknown_model_prefix(tmp_path, monkeypatch):
    home = _make_home(tmp_path)
    reviewer = DISJOINT_REVIEWER + "auxiliary:\n  judge:\n    provider: mistral\n    model: mistral-large\n"
    _write_family_configs(home, DISJOINT_ENGINEER, reviewer)
    _force_skipped_runtime(monkeypatch)

    report = installer.check_runtime(home, ["architect-lead", "engineer", "reviewer"])
    mfi = report["model_family_independence"]
    assert mfi["ok"] is False
    assert mfi["unknown_models"] == ["mistral-large"]
    assert report["ok"] is False


def test_model_family_independence_skipped_when_roles_not_selected(tmp_path):
    home = _make_home(tmp_path)
    _write_family_configs(home, DISJOINT_ENGINEER, "model:\n  provider: zai\n  default: glm-5.4\n")
    mfi = installer.model_family_independence(home, ["architect-lead", "engineer"])
    assert mfi["ok"] is True and mfi["skipped"] is True
