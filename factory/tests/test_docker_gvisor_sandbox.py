"""Unit tests for the Hub Docker+gVisor sandbox environment and sandbox-broker HTTP lifecycle."""
from __future__ import annotations

import importlib.util
import json
import sys
import threading
import types
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest


def _load_sandbox_module(monkeypatch):
    agent = types.ModuleType("agent")
    provider = types.ModuleType("agent.terminal_env_provider")
    provider.TerminalEnvironmentProvider = type("TerminalEnvironmentProvider", (), {})

    terminal_backends = types.ModuleType("terminal_backends")
    env_mod = types.ModuleType("terminal_backends.environment")

    class Base:
        def __init__(self, cwd, timeout):
            self.cwd, self.timeout = cwd, timeout

    env_mod.BaseEnvironment = Base
    out_mod = types.ModuleType("tools.environments.base_output")
    out_mod._popen_bash = lambda *a, **kw: None
    policy_mod = types.ModuleType("tools.environments.local_env_policy")
    policy_mod._is_hermes_internal_secret = lambda name: False
    remote_mod = types.ModuleType("tools.environments.remote_common")
    remote_mod.bash_argv = lambda command, login=False: ["bash", "-c", command]
    remote_mod.load_hermes_env_vars = lambda: {}
    remote_mod.resolve_passthrough_env = lambda **kwargs: ({}, set())

    cli = types.ModuleType("hermes_cli")
    cli_config = types.ModuleType("hermes_cli.config")
    cli_config.read_raw_config = lambda: {}
    cli_config.cfg_get = lambda config, *keys: None

    for name, mod in {
        "agent": agent,
        "agent.terminal_env_provider": provider,
        "terminal_backends": terminal_backends,
        "terminal_backends.environment": env_mod,
        "terminal_backends.environment_output": out_mod,
        "terminal_backends.local_env_policy": policy_mod,
        "terminal_backends.remote_common": remote_mod,
        "hermes_cli": cli,
        "hermes_cli.config": cli_config,
    }.items():
        monkeypatch.setitem(sys.modules, name, mod)

    spec = importlib.util.spec_from_file_location("aitown_gvisor_test_mod", Path(__file__).parents[1] / "sandbox" / "__init__.py")
    assert spec and spec.loader
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def test_docker_gvisor_environment_http_lifecycle(monkeypatch):
    mod = _load_sandbox_module(monkeypatch)
    requests: list[tuple[str, str, dict | None]] = []

    class BrokerHandler(BaseHTTPRequestHandler):
        def _write_json(self, code: int, payload: dict):
            raw = json.dumps(payload).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def do_POST(self):
            length = int(self.headers.get("Content-Length") or "0")
            body = json.loads(self.rfile.read(length).decode("utf-8")) if length else {}
            requests.append(("POST", self.path, body))
            if self.path == "/v1/sandboxes":
                self._write_json(201, {"id": "sbx-card-42", "runtime": "runsc"})
                return
            if self.path == "/v1/sandboxes/sbx-card-42/exec":
                self._write_json(200, {"stdout": "ok-out\n", "stderr": "warn-err", "exit_code": 0})
                return
            self._write_json(404, {"error": "unknown endpoint"})

        def do_DELETE(self):
            requests.append(("DELETE", self.path, None))
            self._write_json(200, {"deleted": True})

        def log_message(self, *args):
            pass

    srv = ThreadingHTTPServer(("127.0.0.1", 0), BrokerHandler)
    th = threading.Thread(target=srv.serve_forever, daemon=True)
    th.start()
    try:
        endpoint = f"http://127.0.0.1:{srv.server_port}"
        env = mod.DockerGVisorEnvironment(
            "/workspaces",
            45,
            task_id="card-42",
            env={"AITOWN_SANDBOX_BROKER_SOCKET": endpoint, "AITOWN_SANDBOX_IMAGE": "aitown/sandbox-base:1.0.0"},
        )
        assert env.sandbox_id == "sbx-card-42"
        assert env.uses_host_filesystem is False

        res = env.execute("echo hello", cwd="/workspaces/card-42")
        assert res == {"output": "ok-out\n\nwarn-err", "returncode": 0}

        env.cleanup()
        env.cleanup()  # idempotent second cleanup
        with pytest.raises(RuntimeError, match="closed"):
            env.execute("echo after-close")
    finally:
        srv.shutdown()
        srv.server_close()

    assert [(m, p) for m, p, _ in requests] == [
        ("POST", "/v1/sandboxes"),
        ("POST", "/v1/sandboxes/sbx-card-42/exec"),
        ("DELETE", "/v1/sandboxes/sbx-card-42"),
    ]
    create_body = requests[0][2]
    assert create_body["task_id"] == "card-42"
    assert create_body["image"] == "aitown/sandbox-base:1.0.0"
    exec_body = requests[1][2]
    assert exec_body["command"] == ["bash", "-lc", "echo hello"]
    assert exec_body["workdir"] == "/workspaces/card-42"


