"""Terminal and file-tool transport for the Bright sandbox broker."""

import atexit
import base64
import http.client
import json
import logging
import os
import posixpath
import re
import shlex
import socket
import uuid

from agent.terminal_env_provider import TerminalEnvironmentProvider
from terminal_backends.environment import BaseEnvironment

from .image_digest import IMAGE_DIGEST_TOOL, register_image_digest_tool

LOG = logging.getLogger(__name__)
TASK_ID = re.compile(r"[a-z0-9][a-z0-9_-]{0,63}")
ROLES = {"architect-lead", "engineer", "reviewer"}
DEFAULT_SOCKET = "/run/sandbox-broker/broker.sock"
MAX_EXEC_SECONDS = 1800


class BrokerConnection(http.client.HTTPConnection):
    def __init__(self, path, timeout):
        super().__init__("localhost", timeout=timeout)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.path)


def broker_request(socket_path, method, route, payload=None, *, timeout):
    connection = BrokerConnection(socket_path, timeout)
    try:
        body = json.dumps(payload) if payload is not None else None
        connection.request(method, route, body, {"Content-Type": "application/json"})
        with connection.getresponse() as response:
            if not 200 <= response.status < 300:
                raise RuntimeError(f"sandbox-broker refused {method} (HTTP {response.status})")
            # Docker's broker stream is capped at 4 MiB; JSON can escape a byte as six characters.
            limit = 24 * 1024 * 1024 + 1024
            data = response.read(limit + 1)
            if len(data) > limit:
                raise RuntimeError("sandbox-broker response exceeded its size limit")
            result = json.loads(data)
            if not isinstance(result, dict):
                raise RuntimeError("invalid sandbox-broker response")
            return result
    except (OSError, http.client.HTTPException, ValueError) as exc:
        raise RuntimeError(f"sandbox-broker unavailable during {method}") from exc
    finally:
        connection.close()


def sandbox_settings():
    role = os.environ.get("AITOWN_SANDBOX_ROLE")
    task = os.environ.get("AITOWN_SANDBOX_TASK_ID")
    socket_path = os.environ.get("AITOWN_SANDBOX_BROKER_SOCKET", DEFAULT_SOCKET)
    if role not in ROLES:
        raise RuntimeError("unknown AI Town sandbox role")
    if task is not None and not TASK_ID.fullmatch(task):
        raise RuntimeError("invalid AI Town sandbox task ID")
    if not posixpath.isabs(socket_path):
        raise RuntimeError("sandbox-broker socket path must be absolute")
    return role, task, socket_path


class SandboxEnvironment(BaseEnvironment):
    uses_host_filesystem = False
    background_refusal = "The AI Town broker supports foreground commands only."

    def __init__(self, timeout, *, role, task, socket_path):
        task_id = task if task is not None else uuid.uuid4().hex
        root = f"/workspaces/{task_id}"
        self.socket_path = socket_path
        self.route = None
        self.root = root
        self.initial_cwd = f"{root}/repo" if task is not None else root
        super().__init__(cwd=self.initial_cwd, timeout=timeout, persist_env=False)

        result = broker_request(socket_path, "POST", "/v1/sandboxes", {
            "task_id": task_id,
            "workspace_read_only": role in {"architect-lead", "reviewer"},
        }, timeout=100)
        sandbox_id = result.get("id")
        if not isinstance(sandbox_id, str) or not re.fullmatch(r"[a-f0-9]{64}", sandbox_id):
            raise RuntimeError("sandbox-broker did not return a valid container ID")
        self.route = f"/v1/sandboxes/{sandbox_id}"
        atexit.register(self.cleanup)

    def execute(self, command, cwd=None, *, timeout=None, stdin_data=None, **kwargs):
        if self.route is None:
            raise RuntimeError("AI Town sandbox is closed")
        directory = cwd or self.cwd
        if directory == "/workspaces":
            directory = self.initial_cwd
        directory = posixpath.join(self.cwd, directory)
        seconds = min(MAX_EXEC_SECONDS, max(1, int(timeout or self.timeout)))
        if stdin_data is not None:
            # The broker has no stdin channel. This preserves trailing newlines and shell literals.
            encoded = base64.b64encode(stdin_data.encode()).decode("ascii")
            command = f"{{\n{command}\n}} < <(printf '%s' {shlex.quote(encoded)} | base64 -d)"
        marker = f"AITOWN_CWD_{uuid.uuid4().hex}"
        script = (
            f"cd -- {shlex.quote(directory)} || exit 126\n"
            f"{command}\n"
            "aitown_status=$?\n"
            f"printf '\\n{marker}%s\\n' \"$PWD\"\n"
            "exit \"$aitown_status\""
        )
        result = broker_request(self.socket_path, "POST", self.route + "/exec", {
            "command": ["bash", "-c", script],
            "workdir": self.root,
            "timeout_seconds": seconds,
            # Literal worker settings only. No Hermes process or profile environment is forwarded.
            "env": {"GIT_TERMINAL_PROMPT": "0"},
        }, timeout=seconds + 30)
        code, output, stderr = result.get("exit_code"), result.get("stdout"), result.get("stderr")
        if type(code) is not int or not isinstance(output, str) or not isinstance(stderr, str):
            raise RuntimeError("invalid sandbox-broker exec result")
        prefix, found, observed_cwd = output.rpartition("\n" + marker)
        if found:
            output = prefix
        reply = {"output": output + ("\n" if output and stderr else "") + stderr, "returncode": code}
        if found and observed_cwd.startswith("/"):
            reply.update(cwd=observed_cwd.removesuffix("\n"), cwd_observed=True)
        return reply

    def _spawn_long_lived(self, argv, child_env):
        raise RuntimeError(self.background_refusal)

    def cleanup(self):
        route, self.route = getattr(self, "route", None), None
        if route is not None:
            atexit.unregister(self.cleanup)
            try:
                broker_request(self.socket_path, "DELETE", route, timeout=5)
            except RuntimeError:
                LOG.warning("Sandbox cleanup could not reach the broker; broker TTL applies")


class SandboxProvider(TerminalEnvironmentProvider):
    name = "aitown-sandbox"
    display_name = "AI Town gVisor sandbox"
    default_cwd = "/workspaces"
    is_container = True
    skip_container_guards = True
    session_isolated_when_nonpersistent = True

    def is_available(self):
        try:
            _, _, path = sandbox_settings()
            return broker_request(path, "GET", "/healthz", timeout=2).get("ok") is True
        except RuntimeError:
            return False

    def create_environment(self, *, timeout, task_id="default", **kwargs):
        role, task, socket_path = sandbox_settings()
        env = SandboxEnvironment(timeout, role=role, task=task, socket_path=socket_path)
        from tools.terminal_tool import record_session_cwd, session_cwd_key

        record_session_cwd(session_cwd_key(task_id), env.cwd)
        return env


def register(ctx):
    ctx.register_terminal_environment_provider(SandboxProvider())
    register_image_digest_tool(ctx)
    ctx.register_hook("pre_tool_call", guard_tool)


def guard_tool(tool_name, task_id, **kwargs):
    from terminal_backends.workspace_paths import _terminal_env_type_for_task

    role = os.environ.get("AITOWN_SANDBOX_ROLE")
    if role == "architect-lead" and tool_name == "memory":
        return None
    if (role in ROLES and tool_name in {"terminal", "read_file", "write_file", "patch", "search_files", IMAGE_DIGEST_TOOL}
            and _terminal_env_type_for_task(task_id or "default") == SandboxProvider.name):
        return None
    return {"action": "block", "message": "Tool unavailable under the AI Town sandbox policy."}
