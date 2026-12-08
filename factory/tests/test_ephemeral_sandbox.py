from __future__ import annotations

import importlib.util
import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(REPO))

from plugin.gates_and_blockers import classify_blocker  # noqa: E402
from plugin.project_contract import detect_project_stack  # noqa: E402


def _load_installer():
    spec = importlib.util.spec_from_file_location("install_profiles_ephemeral_test", REPO / "scripts" / "install_profiles.py")
    assert spec and spec.loader
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def test_triage_docker_unavailable_is_auto_recoverable_capability_block():
    info = classify_blocker(
        {
            "status": "triage",
            "assignee": "engineer",
            "title": "Upgrade deps",
            "block_recurrences": 5,
            "block_kind": "runtime_error",
            "last_failure_error": "DockerUnavailableException: /var/run/docker.sock",
        }
    )
    assert info["category"] == "needs_capability"
    assert info["auto_recoverable"] is True


def test_detect_project_stack_has_no_testcontainers_guesswork(tmp_path):
    (tmp_path / "Api.Tests.csproj").write_text(
        '<Project><ItemGroup><PackageReference Include="Testcontainers.PostgreSql" Version="4.0.0"/></ItemGroup></Project>'
    )
    stack = detect_project_stack(tmp_path)
    assert "uses_testcontainers" not in stack and "container_services" not in stack
    assert stack["integration_evidence"] == "github_actions"


def test_execution_yaml_uses_static_toolchains_pvc_without_hostpath(monkeypatch):
    installer = _load_installer()
    cfg = installer.execution_config()
    assert cfg["k8s"]["toolchains_pvc"] == "sandbox-toolchains-cache"
    assert "toolchains_hostpath" not in cfg["k8s"]

    monkeypatch.setattr(
        installer,
        "load_yaml",
        lambda _: {"sandbox_mode": "k8s", "k8s": {"toolchains_hostpath": "/var/lib/aitown-agent/toolchains"}},
    )
    with pytest.raises(ValueError, match="toolchains_hostpath"):
        installer.execution_config()
