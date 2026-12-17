"""Behaviour of scripts/install_profiles.py that does not need a Hermes CLI."""
from __future__ import annotations

import importlib.util
import json
from pathlib import Path

import pytest
import yaml

REPO = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("install_profiles", REPO / "scripts" / "install_profiles.py")
assert spec and spec.loader
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)

LEAD_POLICY = yaml.safe_load((REPO / "config" / "config-policy" / "architect-lead.yaml").read_text(encoding="utf-8"))

@pytest.fixture(autouse=True)
def isolate_managed_toolchains(tmp_path, monkeypatch):
    monkeypatch.delenv("RISEON_TOOLCHAINS_DIR", raising=False)
    monkeypatch.setattr(installer, "DEFAULT_TOOLCHAINS_DIR", tmp_path / "absent-toolchains")


@pytest.mark.parametrize("changed", [False, True])
@pytest.mark.parametrize("same_user", [False, True])
def test_apply_converges_managed_dotnet_before_profiles(tmp_path, monkeypatch, capsys, changed, same_user):
    from types import SimpleNamespace

    toolchains = tmp_path / "toolchains"
    toolchains.mkdir()
    monkeypatch.setenv("RISEON_TOOLCHAINS_DIR", str(toolchains))
    monkeypatch.setattr(installer.pwd, "getpwnam", lambda name: SimpleNamespace(pw_uid=123))
    monkeypatch.setattr(installer.os, "geteuid", lambda: 123 if same_user else 0)
    calls = []

    def run(command, **kwargs):
        calls.append("dotnet")
        if not same_user:
            assert command[:4] == ["sudo", "-u", "aitown-agent", "--"]
            command = command[4:]
        assert command[:3] == [installer.sys.executable, "-B", "-c"]
        assert "from plugin.project_contract import sync_dotnet_multiversion_root" in command[3]
        assert command[4:] == [str(REPO), str(toolchains)]
        assert kwargs == {"check": True, "capture_output": True, "text": True}
        return SimpleNamespace(stdout=json.dumps({"changed": changed}))

    monkeypatch.setattr(installer.subprocess, "run", run)
    monkeypatch.setattr(installer.Hermes, "run", lambda *args, **kwargs: calls.append("cli"))
    monkeypatch.setattr(installer, "apply_home", lambda h: calls.append("home") or [])
    monkeypatch.setattr(installer, "remove_retired_profiles", lambda h: [])
    monkeypatch.setattr(installer, "apply_profile", lambda *args: [])
    monkeypatch.setattr(installer, "sync_profile_credentials", lambda *args: [])
    monkeypatch.setattr(installer, "tighten_profile_home_mode", lambda *args: [])
    monkeypatch.setattr(installer, "drift_report", lambda *args: [])
    assert installer.main(["apply", "--hermes-home", str(tmp_path / "home"),
                           "--profiles", "engineer", "--skip-plugins"]) == 0
    assert calls == ["dotnet", "cli", "home"]
    output = capsys.readouterr().out
    assert ("CHANGED managed .NET toolchain converged" in output) is changed
    assert "OK: no drift" in output


def test_non_apply_actions_never_sync_managed_dotnet(tmp_path, monkeypatch):
    toolchains = tmp_path / "toolchains"
    toolchains.mkdir()
    monkeypatch.setenv("RISEON_TOOLCHAINS_DIR", str(toolchains))
    monkeypatch.setattr(installer, "sync_managed_dotnet_root", lambda: pytest.fail("unexpected sync"))
    monkeypatch.setattr(installer, "drift_report", lambda *args: [])
    monkeypatch.setattr(installer, "install_desktop_plugin", lambda *args, **kwargs: {})
    for action in ("check", "paths", "desktop-install"):
        assert installer.main([action, "--hermes-home", str(tmp_path / "home")]) == 0


def test_apply_dotnet_failure_prevents_profile_changes(tmp_path, monkeypatch):
    toolchains = tmp_path / "toolchains"
    toolchains.mkdir()
    monkeypatch.setenv("RISEON_TOOLCHAINS_DIR", str(toolchains))
    monkeypatch.setattr(installer.pwd, "getpwnam", lambda name: type("Account", (), {"pw_uid": 123})())
    monkeypatch.setattr(installer.subprocess, "run", lambda *args, **kwargs: (_ for _ in ()).throw(RuntimeError("sync failed")))
    monkeypatch.setattr(installer.Hermes, "run", lambda *args, **kwargs: pytest.fail("unexpected CLI call"))
    with pytest.raises(RuntimeError, match="sync failed"):
        installer.main(["apply", "--hermes-home", str(tmp_path / "home"), "--profiles", "engineer"])

@pytest.mark.parametrize(
    "relative,contents",
    [
        ("installs/one/publication.json", b'{"configs":[{"config":"/elsewhere/config.yaml"}]}'),
        ("installs/one/publication.json", b"{malformed"),
        (".publish-root", b"root temp"),
        ("profiles/engineer/.publish-profile", b"profile temp"),
    ],
)
def test_pending_publication_refuses_apply_and_plugin_handler_without_side_effects(
    tmp_path, monkeypatch, relative, contents
):
    artifact = tmp_path / relative
    artifact.parent.mkdir(parents=True, exist_ok=True)
    artifact.write_bytes(contents)
    calls = []
    monkeypatch.setattr(installer.Hermes, "run", lambda *args, **kwargs: calls.append(args))
    monkeypatch.setattr(installer, "apply_home", lambda *args: calls.append("apply_home"))
    monkeypatch.setattr(installer, "plugin_specs", lambda: calls.append("plugin_specs"))
    before = sorted(str(p.relative_to(tmp_path)) for p in tmp_path.rglob("*"))

    with pytest.raises(RuntimeError, match="maintenance outside the worker") as error:
        installer.main(["apply", "--hermes-home", str(tmp_path), "--profiles", "engineer"])
    assert str(artifact) in str(error.value)
    with pytest.raises(RuntimeError, match="maintenance outside the worker"):
        installer.apply_plugins(installer.Hermes("hermes", tmp_path), ["engineer"])
    assert calls == []
    assert artifact.read_bytes() == contents
    assert sorted(str(p.relative_to(tmp_path)) for p in tmp_path.rglob("*")) == before


def test_read_only_actions_leave_pending_publications_untouched(tmp_path, monkeypatch, capsys):
    journal = tmp_path / "installs" / "one" / "publication.json"
    journal.parent.mkdir(parents=True)
    journal.write_bytes(b"{malformed")
    temp = tmp_path / ".publish-temp"
    temp.write_bytes(b"pending")
    monkeypatch.setattr(installer, "drift_report", lambda *args: [])
    monkeypatch.setattr(installer.Hermes, "run", lambda *args, **kwargs: pytest.fail("unexpected CLI call"))
    for action in ("check", "paths"):
        assert installer.main([action, "--hermes-home", str(tmp_path), "--profiles", "engineer"]) == 0
        output = capsys.readouterr().out.lower()
        assert "reconciled" not in output and "removed" not in output
    assert journal.read_bytes() == b"{malformed"
    assert temp.read_bytes() == b"pending"


def test_apply_without_pending_publication_proceeds(tmp_path, monkeypatch):
    calls = []
    monkeypatch.setattr(installer.Hermes, "run", lambda self, *args, **kwargs: calls.append(args))
    monkeypatch.setattr(installer, "apply_home", lambda h: [])
    monkeypatch.setattr(installer, "remove_retired_profiles", lambda h: [])
    monkeypatch.setattr(installer, "apply_profile", lambda h, name, adopt: calls.append(name) or [])
    monkeypatch.setattr(installer, "sync_profile_credentials", lambda home: [])
    monkeypatch.setattr(installer, "tighten_profile_home_mode", lambda *args: [])
    monkeypatch.setattr(installer, "drift_report", lambda *args: [])
    assert installer.main([
        "apply", "--hermes-home", str(tmp_path), "--profiles", "engineer", "--skip-plugins"
    ]) == 0
    assert calls == [("profile", "list"), "engineer"]


def test_apply_rechecks_journal_created_by_profile_manager(tmp_path, monkeypatch, capsys):
    journal = tmp_path / "installs" / "one" / "publication.json"

    def run(self, *args, **kwargs):
        journal.parent.mkdir(parents=True)
        journal.write_bytes(b"pending")

    monkeypatch.setattr(installer.Hermes, "run", run)
    monkeypatch.setattr(installer, "apply_home", lambda h: [])
    monkeypatch.setattr(installer, "remove_retired_profiles", lambda h: [])
    monkeypatch.setattr(installer, "apply_profile", lambda *args: [])
    monkeypatch.setattr(installer, "sync_profile_credentials", lambda home: [])
    monkeypatch.setattr(installer, "tighten_profile_home_mode", lambda *args: [])
    monkeypatch.setattr(installer, "drift_report", lambda *args: [])
    with pytest.raises(RuntimeError, match="Pending Hermes publication artifacts"):
        installer.main(["apply", "--hermes-home", str(tmp_path), "--profiles", "engineer", "--skip-plugins"])
    assert journal.read_bytes() == b"pending"
    assert "OK: no drift" not in capsys.readouterr().out


def test_plugin_install_rechecks_journal_created_by_profile_manager(tmp_path, monkeypatch):
    journal = tmp_path / "installs" / "one" / "publication.json"

    def run(self, *args, **kwargs):
        journal.parent.mkdir(parents=True)
        journal.write_bytes(b"pending")

    monkeypatch.setattr(installer.Hermes, "run", run)
    monkeypatch.setattr(installer, "plugin_specs", lambda: {
        "example": {"source": "https://example.test/plugin", "ref": "abc", "profiles": ["engineer"]}
    })
    monkeypatch.setattr(installer, "installed_plugin_ref", lambda *args: None)
    with pytest.raises(RuntimeError, match="Pending Hermes publication artifacts"):
        installer.apply_plugins(installer.Hermes("hermes", tmp_path), ["engineer"])
    assert journal.read_bytes() == b"pending"


@pytest.mark.parametrize("relative", [".", "installs", "profiles", "profiles/engineer"])
def test_publication_guard_propagates_directory_read_failure(tmp_path, monkeypatch, relative):
    directory = tmp_path / relative
    directory.mkdir(parents=True, exist_ok=True)
    scandir = installer.os.scandir

    def denied(path):
        if Path(path) == directory:
            raise PermissionError("cannot read publication directory")
        return scandir(path)

    monkeypatch.setattr(installer.os, "scandir", denied)
    with pytest.raises(PermissionError, match="cannot read publication directory"):
        installer.require_no_pending_publications(tmp_path)


def test_publication_guard_propagates_journal_stat_failure(tmp_path, monkeypatch):
    journal = tmp_path / "installs" / "one" / "publication.json"
    journal.parent.mkdir(parents=True)
    lstat = Path.lstat

    def denied(path):
        if path == journal:
            raise PermissionError("cannot inspect journal")
        return lstat(path)

    monkeypatch.setattr(Path, "lstat", denied)
    with pytest.raises(PermissionError, match="cannot inspect journal"):
        installer.require_no_pending_publications(tmp_path)


def test_publication_guard_accepts_missing_home_and_directories(tmp_path):
    installer.require_no_pending_publications(tmp_path / "missing")
    installer.require_no_pending_publications(tmp_path)

def test_registry_matches_distributions():
    reg = installer.registry()
    assert sorted(reg) == sorted(p.name for p in (REPO / "profiles").iterdir() if p.is_dir())
    for name, s in reg.items():
        assert s["config"] in {"replace", "merge"}, name
        if s["config"] == "merge":
            assert (REPO / s["policy"]).is_file(), name


def test_lead_shipped_config_already_satisfies_policy():
    shipped = yaml.safe_load((REPO / "profiles" / "architect-lead" / "config.yaml").read_text(encoding="utf-8"))
    assert installer.plain(installer.apply_policy(shipped, LEAD_POLICY)) == shipped


