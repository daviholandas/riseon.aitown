import sys
import types
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
agent = types.ModuleType("agent")
provider = types.ModuleType("agent.terminal_env_provider")
provider.TerminalEnvironmentProvider = type("TerminalEnvironmentProvider", (), {})
tools = types.ModuleType("tools")
envs = types.ModuleType("tools.environments")
base = types.ModuleType("tools.environments.base")
base.BaseEnvironment = type("BaseEnvironment", (), {"__init__": lambda self, cwd, timeout: setattr(self, "cwd", cwd)})
sys.modules.update({
    "agent": agent,
    "agent.terminal_env_provider": provider,
    "tools": tools,
    "tools.environments": envs,
    "tools.environments.base": base,
})

import sandbox as sb  # noqa: E402
from sandbox import resolve_sandbox_route  # noqa: E402


def test_container_only_sandbox_route_and_rejects_non_gvisor():
    cfg = {"sandbox_mode": "docker-gvisor"}
    assert resolve_sandbox_route("t-1", env={}, execution_cfg=cfg) == {
        "backend": "docker-gvisor",
        "mode": "docker-gvisor",
        "task_id": "t-1",
    }
    assert resolve_sandbox_route("default", env={"HERMES_KANBAN_TASK": "t_kanban"}, execution_cfg=cfg) == {
        "backend": "docker-gvisor",
        "mode": "docker-gvisor",
        "task_id": "t_kanban",
    }
    for bad_mode in ("k8s", "risk", "local", "bubblewrap"):
        with pytest.raises(ValueError, match="unsupported sandbox_mode"):
            resolve_sandbox_route("t", env={}, execution_cfg={"sandbox_mode": bad_mode})
        with pytest.raises(ValueError, match="unsupported sandbox_mode"):
            resolve_sandbox_route("t", env={"AITOWN_SANDBOX_MODE": bad_mode}, execution_cfg=cfg)


def test_container_provider_delegates_to_docker_gvisor_and_fails_closed(tmp_path, monkeypatch):
    calls = []
    gvisor = type("GVisor", (), {
        "create_environment": lambda self, **kw: calls.append(kw) or "gvisor-env",
        "is_available": lambda self: True,
    })()
    provider = sb.ContainerSandboxProvider(
        provider_resolver=lambda name: gvisor,
        execution_cfg={"sandbox_mode": "docker-gvisor"},
    )
    assert provider.name == "aitown-sandbox"
    assert provider.default_cwd == "/workspaces"
    assert provider.create_environment(cwd="/workspaces", timeout=60, task_id="card-9") == "gvisor-env"
    assert calls[-1]["cwd"] == "/workspaces"
    assert calls[-1]["task_id"] == "card-9"

    # Fails closed when sandbox-broker Unix socket is absent
    missing_sock = tmp_path / "missing.sock"
    monkeypatch.setenv("AITOWN_SANDBOX_BROKER_SOCKET", str(missing_sock))
    real_provider = sb.ContainerSandboxProvider(execution_cfg={"sandbox_mode": "docker-gvisor"})
    assert real_provider.is_available() is False
    with pytest.raises(RuntimeError, match="sandbox-broker unavailable"):
        real_provider.create_environment(cwd="/workspaces", timeout=30, task_id="card-10")
