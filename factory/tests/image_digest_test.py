#!/usr/bin/env python3
"""Unit tests for factory/sandbox/image_digest.py and plugin registration/guarding."""

import importlib
import json
import os
import socketserver
import sys
import tempfile
import threading
import types
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "factory"))


def install_hermes_stubs():
    provider_mod = types.ModuleType("agent.terminal_env_provider")
    provider_mod.TerminalEnvironmentProvider = object
    agent_mod = types.ModuleType("agent")
    agent_mod.terminal_env_provider = provider_mod

    env_mod = types.ModuleType("terminal_backends.environment")
    env_mod.BaseEnvironment = object
    ws_mod = types.ModuleType("terminal_backends.workspace_paths")
    ws_mod._terminal_env_type_for_task = lambda _task_id: "aitown-sandbox"
    tb_mod = types.ModuleType("terminal_backends")
    tb_mod.environment = env_mod
    tb_mod.workspace_paths = ws_mod

    for name, mod in {
        "agent": agent_mod,
        "agent.terminal_env_provider": provider_mod,
        "terminal_backends": tb_mod,
        "terminal_backends.environment": env_mod,
        "terminal_backends.workspace_paths": ws_mod,
    }.items():
        sys.modules.setdefault(name, mod)


class _FakeGatewayHandler(BaseHTTPRequestHandler):
    status = 200
    response = {}
    last_path = None
    last_body = None

    def log_message(self, *_args):
        pass

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        raw = self.rfile.read(length)
        type(self).last_path = self.path
        type(self).last_body = json.loads(raw.decode("utf-8"))
        data = json.dumps(type(self).response).encode("utf-8")
        self.send_response(type(self).status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


def test_validation(mod):
    assert mod.validate_inputs("alpine", "3.21") is None
    assert mod.validate_inputs("docker.io/library/alpine", "3.21") is None
    assert mod.validate_inputs("mcr.microsoft.com/dotnet/runtime", "10.0") is None
    assert mod.validate_inputs("ghcr.io/octo-org/example", "1.2.3") is None
    assert mod.validate_inputs("quay.io/octo-org/example", "v1.0") is None
    assert mod.validate_inputs("registry.k8s.io/pause", "3.10") is None
    assert mod.validate_inputs("gcr.io/distroless/static-debian12", "nonroot") is None
    assert mod.validate_inputs("public.ecr.aws/docker/library/alpine", "3.21") is None

    bad = [
        ("", "1.0"),
        ("alpine", ""),
        ("evil.example/app", "1.0"),
        ("gcr.io/other/app", "1.0"),
        ("alpine:3.21", "3.21"),
        ("alpine@sha256:" + "a" * 64, "3.21"),
        ("ghcr.io:443/octo-org/example", "1.0"),
        ("https://ghcr.io/octo-org/example", "1.0"),
        ("ghcr.io/octo-org/%65xample", "1.0"),
        ("ghcr.io/octo-org/../other", "1.0"),
        ("alpine", "1..2"),
        ("alpine", "-bad"),
        ("alpine", "a" * 129),
        ("ghcr.io/" + "a" * 200, "1.0"),
        ("ghcr.io/a/b/c/d/e", "1.0"),
        ("GHCR.io/octo-org/example", "1.0"),
        ("alpine ", "3.21"),
    ]
    for image, tag in bad:
        err = mod.validate_inputs(image, tag)
        assert isinstance(err, str) and err, f"expected refusal for ({image!r}, {tag!r})"


def test_gateway_call_and_errors(mod):
    server = HTTPServer(("127.0.0.1", 0), _FakeGatewayHandler)
    port = server.server_address[1]
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        url = f"http://127.0.0.1:{port}"
        digest = "sha256:" + "a" * 64
        _FakeGatewayHandler.status = 200
        _FakeGatewayHandler.response = {
            "reference": f"docker.io/library/alpine@{digest}",
            "registry": "docker.io",
            "repository": "library/alpine",
            "tag": "3.21",
            "digest": digest,
            "media_type": "application/vnd.oci.image.index.v1+json",
            "platforms": ["linux/amd64", "linux/arm64/v8"],
            "cached": False,
        }
        res = mod.resolve_image_digest("alpine", "3.21", gateway_url=url, timeout=5)
        assert _FakeGatewayHandler.last_path == "/image-digest/resolve"
        assert _FakeGatewayHandler.last_body == {"image": "alpine", "tag": "3.21"}
        assert res["reference"] == f"docker.io/library/alpine@{digest}"
        assert res["platforms"] == ["linux/amd64", "linux/arm64/v8"]

        _FakeGatewayHandler.status = 404
        _FakeGatewayHandler.response = {"error": "image docker.io/library/nope:1.0 was not found"}
        err = mod.resolve_image_digest("nope", "1.0", gateway_url=url, timeout=5)
        assert err == {"error": "image docker.io/library/nope:1.0 was not found"}

        # Unexpected handler arguments are refused before calling the gateway.
        out = json.loads(mod.handle_resolve_image_digest({"image": "alpine", "tag": "3.21", "url": "https://evil"}))
        assert "unexpected argument" in out["error"]
    finally:
        server.shutdown()
        server.server_close()


def test_registration_and_role_guard(sandbox_pkg):
    tools = []
    hooks = []
    providers = []

    class FakeCtx:
        def register_terminal_environment_provider(self, provider):
            providers.append(provider)

        def register_tool(self, **kwargs):
            tools.append(kwargs)

        def register_hook(self, name, fn):
            hooks.append((name, fn))

    sandbox_pkg.register(FakeCtx())
    assert len(providers) == 1
    assert len(tools) == 1
    tool = tools[0]
    assert tool["name"] == "resolve_image_digest"
    assert tool["toolset"] == "terminal"
    assert tool["schema"]["parameters"]["required"] == ["image", "tag"]
    assert tool["schema"]["parameters"]["additionalProperties"] is False

    for role in ("architect-lead", "engineer", "reviewer"):
        with mock.patch.dict(os.environ, {"AITOWN_SANDBOX_ROLE": role}, clear=False):
            assert sandbox_pkg.guard_tool("resolve_image_digest", "task-1") is None, role
            blocked = sandbox_pkg.guard_tool("web_search", "task-1")
            assert blocked and blocked["action"] == "block", role


def test_github_read(sandbox_pkg):
    """The tool exists only with the socket, sends the run of the process and returns the answer as it came."""
    mod = importlib.import_module("sandbox.github_read")
    asked = []

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass

        def do_POST(self):
            asked.append((self.path, json.loads(self.rfile.read(int(self.headers["Content-Length"])))))
            data = b'{"issues":[{"number":7}]}'
            self.send_response(200)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

    class Server(socketserver.UnixStreamServer):
        def get_request(self):
            request, _ = super().get_request()
            return request, ("runner", 0)

    tools = []
    ctx = types.SimpleNamespace(register_tool=lambda **kwargs: tools.append(kwargs))
    with tempfile.TemporaryDirectory() as tmp:
        path = os.path.join(tmp, "github.sock")
        with mock.patch.dict(os.environ, {"AITOWN_GITHUB_SOCKET": path, "AITOWN_SANDBOX_TASK_ID": "run-1",
                                          "AITOWN_SANDBOX_ROLE": "architect-lead"}):
            mod.register_github_tool(ctx)
            assert tools == [], "no tool without the socket of the dispatcher"
            with Server(path, Handler) as server:
                threading.Thread(target=server.serve_forever, daemon=True).start()
                mod.register_github_tool(ctx)
                answer = tools[0]["handler"]({"action": "issues", "repo": "other/repo"}, task_id="x")
                server.shutdown()
            assert json.loads(answer) == {"issues": [{"number": 7}]}
            # The dispatcher refuses an unknown field; the run is never taken from the model.
            assert asked == [("/v1/github", {"run": "run-1", "args": {"action": "issues", "repo": "other/repo"}})], asked
            assert sandbox_pkg.guard_tool("github_read", "task-1") is None
            os.unlink(path)
            assert "error" in json.loads(tools[0]["handler"]({"action": "issues"}))
    assert tools[0]["schema"]["parameters"]["required"] == ["action"] and tools[0]["toolset"] == "terminal"


def main():
    install_hermes_stubs()
    sandbox_pkg = importlib.import_module("sandbox")
    mod = importlib.import_module("sandbox.image_digest")
    test_validation(mod)
    test_gateway_call_and_errors(mod)
    test_registration_and_role_guard(sandbox_pkg)
    test_github_read(sandbox_pkg)
    print("image_digest tool tests passed")


if __name__ == "__main__":
    main()