def test_execution_toggle_enforces_docker_gvisor_container_sandbox(monkeypatch):
    monkeypatch.setattr(installer, "execution_config", lambda: {"sandbox_mode": "docker-gvisor"})
    eng = installer.desired_config("engineer", {})
    assert eng["terminal"]["backend"] == "aitown-sandbox"
    assert eng["terminal"]["cwd"] == "/workspaces"
    assert "aitown-sandbox" in eng["plugins"]["enabled"]
    assert "aitown-sandbox" not in eng["plugins"]["disabled"]

    monkeypatch.setattr(installer, "execution_config", lambda: {"sandbox_mode": "k8s"})
    with pytest.raises(ValueError, match="only 'docker-gvisor' is supported"):
        installer.desired_config("engineer", {})

    # Reviewer also uses container-only aitown-sandbox.
    monkeypatch.setattr(installer, "execution_config", lambda: {"sandbox_mode": "docker-gvisor"})
    rev = installer.desired_config("reviewer", {})
    assert rev["terminal"]["backend"] == "aitown-sandbox"


def test_execution_toggle_ignores_legacy_local_override(tmp_path, monkeypatch):
    legacy = tmp_path / "factory-control-overrides.yaml"
    legacy.write_text("sandbox_mode: k8s\n", encoding="utf-8")
    monkeypatch.setattr(installer, "execution_config", lambda: {"sandbox_mode": "docker-gvisor"})
    cfg = installer.desired_config("engineer", {}, home=tmp_path)
    assert cfg["terminal"]["backend"] == "aitown-sandbox"
    assert legacy.read_text(encoding="utf-8") == "sandbox_mode: k8s\n"


@pytest.mark.parametrize("bad_mode", ["local", "bubblewrap", "k8s", "risk"])
def test_execution_config_rejects_invalid_mode(monkeypatch, bad_mode):
    monkeypatch.setattr(installer, "load_yaml", lambda _: {"sandbox_mode": bad_mode})
    with pytest.raises(ValueError, match="sandbox_mode"):
        installer.execution_config()


def test_execution_config_rejects_k8s_and_toolchains_hostpath(monkeypatch):
    real = installer.execution_config()
    assert real["sandbox_mode"] == "docker-gvisor"
    assert "k8s" not in real
    assert "toolchains_hostpath" not in real

    for bad_cfg in [
        {"sandbox_mode": "docker-gvisor", "toolchains_hostpath": "/var/lib/aitown-agent/toolchains"},
        {"sandbox_mode": "docker-gvisor", "k8s": {"namespace": "sandbox"}},
        {"sandbox_mode": "k8s"},
        {"sandbox_mode": "docker-gvisor", "docker_gvisor": "not-a-dict"},
    ]:
        monkeypatch.setattr(installer, "load_yaml", lambda _, cfg=bad_cfg: cfg)
        with pytest.raises(ValueError):
            installer.execution_config()


def test_apply_plugins_enforces_aitown_sandbox_and_respects_retired_plugins(tmp_path, monkeypatch):
    class FakeHermes(installer.Hermes):
        def __init__(self, home):
            super().__init__("hermes", home)
            self.calls = []

        def run(self, *args, **kwargs):
            self.calls.append(args)
            return ""

    h = FakeHermes(tmp_path)
    (tmp_path / "profiles" / "engineer").mkdir(parents=True)
    monkeypatch.setattr(installer, "installed_plugin_ref", lambda *_: None)

    monkeypatch.setattr(installer, "execution_config", lambda: {"sandbox_mode": "docker-gvisor"})
    installer.apply_plugins(h, ["engineer"])
    assert ("-p", "engineer", "plugins", "enable", "aitown-sandbox") in h.calls
    assert ("-p", "engineer", "plugins", "enable", "aitown-governance") in h.calls
    assert (tmp_path / "profiles" / "engineer" / "plugins" / "aitown-sandbox" / "__init__.py").is_file()
    assert not any("bubblewrap" in c for c in h.calls)
    assert not any("hermes-mobile-app-connector" in c and p == "engineer" for c in h.calls for p in [c[1] if len(c) > 1 else ""])


def test_whitespace_padded_scalars_are_flagged():
    assert installer.dirty_scalars({"terminal": {"cwd": " /home/x"}, "model": {"default": "gpt"}}) == ["terminal.cwd"]
    assert installer.dirty_scalars({"a": "x", "b": ["y", " z"], "c": ["p", "q"]}) == ["b"]
    assert installer.dirty_scalars({"mcp_servers": {"factory": {"h": "Bearer x"}}, "n": 1}) == []


def test_policy_preserves_runtime_keys_and_operator_defaults():
    live = {
        "_config_version": 52,
        "platform_toolsets": {"telegram": ["web"]},
        "approvals": {"mode": "smart"},
        "model": {"provider": "copilot", "default": "x", "api_mode": "chat_completions", "base_url": "u"},
        "skills": {"disabled": "claude-code", "auto_load": ["other"]},
        "agent": {"disabled_toolsets": ["browser"], "reasoning_effort": "high"},
        "delegation": {"max_async_children": 4, "reasoning_effort": "high"},
        "kanban": {"dispatch_profiles": []},
        "mcp_servers": {
            "ctx": {"command": "npx", "args": ["-y", "pkg"], "enabled": True},
            "factory": {"url": "custom", "enabled": True},
        },
    }
    out = installer.apply_policy(live, LEAD_POLICY)
    assert out["platform_toolsets"] == {"telegram": ["web"]}
    assert out["approvals"]["mode"] == "smart"
    assert out["model"]["provider"] == "openai-codex" and out["model"]["default"] == "gpt-6.1-sol"
    assert "api_mode" not in out["model"] and out["model"]["base_url"] == "u"
    assert out["skills"]["disabled"][0] == "claude-code" and "paperclip-dispatch" in out["skills"]["disabled"]
    assert out["skills"]["auto_load"] == ["other", "factory-architect-lead"]
    assert out["agent"]["disabled_toolsets"] == ["browser", "cronjob", "code_execution"]
    assert out["agent"]["reasoning_effort"] == "high"
    assert "max_async_children" not in out["delegation"] and out["delegation"]["reasoning_effort"] == "high"
    assert out["mcp_servers"]["ctx"]["enabled"] is False
    assert "factory" not in out["mcp_servers"]
    assert "dispatch_profiles" not in out["kanban"]
    assert live["model"]["provider"] == "copilot"
    assert installer.apply_policy(out, LEAD_POLICY) == out


def test_apply_home_creates_shared_memory_dir_and_cleans_retired_hindsight(tmp_path):
    class FakeHermes(installer.Hermes):
        def __init__(self, home):
            super().__init__("hermes", home)
            self.calls = []

        def run(self, *args, **kwargs):
            self.calls.append(args)
            return ""

    h = FakeHermes(tmp_path)
    (tmp_path / "config.yaml").write_text(
        yaml.safe_dump({"plugins": {"enabled": ["aitown-governance", "hindsight"]}}),
        encoding="utf-8",
    )
    (tmp_path / "plugins" / "hindsight").mkdir(parents=True)

    home_changes = installer.apply_home(h)
    assert "default: created shared memory directory" in home_changes
    assert (tmp_path / "memory").is_dir()

    retired_changes = installer.remove_retired_plugins(h, ["architect-lead"])
    assert any("default: retired plugin hindsight removed" in c for c in retired_changes)
    assert not (tmp_path / "plugins" / "hindsight").exists()
    cfg_after = yaml.safe_load((tmp_path / "config.yaml").read_text(encoding="utf-8"))
    assert "hindsight" not in cfg_after["plugins"]["enabled"]


def test_governed_paths_cover_every_profile_and_never_secrets(tmp_path):
    paths = installer.governed_paths(tmp_path)
    ro = set(paths["readonly"])
    lead = tmp_path / "profiles" / "architect-lead"
    for skill in installer.shipped_skill_dirs("architect-lead"):
        assert str(lead / "skills" / skill) in ro
    assert str(lead / "skills") not in ro, "Lead keeps runtime skill_manage for its own skills"
    assert str(lead / "config.yaml") not in ro, "Lead config is runtime-writable (merge mode)"
    for worker in ("engineer", "reviewer"):
        for rel in ("SOUL.md", "profile.yaml", "distribution.yaml", "config.yaml", "skills"):
            assert str(tmp_path / "profiles" / worker / rel) in ro
    assert str(tmp_path / "profiles" / "engineer" / "plugins" / "aitown-sandbox") in ro
    for p in paths["managed"] + paths["readonly"]:
        assert not any(bad in p for bad in ("auth.json", ".env", "sessions", "memories", "state.db"))
    assert str(lead / "SOUL.md") in paths["managed"]


def test_local_governance_plugin_is_readonly_everywhere_and_digest_ignores_pycache(tmp_path):
    paths = installer.governed_paths(tmp_path)
    for name in installer.registry():
        assert str(tmp_path / "profiles" / name / "plugins" / "aitown-governance") in paths["readonly"]
        assert str(tmp_path / "profiles" / name / "plugins" / "aitown-governance") not in paths["managed"]
    assert str(tmp_path / "plugins" / "aitown-governance") in paths["readonly"]
    assert str(tmp_path / "plugins" / "aitown-governance") not in paths["managed"]
    src = REPO / "plugin"
    stage = installer.stage_tree(src)
    try:
        (stage / "__pycache__").mkdir(exist_ok=True)
        (stage / "__pycache__" / "x.pyc").write_bytes(b"junk")
        assert installer.tree_digest(stage) == installer.tree_digest(src)
        assert installer.plugin_want(installer.plugin_specs()["aitown-governance"]) == installer.tree_digest(
            src, exclude=("desktop",)
        )
    finally:
        installer.shutil.rmtree(stage.parent)


def test_retired_profiles_removed_only_from_explicit_list(tmp_path):
    class FakeHermes(installer.Hermes):
        def __init__(self, home):
            super().__init__("hermes", home)
            self.calls = []

        def run(self, *args, **kwargs):
            self.calls.append(args)
            if args[1] == "delete":
                installer.shutil.rmtree(self.profile_dir(args[2]))
            return ""

    h = FakeHermes(tmp_path)
    retired = installer.retired_profiles()
    for name in [*retired, "unrelated"]:
        h.profile_dir(name).mkdir(parents=True)
    changes = installer.remove_retired_profiles(h)
    assert len(changes) == len(retired)
    assert h.calls == [("profile", "delete", name, "--yes") for name in retired]
    assert h.profile_dir("unrelated").is_dir()
    assert installer.remove_retired_profiles(h) == []
    assert h.calls[len(retired):] == [("profile", "purge-identity", name) for name in retired]


def test_retired_profile_removal_rejects_unsafe_registry_and_symlink(tmp_path, monkeypatch):
    policy = {"profiles": {"engineer": {}}, "retired_profiles": ["../other"]}
    monkeypatch.setattr(installer, "load_yaml", lambda _: policy)
    with pytest.raises(ValueError):
        installer.retired_profiles()
    policy["retired_profiles"] = ["engineer"]
    with pytest.raises(ValueError):
        installer.retired_profiles()
    policy["retired_profiles"] = ["old"]
    h = installer.Hermes("hermes", tmp_path)
    target = tmp_path / "other"
    target.mkdir()
    (tmp_path / "profiles").mkdir()
    h.profile_dir("old").symlink_to(target, target_is_directory=True)
    with pytest.raises(RuntimeError, match="symlink"):
        installer.remove_retired_profiles(h)
    assert target.is_dir()


def test_retired_profile_removal_fails_when_cli_does_not_delete(tmp_path, monkeypatch):
    monkeypatch.setattr(installer, "retired_profiles", lambda: ["old"])
    h = installer.Hermes("hermes", tmp_path)
    h.profile_dir("old").mkdir(parents=True)
    monkeypatch.setattr(h, "run", lambda *args: "")
    with pytest.raises(RuntimeError, match="did not remove"):
        installer.remove_retired_profiles(h)


