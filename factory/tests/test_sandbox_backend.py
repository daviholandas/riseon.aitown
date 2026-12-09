"""Unit tests for container-only aitown-sandbox backend registration, image validation, and Hermes v0.23.6 imports."""
from __future__ import annotations

import importlib.util
import json
import sys
import threading
import types
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest


def _load_v0236_sandbox_module(monkeypatch):
    agent = types.ModuleType("agent")
    provider = types.ModuleType("agent.terminal_env_provider")
    provider.TerminalEnvironmentProvider = type("TerminalEnvironmentProvider", (), {})

    terminal_backends = types.ModuleType("terminal_backends")
    env_mod = types.ModuleType("terminal_backends.environment")

    class Base:
        def __init__(self, cwd, timeout):
            self.cwd, self.timeout = cwd, timeout

    env_mod.BaseEnvironment = Base

    for legacy_name in list(sys.modules):
        if legacy_name == "tools" or legacy_name.startswith("tools.environments"):
            monkeypatch.delitem(sys.modules, legacy_name, raising=False)

    for name, module in {
        "agent": agent,
        "agent.terminal_env_provider": provider,
        "terminal_backends": terminal_backends,
        "terminal_backends.environment": env_mod,
    }.items():
        monkeypatch.setitem(sys.modules, name, module)

    spec = importlib.util.spec_from_file_location("sandbox_v0236_plugin", Path(__file__).parents[1] / "sandbox" / "__init__.py")
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module, Base


def test_register_exposes_only_container_providers(monkeypatch):
    mod, base_cls = _load_v0236_sandbox_module(monkeypatch)
    registered = []

    class FakeCtx:
        def register_terminal_environment_provider(self, prov):
            registered.append(prov)

    mod.register(FakeCtx())
    names = [p.name for p in registered]
    assert names == ["aitown-sandbox", "aitown-docker-gvisor"]
    assert "aitown-k8s-sandbox" not in names
    assert issubclass(mod.DockerGVisorEnvironment, base_cls)
    for prov in registered:
        assert prov.is_remote is False
        assert prov.is_container is True
        assert prov.default_cwd == "/workspaces"


@pytest.mark.parametrize(
    "image",
    [
        "aitown/sandbox-base:1.0.0",
        "ghcr.io/example-org/aitown-infra/aitown-sandbox-base:v3@sha256:" + "a" * 64,
        "ghcr.io/example-org/aitown-infra/aitown-sandbox-base@sha256:" + "0123456789abcdef" * 4,
        "registry.internal:5000/team/sandbox-base:2026.12@sha256:" + "f" * 64,
    ],
)
def test_image_regex_accepts_valid_and_pinned_images(monkeypatch, image):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    assert mod.IMAGE_RE.fullmatch(image)


@pytest.mark.parametrize(
    "bad_image",
    [
        "bad image",
        "../escape:v1",
        "ghcr.io/org/" + "a" * 290,
        "",
    ],
)
def test_invalid_sandbox_image_rejected_before_broker_call(monkeypatch, tmp_path, bad_image):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    sock = tmp_path / "broker.sock"
    sock.write_text("", encoding="utf-8")
    if bad_image == "":
        monkeypatch.setattr(mod, "DEFAULT_GVISOR_IMAGE", "")
    with pytest.raises(RuntimeError, match="invalid sandbox image"):
        mod.DockerGVisorEnvironment(
            "/workspaces",
            30,
            env={"AITOWN_SANDBOX_BROKER_SOCKET": str(sock), "AITOWN_SANDBOX_IMAGE": bad_image},
        )


def test_task_id_sanitization_and_container_provider_fail_closed(monkeypatch, tmp_path):
    mod, _ = _load_v0236_sandbox_module(monkeypatch)
    assert mod._sanitize_task_id("../Card #42!") == "card-42"
    assert mod._sanitize_task_id("___") == "t-default"
    assert mod._sanitize_task_id("") == "task"

    requests = []

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            length = int(self.headers.get("Content-Length") or "0")
            body = json.loads(self.rfile.read(length).decode("utf-8")) if length else {}
            requests.append((self.path, body))
            raw = json.dumps({"error": "image forbidden"}).encode("utf-8")
            self.send_response(403)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def log_message(self, *args):
            pass

    srv = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    th = threading.Thread(target=srv.serve_forever, daemon=True)
    th.start()
    try:
        endpoint = f"http://127.0.0.1:{srv.server_port}"
        monkeypatch.setenv("AITOWN_SANDBOX_BROKER_SOCKET", endpoint)
        prov = mod.ContainerSandboxProvider(execution_cfg={"sandbox_mode": "docker-gvisor"})
        assert prov.is_available() is True
        with pytest.raises(RuntimeError, match="sandbox-broker create failed \\(403\\)"):
            prov.create_environment(cwd="/workspaces", timeout=30, task_id="card-1")
        assert len(requests) == 1
    finally:
        srv.shutdown()
        srv.server_close()

    # Unsupported sandbox mode fails closed
    bad_prov = mod.ContainerSandboxProvider(execution_cfg={"sandbox_mode": "k8s"})
    with pytest.raises(ValueError, match="unsupported sandbox_mode"):
        bad_prov.create_environment(cwd="/workspaces", timeout=30, task_id="card-2")
