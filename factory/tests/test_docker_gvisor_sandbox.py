"""Unit tests for the Hub Docker+gVisor sandbox environment and sandbox-broker HTTP lifecycle."""
from __future__ import annotations

import importlib.util
import json
import shlex
import shutil
import subprocess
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
    assert exec_body["command"][:2] == ["bash", "-c"]
    assert "echo hello" in exec_body["command"][2]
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


TASK_WORKDIR = "/workspaces/card-42"
HOST_WORKSPACE = "/var/lib/aitown/hermes-home/kanban/workspaces/card-42"


def _fake_broker(calls: list[dict], *, stdout: str = "", stderr: str = "", exit_code: int = 0):
    class FakeBroker:
        def is_available(self):
            return True

        def request(self, method, path, payload=None, timeout=60.0):
            calls.append({"method": method, "path": path, "payload": payload, "timeout": timeout})
            if path == "/v1/sandboxes":
                return 201, {"id": "sbx-42"}
            return 200, {"stdout": stdout, "stderr": stderr, "exit_code": exit_code}

    return FakeBroker()


@pytest.mark.parametrize(
    "raw_cwd,host_cwd,expected",
    [
        (None, None, TASK_WORKDIR),
        ("/workspaces", None, TASK_WORKDIR),
        ("/workspaces/", None, TASK_WORKDIR),
        ("/workspaces/.", None, TASK_WORKDIR),
        ("/workspaces//", None, TASK_WORKDIR),
        ("repo", None, f"{TASK_WORKDIR}/repo"),
        (f"{TASK_WORKDIR}/repo", None, f"{TASK_WORKDIR}/repo"),
        ("..", None, TASK_WORKDIR),
        ("~", None, TASK_WORKDIR),
        ("/etc", None, TASK_WORKDIR),
        ("/workspaces/other-task", None, TASK_WORKDIR),
        (HOST_WORKSPACE, HOST_WORKSPACE, TASK_WORKDIR),
        (f"{HOST_WORKSPACE}/repo", HOST_WORKSPACE, f"{TASK_WORKDIR}/repo"),
        (f"{HOST_WORKSPACE}/repo", None, TASK_WORKDIR),
    ],
)
def test_exec_workdir_is_always_inside_the_task_workspace(monkeypatch, raw_cwd, host_cwd, expected):
    mod = _load_sandbox_module(monkeypatch)
    calls: list[dict] = []
    env = mod.DockerGVisorEnvironment(
        "/workspaces",
        60,
        task_id="card-42",
        broker=_fake_broker(calls),
        env={},
        host_cwd=host_cwd,
    )
    env.execute("echo hi", cwd=raw_cwd)

    workdir = calls[-1]["payload"]["workdir"]
    assert workdir == expected
    assert workdir == TASK_WORKDIR or workdir.startswith(TASK_WORKDIR + "/")
    assert ".." not in workdir.split("/")


def test_execute_reports_observed_cwd_and_strips_the_marker_line(monkeypatch):
    mod = _load_sandbox_module(monkeypatch)
    calls: list[dict] = []
    marker = mod._CWD_MARKER
    observed = f"{TASK_WORKDIR}/repo"
    stdout = f"hello\n\n{marker}{observed}{marker}\n"
    env = mod.DockerGVisorEnvironment(
        "/workspaces",
        60,
        task_id="card-42",
        broker=_fake_broker(calls, stdout=stdout, stderr="warn-err", exit_code=7),
        env={},
    )

    res = env.execute("cd repo && echo hello")

    assert res == {
        "output": "hello\n\nwarn-err",
        "returncode": 7,
        "cwd": observed,
        "cwd_observed": True,
    }
    assert marker not in res["output"]
    assert env.cwd == observed

    script = calls[-1]["payload"]["command"][2]
    assert calls[-1]["payload"]["command"][:2] == ["bash", "-c"]
    assert f"builtin cd -- {TASK_WORKDIR} || exit 126" in script
    assert "cd repo && echo hello" in script
    assert marker in script


def test_environment_and_providers_expose_and_forward_host_cwd(monkeypatch):
    mod = _load_sandbox_module(monkeypatch)
    monkeypatch.setattr(mod, "resolve_sandbox_role", lambda env=None: "")
    monkeypatch.setattr(mod, "BrokerClient", lambda *args, **kwargs: _fake_broker([]))

    env = mod.DockerGVisorEnvironment(
        "/workspaces", 60, task_id="card-42", broker=_fake_broker([]), env={}, host_cwd=HOST_WORKSPACE
    )
    assert env.host_cwd == HOST_WORKSPACE
    assert env.host_cwd_mount == TASK_WORKDIR

    plain = mod.DockerGVisorEnvironment("/workspaces", 60, task_id="card-42", broker=_fake_broker([]), env={})
    assert plain.host_cwd is None
    assert plain.host_cwd_mount == TASK_WORKDIR

    direct = mod.DockerGVisorProvider().create_environment(
        cwd=HOST_WORKSPACE, timeout=30, task_id="card-42", host_cwd=HOST_WORKSPACE
    )
    assert direct.host_cwd == HOST_WORKSPACE

    container = mod.ContainerSandboxProvider(execution_cfg={"sandbox_mode": "docker-gvisor"}).create_environment(
        cwd=HOST_WORKSPACE, timeout=30, task_id="card-42", host_cwd=HOST_WORKSPACE
    )
    assert container.host_cwd == HOST_WORKSPACE

    seen: dict = {}

    class Delegate:
        def create_environment(self, **kwargs):
            seen["kwargs"] = kwargs
            return "delegated"

    def resolver(name):
        seen["name"] = name
        return Delegate()

    delegated = mod.ContainerSandboxProvider(provider_resolver=resolver).create_environment(
        cwd="/workspaces", timeout=30, task_id="card-42", host_cwd=HOST_WORKSPACE
    )
    assert delegated == "delegated"
    assert seen["name"] == "docker-gvisor"
    assert seen["kwargs"]["host_cwd"] == HOST_WORKSPACE