@pytest.mark.parametrize("removed,pending,purge_fails", [
    (True, True, False),
    (True, True, True),
    (True, False, False),
    (False, True, False),
])
def test_retired_profile_partial_delete(tmp_path, monkeypatch, removed, pending, purge_fails):
    monkeypatch.setattr(installer, "retired_profiles", lambda: ["old"])
    h = installer.Hermes("hermes", tmp_path)
    path = h.profile_dir("old")
    path.mkdir(parents=True)
    calls = []
    message = ("Error: Profile 'old' was deleted, but its session/routing identity "
               "settlement is still pending — run: hermes profile purge-identity old")

    def run(cmd, **kwargs):
        calls.append(cmd[1:])
        if cmd[2] == "delete":
            if removed:
                path.rmdir()
            return installer.subprocess.CompletedProcess(cmd, 1, message if pending else "unrelated error", "")
        return installer.subprocess.CompletedProcess(cmd, 1 if purge_fails else 0, "", "purge failed" if purge_fails else "")

    monkeypatch.setattr(installer.subprocess, "run", run)
    if removed and pending and not purge_fails:
        assert installer.remove_retired_profiles(h) == ["old: retired profile deleted"]
    else:
        with pytest.raises(installer.HermesCommandError, match="purge failed" if purge_fails else "exit 1"):
            installer.remove_retired_profiles(h)
    assert calls == ([["profile", "delete", "old", "--yes"], ["profile", "purge-identity", "old"]]
                     if removed and pending else [["profile", "delete", "old", "--yes"]])


def test_retired_profile_missing_retries_identity_purge(tmp_path, monkeypatch):
    monkeypatch.setattr(installer, "retired_profiles", lambda: ["old"])
    h = installer.Hermes("hermes", tmp_path)
    calls = []
    monkeypatch.setattr(h, "run", lambda *args: calls.append(args) or "")
    assert installer.remove_retired_profiles(h) == []
    assert calls == [("profile", "purge-identity", "old")]


def test_retired_profile_missing_propagates_purge_failure(tmp_path, monkeypatch):
    monkeypatch.setattr(installer, "retired_profiles", lambda: ["old"])
    h = installer.Hermes("hermes", tmp_path)

    def fail(*args):
        raise RuntimeError("purge failed")

    monkeypatch.setattr(h, "run", fail)
    with pytest.raises(RuntimeError, match="purge failed"):
        installer.remove_retired_profiles(h)


def test_desktop_install_copies_and_links_without_package_marker(tmp_path):
    dest_dir = tmp_path / "desktop-plugins" / "aitown-governance"
    dest_dir.mkdir(parents=True)
    marker = dest_dir / ".hermes-package.json"
    marker.write_text('{"package": "aitown-governance"}\n', encoding="utf-8")
    retired_dir = tmp_path / "desktop-plugins" / "riseon-governance"
    retired_dir.mkdir(parents=True)
    (retired_dir / "plugin.js").write_text("export default { id: 'riseon-governance' };\n", encoding="utf-8")

    res_copy = installer.install_desktop_plugin(tmp_path, link=False)
    dest = dest_dir / "plugin.js"
    assert dest.is_file() and not dest.is_symlink()
    assert res_copy["mode"] == "copy"
    assert not marker.exists()
    assert not retired_dir.exists()
    assert dest.read_text(encoding="utf-8") == (REPO / "plugin" / "desktop" / "plugin.js").read_text(encoding="utf-8")

    res_link = installer.install_desktop_plugin(tmp_path, link=True)
    assert res_link["mode"] == "symlink"
    assert dest.is_symlink()
    assert dest.resolve() == (REPO / "plugin" / "desktop" / "plugin.js").resolve()
    assert not marker.exists()


def test_dashboard_home_local_plugin_applied_and_drift_checked(tmp_path):
    class FakeHermes(installer.Hermes):
        def __init__(self, home):
            super().__init__("hermes", home)
            self.calls = []

        def run(self, *args, **kwargs):
            self.calls.append(args)
            if len(args) >= 5 and args[:4] == ("-p", "default", "plugins", "enable"):
                cfg_path = self.home / "config.yaml"
                data = yaml.safe_load(cfg_path.read_text(encoding="utf-8")) if cfg_path.is_file() else {}
                plugins = data.setdefault("plugins", {})
                enabled = list(plugins.get("enabled") or [])
                if args[4] not in enabled:
                    enabled.append(args[4])
                plugins["enabled"] = enabled
                cfg_path.write_text(yaml.safe_dump(data, sort_keys=False), encoding="utf-8")
            return ""

    h = FakeHermes(tmp_path)
    (tmp_path / "config.yaml").write_text(yaml.safe_dump({"plugins": {"enabled": []}}), encoding="utf-8")
    before = [d for d in installer.drift_report(h, [], False) if "aitown-governance" in d]
    assert any("default: plugin aitown-governance at none" in d for d in before)
    assert any("default: plugin aitown-governance not enabled" in d for d in before)
    assert any("default: desktop-plugin aitown-governance missing or symlinked" in d for d in before)

    changes = installer.apply_plugins(h, [])
    assert any("default: plugin aitown-governance @" in c for c in changes)
    assert "default: plugin aitown-governance enabled" in changes
    assert any("default: desktop-plugin aitown-governance @" in c for c in changes)
    assert (tmp_path / "plugins" / "aitown-governance" / "dashboard" / "plugin_api.py").is_file()
    assert not (tmp_path / "plugins" / "aitown-governance" / "desktop").exists()
    desktop_js = tmp_path / "desktop-plugins" / "aitown-governance" / "plugin.js"
    assert desktop_js.is_file() and not desktop_js.is_symlink()
    assert not (tmp_path / "desktop-plugins" / "aitown-governance" / ".hermes-package.json").exists()

    after = [d for d in installer.drift_report(h, [], False) if "aitown-governance" in d]
    assert after == []


def test_apply_plugins_strips_desktop_subdir_and_maintains_standalone_desktop_plugin(tmp_path, monkeypatch):
    class FakeHermes(installer.Hermes):
        def __init__(self, home):
            super().__init__("hermes", home)

        def run(self, *args, **kwargs):
            if len(args) >= 5 and args[0] == "-p" and args[2:4] == ("plugins", "enable"):
                cfg_path = self.profile_dir(args[1]) / "config.yaml"
                data = yaml.safe_load(cfg_path.read_text(encoding="utf-8")) if cfg_path.is_file() else {}
                plugins = data.setdefault("plugins", {})
                enabled = list(plugins.get("enabled") or [])
                if args[4] not in enabled:
                    enabled.append(args[4])
                plugins["enabled"] = enabled
                cfg_path.write_text(yaml.safe_dump(data, sort_keys=False), encoding="utf-8")
            return ""

    h = FakeHermes(tmp_path)
    (tmp_path / "config.yaml").write_text(yaml.safe_dump({"plugins": {"enabled": []}}), encoding="utf-8")
    profiles = ["architect-lead", "engineer", "reviewer"]
    for prof in profiles:
        pdir = h.profile_dir(prof)
        pdir.mkdir(parents=True)
        (pdir / "config.yaml").write_text(yaml.safe_dump({"plugins": {"enabled": []}}), encoding="utf-8")

    # Seed pre-fix state: desktop/ inside plugins/aitown-governance/, .hermes-package.json,
    # stale desktop-plugins/aitown-governance/plugin.js, and legacy desktop-plugins/riseon-governance/.
    for pdir in [tmp_path, *(h.profile_dir(p) for p in profiles)]:
        stale_desktop = pdir / "plugins" / "aitown-governance" / "desktop"
        stale_desktop.mkdir(parents=True)
        (stale_desktop / "plugin.js").write_text("stale\n", encoding="utf-8")

    dp_dir = tmp_path / "desktop-plugins" / "aitown-governance"
    dp_dir.mkdir(parents=True)
    (dp_dir / "plugin.js").write_text("outdated-bundle\n", encoding="utf-8")
    (dp_dir / ".hermes-package.json").write_text('{"package": "aitown-governance"}\n', encoding="utf-8")
    legacy_dp = tmp_path / "desktop-plugins" / "riseon-governance"
    legacy_dp.mkdir(parents=True)
    (legacy_dp / "plugin.js").write_text("legacy\n", encoding="utf-8")

    local_only_specs = {
        k: v for k, v in installer.plugin_specs().items() if str(v.get("source", "")).startswith("local:")
    }
    monkeypatch.setattr(installer, "plugin_specs", lambda: local_only_specs)

    before_drift = installer.drift_report(h, profiles, False)
    assert any("default: retired desktop-plugin riseon-governance present" == d for d in before_drift)
    assert any("default: desktop-plugin aitown-governance has package marker" in d for d in before_drift)
    assert any("default: desktop-plugin aitown-governance at" in d for d in before_drift)

    changes = installer.apply_plugins(h, profiles)
    assert "default: retired desktop-plugin riseon-governance removed" in changes
    assert any("default: desktop-plugin aitown-governance @" in c for c in changes)
    assert "default: desktop-plugin aitown-governance cleared package marker" in changes

    for pdir in [tmp_path, *(h.profile_dir(p) for p in profiles)]:
        assert not (pdir / "plugins" / "aitown-governance" / "desktop").exists()
        assert (pdir / "plugins" / "aitown-governance" / "dashboard" / "plugin_api.py").is_file()

    dest_js = dp_dir / "plugin.js"
    want_js = (REPO / "plugin" / "desktop" / "plugin.js").read_text(encoding="utf-8")
    assert dest_js.is_file() and not dest_js.is_symlink()
    assert dest_js.read_text(encoding="utf-8") == want_js
    assert not (dp_dir / ".hermes-package.json").exists()
    assert not legacy_dp.exists()

    # After apply_plugins: zero plugin/desktop-plugin drift, idempotent second run.
    def _plugin_drift():
        return [
            d for d in installer.drift_report(h, profiles, False)
            if "plugin " in d or "desktop-plugin " in d
        ]

    assert _plugin_drift() == []
    assert installer.apply_plugins(h, profiles) == []

    # Vector 1: re-introducing .hermes-package.json is flagged and removed idempotently.
    (dp_dir / ".hermes-package.json").write_text('{"package": "aitown-governance"}\n', encoding="utf-8")
    assert any("has package marker" in d for d in _plugin_drift())
    assert installer.apply_plugins(h, profiles) == ["default: desktop-plugin aitown-governance cleared package marker"]
    assert _plugin_drift() == []

    # Vector 2: replacing plugin.js with a symlink is flagged and replaced with a regular file.
    dest_js.unlink()
    dest_js.symlink_to((REPO / "plugin" / "desktop" / "plugin.js").resolve())
    assert any("missing or symlinked" in d for d in _plugin_drift())
    assert any("default: desktop-plugin aitown-governance @" in c for c in installer.apply_plugins(h, profiles))
    assert dest_js.is_file() and not dest_js.is_symlink()
    assert _plugin_drift() == []

    # Vector 3: stale plugins/aitown-governance/desktop/ inside default or profile triggers drift & cleanup.
    for pdir in (tmp_path, h.profile_dir("engineer")):
        d = pdir / "plugins" / "aitown-governance" / "desktop"
        d.mkdir(parents=True)
        (d / "plugin.js").write_text(want_js, encoding="utf-8")
    drift_sub = _plugin_drift()
    assert any(d.startswith("default: plugin aitown-governance") for d in drift_sub)
    assert any(d.startswith("engineer: plugin aitown-governance") for d in drift_sub)
    installer.apply_plugins(h, profiles)
    assert not (tmp_path / "plugins" / "aitown-governance" / "desktop").exists()
    assert not (h.profile_dir("engineer") / "plugins" / "aitown-governance" / "desktop").exists()
    assert _plugin_drift() == []

    # Vector 4: re-creating legacy riseon-governance/ is flagged and removed.
    legacy_dp.mkdir(parents=True)
    (legacy_dp / "plugin.js").write_text("legacy\n", encoding="utf-8")
    assert "default: retired desktop-plugin riseon-governance present" in _plugin_drift()
    assert installer.apply_plugins(h, profiles) == ["default: retired desktop-plugin riseon-governance removed"]
    assert _plugin_drift() == []


