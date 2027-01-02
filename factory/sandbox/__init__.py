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
import time
import uuid
from datetime import datetime, timezone

from agent.terminal_env_provider import TerminalEnvironmentProvider
from terminal_backends.environment import BaseEnvironment

from .github_read import GITHUB_TOOL, register_github_tool
from .image_digest import IMAGE_DIGEST_TOOL, register_image_digest_tool

LOG = logging.getLogger(__name__)
TASK_ID = re.compile(r"[a-z0-9][a-z0-9_-]{0,63}")
ROLES = {"architect-lead", "engineer", "reviewer"}
DEFAULT_SOCKET = "/run/sandbox-broker/broker.sock"
MAX_EXEC_SECONDS = 1800
# How many times a run gets its sandbox recreated after the memory limit killed it. The third kill ends the run:
# repeating the same command would only spend the run's budget on the same wall.
MAX_MEMORY_RESTARTS = 2
# Per-run event log read by run_trace.py: one JSON object per line under the run home's logs/.
SANDBOX_LOG = "aitown-sandbox.log"
RFC3339 = re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z")


class BrokerGone(RuntimeError):
    """The broker answered 410: this run's sandbox ended. `code` says how (stable, machine-readable):
    out_of_memory, expired, removed or unknown. `memory_mb` is the sandbox's limit when known."""

    def __init__(self, code, memory_mb=0):
        super().__init__(f"sandbox-broker: sandbox ended ({code})")
        self.code = code
        self.memory_mb = memory_mb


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
            # Docker's broker stream is capped at 4 MiB; JSON can escape a byte as six characters.
            limit = 24 * 1024 * 1024 + 1024
            data = response.read(limit + 1)
            if len(data) > limit:
                raise RuntimeError("sandbox-broker response exceeded its size limit")
            if not 200 <= response.status < 300:
                if response.status == 410:
                    result = json.loads(data)
                    if isinstance(result, dict) and isinstance(result.get("code"), str):
                        limit = result.get("memory_mb")
                        raise BrokerGone(result["code"], limit if type(limit) is int and limit > 0 else 0)
                raise RuntimeError(f"sandbox-broker refused {method} (HTTP {response.status})")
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


def sandbox_log_path():
    """The per-run event log under the run home (HERMES_HOME of the gateway this plugin runs in), if any."""
    home = os.environ.get("HERMES_HOME")
    if not home:
        return None
    return os.path.join(home, "logs", SANDBOX_LOG)


def record_sandbox_event(event, **fields):
    """Append one JSON line to the run's sandbox event log; run_trace.py turns it into run history steps.
    Best effort: a home without a writable log directory never fails a command."""
    path = sandbox_log_path()
    if not path:
        return
    try:
        os.makedirs(os.path.dirname(path), exist_ok=True)
        line = json.dumps({"at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z",
                           "event": event, **fields}, ensure_ascii=False) + "\n"
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
        try:
            os.write(fd, line.encode("utf-8"))
        finally:
            os.close(fd)
    except OSError:
        LOG.warning("Sandbox event %s could not be recorded", event)


def memory_message(memory_mb):
    return f"{memory_mb} MB" if memory_mb else "its memory limit"