def test_environment_constructs_without_hermes_terminal_tool(monkeypatch):
    mod = _load_sandbox_module(monkeypatch)
    monkeypatch.delitem(sys.modules, "tools", raising=False)
    monkeypatch.delitem(sys.modules, "tools.terminal_tool", raising=False)

    env = mod.DockerGVisorEnvironment(
        "/workspaces", 60, task_id="card-42", broker=_fake_broker([]), env={}
    )
    assert env.sandbox_id == "sbx-42"


def test_session_cwd_is_seeded_when_hermes_terminal_tool_is_available(monkeypatch):
    mod = _load_sandbox_module(monkeypatch)
    recorded: list[tuple[str, str]] = []
    terminal_tool = types.ModuleType("tools.terminal_tool")
    terminal_tool.session_cwd_key = lambda task_id: f"session:{task_id}"
    terminal_tool.record_session_cwd = lambda key, cwd: recorded.append((key, cwd))
    monkeypatch.setitem(sys.modules, "tools", types.ModuleType("tools"))
    monkeypatch.setitem(sys.modules, "tools.terminal_tool", terminal_tool)

    mod.DockerGVisorEnvironment("/workspaces", 60, task_id="card-42", broker=_fake_broker([]), env={})

    assert recorded == [("session:card-42", TASK_WORKDIR)]


@pytest.mark.parametrize("stdin_data", [None, ""])
def test_execute_without_stdin_data_keeps_the_plain_command(monkeypatch, stdin_data):
    mod = _load_sandbox_module(monkeypatch)
    calls: list[dict] = []
    env = mod.DockerGVisorEnvironment("/workspaces", 60, task_id="card-42", broker=_fake_broker(calls), env={})

    env.execute("echo hi", stdin_data=stdin_data)

    script = calls[-1]["payload"]["command"][2]
    assert "echo hi" in script
    assert "AITOWN_STDIN_" not in script


def test_execute_embeds_stdin_data_in_the_broker_command(monkeypatch):
    """Hermes' file tools pipe every write through `execute(..., stdin_data=...)`; the broker has no stdin
    channel, so the payload must reach the sandbox inside the command instead of being dropped."""
    mod = _load_sandbox_module(monkeypatch)
    calls: list[dict] = []
    env = mod.DockerGVisorEnvironment("/workspaces", 60, task_id="card-42", broker=_fake_broker(calls), env={})

    env.execute("cat > out.txt", cwd=f"{TASK_WORKDIR}/repo", stdin_data="payload $HOME `id`\n")

    payload = calls[-1]["payload"]
    script = payload["command"][2]
    assert payload["command"][:2] == ["bash", "-c"]
    assert payload["workdir"] == f"{TASK_WORKDIR}/repo"
    assert "cat > out.txt" in script
    assert "payload $HOME `id`" in script
    assert script.count("AITOWN_STDIN_") >= 2  # quoted heredoc delimiter, never expanded
    assert mod._CWD_MARKER in script


@pytest.mark.parametrize(
    "payload",
    [
        "hello\n",
        "hello",
        "line1\nline2\n\n",
        "a$(echo b)`c`\"d\"'e'\\n$f\n",
        "AITOWN_STDIN_0123456789ab\n",
    ],
)
def test_stdin_heredoc_delivers_the_payload_byte_for_byte(monkeypatch, tmp_path, payload):
    """`write_file` verifies a sha256 of the bytes it sent, so the heredoc must reproduce them exactly:
    no expansion, and no newline added to (or removed from) a payload that lacks a trailing one."""
    mod = _load_sandbox_module(monkeypatch)
    if shutil.which("bash") is None:  # pragma: no cover - the Hub and CI images always ship bash
        pytest.skip("bash is required to verify the generated wrapper")

    target = tmp_path / "written.bin"
    script = mod._embed_stdin_heredoc(f"cat > {shlex.quote(str(target))}", payload)
    subprocess.run(["bash", "-c", script], check=True, cwd=tmp_path)

    assert target.read_bytes() == payload.encode()


def test_execute_uses_non_login_bash_and_disables_git_terminal_prompt(monkeypatch):
    mod = _load_sandbox_module(monkeypatch)
    calls: list[dict] = []
    env = mod.DockerGVisorEnvironment("/workspaces", 60, task_id="card-42", broker=_fake_broker(calls), env={})

    env.execute("echo $PATH")

    payload = calls[-1]["payload"]
    assert payload["command"][:2] == ["bash", "-c"]
    assert "-l" not in payload["command"][:2]
    assert "-lc" not in payload["command"][:2]
    assert payload["env"]["GIT_TERMINAL_PROMPT"] == "0"


def test_sandbox_env_normalizes_forgejo_url_trailing_slash(monkeypatch):
    mod = _load_sandbox_module(monkeypatch)
    env = mod.build_sandbox_env("reviewer", {"AITOWN_FORGEJO_URL": " https://forge.example.test/ "})
    assert env["AITOWN_FORGEJO_URL"] == "https://forge.example.test"