def test_sync_profile_credentials_and_apply_home(tmp_path):
    class FakeHermes(installer.Hermes):
        def __init__(self, home):
            super().__init__("hermes", home)
            self.calls = []

        def run(self, *args, **kwargs):
            self.calls.append(args)
            return ""

    h = FakeHermes(tmp_path)
    (tmp_path / "config.yaml").write_text(
        yaml.safe_dump({"model": {"provider": "openai-codex", "default": "gpt-6.1-sol", "api_mode": "anthropic_messages", "base_url": "https://bad"}}),
        encoding="utf-8",
    )
    for prof in ("architect-lead", "engineer", "reviewer"):
        (tmp_path / "profiles" / prof).mkdir(parents=True)
    (tmp_path / ".env").write_text("GITHUB_TOKEN=ghp-stale-default\nKILOCODE_API_KEY=kilo-val-123\n", encoding="utf-8")
    (tmp_path / "profiles" / "engineer" / ".env").write_text("GITHUB_TOKEN=ghp-stale-default\n", encoding="utf-8")
    (tmp_path / "profiles" / "architect-lead" / ".env").write_text(
        "TELEGRAM_BOT_TOKEN=tg-123\nGITHUB_TOKEN=ghp-shared-val\nFIRECRAWL_API_KEY=fc-val\n",
        encoding="utf-8",
    )
    (tmp_path / "profiles" / "architect-lead" / "auth.json").write_text(
        json.dumps({"version": 1, "providers": {"openai-codex": {"tokens": "t"}}, "credential_pool": {"anthropic": [{"access_token": "a"}]}}),
        encoding="utf-8",
    )

    home_changes = installer.apply_home(h)
    assert any("cleared conflicting" in c for c in home_changes)
    assert any("SOUL.md mirrored" in c for c in home_changes)
    str_calls = [c for c in h.calls if c[:4] == ("-p", "default", "config", "set") and c[4] == "gateway.default_profile"]
    assert str_calls and str_calls[0][5] == "architect-lead"
    root_cfg = yaml.safe_load((tmp_path / "config.yaml").read_text(encoding="utf-8"))
    assert "api_mode" not in root_cfg["model"] and "base_url" not in root_cfg["model"]

    cred_changes = installer.sync_profile_credentials(tmp_path)
    assert cred_changes
    for c in cred_changes:
        assert "ghp-shared-val" not in c and "fc-val" not in c and "kilo-val-123" not in c
    eng_env = (tmp_path / "profiles" / "engineer" / ".env").read_text(encoding="utf-8")
    assert "GITHUB_TOKEN=ghp-shared-val" in eng_env
    assert "RISEON_GITHUB_TOKEN=ghp-shared-val" in eng_env
    rev_env = (tmp_path / "profiles" / "reviewer" / ".env").read_text(encoding="utf-8")
    assert "GITHUB_TOKEN=ghp-shared-val" in rev_env
    assert "RISEON_GITHUB_READ_TOKEN=ghp-shared-val" in rev_env
    assert "FIRECRAWL_API_KEY=fc-val" in rev_env
    assert "KILOCODE_API_KEY=kilo-val-123" in rev_env
    rev_auth = json.loads((tmp_path / "profiles" / "reviewer" / "auth.json").read_text(encoding="utf-8"))
    assert rev_auth["providers"]["openai-codex"] == {"tokens": "t"}
    assert rev_auth["credential_pool"]["anthropic"] == [{"access_token": "a"}]


def test_tokeneconomizer_runtime_checkout_convergence_and_drift(tmp_path, monkeypatch):
    import stat
    import subprocess

    upstream = tmp_path / "upstream-te"
    (upstream / "plugin" / "hermes").mkdir(parents=True)
    (upstream / "plugin" / "scripts").mkdir(parents=True)
    (upstream / "tokeneconomizer" / "plugin").mkdir(parents=True)
    (upstream / "plugin" / "hermes" / "__init__.py").write_text(
        'import os\n'
        'GATEWAY_SOURCES = ("api_server", "discord", "telegram", "webhook")\n'
        'SCHEDULED_SOURCES = ("cron",)\n\n'
        'def hermes_home():\n'
        '    return os.environ.get("HERMES_HOME") or "/tmp/hermes"\n\n'
        'def dispatch(payload, cwd, mode, home):\n'
        '    env = dict(os.environ, PYTHONUTF8="1", TE_HERMES_MODE=mode, HERMES_HOME=home)\n'
        '    return env\n\n'
        'def te_command(raw_args="", cwd=None):\n'
        '    return dict(\n'
        '        env=dict(os.environ, PYTHONUTF8="1", HERMES_HOME=hermes_home()),\n'
        '    )["env"]\n',
        encoding="utf-8",
    )
    (upstream / "tokeneconomizer" / "plugin" / "sidecall.py").write_text(
        'import os\n\n'
        'def _hermes_env():\n'
        '    """Upstream _hermes_env body."""\n'
        '    env = dict(os.environ)\n'
        '    for key in ("TE_SIDECALL", "TE_HERMES_MODE", "PYTHONPATH"):\n'
        '        env.pop(key, None)\n'
        '    return env\n',
        encoding="utf-8",
    )
    (upstream / "plugin" / "scripts" / "te").write_text("#!/bin/sh\necho ok\n", encoding="utf-8")
    (upstream / "plugin" / "scripts" / "te_bootstrap.py").write_text("print('ok')\n", encoding="utf-8")

    def git(*args):
        return subprocess.run(
            ["git", "-C", str(upstream), "-c", "user.name=Test", "-c", "user.email=test@example.com", *args],
            check=True,
            capture_output=True,
            text=True,
        )

    git("init")
    git("add", ".")
    git("commit", "-m", "init upstream tokeneconomizer")
    sha = git("rev-parse", "HEAD").stdout.strip()

    home = tmp_path / "hermes-home"
    home.mkdir()
    (home / "config.yaml").write_text(yaml.safe_dump({"plugins": {"enabled": []}}), encoding="utf-8")
    for prof in ("architect-lead", "engineer", "reviewer"):
        (home / "profiles" / prof).mkdir(parents=True)
        (home / "profiles" / prof / "config.yaml").write_text(
            yaml.safe_dump({"plugins": {"enabled": []}}),
            encoding="utf-8",
        )

    te_root = tmp_path / "te-home"
    monkeypatch.setenv("TOKENECONOMIZER_HOME", str(te_root))

    specs = installer.plugin_specs()
    specs["tokeneconomizer"] = {
        **specs["tokeneconomizer"],
        "source": str(upstream),
        "ref": sha,
    }
    monkeypatch.setattr(installer, "plugin_specs", lambda: specs)

    class FakeHermes(installer.Hermes):
        def run(self, *args, **kwargs):
            if len(args) >= 5 and args[0] == "-p" and args[2:4] == ("plugins", "enable"):
                cfg_path = self.profile_dir(args[1]) / "config.yaml"
                data = yaml.safe_load(cfg_path.read_text(encoding="utf-8")) if cfg_path.is_file() else {}
                plugins = data.setdefault("plugins", {})
                enabled = list(plugins.get("enabled") or [])
                if args[4] not in enabled:
                    enabled.append(args[4])
                plugins["enabled"] = enabled
                cfg_path.write_text(yaml.safe_dump(data, sort_keys=False), encoding="utf-8")
            return ""

    h = FakeHermes("hermes", home)
    real_installed_ref = installer.installed_plugin_ref
    monkeypatch.setattr(
        installer,
        "installed_plugin_ref",
        lambda prof_h, p, pl: real_installed_ref(prof_h, p, pl)
        if (pl == "tokeneconomizer" or str(specs[pl]["source"]).startswith("local:"))
        else specs[pl]["ref"],
    )

    changes = installer.apply_plugins(h, ["architect-lead", "engineer", "reviewer"])
    assert any("tokeneconomizer: cloned" in c for c in changes)
    assert any("patched desktop+kanban" in c for c in changes)

    init_text = (te_root / "src" / "plugin" / "hermes" / "__init__.py").read_text(encoding="utf-8")
    sc_text = (te_root / "src" / "tokeneconomizer" / "plugin" / "sidecall.py").read_text(encoding="utf-8")
    assert '"desktop"' in init_text and 'SCHEDULED_SOURCES = ("cron", "kanban")' in init_text
    assert "_clean_hermes_env(" in init_text and "dict(os.environ" not in init_text
    assert 'not key.startswith("HERMES_KANBAN_")' in sc_text and '"HERMES_SESSION_SOURCE"' in sc_text
    wrapper = te_root / "bin" / "te"
    assert wrapper.is_file() and not wrapper.is_symlink()
    assert stat.S_IMODE(wrapper.stat().st_mode) == 0o755
    cfg = json.loads((te_root / "config.json").read_text(encoding="utf-8"))
    assert cfg["loopguard"] == "nudge"
    assert cfg["microskills"] == "envfacts+distiller"
    assert cfg["hermes_cli"] == "/usr/local/bin/hermes"

    for prof in ("default", "architect-lead", "engineer", "reviewer"):
        link = h.profile_dir(prof) / "plugins" / "tokeneconomizer"
        assert link.is_symlink() and link.resolve() == (te_root / "src" / "plugin" / "hermes").resolve()
        prof_cfg = yaml.safe_load((h.profile_dir(prof) / "config.yaml").read_text(encoding="utf-8"))
        assert "tokeneconomizer" in prof_cfg["plugins"]["enabled"]
        assert real_installed_ref(h, prof, "tokeneconomizer") == sha

    te_drift = [d for d in installer.drift_report(h, ["architect-lead", "engineer", "reviewer"], False) if "tokeneconomizer" in d]
    assert te_drift == []

    # Reproduz Run 8 de twomoney:#t_83900ee1: nenhuma variável HERMES_KANBAN_* ou marcador de worker pode vazar.
    leaked_env = {
        "HERMES_KANBAN_TASK": "t_83900ee1",
        "HERMES_KANBAN_BOARD": "twomoney",
        "HERMES_KANBAN_DB": str(tmp_path / "twomoney" / "kanban.db"),
        "HERMES_KANBAN_RUN_ID": "8",
        "HERMES_KANBAN_CLAIM_LOCK": "aitwon:2373496",
        "HERMES_KANBAN_GOAL_MODE": "1",
        "HERMES_KANBAN_GOAL_MAX_TURNS": "12",
        "HERMES_KANBAN_WORKSPACE": "/var/lib/aitown-agent/workspaces/t_83900ee1",
        "HERMES_KANBAN_WORKSPACES_ROOT": "/var/lib/aitown-agent/workspaces",
        "HERMES_KANBAN_BRANCH": "feat/t_83900ee1-dotnet11-implementation",
        "HERMES_SESSION_SOURCE": "kanban",
        "HERMES_SESSION_SOURCE_EXPLICIT": "1",
        "HERMES_TURN_AUTHOR": "kanban:dispatcher",
        "HERMES_TENANT": "twomoney",
        "HERMES_SINGLE_QUERY_SESSION": "1",
        "HERMES_INTERACTIVE": "0",
        "HERMES_GATEWAY_SESSION": "local-8602",
        "HERMES_EPHEMERAL_SYSTEM_PROMPT": "prompt",
        "HERMES_PREFILL_MESSAGES_FILE": "/tmp/prefill.json",
        "HERMES_TUI_CLIENT_ENV": "1",
        "TERMINAL_CWD": "/var/lib/aitown-agent/workspaces/t_83900ee1",
        "TERMINAL_TIMEOUT": "120",
        "TERMINAL_MAX_FOREGROUND_TIMEOUT": "300",
        "HERMES_HOME": str(home / "profiles" / "engineer"),
        "HERMES_PROFILE": "engineer",
        "TE_SIDECALL": "1",
        "TE_HERMES_MODE": "oneshot",
        "PYTHONPATH": "/tmp/extra",
    }
    for key, val in leaked_env.items():
        monkeypatch.setenv(key, val)

    init_ns: dict = {}
    exec(init_text, init_ns)
    dispatch_env = init_ns["dispatch"]({}, "/tmp", "oneshot", leaked_env["HERMES_HOME"])
    te_cmd_env = init_ns["te_command"]()
    sc_ns: dict = {}
    exec(sc_text, sc_ns)
    sidecall_env = sc_ns["_hermes_env"]()

    for cleaned in (dispatch_env, te_cmd_env, sidecall_env):
        assert not any(k.startswith("HERMES_KANBAN_") for k in cleaned), [k for k in cleaned if k.startswith("HERMES_KANBAN_")]
        for key in installer._TE_SCRUB_ENV_KEYS:
            assert key not in cleaned, key
        assert cleaned["HERMES_HOME"] == leaked_env["HERMES_HOME"]
        assert cleaned["HERMES_PROFILE"] == "engineer"
    for sidecall_only in ("TE_SIDECALL", "TE_HERMES_MODE", "PYTHONPATH"):
        assert sidecall_only not in sidecall_env

    # Compatibilidade idempotente com checkout legado já com patch desktop+kanban (estado atual da VPS).
    (te_root / "src" / "plugin" / "hermes" / "__init__.py").write_text(
        'import os\n'
        'GATEWAY_SOURCES = ("api_server", "discord", "telegram", "webhook", "desktop")\n'
        'SCHEDULED_SOURCES = ("cron", "kanban")\n\n'
        'def hermes_home():\n'
        '    return os.environ.get("HERMES_HOME") or "/tmp/hermes"\n\n'
        'def dispatch(payload, cwd, mode, home):\n'
        '    env = dict(os.environ, PYTHONUTF8="1", TE_HERMES_MODE=mode, HERMES_HOME=home)\n'
        '    return env\n\n'
        'def te_command(raw_args="", cwd=None):\n'
        '    return dict(env=dict(os.environ, PYTHONUTF8="1", HERMES_HOME=hermes_home()))["env"]\n',
        encoding="utf-8",
    )
    (te_root / "src" / "tokeneconomizer" / "plugin" / "sidecall.py").write_text(
        'import os\n\n'
        'def _hermes_env():\n'
        '    env = dict(os.environ)\n'
        '    for key in ("TE_SIDECALL", "TE_HERMES_MODE", "PYTHONPATH"):\n'
        '        env.pop(key, None)\n'
        '    return env\n',
        encoding="utf-8",
    )
    ok_before, status_before = installer._tokeneconomizer_state_ok(h, specs["tokeneconomizer"])
    assert (ok_before, status_before) == (False, "unpatched")
    upgrade_changes = installer.apply_plugins(h, ["architect-lead", "engineer", "reviewer"])
    assert any("patched desktop+kanban" in c for c in upgrade_changes)
    ok_after, status_after = installer._tokeneconomizer_state_ok(h, specs["tokeneconomizer"])
    assert (ok_after, status_after) == (True, sha)
    assert [d for d in installer.drift_report(h, ["architect-lead", "engineer", "reviewer"], False) if "tokeneconomizer" in d] == []