class SandboxEnvironment(BaseEnvironment):
    uses_host_filesystem = False
    background_refusal = "The AI Town broker supports foreground commands only."

    def __init__(self, timeout, *, role, task, socket_path):
        task_id = task if task is not None else uuid.uuid4().hex
        root = f"/workspaces/{task_id}"
        self.socket_path = socket_path
        self.task_id = task_id
        self.role = role
        self.route = None
        self.root = root
        self.read_only = role in {"architect-lead", "reviewer"}
        self.initial_cwd = f"{root}/repo" if task is not None else root
        self.memory_restarts = 0
        self.memory_limit_mb = 0
        self.expires_at = None
        # Set when the run can no longer continue: every later command fails with this message.
        self.terminal = None
        super().__init__(cwd=self.initial_cwd, timeout=timeout, persist_env=False)
        self.open()
        atexit.register(self.cleanup)

    def open(self):
        """Create this run's sandbox. After the first time (the memory limit killed it) the replacement keeps
        the same workspace and /cache and the deadline of the original: a restart never extends the run."""
        payload = {"task_id": self.task_id, "workspace_read_only": self.read_only}
        if self.expires_at is not None:
            remaining = int(self.expires_at - time.time())
            if remaining <= 0:
                raise RuntimeError("The AI Town sandbox expired before it could be recreated: its time to live elapsed.")
            payload["ttl_seconds"] = max(1, remaining)
        result = broker_request(self.socket_path, "POST", "/v1/sandboxes", payload, timeout=100)
        sandbox_id = result.get("id")
        if not isinstance(sandbox_id, str) or not re.fullmatch(r"[a-f0-9]{64}", sandbox_id):
            raise RuntimeError("sandbox-broker did not return a valid container ID")
        memory = result.get("memory_mb")
        self.memory_limit_mb = memory if type(memory) is int and memory > 0 else self.memory_limit_mb
        expires = result.get("expires_at")
        if self.expires_at is None and isinstance(expires, str) and RFC3339.fullmatch(expires):
            self.expires_at = datetime.fromisoformat(expires.replace("Z", "+00:00")).timestamp()
        self.route = f"/v1/sandboxes/{sandbox_id}"

    def execute(self, command, cwd=None, *, timeout=None, stdin_data=None, **kwargs):
        if self.route is None:
            raise RuntimeError(self.terminal or "AI Town sandbox is closed")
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
        try:
            result = broker_request(self.socket_path, "POST", self.route + "/exec", {
                "command": ["bash", "-c", script],
                "workdir": self.root,
                "timeout_seconds": seconds,
                # Literal worker settings only. No Hermes process or profile environment is forwarded.
                "env": {"GIT_TERMINAL_PROMPT": "0"},
            }, timeout=seconds + 30)
        except BrokerGone as gone:
            return self.recover(gone)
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

    def recover(self, gone):
        """The sandbox ended under the command. Only the memory limit gets a replacement (at most
        MAX_MEMORY_RESTARTS times per run); anything else ends the run. The command is never rerun here: the
        agent decides, knowing what was lost."""
        if gone.code == "out_of_memory" and self.memory_restarts < MAX_MEMORY_RESTARTS:
            self.memory_restarts += 1
            attempt = self.memory_restarts
            record_sandbox_event(gone.code, restart=attempt, max_restarts=MAX_MEMORY_RESTARTS,
                                 memory_mb=gone.memory_mb or self.memory_limit_mb, terminal=False)
            try:
                self.open()
            except RuntimeError as exc:
                raise self.end_run(gone.code, f"The sandbox ran out of memory and could not be recreated ({exc}). "
                                              "Stop here: do not run more commands.")
            limit = memory_message(gone.memory_mb or self.memory_limit_mb)
            return {"output": (
                f"The sandbox ran out of memory: the command used more than {limit} and the sandbox was killed. "
                f"A new sandbox was created (restart {attempt} of {MAX_MEMORY_RESTARTS}) with the same workspace "
                "and /cache, so your files are intact, temporary files on /cache included. Every background "
                "process is gone and the RAM-backed /tmp was cleared. The command that failed was NOT rerun. "
                "Run it again with less parallelism (fewer test or build workers, smaller batches) or split it "
                "into smaller steps."), "returncode": 1}
        kills = self.memory_restarts + 1
        if gone.code == "out_of_memory":
            limit = memory_message(gone.memory_mb or self.memory_limit_mb)
            message = (f"The sandbox ran out of memory {kills} times: the command used more than {limit} and the "
                       f"sandbox was killed, even after {MAX_MEMORY_RESTARTS} restarts. Stop here: do not run more "
                       "commands. Report what was completed so far and which command needs less memory, then end "
                       "this run.")
        elif gone.code == "out_of_disk":
            message = ("The sandbox was stopped because its caches, temporary files and home directory used more disk "
                       "than the limit. The project files are kept. Stop here: do not run more commands. Report what "
                       "was completed so far and which command wrote so much, then end this run.")
        elif gone.code == "expired":
            message = ("The sandbox expired: the time allowed for this run's sandbox elapsed. Stop here: do not "
                       "run more commands. Report what was completed so far, then end this run.")
        else:
            message = ("The sandbox was stopped and no longer exists; every process in it is gone. Stop here: do "
                       "not run more commands. Report what was completed so far, then end this run.")
        raise self.end_run(gone.code, message)

    def end_run(self, event, message):
        """End the run for this sandbox (recorded for the run history) and return the error every later
        command fails with."""
        record_sandbox_event(event, terminal=True, memory_mb=self.memory_limit_mb,
                             memory_restarts=self.memory_restarts, message=message)
        self.terminal = message
        self.route = None
        LOG.error("AI Town sandbox run ended: %s", message)
        return RuntimeError(message)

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
    register_github_tool(ctx)
    ctx.register_hook("pre_tool_call", guard_tool)


def guard_tool(tool_name, task_id, **kwargs):
    from terminal_backends.workspace_paths import _terminal_env_type_for_task

    role = os.environ.get("AITOWN_SANDBOX_ROLE")
    if role == "architect-lead" and tool_name == "memory":
        return None
    if (role in ROLES and tool_name in {"terminal", "read_file", "write_file", "patch", "search_files", IMAGE_DIGEST_TOOL, GITHUB_TOOL}
            and _terminal_env_type_for_task(task_id or "default") == SandboxProvider.name):
        return None
    return {"action": "block", "message": "Tool unavailable under the AI Town sandbox policy."}
