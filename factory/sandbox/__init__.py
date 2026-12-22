"""Hermes terminal environment provider backed exclusively by Hub Docker + gVisor containers."""
from __future__ import annotations

import http.client
import json
import logging
import os
from pathlib import Path
import posixpath
import re
import shlex
import socket
import urllib.parse
import uuid

from agent.terminal_env_provider import TerminalEnvironmentProvider
try:
    from terminal_backends.environment import BaseEnvironment
except ImportError:
    from tools.environments.base import BaseEnvironment

logger = logging.getLogger(__name__)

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


# --- Per-role sandbox credentials -------------------------------------------------------------------------
# Hermes does NOT hand `terminal.env_passthrough` / any forward list to a plugin terminal provider, and
# `BaseEnvironment.execute()` is fully overridden below, so a profile-level `sandbox_forward_env` key is
# never consulted (it was a silent no-op). Forwarding is therefore explicit and code-defined here: the
# acting role gets ONLY its own forge identity, delivered per exec through the broker's `ExecRequest.Env`
# (never at container creation, so it is absent from `docker inspect`). Every other variable of the Hermes
# process (LLM keys, Telegram, dashboard password, Woodpecker token, other roles' tokens) stays out.
#
# Keep in sync with plugin/forge/credentials.py (tests/test_role_credentials.py asserts it).
LEAD_ROLE = "architect-lead"
ROLES = (LEAD_ROLE, "engineer", "reviewer")
# Non-secret routing variables every sandbox may see.
SANDBOX_PLAIN_ENV = ("AITOWN_FORGE_PROVIDER", "AITOWN_FORGEJO_URL")
# Static non-secret runtime defaults injected into every sandbox exec.
SANDBOX_STATIC_ENV: dict[str, str] = {"GIT_TERMINAL_PROMPT": "0"}
# sandbox variable -> host variable holding the role's token. The architect-lead gets NO token: it reads the
# forge through in-process plugin tools and its terminal is a credential-free scratch sandbox.
ROLE_SANDBOX_TOKEN_SOURCES: dict[str, dict[str, str]] = {
    LEAD_ROLE: {},
    "engineer": {
        "AITOWN_FORGE_TOKEN": "AITOWN_FORGEJO_ENGINEER_TOKEN",
        "GITHUB_TOKEN": "AITOWN_GITHUB_ENGINEER_TOKEN",
    },
    "reviewer": {
        "AITOWN_FORGE_TOKEN": "AITOWN_FORGEJO_REVIEWER_TOKEN",
        "GITHUB_TOKEN": "AITOWN_GITHUB_REVIEWER_TOKEN",
    },
}
# Final allowlist enforced on whatever is sent to the broker (defense in depth against a bad table edit).
ALLOWED_SANDBOX_ENV_NAMES = frozenset(SANDBOX_PLAIN_ENV) | frozenset(SANDBOX_STATIC_ENV) | {
    name for mapping in ROLE_SANDBOX_TOKEN_SOURCES.values() for name in mapping
}
# Host variables that must never be a source for a sandbox variable (any role).
_NEVER_FORWARD_SOURCES = re.compile(
    r"(?i)(?:WOODPECKER|TELEGRAM|DASHBOARD|OPENAI|ANTHROPIC|GOOGLE|KILOCODE|NOUS|FIRECRAWL|API_KEY|PASSWORD|PASSKEY"
    r"|APP_TOKEN|APP_PRIVATE|ADMIN|DNS_API)"
)
_REVIEWER_WRITE_SOURCES = re.compile(r"(?i)(?:ENGINEER|LEGACY|_ADMIN|APP_)")