def test_apply_profile_tightens_group_writable_profile_dir(tmp_path, monkeypatch):
    import stat

    h = installer.Hermes("hermes", tmp_path)
    pdir = h.profile_dir("engineer")
    pdir.mkdir(parents=True)
    (pdir / "distribution.yaml").write_text("name: engineer\nversion: 1.0.0\n", encoding="utf-8")
    pdir.chmod(0o2770)
    assert stat.S_IMODE(pdir.stat().st_mode) == 0o2770

    monkeypatch.setattr(installer, "files_drift", lambda *_: [])
    monkeypatch.setattr(installer, "converge_profile_config", lambda *_: [])

    changes = installer.apply_profile(h, "engineer", set())
    mode = stat.S_IMODE(pdir.stat().st_mode)
    assert mode == 0o0750
    assert (mode & 0o022) == 0
    assert "engineer: profile home mode tightened (2770 -> 0750)" in changes


def test_converge_kanban_workspaces_links_migrates_and_symlinks(tmp_path):
    home = tmp_path / "hermes-home"
    target_root = tmp_path / "writable-workspaces"
    target_root.mkdir(parents=True)

    legacy_ws = home / "kanban" / "workspaces" / "t_legacy"
    legacy_ws.mkdir(parents=True)
    (legacy_ws / "note.txt").write_text("legacy", encoding="utf-8")

    board_ws = home / "kanban" / "boards" / "twomoney" / "workspaces" / "t_1"
    board_ws.mkdir(parents=True)
    (board_ws / "spec.md").write_text("spec-bytes", encoding="utf-8")

    changes = installer.converge_kanban_workspaces_links(home, target_root=target_root)
    assert "kanban: linked kanban/workspaces -> " + str(target_root) in changes
    assert "kanban: linked kanban/boards/twomoney/workspaces -> " + str(target_root) in changes
    assert (home / "kanban" / "workspaces").is_symlink()
    assert (home / "kanban" / "workspaces").resolve() == target_root.resolve()
    assert (home / "kanban" / "boards" / "twomoney" / "workspaces").is_symlink()
    assert (home / "kanban" / "boards" / "twomoney" / "workspaces").resolve() == target_root.resolve()
    assert (target_root / "t_legacy" / "note.txt").read_text(encoding="utf-8") == "legacy"
    assert (target_root / "t_1" / "spec.md").read_text(encoding="utf-8") == "spec-bytes"

    # Idempotent on second pass
    assert installer.converge_kanban_workspaces_links(home, target_root=target_root) == []


def test_hermes_wrapper_overrides_legacy_hermes_home_mode(tmp_path, monkeypatch):
    monkeypatch.setenv("HERMES_HOME_MODE", "2770")
    h = installer.Hermes("hermes", tmp_path)
    assert h.env["HERMES_HOME_MODE"] == "0750"


def test_sync_profile_credentials_preserves_distinct_read_and_write_tokens(tmp_path):
    for prof in ("architect-lead", "engineer", "reviewer"):
        (tmp_path / "profiles" / prof).mkdir(parents=True)
    (tmp_path / ".env").write_text("GITHUB_TOKEN=ghp-stale-default\n", encoding="utf-8")
    (tmp_path / "profiles" / "architect-lead" / ".env").write_text(
        "GITHUB_TOKEN=ghp-read-only-token\nRISEON_GITHUB_READ_TOKEN=ghp-read-only-token\n",
        encoding="utf-8",
    )
    (tmp_path / "profiles" / "engineer" / ".env").write_text(
        "GITHUB_TOKEN=ghp-engineer-write-token\nRISEON_GITHUB_TOKEN=ghp-engineer-write-token\n",
        encoding="utf-8",
    )
    (tmp_path / "profiles" / "reviewer" / ".env").write_text(
        "GITHUB_TOKEN=ghp-stale-reviewer\n",
        encoding="utf-8",
    )

    changes = installer.sync_profile_credentials(tmp_path)
    assert changes
    for c in changes:
        assert "ghp-read-only-token" not in c and "ghp-engineer-write-token" not in c

    lead_env = installer._parse_dotenv(tmp_path / "profiles" / "architect-lead" / ".env")
    assert lead_env["GITHUB_TOKEN"] == "ghp-read-only-token"
    assert lead_env["RISEON_GITHUB_READ_TOKEN"] == "ghp-read-only-token"
    assert lead_env["RISEON_GITHUB_TOKEN"] == "ghp-engineer-write-token"

    eng_env = installer._parse_dotenv(tmp_path / "profiles" / "engineer" / ".env")
    assert eng_env["GITHUB_TOKEN"] == "ghp-engineer-write-token"
    assert eng_env["RISEON_GITHUB_TOKEN"] == "ghp-engineer-write-token"
    assert "RISEON_GITHUB_READ_TOKEN" not in eng_env

    rev_env = installer._parse_dotenv(tmp_path / "profiles" / "reviewer" / ".env")
    assert rev_env["GITHUB_TOKEN"] == "ghp-read-only-token"
    assert rev_env["RISEON_GITHUB_READ_TOKEN"] == "ghp-read-only-token"
    assert "RISEON_GITHUB_TOKEN" not in rev_env

    assert installer.sync_profile_credentials(tmp_path) == []


def test_sandbox_mode_env_sync_converges_docker_gvisor(tmp_path, monkeypatch):
    engineer = tmp_path / "profiles/engineer"
    reviewer = tmp_path / "profiles/reviewer"
    engineer.mkdir(parents=True)
    reviewer.mkdir(parents=True)
    eng_env_path = engineer / ".env"
    rev_env_path = reviewer / ".env"
    eng_env_path.write_text("AITOWN_SANDBOX_MODE=risk\n", encoding="utf-8")

    monkeypatch.setattr(installer, "execution_config", lambda: {"sandbox_mode": "docker-gvisor"})
    installer.sync_profile_credentials(tmp_path)
    assert installer._parse_dotenv(eng_env_path)["AITOWN_SANDBOX_MODE"] == "docker-gvisor"
    assert installer._parse_dotenv(rev_env_path)["AITOWN_SANDBOX_MODE"] == "docker-gvisor"

    for bad_mode in ("k8s", "risk", "local", "bubblewrap"):
        monkeypatch.setattr(installer, "execution_config", lambda m=bad_mode: {"sandbox_mode": m})
        with pytest.raises(ValueError, match="unsupported sandbox_mode"):
            installer.sync_profile_credentials(tmp_path)


@pytest.mark.parametrize("bad", [
    {"sandbox_mode": "risk"},
    {"sandbox_mode": "k8s"},
    {"sandbox_mode": "docker-gvisor", "k8s": {"namespace": "sandbox"}},
    {"sandbox_mode": "docker-gvisor", "toolchains_hostpath": "/host"},
])
def test_execution_config_rejects_invalid_routing_and_hostpath(tmp_path, monkeypatch, bad):
    cfg_dir = tmp_path / "config"
    cfg_dir.mkdir()
    (cfg_dir / "execution.yaml").write_text(yaml.safe_dump(bad), encoding="utf-8")
    monkeypatch.setattr(installer, "FACTORY", cfg_dir)
    with pytest.raises(ValueError):
        installer.execution_config()


