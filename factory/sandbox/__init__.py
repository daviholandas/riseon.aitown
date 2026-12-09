"""Hermes terminal environment provider backed exclusively by Hub Docker + gVisor containers."""
from __future__ import annotations

import http.client
import json
import os
from pathlib import Path
import re
import socket
import urllib.parse

from agent.terminal_env_provider import TerminalEnvironmentProvider
try:
    from terminal_backends.environment import BaseEnvironment
except ImportError:
    from tools.environments.base import BaseEnvironment

DEFAULT_BROKER_SOCKET = "/run/sandbox-broker/broker.sock"
DEFAULT_GVISOR_IMAGE = "aitown/sandbox-base:1.0.0"

# Must stay consistent with the broker (internal/sandboxbroker/policy.go): the broker wraps each exec in
# `timeout --kill-after=10s`, rejects timeout_seconds above its ceiling, and bounds the stream with
# timeout + kill-after + 15 s. The client socket timeout therefore waits for the full exec window.
DEFAULT_EXEC_TIMEOUT_SECONDS = 600
DEFAULT_MAX_EXEC_SECONDS = 1800
EXEC_KILL_AFTER_SECONDS = 10
EXEC_STREAM_GRACE_SECONDS = 15
EXEC_SOCKET_MARGIN_SECONDS = 10

IMAGE_RE = re.compile(
    r"^(?=.{2,300}\Z)"
    r"(?:[A-Za-z0-9][A-Za-z0-9._-]*(?::[0-9]{1,5})?/)?"
    r"[A-Za-z0-9][A-Za-z0-9._-]*(?:/[A-Za-z0-9][A-Za-z0-9._-]*)*"
    r"(?::[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?"
    r"(?:@sha256:[0-9a-f]{64})?\Z"
)


def resolve_sandbox_route(task_id, *, env=None, execution_cfg=None):
    """Validate container-only sandbox mode (`docker-gvisor`) and resolve effective task ID."""
    env = os.environ if env is None else env
    cfg = execution_cfg or {}
    raw_mode = str(
        env.get("AITOWN_SANDBOX_MODE")
        or env.get("RISEON_SANDBOX_MODE")
        or cfg.get("sandbox_mode")
        or "docker-gvisor"
    ).strip().lower()
    if raw_mode != "docker-gvisor":
        raise ValueError(f"unsupported sandbox_mode {raw_mode!r}: only 'docker-gvisor' is supported")

    raw_task_id = str(task_id or "").strip()
    if raw_task_id in {"", "default"}:
        env_task = str(env.get("HERMES_KANBAN_TASK") or "").strip()
        effective_task_id = env_task or raw_task_id or "default"
    else:
        effective_task_id = raw_task_id

    return {
        "backend": "docker-gvisor",
        "mode": "docker-gvisor",
        "task_id": effective_task_id,
    }


class _UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, socket_path: str, timeout: float = 60.0):
        super().__init__("localhost", timeout=timeout)
        self._socket_path = socket_path

    def connect(self):
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        sock.connect(self._socket_path)
        self.sock = sock


class BrokerClient:
    """Minimal HTTP client talking to Hub sandbox-broker over Unix socket or HTTP URL."""

    def __init__(self, endpoint: str | None = None):
        raw = (endpoint or os.environ.get("AITOWN_SANDBOX_BROKER_SOCKET") or DEFAULT_BROKER_SOCKET).strip()
        self.endpoint = raw

    def is_available(self) -> bool:
        if self.endpoint.startswith(("http://", "https://")):
            return True
        return Path(self.endpoint).exists()

    def request(self, method: str, path: str, payload: dict | None = None, timeout: float = 60.0) -> tuple[int, dict]:
        body = json.dumps(payload).encode("utf-8") if payload is not None else None
        headers = {"Accept": "application/json"}
        if body is not None:
            headers["Content-Type"] = "application/json"

        if self.endpoint.startswith(("http://", "https://")):
            parsed = urllib.parse.urlparse(self.endpoint)
            conn_cls = http.client.HTTPSConnection if parsed.scheme == "https" else http.client.HTTPConnection
            conn = conn_cls(parsed.netloc, timeout=timeout)
        else:
            conn = _UnixHTTPConnection(self.endpoint, timeout=timeout)

        try:
            conn.request(method, path, body=body, headers=headers)
            resp = conn.getresponse()
            raw = resp.read()
            data = json.loads(raw.decode("utf-8")) if raw else {}
            return resp.status, data if isinstance(data, dict) else {"data": data}
        finally:
            conn.close()


def _sanitize_task_id(task_id: str) -> str:
    slug = re.sub(r"[^a-z0-9_-]+", "-", str(task_id or "task").lower()).strip("-_")[:64]
    if not slug or not slug[0].isalnum():
        slug = "t-" + (slug or "default")
    return slug[:64]