def resolve_sandbox_role(env=None):
    """Acting factory role: Hermes profile name (override-aware), launcher pins, then HERMES_HOME basename.

    Returns "" when no factory profile can be identified; `build_sandbox_env` then treats it exactly like
    the credential-free `architect-lead` (fail closed: unknown callers never receive a forge token).
    """
    source = os.environ if env is None else env
    if source is os.environ:
        try:
            from hermes_cli.profiles import current_profile_name  # type: ignore

            name = str(current_profile_name() or "").strip().lower()
            if name in ROLES:
                return name
        except Exception:
            pass
    for var in ("HERMES_PROFILE_NAME", "HERMES_PROFILE"):
        cand = str(source.get(var) or "").strip().lower()
        if cand in ROLES:
            return cand
    home = str(source.get("HERMES_HOME") or "").strip()
    if home and Path(home).name.lower() in ROLES:
        return Path(home).name.lower()
    return ""


def build_sandbox_env(role, env=None):
    """Return the exact env a sandbox exec of `role` receives (host values resolved from `env`)."""
    source = os.environ if env is None else env
    if role not in ROLE_SANDBOX_TOKEN_SOURCES:
        role = LEAD_ROLE
    out = dict(SANDBOX_STATIC_ENV)
    for name in SANDBOX_PLAIN_ENV:
        val = str(source.get(name) or "").strip()
        if name == "AITOWN_FORGEJO_URL":
            # aitown-git-credential and tea extract the host from this value; a trailing slash breaks the match.
            val = val.rstrip("/")
        if val:
            out[name] = val
    for sandbox_name, host_name in ROLE_SANDBOX_TOKEN_SOURCES[role].items():
        if _NEVER_FORWARD_SOURCES.search(host_name):
            raise RuntimeError(f"refusing to forward {host_name!r} into a sandbox")
        if role == "reviewer" and _REVIEWER_WRITE_SOURCES.search(host_name):
            raise RuntimeError(f"reviewer sandbox must not receive write-capable credential {host_name!r}")
        val = str(source.get(host_name) or "").strip()
        if val:
            out[sandbox_name] = val
    if "AITOWN_FORGE_TOKEN" in out and "AITOWN_FORGEJO_URL" not in out:
        logger.warning(
            "AITOWN_FORGE_TOKEN is set for role %r but AITOWN_FORGEJO_URL is missing; Forgejo git/tea auth will fail",
            role,
        )
    extra = set(out) - ALLOWED_SANDBOX_ENV_NAMES
    if extra:
        raise RuntimeError(f"sandbox env contains non-allowlisted names: {sorted(extra)}")
    return out


def resolve_sandbox_route(task_id, *, env=None, execution_cfg=None, role=None):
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

    if role == LEAD_ROLE:
        # The orchestrator gets its own namespace: its scratch sandbox can never collide with, or mount
        # the workspace subpath of, a worker card.
        # Idempotent: the provider chain (aitown-sandbox -> docker-gvisor) resolves the route twice.
        if effective_task_id in {"", "default"}:
            effective_task_id = LEAD_ROLE
        elif effective_task_id != LEAD_ROLE and not effective_task_id.startswith("lead-"):
            effective_task_id = f"lead-{effective_task_id}"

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


# Marker emitted by every exec wrapper so the final working directory is observable from stdout.
# Mirrors Hermes `terminal_backends.environment_session_env._split_cwd_marker`: the observed cwd sits
# between the LAST marker and the previous marker, which must be within 4096 characters.
_CWD_MARKER = "__AITOWN_SANDBOX_CWD__"
_CWD_MARKER_WINDOW = 4096


def _normalize_sandbox_workdir(raw_cwd, task_workdir: str, host_cwd=None) -> str:
    """Resolve any Hermes-side cwd to a path the broker accepts: `task_workdir` or strictly under it.

    The broker mounts only `/workspaces/<task-id>` and rejects everything else fail-closed, so this
    narrows what the client asks for: the provider root (`/workspaces`), other tasks' directories,
    Hermes-host paths and traversal attempts all collapse back to the task workspace.
    """
    cleaned = str(raw_cwd or "").strip()
    if cleaned in {"", ".", "./", "~"} or cleaned.startswith("~"):
        return task_workdir

    if cleaned.startswith("/"):
        candidate = posixpath.normpath(cleaned)
    else:
        candidate = posixpath.normpath(posixpath.join(task_workdir, cleaned))

    if isinstance(host_cwd, str) and host_cwd.strip():
        host_root = posixpath.normpath(host_cwd.strip())
        if candidate == host_root:
            return task_workdir
        host_prefix = host_root.rstrip("/") + "/"
        if candidate.startswith(host_prefix):
            candidate = posixpath.normpath(posixpath.join(task_workdir, candidate[len(host_prefix):]))

    if candidate == task_workdir or candidate.startswith(task_workdir + "/"):
        return candidate
    return task_workdir