def test_github_app_jwt_signing_minting_and_rotation(tmp_path, monkeypatch):
    import base64
    import io
    import shutil
    import subprocess
    import sys
    if str(REPO) not in sys.path:
        sys.path.insert(0, str(REPO))
    from plugin import factory_platform as fp
    from plugin.forge import github as gh_forge

    openssl = shutil.which("openssl") or "/usr/bin/openssl"
    priv = tmp_path / "app.pem"
    pub = tmp_path / "app.pub.pem"
    subprocess.run([openssl, "genrsa", "-out", str(priv), "2048"], check=True, capture_output=True)
    subprocess.run([openssl, "rsa", "-in", str(priv), "-pubout", "-out", str(pub)], check=True, capture_output=True)

    pem_text = priv.read_text(encoding="utf-8")
    jwt_tok = gh_forge.build_github_app_jwt("123456", pem_text, now=1700000000)
    parts = jwt_tok.split(".")
    assert len(parts) == 3

    def _b64dec(seg: str) -> bytes:
        return base64.urlsafe_b64decode(seg + "=" * (-len(seg) % 4))

    header = json.loads(_b64dec(parts[0]))
    payload = json.loads(_b64dec(parts[1]))
    assert header == {"alg": "RS256", "typ": "JWT"}
    assert payload["iss"] == "123456" and payload["exp"] - payload["iat"] == 600

    sig_file = tmp_path / "jwt.sig"
    sig_file.write_bytes(_b64dec(parts[2]))
    ver = subprocess.run(
        [openssl, "dgst", "-sha256", "-verify", str(pub), "-signature", str(sig_file)],
        input=f"{parts[0]}.{parts[1]}".encode("ascii"),
        capture_output=True,
        check=False,
    )
    assert ver.returncode == 0

    class FakeResp(io.BytesIO):
        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

    seen_urls = []

    def fake_urlopen(req, timeout=20):
        seen_urls.append(req.full_url)
        assert req.headers.get("Authorization", "").startswith("Bearer ")
        return FakeResp(json.dumps({
            "token": "ghs_minted_installation_token_01",
            "expires_at": "2099-01-01T00:00:00Z",
            "permissions": {"contents": "write", "checks": "read"},
        }).encode("utf-8"))

    for k in ("AITOWN_GITHUB_APP_TOKEN", "AITOWN_GITHUB_READ_TOKEN", "AITOWN_GITHUB_TOKEN",
              "RISEON_GITHUB_APP_TOKEN", "RISEON_GITHUB_READ_TOKEN", "RISEON_GITHUB_TOKEN", "GITHUB_TOKEN"):
        monkeypatch.delenv(k, raising=False)
    monkeypatch.setenv("HERMES_HOME", str(tmp_path / "empty-home"))
    monkeypatch.setenv("RISEON_HERMES_ROOT", str(tmp_path / "empty-home"))
    monkeypatch.setenv("AITOWN_GITHUB_APP_ID", "123456")
    monkeypatch.setenv("AITOWN_GITHUB_APP_INSTALLATION_ID", "987654")
    monkeypatch.setenv("AITOWN_GITHUB_APP_PRIVATE_KEY_PATH", str(priv))
    fp._APP_TOKEN_CACHE.update({"token": "", "expires_epoch": 0.0, "cache_key": ""})
    tok, src = fp._mint_app_token_from_config(opener=fake_urlopen)
    assert tok == "ghs_minted_installation_token_01"
    assert seen_urls == ["https://api.github.com/app/installations/987654/access_tokens"]
    assert src == "github_app:123456"
    assert fp.github_auth_mode() == "github_app"


def test_factory_platform_prefers_token_file_over_stale_env_and_tracks_rotation(tmp_path, monkeypatch):
    import sys
    if str(REPO) not in sys.path:
        sys.path.insert(0, str(REPO))
    from plugin import factory_platform as fp

    for k in (
        "AITOWN_GITHUB_APP_TOKEN_FILE",
        "AITOWN_GITHUB_APP_TOKEN",
        "AITOWN_GITHUB_APP_ID",
        "AITOWN_GITHUB_APP_INSTALLATION_ID",
        "AITOWN_GITHUB_APP_PRIVATE_KEY_PATH",
        "AITOWN_GITHUB_READ_TOKEN",
        "AITOWN_GITHUB_TOKEN",
        "RISEON_GITHUB_APP_TOKEN_FILE",
        "RISEON_GITHUB_APP_TOKEN",
        "RISEON_GITHUB_APP_ID",
        "RISEON_GITHUB_APP_INSTALLATION_ID",
        "RISEON_GITHUB_APP_PRIVATE_KEY_PATH",
        "RISEON_GITHUB_READ_TOKEN",
        "RISEON_GITHUB_TOKEN",
        "GITHUB_TOKEN",
        "HERMES_HOME",
        "RISEON_HERMES_ROOT",
    ):
        monkeypatch.delenv(k, raising=False)

    ro_file = tmp_path / "readonly" / "token"
    ro_file.parent.mkdir(parents=True)
    ro_file.write_text("ghs_file_tok_1\n", encoding="utf-8")

    monkeypatch.setenv("GITHUB_TOKEN", "ghs_stale_env_tok")
    monkeypatch.setenv("AITOWN_GITHUB_APP_TOKEN", "ghs_stale_app_env_tok")
    monkeypatch.setenv("AITOWN_GITHUB_APP_TOKEN_FILE", str(ro_file))

    tok, src = fp._resolve_github_token_with_source()
    assert tok == "ghs_file_tok_1"
    assert src == "file:env:AITOWN_GITHUB_APP_TOKEN_FILE"
    assert fp.github_auth_mode() == "github_app"

    # Simulate root timer atomically rotating the token file on disk without restarting process.
    ro_file.write_text("ghs_file_tok_2\n", encoding="utf-8")
    tok2, src2 = fp._resolve_github_token_with_source()
    assert tok2 == "ghs_file_tok_2"
    assert src2 == "file:env:AITOWN_GITHUB_APP_TOKEN_FILE"

    # Also verify .env-configured RISEON_GITHUB_APP_TOKEN_FILE beats stale GITHUB_TOKEN in .env.
    monkeypatch.delenv("AITOWN_GITHUB_APP_TOKEN_FILE", raising=False)
    monkeypatch.delenv("GITHUB_TOKEN", raising=False)
    monkeypatch.delenv("AITOWN_GITHUB_APP_TOKEN", raising=False)
    hermes_root = tmp_path / "hermes-home"
    lead_dir = hermes_root / "profiles" / "architect-lead"
    lead_dir.mkdir(parents=True)
    (lead_dir / ".env").write_text(
        f"GITHUB_TOKEN=github_pat_stale\nRISEON_GITHUB_APP_TOKEN_FILE={ro_file}\n",
        encoding="utf-8",
    )
    monkeypatch.setenv("RISEON_HERMES_ROOT", str(hermes_root))
    tok3, src3 = fp._resolve_github_token_with_source()
    assert tok3 == "ghs_file_tok_2"
    assert src3.startswith("file:architect-lead/.env:")
    assert fp.github_auth_mode() == "github_app"


def test_sync_credentials_preserve_scoped_app_token_files(tmp_path):
    ro_file = tmp_path / "run" / "readonly" / "token"
    eng_file = tmp_path / "run" / "engineer" / "token"
    ro_file.parent.mkdir(parents=True)
    eng_file.parent.mkdir(parents=True)
    ro_file.write_text("ghs_ro_live_1\n", encoding="utf-8")
    eng_file.write_text("ghs_eng_live_2\n", encoding="utf-8")

    home = tmp_path / "hermes-home"
    for prof in ("architect-lead", "engineer", "reviewer"):
        (home / "profiles" / prof).mkdir(parents=True)

    (home / ".env").write_text(
        f"RISEON_GITHUB_APP_TOKEN_FILE={ro_file}\n"
        "RISEON_GITHUB_APP_TOKEN=ghs_ro_live_1\n"
        "GITHUB_TOKEN=ghs_ro_live_1\n"
        "RISEON_GITHUB_READ_TOKEN=ghs_ro_live_1\n"
        "RISEON_GITHUB_TOKEN=ghs_eng_live_2\n",
        encoding="utf-8",
    )
    (home / "profiles" / "architect-lead" / ".env").write_text(
        f"RISEON_GITHUB_APP_TOKEN_FILE={ro_file}\n"
        "RISEON_GITHUB_APP_TOKEN=ghs_ro_live_1\n"
        "GITHUB_TOKEN=ghs_ro_live_1\n"
        "RISEON_GITHUB_READ_TOKEN=ghs_ro_live_1\n"
        "RISEON_GITHUB_TOKEN=ghs_eng_live_2\n",
        encoding="utf-8",
    )
    (home / "profiles" / "reviewer" / ".env").write_text(
        f"RISEON_GITHUB_APP_TOKEN_FILE={ro_file}\n"
        "RISEON_GITHUB_APP_TOKEN=ghs_ro_live_1\n"
        "GITHUB_TOKEN=ghs_ro_live_1\n"
        "RISEON_GITHUB_READ_TOKEN=ghs_ro_live_1\n",
        encoding="utf-8",
    )
    (home / "profiles" / "engineer" / ".env").write_text(
        f"RISEON_GITHUB_APP_TOKEN_FILE={eng_file}\n"
        "RISEON_GITHUB_APP_TOKEN=ghs_eng_live_2\n"
        "GITHUB_TOKEN=ghs_eng_live_2\n"
        "RISEON_GITHUB_TOKEN=ghs_eng_live_2\n",
        encoding="utf-8",
    )

    first_changes = installer.sync_profile_credentials(home)
    assert all("GITHUB" not in c for c in first_changes)
    assert installer.sync_profile_credentials(home) == []
    assert installer._parse_dotenv(home / "profiles" / "reviewer" / ".env")["RISEON_GITHUB_APP_TOKEN"] == "ghs_ro_live_1"
    assert installer._parse_dotenv(home / "profiles" / "engineer" / ".env")["RISEON_GITHUB_APP_TOKEN"] == "ghs_eng_live_2"

    (home / "profiles" / "reviewer" / ".env").write_text("GITHUB_TOKEN=stale_ro\n", encoding="utf-8")
    changes = installer.sync_profile_credentials(home)
    assert any(c.startswith("reviewer:") for c in changes)
    rev_env = installer._parse_dotenv(home / "profiles" / "reviewer" / ".env")
    assert rev_env["RISEON_GITHUB_APP_TOKEN_FILE"] == str(ro_file)
    assert rev_env["RISEON_GITHUB_APP_TOKEN"] == "ghs_ro_live_1"
    assert rev_env["GITHUB_TOKEN"] == "ghs_ro_live_1"
    assert "RISEON_GITHUB_TOKEN" not in rev_env


def test_apply_policy_removes_from_list_preserving_other_plugins():
    live = {
        "plugins": {
            "enabled": [
                "custom-plugin",
                "antigravity-subscription-directsdk",
                "antigravity-oauth",
                "snyk",
                "hindsight",
                "claude-subscription-directsdk",
                "aitown-governance",
            ],
            "disabled": ["antigravity-oauth", "snyk", "hindsight", "some-disabled-plugin"],
            "entries": {
                "claude-subscription-directsdk": {
                    "claude_config_dir": "/var/lib/aitown/hermes-home/claude",
                    "extra_usage": "stop",
                },
            },
        },
    }
    out = installer.apply_policy(live, LEAD_POLICY)
    assert out["plugins"]["enabled"] == [
        "custom-plugin",
        "aitown-governance",
        "advanced-delegation",
        "hermes-security",
        "quota",
        "tokeneconomizer",
        "google",
        "claude-subscription-directsdk-experimental",
        "hermes-mobile-app-connector",
        "holographic",
        "aitown-sandbox",
    ]
    assert "claude-subscription-directsdk" not in out["plugins"]["enabled"]
    assert "claude-subscription-directsdk" not in out["plugins"]["entries"]
    assert out["plugins"]["entries"]["claude-subscription-directsdk-experimental"]["settings"] == {
        "claude_config_dir": "/var/lib/aitown/hermes-home/claude",
        "max_concurrent": 2,
        "extra_usage": "stop",
        "claude_code_telemetry": False,
    }
    assert out["plugins"]["disabled"] == ["some-disabled-plugin"]
    assert out["plugins"]["entries"]["hermes-security"]["allow_gateway_injection"] is False