def test_docker_gvisor_environment_rejects_bad_image_and_missing_socket(monkeypatch, tmp_path):
    mod = _load_sandbox_module(monkeypatch)
    missing_sock = tmp_path / "missing.sock"
    with pytest.raises(RuntimeError, match="sandbox-broker unavailable"):
        mod.DockerGVisorEnvironment("/workspaces", 30, env={"AITOWN_SANDBOX_BROKER_SOCKET": str(missing_sock)})

    existing_sock = tmp_path / "broker.sock"
    existing_sock.write_text("", encoding="utf-8")
    with pytest.raises(RuntimeError, match="invalid sandbox image"):
        mod.DockerGVisorEnvironment(
            "/workspaces",
            30,
            env={"AITOWN_SANDBOX_BROKER_SOCKET": str(existing_sock), "AITOWN_SANDBOX_IMAGE": "../bad image"},
        )


def test_docker_gvisor_provider_reports_name(monkeypatch):
    mod = _load_sandbox_module(monkeypatch)
    assert mod.DockerGVisorProvider().name == "aitown-docker-gvisor"


def test_exec_timeouts_are_clamped_and_socket_timeout_covers_kill_window(monkeypatch):
    mod = _load_sandbox_module(monkeypatch)
    calls: list[dict] = []

    class FakeBroker:
        def is_available(self):
            return True

        def request(self, method, path, payload=None, timeout=60.0):
            calls.append({"method": method, "path": path, "payload": payload, "timeout": timeout})
            if path == "/v1/sandboxes":
                return 201, {"id": "sbx-1"}
            return 200, {"stdout": "", "stderr": "", "exit_code": 0}

    env = mod.DockerGVisorEnvironment("/workspaces", 300, task_id="t1", broker=FakeBroker(), env={})
    env.execute("go test ./...")
    # Long builds (> the old 60 s cap) pass through; socket waits for timeout + kill-after + grace + margin.
    assert calls[-1]["payload"]["timeout_seconds"] == 300
    assert calls[-1]["timeout"] == 300 + 10 + 15 + 10
    # Requests above the broker ceiling are clamped client-side instead of being rejected with 400.
    env.execute("sleep 99999", timeout=99999)
    assert calls[-1]["payload"]["timeout_seconds"] == 1800
    assert calls[-1]["timeout"] > 1800


def test_docker_gvisor_normalizes_root_workdir_without_rewriting_other_paths(monkeypatch):
    mod = _load_sandbox_module(monkeypatch)
    calls: list[dict] = []

    class FakeBroker:
        def is_available(self):
            return True

        def request(self, method, path, payload=None, timeout=60.0):
            calls.append({"method": method, "path": path, "payload": payload})
            if path == "/v1/sandboxes":
                return 201, {"id": "sbx-42"}
            return 200, {"stdout": "", "stderr": "", "exit_code": 0}

    env = mod.DockerGVisorEnvironment("/workspaces", 60, task_id="card-42", broker=FakeBroker(), env={})
    assert env.cwd == "/workspaces/card-42"

    env.execute("echo hi", cwd="/workspaces")
    assert calls[-1]["payload"]["workdir"] == "/workspaces/card-42"

    env.execute("echo hi", cwd="/workspaces/")
    assert calls[-1]["payload"]["workdir"] == "/workspaces/card-42"

    env.execute("echo hi", cwd="/workspaces/card-42/sub")
    assert calls[-1]["payload"]["workdir"] == "/workspaces/card-42/sub"

    # Cross-task paths must NOT be silently rewritten; the broker rejects them fail-closed.
    env.execute("echo hi", cwd="/workspaces/other")
    assert calls[-1]["payload"]["workdir"] == "/workspaces/other"