def _embed_stdin_heredoc(command: str, stdin_data: str) -> str:
    """Feed `stdin_data` to `command` through a quoted heredoc, byte for byte.

    The broker exposes no stdin channel (`ExecRequest` is command + workdir + env), so a payload
    must ride inside the command. This mirrors Hermes' own plugin-backend stdin mode
    (`BaseEnvironment._stdin_mode = "heredoc"`): the body is quoted, so nothing in it is expanded,
    and the process substitution re-emits it minus the newline the heredoc always appends, which
    keeps `write_file`'s byte-exact sha256 verification happy. The delimiter is regenerated until
    it cannot appear in the payload.
    """
    delimiter = f"AITOWN_STDIN_{uuid.uuid4().hex[:12]}"
    while delimiter in stdin_data:
        delimiter = f"AITOWN_STDIN_{uuid.uuid4().hex[:12]}"
    return (
        f"{{\n{command}\n}} << '{delimiter}' < <(IFS= read -r -d '' s || :; printf '%s' \"${{s%?}}\")\n"
        f"{stdin_data}\n{delimiter}"
    )


def _split_cwd_marker(output: str) -> tuple[str, str | None]:
    """Return `(output_without_marker, observed_cwd_or_None)` for the injected cwd marker pair."""
    end = output.rfind(_CWD_MARKER)
    if end < 0:
        return output, None
    start = output.rfind(_CWD_MARKER, max(0, end - _CWD_MARKER_WINDOW), end)
    if start < 0:
        return output, None
    observed = output[start + len(_CWD_MARKER):end].strip()
    if not observed:
        return output, None
    # The injected `printf` adds one newline before and one after the marker line; drop exactly those.
    prefix = output[:start]
    suffix = output[end + len(_CWD_MARKER):]
    if prefix.endswith("\n"):
        prefix = prefix[:-1]
    if suffix.startswith("\n"):
        suffix = suffix[1:]
    return prefix + suffix, observed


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
        role=None,
        host_cwd=None,
    ):
        self.task_slug = _sanitize_task_id(task_id)
        self.task_workdir = f"/workspaces/{self.task_slug}"
        # Hermes reads both through `getattr` to translate host workspace paths into sandbox paths.
        self.host_cwd = host_cwd or None
        self.host_cwd_mount = self.task_workdir
        super().__init__(cwd=_normalize_sandbox_workdir(cwd, self.task_workdir, self.host_cwd), timeout=timeout)
        self.env = os.environ if env is None else env
        self.role = role if role in ROLES else resolve_sandbox_role(self.env)  # "" = unknown, token-free
        self.exec_cfg = exec_cfg or {}
        socket_ep = (
            self.env.get("AITOWN_SANDBOX_BROKER_SOCKET")
            or self.exec_cfg.get("broker_socket")
            or DEFAULT_BROKER_SOCKET
        )
        self.broker = broker or BrokerClient(socket_ep)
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

        # Best-effort: seed Hermes' session cwd so file tools anchor relative paths inside the task
        # workspace from the first call. Hermes internals are optional here; this must never raise.
        try:
            from tools.terminal_tool import record_session_cwd, session_cwd_key
            record_session_cwd(session_cwd_key(task_id), self.task_workdir)
        except Exception:
            pass

    def execute(self, command: str, cwd=None, *, timeout=None, stdin_data=None, **kwargs):
        if self.closed:
            raise RuntimeError("sandbox environment is closed")
        max_exec = int(self.exec_cfg.get("max_exec_seconds") or DEFAULT_MAX_EXEC_SECONDS)
        eff_timeout = min(int(timeout or self.timeout or DEFAULT_EXEC_TIMEOUT_SECONDS), max_exec)
        eff_cwd = _normalize_sandbox_workdir(
            cwd if cwd is not None else getattr(self, "cwd", None), self.task_workdir, self.host_cwd
        )
        # Hermes' file tools pipe every write through `execute(..., stdin_data=...)` (the broker has no stdin
        # channel, so the payload must be embedded); dropping it silently truncated files to zero bytes and
        # made `write_file`/`patch` unusable in the sandbox.
        body = str(command)
        if stdin_data:
            body = _embed_stdin_heredoc(body, str(stdin_data))
        # `BaseEnvironment.execute()` is fully overridden, so no cwd marker would otherwise be emitted and
        # Hermes would keep anchoring file tools on the profile root. Wrap the command to observe the final
        # working directory, and always ask the broker for a path inside the task workspace.
        script = (
            f"builtin cd -- {shlex.quote(eff_cwd)} || exit 126\n"
            f"{body}\n"
            "__aitown_ec=$?\n"
            f"printf '\\n{_CWD_MARKER}%s{_CWD_MARKER}\\n' \"$PWD\"\n"
            "exit $__aitown_ec\n"
        )
        payload = {
            # Non-login bash preserves the container ENV PATH (including /toolchains/shims); a login shell (-l)
            # sources Debian's /etc/profile, which resets PATH and hides python/python3/dotnet/node/go/cargo/uv/java.
            "command": ["bash", "-c", script],
            "timeout_seconds": eff_timeout,
            "workdir": eff_cwd,
        }
        exec_env = build_sandbox_env(self.role, self.env)
        if exec_env:
            payload["env"] = exec_env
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
        out, observed = _split_cwd_marker(str(data.get("stdout") or ""))
        err = str(data.get("stderr") or "")
        combined = out + (("\n" + err) if err and out else err)
        result = {"output": combined, "returncode": int(data.get("exit_code", 0))}
        if observed:
            result["cwd"] = observed
            result["cwd_observed"] = True
            self.cwd = observed
        return result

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

    def create_environment(
        self, *, cwd, timeout, task_id="default", image=None, container_config=None, host_cwd=None, **kwargs
    ):
        cfg = _load_execution_cfg()
        role = resolve_sandbox_role()
        route = resolve_sandbox_route(task_id, env=os.environ, execution_cfg=cfg, role=role)
        return DockerGVisorEnvironment(
            cwd,
            timeout,
            task_id=route.get("task_id") or task_id,
            exec_cfg=cfg.get("docker_gvisor") or {},
            image=image,
            role=role,
            host_cwd=host_cwd,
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

    def create_environment(
        self, *, cwd, timeout, task_id="default", image=None, container_config=None, host_cwd=None, **kwargs
    ):
        cfg = self.execution_cfg if self.execution_cfg is not None else _load_execution_cfg()
        role = resolve_sandbox_role()
        route = resolve_sandbox_route(task_id, env=os.environ, execution_cfg=cfg, role=role)
        eff_task_id = route.get("task_id") or task_id
        if self.provider_resolver:
            return self.provider_resolver("docker-gvisor").create_environment(
                cwd=cwd,
                timeout=timeout,
                task_id=eff_task_id,
                image=image,
                container_config=container_config,
                host_cwd=host_cwd,
            )
        return DockerGVisorEnvironment(
            cwd,
            timeout,
            task_id=eff_task_id,
            exec_cfg=cfg.get("docker_gvisor") or {},
            image=image,
            role=role,
            host_cwd=host_cwd,
        )


def register(ctx):
    ctx.register_terminal_environment_provider(ContainerSandboxProvider())
    ctx.register_terminal_environment_provider(DockerGVisorProvider())