def test_remove_retired_plugins_and_drift_report(tmp_path):
    h = installer.Hermes("hermes", tmp_path)

    # Set up retired plugin directory, symlink, install metadata, and config entries.
    default_plugins = tmp_path / "plugins"
    (default_plugins / "antigravity-oauth").mkdir(parents=True)
    (default_plugins / "antigravity-oauth" / "plugin.py").write_text("x=1\n", encoding="utf-8")
    (default_plugins / "snyk").mkdir(parents=True)
    (default_plugins / "snyk" / "plugin.yaml").write_text("name: snyk\n", encoding="utf-8")
    (default_plugins / ".install-metadata.json").write_text(
        json.dumps({"antigravity-oauth": {"pinned": True}, "snyk": {"pinned": True}, "quota": {"pinned": True}}),
        encoding="utf-8",
    )
    (tmp_path / "config.yaml").write_text(
        yaml.safe_dump({"plugins": {"enabled": ["aitown-governance", "antigravity-oauth", "snyk"]}}),
        encoding="utf-8",
    )

    rev_dir = tmp_path / "profiles" / "reviewer"
    rev_plugins = rev_dir / "plugins"
    (rev_plugins / "antigravity-subscription-directsdk").mkdir(parents=True)
    symlink_target = tmp_path / "external-ag-oauth"
    symlink_target.mkdir()
    (rev_plugins / "antigravity-oauth").symlink_to(symlink_target)
    (rev_plugins / ".install-metadata.json").write_text(
        json.dumps({"antigravity-subscription-directsdk": {"pinned": True}, "custom-pinned": {"pinned": True}}),
        encoding="utf-8",
    )
    (rev_dir / "config.yaml").write_text(
        yaml.safe_dump({
            "plugins": {
                "enabled": ["antigravity-oauth", "antigravity-subscription-directsdk", "aitown-governance"],
                "disabled": ["antigravity-oauth"],
            }
        }),
        encoding="utf-8",
    )

    before = [d for d in installer.drift_report(h, ["reviewer"], False) if "retired plugin" in d]
    assert "default: retired plugin antigravity-oauth present" in before
    assert "default: retired plugin snyk present" in before
    assert "reviewer: retired plugin antigravity-oauth present" in before
    assert "reviewer: retired plugin antigravity-subscription-directsdk present" in before

    changes = installer.remove_retired_plugins(h, ["reviewer"])
    assert any("default: retired plugin antigravity-oauth removed" in c for c in changes)
    assert any("default: retired plugin snyk removed" in c for c in changes)
    assert any("reviewer: retired plugin antigravity-subscription-directsdk removed" in c for c in changes)
    assert not (default_plugins / "antigravity-oauth").exists()
    assert not (default_plugins / "snyk").exists()
    assert not (rev_plugins / "antigravity-subscription-directsdk").exists()
    assert not (rev_plugins / "antigravity-oauth").is_symlink()
    assert symlink_target.is_dir()  # symlink removed, external target untouched

    default_meta = json.loads((default_plugins / ".install-metadata.json").read_text(encoding="utf-8"))
    assert default_meta == {"quota": {"pinned": True}}
    rev_meta = json.loads((rev_plugins / ".install-metadata.json").read_text(encoding="utf-8"))
    assert rev_meta == {"custom-pinned": {"pinned": True}}

    default_cfg = yaml.safe_load((tmp_path / "config.yaml").read_text(encoding="utf-8"))
    assert default_cfg["plugins"]["enabled"] == ["aitown-governance"]
    rev_cfg = yaml.safe_load((rev_dir / "config.yaml").read_text(encoding="utf-8"))
    assert rev_cfg["plugins"]["enabled"] == ["aitown-governance"]
    assert rev_cfg["plugins"]["disabled"] == []

    after = [d for d in installer.drift_report(h, ["reviewer"], False) if "retired plugin" in d]
    assert after == []


def test_lead_only_memory_plugin_is_withdrawn_from_workers(tmp_path):
    """ADR-0009: holographic is pinned for architect-lead only; a Hub synced before keeps it in worker profiles."""
    h = installer.Hermes("hermes", tmp_path)
    assert installer.plugin_specs()["holographic"]["profiles"] == ["architect-lead"]

    eng_dir = tmp_path / "profiles" / "engineer"
    eng_plugins = eng_dir / "plugins"
    (eng_plugins / "holographic").mkdir(parents=True)
    (eng_plugins / "holographic" / "__init__.py").write_text("x = 1\n", encoding="utf-8")
    (eng_plugins / "aitown-governance").mkdir()
    (eng_plugins / "operator-plugin").mkdir()  # not factory-pinned: never touched
    (eng_plugins / ".install-metadata.json").write_text(
        json.dumps({"holographic": {"pinned": True}, "operator-plugin": {"pinned": True}}), encoding="utf-8")
    (eng_dir / "config.yaml").write_text(
        yaml.safe_dump({"plugins": {"enabled": ["aitown-governance", "holographic"], "disabled": ["holographic"]}}),
        encoding="utf-8")
    lead_plugins = tmp_path / "profiles" / "architect-lead" / "plugins"
    (lead_plugins / "holographic").mkdir(parents=True)

    names = ["architect-lead", "engineer"]
    before = [d for d in installer.drift_report(h, names, False) if "not listed" in d]
    assert before == ["engineer: plugin holographic present but not listed for this profile"]

    changes = installer.remove_unlisted_plugins(h, names)
    assert changes == ["engineer: plugin holographic removed (not listed for this profile)"]
    assert not (eng_plugins / "holographic").exists()
    assert (eng_plugins / "aitown-governance").is_dir() and (eng_plugins / "operator-plugin").is_dir()
    assert (lead_plugins / "holographic").is_dir()
    assert json.loads((eng_plugins / ".install-metadata.json").read_text(encoding="utf-8")) == {"operator-plugin": {"pinned": True}}
    eng_cfg = yaml.safe_load((eng_dir / "config.yaml").read_text(encoding="utf-8"))
    assert eng_cfg["plugins"] == {"enabled": ["aitown-governance"], "disabled": []}

    assert [d for d in installer.drift_report(h, names, False) if "not listed" in d] == []
    assert installer.remove_unlisted_plugins(h, names) == []


def test_hermes_wrapper_disables_lazy_installs_and_cleans_retired_plugin_markers(tmp_path):
    h = installer.Hermes("hermes", tmp_path)
    assert h.env["HERMES_DISABLE_LAZY_INSTALLS"] == "1"

    default_cache = tmp_path / "cache"
    default_cache.mkdir(parents=True)
    (default_cache / "default-plugins.installing-snyk").write_text("", encoding="utf-8")
    (tmp_path / "plugins" / "snyk").mkdir(parents=True)
    (tmp_path / "config.yaml").write_text(
        yaml.safe_dump({
            "plugins": {"enabled": ["aitown-governance", "snyk"]},
            "_default_plugins_installed": ["snyk", "hermes-mobile-app-connector"],
        }),
        encoding="utf-8",
    )

    eng_dir = tmp_path / "profiles" / "engineer"
    eng_cache = eng_dir / "cache"
    eng_cache.mkdir(parents=True)
    (eng_cache / "default-plugins.placed-snyk").write_text("", encoding="utf-8")
    (eng_cache / "left-core-default-snyk.failed").write_text("", encoding="utf-8")
    (eng_cache / "unrelated-cache-file").write_text("keep", encoding="utf-8")
    (eng_dir / "config.yaml").write_text(
        yaml.safe_dump({"plugins": {"enabled": ["aitown-governance"]}, "_default_plugins_installed": ["snyk"]}),
        encoding="utf-8",
    )

    before = [d for d in installer.drift_report(h, ["engineer"], False) if "snyk" in d]
    assert sorted(before) == [
        "default: retired plugin snyk present",
        "engineer: retired plugin snyk present",
    ]

    changes = installer.remove_retired_plugins(h, ["engineer"])
    assert any("default: retired plugin snyk removed" in c for c in changes)
    assert any("default-plugins.installing-snyk removed" in c for c in changes)
    assert any("default: retired plugin snyk removed from _default_plugins_installed" in c for c in changes)
    assert any("default-plugins.placed-snyk removed" in c for c in changes)
    assert any("left-core-default-snyk.failed removed" in c for c in changes)
    assert not (default_cache / "default-plugins.installing-snyk").exists()
    assert not (eng_cache / "default-plugins.placed-snyk").exists()
    assert not (eng_cache / "left-core-default-snyk.failed").exists()
    assert (eng_cache / "unrelated-cache-file").is_file()

    default_cfg = yaml.safe_load((tmp_path / "config.yaml").read_text(encoding="utf-8"))
    assert default_cfg["plugins"]["enabled"] == ["aitown-governance"]
    assert default_cfg["_default_plugins_installed"] == ["hermes-mobile-app-connector"]
    eng_cfg = yaml.safe_load((eng_dir / "config.yaml").read_text(encoding="utf-8"))
    assert eng_cfg["_default_plugins_installed"] == []

    after = [d for d in installer.drift_report(h, ["engineer"], False) if "retired plugin" in d]
    assert after == []


def test_dashboard_home_catalog_plugin_applied_and_drift_checked(tmp_path, monkeypatch):
    mobile_sha = installer.plugin_specs()["hermes-mobile-app-connector"]["ref"]
    claude_sha = installer.plugin_specs()["claude-subscription-directsdk-experimental"]["ref"]
    manifest_by_source = {"claude-subscription-directsdk": "claude-subscription-directsdk-experimental"}

    class FakeHermes(installer.Hermes):
        def __init__(self, home):
            super().__init__("hermes", home)
            self.calls = []

        def run(self, *args, **kwargs):
            self.calls.append(args)
            if len(args) >= 6 and args[0] == "-p" and args[2:4] == ("plugins", "install"):
                profile = args[1]
                source = args[4]
                manifest_name = manifest_by_source.get(source, source)
                ref = args[args.index("--ref") + 1]
                pdir = self.profile_dir(profile)
                meta_path = pdir / "plugins" / ".install-metadata.json"
                meta_path.parent.mkdir(parents=True, exist_ok=True)
                meta = json.loads(meta_path.read_text(encoding="utf-8")) if meta_path.is_file() else {}
                meta[manifest_name] = {"pinned": True, "revision": ref}
                meta_path.write_text(json.dumps(meta), encoding="utf-8")
                if "--enable" in args:
                    cfg_path = pdir / "config.yaml"
                    data = yaml.safe_load(cfg_path.read_text(encoding="utf-8")) if cfg_path.is_file() else {}
                    plugins = data.setdefault("plugins", {})
                    enabled = list(plugins.get("enabled") or [])
                    if manifest_name not in enabled:
                        enabled.append(manifest_name)
                    plugins["enabled"] = enabled
                    cfg_path.write_text(yaml.safe_dump(data, sort_keys=False), encoding="utf-8")
            elif len(args) >= 5 and args[0] == "-p" and args[2:4] == ("plugins", "enable"):
                cfg_path = self.profile_dir(args[1]) / "config.yaml"
                data = yaml.safe_load(cfg_path.read_text(encoding="utf-8")) if cfg_path.is_file() else {}
                plugins = data.setdefault("plugins", {})
                enabled = list(plugins.get("enabled") or [])
                if args[4] not in enabled:
                    enabled.append(args[4])
                plugins["enabled"] = enabled
                cfg_path.write_text(yaml.safe_dump(data, sort_keys=False), encoding="utf-8")
            return ""

    h = FakeHermes(tmp_path)
    (tmp_path / "config.yaml").write_text(yaml.safe_dump({"plugins": {"enabled": []}}), encoding="utf-8")
    for prof in ("architect-lead", "engineer", "reviewer"):
        pdir = tmp_path / "profiles" / prof
        pdir.mkdir(parents=True)
        (pdir / "config.yaml").write_text(yaml.safe_dump({"plugins": {"enabled": []}}), encoding="utf-8")

    # Skip tokeneconomizer network clone in this unit test while keeping real checks for all other plugins.
    specs = installer.plugin_specs()
    specs.pop("tokeneconomizer", None)
    monkeypatch.setattr(installer, "plugin_specs", lambda: specs)

    before = installer.drift_report(h, ["architect-lead", "engineer", "reviewer"], False)
    before_mobile = [d for d in before if "hermes-mobile-app-connector" in d]
    assert f"default: plugin hermes-mobile-app-connector at none (want {mobile_sha[:12]})" in before_mobile
    assert "default: plugin hermes-mobile-app-connector not enabled in config.yaml" in before_mobile
    assert f"architect-lead: plugin hermes-mobile-app-connector at none (want {mobile_sha[:12]})" in before_mobile
    before_claude = [d for d in before if "claude-subscription-directsdk" in d]
    assert f"default: plugin claude-subscription-directsdk-experimental at none (want {claude_sha[:12]})" in before_claude
    assert "default: plugin claude-subscription-directsdk-experimental not enabled in config.yaml" in before_claude
    assert f"architect-lead: plugin claude-subscription-directsdk-experimental at none (want {claude_sha[:12]})" in before_claude
    assert f"engineer: plugin claude-subscription-directsdk-experimental at none (want {claude_sha[:12]})" in before_claude

    changes = installer.apply_plugins(h, ["architect-lead", "engineer", "reviewer"])
    assert f"default: plugin hermes-mobile-app-connector @ {mobile_sha[:12]}" in changes
    assert f"architect-lead: plugin hermes-mobile-app-connector @ {mobile_sha[:12]}" in changes
    assert f"default: plugin claude-subscription-directsdk-experimental @ {claude_sha[:12]}" in changes
    assert f"architect-lead: plugin claude-subscription-directsdk-experimental @ {claude_sha[:12]}" in changes
    assert f"engineer: plugin claude-subscription-directsdk-experimental @ {claude_sha[:12]}" in changes
    for prof in ("default", "architect-lead", "engineer"):
        assert any(
            len(c) >= 5 and c[1] == prof and c[2:5] == ("plugins", "install", "claude-subscription-directsdk")
            for c in h.calls
        ), prof

    after = installer.drift_report(h, ["architect-lead", "engineer", "reviewer"], False)
    assert [d for d in after if "hermes-mobile-app-connector" in d] == []
    assert [d for d in after if "claude-subscription-directsdk" in d] == []
    # Never installed on engineer or reviewer workers (mobile) or reviewer (claude)
    assert not any(
        len(c) >= 5 and c[1] in {"engineer", "reviewer"} and c[4] == "hermes-mobile-app-connector"
        for c in h.calls
    )
    assert not any(
        len(c) >= 5 and c[1] == "reviewer" and c[4] == "claude-subscription-directsdk"
        for c in h.calls
    )