class DockerGVisorEnvironment(BaseEnvironment):
    """Ephemeral gVisor (runsc) container sandbox managed via Hub sandbox-broker."""

    uses_host_filesystem = False

    def __init__(
        self,
        cwd,
        timeout,
        *,
        task_id="default",
        env=None,
        broker=None,
        exec_cfg=None,
        image=None,
    ):
        super().__init__(cwd=cwd or "/workspaces", timeout=timeout)
        self.env = os.environ if env is None else env
        self.exec_cfg = exec_cfg or {}
        socket_ep = (
            self.env.get("AITOWN_SANDBOX_BROKER_SOCKET")
            or self.exec_cfg.get("broker_socket")
            or DEFAULT_BROKER_SOCKET
        )
        self.broker = broker or BrokerClient(socket_ep)
        self.task_slug = _sanitize_task_id(task_id)
        self.sandbox_id = ""
        self.closed = False

        if not self.broker.is_available():
            raise RuntimeError(f"sandbox-broker unavailable at {socket_ep}")

        resolved_image = str(
            self.env.get("AITOWN_SANDBOX_IMAGE")
            or image
            or self.exec_cfg.get("image")
            or DEFAULT_GVISOR_IMAGE
        )
        if not IMAGE_RE.fullmatch(resolved_image):
            raise RuntimeError(f"invalid sandbox image: {resolved_image!r}")

        req_payload = {
            "task_id": self.task_slug,
            "image": resolved_image,
            "memory_mb": int(self.exec_cfg.get("memory_mb") or 1536),
            "cpus": float(self.exec_cfg.get("cpus") or 1.5),
            "ttl_seconds": int(self.exec_cfg.get("ttl_seconds") or 3600),
        }
        status, data = self.broker.request("POST", "/v1/sandboxes", req_payload, timeout=30.0)
        if status >= 300 or not data.get("id"):
            raise RuntimeError(f"sandbox-broker create failed ({status}): {data.get('error', 'unknown error')}")
        self.sandbox_id = str(data["id"])

    def execute(self, command: str, cwd=None, *, timeout=None, **kwargs):
        if self.closed:
            raise RuntimeError("sandbox environment is closed")
        max_exec = int(self.exec_cfg.get("max_exec_seconds") or DEFAULT_MAX_EXEC_SECONDS)
        eff_timeout = min(int(timeout or self.timeout or DEFAULT_EXEC_TIMEOUT_SECONDS), max_exec)
        payload = {
            "command": ["bash", "-lc", str(command)],
            "timeout_seconds": eff_timeout,
        }
        if cwd:
            payload["workdir"] = str(cwd)
        status, data = self.broker.request(
            "POST",
            f"/v1/sandboxes/{urllib.parse.quote(self.sandbox_id, safe='')}/exec",
            payload,
            timeout=float(
                eff_timeout + EXEC_KILL_AFTER_SECONDS + EXEC_STREAM_GRACE_SECONDS + EXEC_SOCKET_MARGIN_SECONDS
            ),
        )
        if status >= 300:
            raise RuntimeError(f"sandbox-broker exec failed ({status}): {data.get('error', 'unknown error')}")
        out = str(data.get("stdout") or "")
        err = str(data.get("stderr") or "")
        combined = out + (("\n" + err) if err and out else err)
        return {"output": combined, "returncode": int(data.get("exit_code", 0))}

    def cleanup(self):
        if self.closed:
            return
        self.closed = True
        if self.sandbox_id:
            try:
                self.broker.request("DELETE", f"/v1/sandboxes/{urllib.parse.quote(self.sandbox_id, safe='')}", timeout=15.0)
            except Exception:
                pass


def _load_execution_cfg() -> dict:
    root = Path(__file__).resolve().parent.parent
    for rel in ("config/execution.yaml", "factory/execution.yaml"):
        cand = root / rel
        if cand.is_file():
            try:
                from ruamel.yaml import YAML
                return YAML(typ="safe").load(cand.read_text(encoding="utf-8")) or {}
            except Exception:
                import yaml
                return yaml.safe_load(cand.read_text(encoding="utf-8")) or {}
    return {}


class DockerGVisorProvider(TerminalEnvironmentProvider):
    name = "aitown-docker-gvisor"
    display_name = "AI Town gVisor Container Sandbox (Hub Broker)"
    is_remote = False
    is_container = True
    skip_container_guards = False
    default_cwd = "/workspaces"

    def is_available(self):
        return BrokerClient().is_available()

    def create_environment(self, *, cwd, timeout, task_id="default", image=None, container_config=None, **kwargs):
        cfg = _load_execution_cfg()
        resolve_sandbox_route(task_id, env=os.environ, execution_cfg=cfg)
        return DockerGVisorEnvironment(
            cwd,
            timeout,
            task_id=task_id,
            exec_cfg=cfg.get("docker_gvisor") or {},
            image=image,
        )


class ContainerSandboxProvider(TerminalEnvironmentProvider):
    name = "aitown-sandbox"
    display_name = "AI Town gVisor Container Sandbox (Hub Broker)"
    is_remote = False
    is_container = True
    skip_container_guards = False
    default_cwd = "/workspaces"

    def __init__(self, provider_resolver=None, *, execution_cfg=None):
        self.provider_resolver = provider_resolver
        self.execution_cfg = execution_cfg

    def is_available(self):
        return DockerGVisorProvider().is_available()

    def create_environment(self, *, cwd, timeout, task_id="default", image=None, container_config=None, **kwargs):
        cfg = self.execution_cfg if self.execution_cfg is not None else _load_execution_cfg()
        route = resolve_sandbox_route(task_id, env=os.environ, execution_cfg=cfg)
        eff_task_id = route.get("task_id") or task_id
        if self.provider_resolver:
            return self.provider_resolver("docker-gvisor").create_environment(
                cwd=cwd,
                timeout=timeout,
                task_id=eff_task_id,
                image=image,
                container_config=container_config,
            )
        return DockerGVisorEnvironment(
            cwd,
            timeout,
            task_id=eff_task_id,
            exec_cfg=cfg.get("docker_gvisor") or {},
            image=image,
        )


def register(ctx):
    ctx.register_terminal_environment_provider(ContainerSandboxProvider())
    ctx.register_terminal_environment_provider(DockerGVisorProvider())
