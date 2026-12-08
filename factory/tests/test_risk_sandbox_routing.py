import sqlite3
import sys
import types
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
agent = types.ModuleType("agent")
provider = types.ModuleType("agent.terminal_env_provider")
provider.TerminalEnvironmentProvider = type("TerminalEnvironmentProvider", (), {})
tools = types.ModuleType("tools")
envs = types.ModuleType("tools.environments")
base = types.ModuleType("tools.environments.base")
base.BaseEnvironment = type("BaseEnvironment", (), {"__init__": lambda self, cwd, timeout: setattr(self, "cwd", cwd)})
out = types.ModuleType("tools.environments.base_output")
out._popen_bash = lambda *a, **k: None
policy = types.ModuleType("tools.environments.local_env_policy")
policy._is_hermes_internal_secret = lambda n: False
remote = types.ModuleType("tools.environments.remote_common")
remote.bash_argv = lambda *a, **k: []
remote.load_hermes_env_vars = lambda: {}
remote.resolve_passthrough_env = lambda **k: ({}, set())
sys.modules.update({
    "agent": agent,
    "agent.terminal_env_provider": provider,
    "tools": tools,
    "tools.environments": envs,
    "tools.environments.base": base,
    "tools.environments.base_output": out,
    "tools.environments.local_env_policy": policy,
    "tools.environments.remote_common": remote,
})

import sandbox as sb  # noqa: E402
from sandbox import resolve_sandbox_route  # noqa: E402


def test_risk_route_matrix_and_overrides():
    cfg = {
        "sandbox_mode": "risk",
        "risk_routing": {
            "routine": "docker-gvisor",
            "feature": "docker-gvisor",
            "sensitive": "k8s",
            "infra": "k8s",
            "default": "docker-gvisor",
        },
    }
    for risk, backend in (("routine", "docker-gvisor"), ("feature", "docker-gvisor"), ("sensitive", "k8s"), ("infra", "k8s")):
        assert resolve_sandbox_route("t", env={"AITOWN_TASK_RISK_CLASS": risk}, execution_cfg=cfg)["backend"] == backend
    assert resolve_sandbox_route("t", env={"AITOWN_SANDBOX_MODE": "docker-gvisor"}, execution_cfg=cfg)["backend"] == "docker-gvisor"
    assert resolve_sandbox_route("t", env={}, execution_cfg={"sandbox_mode": "k8s"})["backend"] == "k8s"


def test_profile_board_sqlite_lookup(tmp_path):
    root = tmp_path
    board = root / "kanban/boards/produtos"
    board.mkdir(parents=True)
    (root / "kanban/current").write_text("produtos")
    db = sqlite3.connect(board / "kanban.db")
    db.execute("CREATE TABLE tasks (id TEXT PRIMARY KEY, body TEXT, risk_class TEXT, workflow_template_id TEXT)")
    db.execute("INSERT INTO tasks VALUES (?,?,?,?)", ("task-1", "[risk=sensitive]", None, "routine-fix"))
    db.commit()
    db.close()
    env = {"HERMES_HOME": str(root / "profiles/engineer")}
    found = sb._lookup_task_risk("task-1", env=env)
    assert found["body"] == "[risk=sensitive]" and found["workflow_template_id"] == "routine-fix"
    assert resolve_sandbox_route("task-1", env={**env, "AITOWN_SANDBOX_MODE": "risk"}, execution_cfg={"sandbox_mode": "risk"})["risk_class"] == "sensitive"


def test_risk_provider_delegates_or_fails_closed(monkeypatch):
    calls = []
    real_sandbox = sb.SandboxEnvironment
    gvisor = type("GVisor", (), {"create_environment": lambda self, **kw: calls.append(kw) or "gvisor-env", "is_available": lambda self: True})()
    provider = sb.RiskRoutedSandboxProvider(
        provider_resolver=lambda name: gvisor,
        execution_cfg={"sandbox_mode": "risk", "risk_routing": {"routine": "docker-gvisor", "feature": "docker-gvisor", "sensitive": "k8s", "infra": "k8s"}},
        task_lookup=lambda task: {"risk_class": task},
    )
    monkeypatch.setattr(sb, "SandboxEnvironment", lambda cwd, timeout, task_id: ("k8s-env", cwd, task_id))
    for risk in ("routine", "feature"):
        assert provider.create_environment(cwd="/workspaces", timeout=1, task_id=risk) == "gvisor-env"
        assert calls[-1]["cwd"] == "/workspaces"
    for risk in ("sensitive", "infra"):
        assert provider.create_environment(cwd="/workspaces", timeout=1, task_id=risk) == ("k8s-env", "/workspace", risk)
    monkeypatch.setattr(sb, "SandboxEnvironment", real_sandbox)
    monkeypatch.setattr(sb, "forward_names", lambda: ())
    monkeypatch.setattr(sb.shutil, "which", lambda name: "/usr/bin/kubectl")
    monkeypatch.delenv("AITOWN_K8S_SANDBOX_KUBECONFIG", raising=False)
    monkeypatch.delenv("RISEON_K8S_SANDBOX_KUBECONFIG", raising=False)
    with __import__("pytest").raises(RuntimeError, match=r"(?i)kubeconfig"):
        provider.create_environment(cwd="/workspaces", timeout=1, task_id="sensitive")
    assert len(calls) == 2


def test_resolve_sandbox_route_uses_hermes_kanban_task_and_default_board_db(tmp_path):
    root = tmp_path
    (root / "profiles/engineer").mkdir(parents=True)
    db = sqlite3.connect(root / "kanban.db")
    db.execute("CREATE TABLE tasks (id TEXT PRIMARY KEY, body TEXT, risk_class TEXT, workflow_template_id TEXT)")
    db.execute("INSERT INTO tasks VALUES (?,?,?,?)", ("t_sens", "[risk=sensitive]", None, "feature-slice"))
    db.commit()
    db.close()
    route = resolve_sandbox_route(
        "default",
        env={
            "HERMES_KANBAN_TASK": "t_sens",
            "HERMES_HOME": str(root / "profiles/engineer"),
            "AITOWN_SANDBOX_MODE": "risk",
        },
        execution_cfg={"sandbox_mode": "risk", "risk_routing": {"routine": "docker-gvisor", "feature": "docker-gvisor", "sensitive": "k8s", "infra": "k8s", "default": "docker-gvisor"}},
    )
    assert route["task_id"] == "t_sens"
    assert route["risk_class"] == "sensitive"
    assert route["source"] == "kanban"
    assert route["backend"] == "k8s"