def test_auxiliary_triage_defaults_seed_missing_and_preserve_operator_overrides(tmp_path):
    h = installer.Hermes("hermes", tmp_path)

    # Empty root config sees auxiliary.triage_specifier.* and kanban_decomposer.* as missing defaults.
    (tmp_path / "config.yaml").write_text(yaml.safe_dump({"model": {"provider": "openai-codex", "default": "gpt-6.1-sol"}}), encoding="utf-8")
    missing_drift = installer.home_drift_keys(h)
    assert "auxiliary.triage_specifier.provider" in missing_drift
    assert "auxiliary.triage_specifier.fallback_chain" in missing_drift
    assert "auxiliary.kanban_decomposer.fallback_chain" in missing_drift

    # Live partial config without fallback_chain reports only the missing key.
    (tmp_path / "config.yaml").write_text(
        yaml.safe_dump({
            "auxiliary": {
                "triage_specifier": {"provider": "nous", "model": "deepseek/deepseek-v4.1-flash", "timeout": 90},
                "kanban_decomposer": {"provider": "openai-codex", "model": "gpt-5.6-luna", "timeout": 120},
            }
        }),
        encoding="utf-8",
    )
    partial_drift = installer.home_drift_keys(h)
    assert "auxiliary.triage_specifier.fallback_chain" in partial_drift
    assert "auxiliary.kanban_decomposer.fallback_chain" in partial_drift
    assert "auxiliary.triage_specifier.provider" not in partial_drift

    # Custom operator values (even empty fallback_chain) produce zero auxiliary drift.
    (tmp_path / "config.yaml").write_text(
        yaml.safe_dump({
            "auxiliary": {
                "triage_specifier": {
                    "provider": "kilocode",
                    "model": "qwen/qwen3.8-flash",
                    "timeout": 90,
                    "fallback_chain": [],
                },
                "kanban_decomposer": {
                    "provider": "nous",
                    "model": "google/gemini-4-argon",
                    "timeout": 150,
                    "fallback_chain": [{"provider": "kilocode", "model": "qwen/qwen3.8-flash"}],
                },
            }
        }),
        encoding="utf-8",
    )
    custom_drift = installer.home_drift_keys(h)
    assert not any(k.startswith(installer.HOME_DEFAULT_KEYS) for k in custom_drift), custom_drift

    # Architect-lead merge policy seeds missing fallback_chain and preserves existing operator edits.
    partial_lead = {
        "auxiliary": {
            "triage_specifier": {"provider": "nous", "model": "deepseek/deepseek-v4.1-flash", "timeout": 90},
        }
    }
    merged_seed = installer.plain(installer.apply_policy(partial_lead, LEAD_POLICY))
    assert merged_seed["auxiliary"]["triage_specifier"]["provider"] == "nous"
    assert merged_seed["auxiliary"]["triage_specifier"]["model"] == "deepseek/deepseek-v4.1-flash"
    assert merged_seed["auxiliary"]["triage_specifier"]["timeout"] == 90
    assert merged_seed["auxiliary"]["triage_specifier"]["fallback_chain"] == LEAD_POLICY["defaults"]["auxiliary"]["triage_specifier"]["fallback_chain"]
    assert merged_seed["auxiliary"]["kanban_decomposer"] == LEAD_POLICY["defaults"]["auxiliary"]["kanban_decomposer"]

    edited_lead = {
        "auxiliary": {
            "triage_specifier": {
                "provider": "kilocode",
                "model": "qwen/qwen3.8-flash",
                "timeout": 45,
                "fallback_chain": [{"provider": "nous", "model": "deepseek/deepseek-v4.1-flash"}],
            },
            "kanban_decomposer": {
                "provider": "auto",
                "model": "",
                "timeout": 180,
                "fallback_chain": [],
            },
        }
    }
    merged_custom = installer.plain(installer.apply_policy(edited_lead, LEAD_POLICY))
    assert merged_custom["auxiliary"]["triage_specifier"] == edited_lead["auxiliary"]["triage_specifier"]
    assert merged_custom["auxiliary"]["kanban_decomposer"] == edited_lead["auxiliary"]["kanban_decomposer"]
    assert merged_custom["auxiliary"]["goal_judge"] == LEAD_POLICY["enforce"]["auxiliary"]["goal_judge"]


# --- Telegram through the Hub credential gateway (ADR-0010) -------------------------------------------------------

def test_home_policy_without_gateway_is_home_yaml(monkeypatch):
    monkeypatch.delenv(installer.TELEGRAM_BOT_API_ENV, raising=False)
    policy = installer.home_policy()
    assert policy == installer.flatten(installer.load_yaml(installer.FACTORY / "home.yaml"))
    assert "platforms.telegram.extra.base_url" not in policy


def test_home_policy_routes_telegram_through_gateway(monkeypatch):
    monkeypatch.setenv(installer.TELEGRAM_BOT_API_ENV, "http://aitown-credential-gateway:8080/telegram/")
    policy = installer.home_policy()
    assert policy["platforms.telegram.extra.base_url"] == "http://aitown-credential-gateway:8080/telegram/bot"
    assert policy["platforms.telegram.extra.base_file_url"] == "http://aitown-credential-gateway:8080/telegram/file/bot"
    # The factory's own Telegram settings are kept next to the overlay.
    assert "platforms.telegram.extra.command_menu.max_commands" in policy


@pytest.mark.parametrize("bad", ["ftp://gw/telegram", "http://gw/telegram?x=1", "http://user@gw/telegram", "gw/telegram"])
def test_home_policy_rejects_odd_telegram_urls(monkeypatch, bad):
    monkeypatch.setenv(installer.TELEGRAM_BOT_API_ENV, bad)
    with pytest.raises(SystemExit):
        installer.home_policy()


def test_hub_compose_wires_telegram_gateway_for_bootstrap_and_runtime():
    compose = yaml.safe_load((REPO.parent / "hub" / "compose.yaml").read_text(encoding="utf-8"))
    for name in ("hermes-bootstrap", "hermes"):
        env = compose["services"][name]["environment"]
        assert env[installer.TELEGRAM_BOT_API_ENV] == "http://aitown-credential-gateway:8080/telegram"
    assert compose["services"]["hermes"]["environment"]["AITOWN_SKIP_FACTORY_BOOTSTRAP"] == "1"
    # The bootstrap that reaches GitHub/PyPI must not hold any secret.
    boot = compose["services"]["hermes-bootstrap"]
    assert "env_file" not in boot
    assert not [k for k in boot["environment"] if k != "TOKENECONOMIZER_HOME" and any(s in k for s in ("TOKEN", "KEY", "PASSWORD", "SECRET"))]
    # This public path must be shared through a persistent volume, never the disposable bootstrap home.
    for name in ("hermes-bootstrap", "hermes"):
        service = compose["services"][name]
        assert service["environment"]["TOKENECONOMIZER_HOME"] == "/var/lib/aitown/hermes-home/.tokeneconomizer"
        assert "hermes-home:/var/lib/aitown/hermes-home" in service["volumes"]


def test_upstream_left_core_marker_is_metadata_but_sandbox_policy_still_detects_drift(tmp_path):
    cfg = installer.load_yaml(REPO / "profiles/reviewer/config.yaml")
    cfg["_left_core_installed"] = True
    path = tmp_path / "config.yaml"
    path.write_text(yaml.safe_dump(cfg))
    assert not installer.config_drift("reviewer", path)
    cfg.setdefault("terminal", {})["backend"] = "local"
    path.write_text(yaml.safe_dump(cfg))
    assert installer.config_drift("reviewer", path)


def test_required_pm_extras_match_hermes_lock_sh():
    import re

    lock_sh = (REPO.parent / "hub" / "images" / "hermes" / "lock.sh").read_text(encoding="utf-8")
    m = re.search(r"^extras=\(([^)]+)\)", lock_sh, re.MULTILINE)
    assert m, "extras=(...) declaration missing from hub/images/hermes/lock.sh"
    locked_extras = tuple(m.group(1).split())
    assert installer.REQUIRED_PM_EXTRAS == locked_extras


def test_sync_pm_extras_noop_without_installs_or_pm(tmp_path, monkeypatch):
    import sys
    from types import SimpleNamespace

    sync_calls = []
    fake_pm = SimpleNamespace(
        enabled_extras=lambda: ["web"],
        sync_venv=lambda extras, **kw: sync_calls.append((extras, kw)),
    )
    monkeypatch.setitem(sys.modules, "pm", fake_pm)
    # Without installs/, PM venv is inactive; runtime uses /opt/venv directly.
    assert installer.sync_pm_extras(tmp_path) == []
    assert installer.pm_extras_drift(tmp_path) == []
    assert sync_calls == []

    # With installs/ present but pm unavailable (host/CI Python), gracefully no-ops.
    (tmp_path / "installs").mkdir()
    monkeypatch.setitem(sys.modules, "pm", None)
    assert installer.sync_pm_extras(tmp_path) == []
    assert installer.pm_extras_drift(tmp_path) == []


def test_sync_pm_extras_syncs_missing_extras_and_scopes_hermes_home(tmp_path, monkeypatch):
    import os
    import sys
    from types import SimpleNamespace

    (tmp_path / "installs").mkdir()
    seen = []
    enabled = ["web"]

    def fake_enabled():
        seen.append(("enabled", os.environ.get("HERMES_HOME")))
        return list(enabled)

    def fake_sync(extras, **kwargs):
        seen.append(("sync", os.environ.get("HERMES_HOME"), list(extras), kwargs))
        enabled.extend(e for e in extras if e not in enabled)

    monkeypatch.setitem(sys.modules, "pm", SimpleNamespace(enabled_extras=fake_enabled, sync_venv=fake_sync))
    monkeypatch.setenv("HERMES_HOME", "/tmp/original-hermes-home")

    assert installer.pm_extras_drift(tmp_path) == [
        "pm: missing required extras: anthropic, telegram, firecrawl, mcp"
    ]
    changes = installer.sync_pm_extras(tmp_path)
    assert changes == ["pm: synced required extras (anthropic, telegram, firecrawl, mcp)"]
    assert seen[0] == ("enabled", str(tmp_path))
    assert seen[1] == ("enabled", str(tmp_path))
    assert seen[2] == ("sync", str(tmp_path), list(installer.REQUIRED_PM_EXTRAS), {"explicit": True})
    assert os.environ.get("HERMES_HOME") == "/tmp/original-hermes-home"

    # Second pass after extras are enabled is a clean no-op with zero drift.
    assert installer.sync_pm_extras(tmp_path) == []
    assert installer.pm_extras_drift(tmp_path) == []
