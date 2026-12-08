"""Hermes terminal environment provider backed by Hub gVisor containers and Spoke K3s Pods."""
from __future__ import annotations

import http.client
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import socket
import sqlite3
import stat
import subprocess
import time
import urllib.parse
import uuid

from agent.terminal_env_provider import TerminalEnvironmentProvider
try:
    from terminal_backends.environment import BaseEnvironment
    from terminal_backends.environment_output import _popen_bash
    from terminal_backends.local_env_policy import _is_hermes_internal_secret
    from terminal_backends.remote_common import bash_argv, load_hermes_env_vars, resolve_passthrough_env
except ImportError:
    from tools.environments.base import BaseEnvironment
    from tools.environments.base_output import _popen_bash
    from tools.environments.local_env_policy import _is_hermes_internal_secret
    from tools.environments.remote_common import bash_argv, load_hermes_env_vars, resolve_passthrough_env

CREDENTIALS = frozenset({"AITOWN_K8S_SANDBOX_KUBECONFIG", "RISEON_K8S_SANDBOX_KUBECONFIG"})
DEFAULT_BROKER_SOCKET = "/run/sandbox-broker/broker.sock"
DEFAULT_GVISOR_IMAGE = "aitown/sandbox-base:1.0.0"
DEFAULT_K8S_IMAGE = "debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e"
DEFAULT_TOOLCHAINS_PVC = "sandbox-toolchains-cache"

NAME = re.compile(r"[a-z0-9](?:[-a-z0-9.]{0,251}[a-z0-9])?\Z")
ENV_NAME = re.compile(r"[a-zA-Z_][a-zA-Z0-9_]*\Z")
IMAGE_RE = re.compile(
    r"^(?=.{2,300}\Z)"
    r"(?:[A-Za-z0-9][A-Za-z0-9._-]*(?::[0-9]{1,5})?/)?"
    r"[A-Za-z0-9][A-Za-z0-9._-]*(?:/[A-Za-z0-9][A-Za-z0-9._-]*)*"
    r"(?::[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?"
    r"(?:@sha256:[0-9a-f]{64})?\Z"
)
QTY_RE = re.compile(r"^[0-9]+(?:m|Ki|Mi|Gi|Ti|k|M|G|T)?\Z")


def _normalize_backend(raw: str | None) -> str:
    val = str(raw or "docker-gvisor").strip().lower()
    if val in {"bubblewrap", "gvisor", "docker", "docker-gvisor"}:
        return "docker-gvisor"
    if val in {"k8s", "kubernetes"}:
        return "k8s"
    return "docker-gvisor"


def resolve_sandbox_route(task_id, *, env=None, execution_cfg=None, task_lookup=None):
    env = os.environ if env is None else env
    cfg = execution_cfg or {}
    raw_mode = str(
        env.get("AITOWN_SANDBOX_MODE")
        or env.get("RISEON_SANDBOX_MODE")
        or cfg.get("sandbox_mode")
        or "docker-gvisor"
    ).strip().lower()
    if raw_mode in {"bubblewrap", "gvisor", "docker"}:
        mode = "docker-gvisor"
    elif raw_mode in {"docker-gvisor", "k8s", "risk"}:
        mode = raw_mode
    else:
        mode = "docker-gvisor"

    raw_task_id = str(task_id or "").strip()
    if raw_task_id in {"", "default"}:
        env_task = str(env.get("HERMES_KANBAN_TASK") or "").strip()
        effective_task_id = env_task or raw_task_id or "default"
    else:
        effective_task_id = raw_task_id

    risk = str(
        env.get("AITOWN_TASK_RISK_CLASS")
        or env.get("RISEON_TASK_RISK_CLASS")
        or env.get("RISEON_SANDBOX_RISK_CLASS")
        or ""
    ).lower()
    source = "environment" if risk else "default"

    if mode == "risk" and not risk:
        meta = task_lookup(effective_task_id) if task_lookup else _lookup_task_risk(effective_task_id, env=env)
        text = str(meta.get("body", ""))
        m = re.search(r"\[risk=(routine|feature|sensitive|infra)\]|risk_class:\s*(routine|feature|sensitive|infra)", text, re.I)
        tpl = meta.get("workflow_template_id")
        risk = str(
            meta.get("risk_class")
            or (m.group(1) or m.group(2) if m else "")
            or (
                "routine" if tpl == "routine-fix"
                else "feature" if tpl in {"feature-slice", "repo-onboarding"}
                else "sensitive" if tpl == "architecture-initiative"
                else ""
            )
        ).lower()
        source = "kanban" if risk else "default"

    routing = cfg.get("risk_routing")
    if not routing and (env.get("AITOWN_SANDBOX_RISK_ROUTING") or env.get("RISEON_SANDBOX_RISK_ROUTING")):
        raw_r = env.get("AITOWN_SANDBOX_RISK_ROUTING") or env.get("RISEON_SANDBOX_RISK_ROUTING")
        try:
            routing = json.loads(raw_r)
        except (TypeError, ValueError):
            routing = None
    fallback = _normalize_backend(cfg.get("fallback_sandbox_mode", "docker-gvisor"))
    routing = routing or {
        "routine": "docker-gvisor",
        "feature": "docker-gvisor",
        "sensitive": "k8s",
        "infra": "k8s",
        "default": fallback,
    }
    if mode == "risk":
        backend = _normalize_backend(routing.get(risk, routing.get("default", fallback)))
    else:
        backend = mode
    return {"risk_class": risk or "unknown", "backend": backend, "mode": mode, "source": source, "task_id": effective_task_id}


def _lookup_task_risk(task_id, env=None):
    """Read task body/metadata from Hermes Kanban without opening a write connection."""
    env = os.environ if env is None else env
    paths = []
    explicit_db = str(env.get("HERMES_KANBAN_DB") or "").strip()
    if explicit_db:
        paths.append(os.path.abspath(os.path.expanduser(explicit_db)))
    hermes_home = str(env.get("HERMES_HOME") or "").strip()
    configured_root = str(env.get("AITOWN_HERMES_ROOT") or env.get("RISEON_HERMES_ROOT") or hermes_home).strip()
    if not configured_root and not paths:
        return {}
    if configured_root:
        root_path = os.path.abspath(os.path.expanduser(configured_root))
        parts = os.path.normpath(root_path).split(os.sep)
        if len(parts) >= 2 and parts[-2] == "profiles":
            root_path = os.path.dirname(os.path.dirname(root_path))
        board_root = os.path.join(root_path, "kanban", "boards")
        active_board = str(env.get("HERMES_KANBAN_BOARD") or "").strip()
        if not active_board:
            try:
                with open(os.path.join(root_path, "kanban", "current"), encoding="utf-8") as current_file:
                    active_board = current_file.read().strip()
            except OSError:
                active_board = ""
        if active_board and re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_-]{0,63}", active_board):
            paths.append(os.path.join(board_root, active_board, "kanban.db"))
        try:
            paths.extend(sorted(os.path.join(board_root, name, "kanban.db") for name in os.listdir(board_root)))
        except OSError:
            pass
        paths.append(os.path.join(root_path, "kanban.db"))
    if hermes_home:
        paths.append(os.path.join(os.path.abspath(os.path.expanduser(hermes_home)), "kanban.db"))
    seen = set()
    for db in paths:
        if db in seen or not os.path.isfile(db):
            continue
        seen.add(db)
        try:
            con = sqlite3.connect(f"file:{db}?mode=ro", uri=True, timeout=1)
            con.row_factory = sqlite3.Row
            try:
                cols = {r[1] for r in con.execute("PRAGMA table_info(tasks)")}
                if "id" not in cols:
                    continue
                wanted = [c for c in ("body", "risk_class", "workflow_template_id") if c in cols]
                if not wanted:
                    continue
                row = con.execute(f"SELECT {','.join(wanted)} FROM tasks WHERE id=?", (str(task_id),)).fetchone()
                if row:
                    return dict(row)
            finally:
                con.close()
        except Exception:
            continue
    return {}


def forward_names():
    from hermes_cli.config import cfg_get, read_raw_config

    names = cfg_get(read_raw_config(), "terminal", "sandbox_forward_env")
    if names is None:
        return ()
    if not isinstance(names, list):
        raise RuntimeError("terminal.sandbox_forward_env must be a list of variable names")
    result = []
    for name in names:
        if (
            not isinstance(name, str)
            or not ENV_NAME.fullmatch(name)
            or name.upper() in CREDENTIALS
            or _is_hermes_internal_secret(name)
        ):
            raise RuntimeError("invalid or prohibited terminal.sandbox_forward_env entry")
        if name not in result:
            result.append(name)
    return tuple(result)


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

        image = str(self.env.get("AITOWN_SANDBOX_IMAGE") or self.exec_cfg.get("image") or DEFAULT_GVISOR_IMAGE)
        if not IMAGE_RE.fullmatch(image):
            raise RuntimeError(f"invalid sandbox image: {image!r}")

        req_payload = {
            "task_id": self.task_slug,
            "image": image,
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
        eff_timeout = int(timeout or self.timeout or 120)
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
            timeout=float(eff_timeout) + 10.0,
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


def credential(env, *names):
    for name in names:
        path = env.get(name, "")
        if not path:
            continue
        try:
            st = os.stat(path)
            if not stat.S_ISREG(st.st_mode) or st.st_mode & 0o077 or st.st_uid != os.geteuid():
                raise RuntimeError(f"{name} must be an owner-only file owned by this user")
            with open(path, "rb") as f:
                data = f.read()
            if not data:
                raise RuntimeError(f"{name} is empty")
            return path, data
        except OSError as exc:
            raise RuntimeError(f"{name} is unreadable") from exc
    raise RuntimeError(f"{names[0]} is required")


def kubectl_args(cfg, *args):
    return ["kubectl", "--kubeconfig", cfg["kubeconfig"], "-n", cfg["namespace"], "--request-timeout=15s", *args]


def _make_pod_name(task_id: str) -> str:
    slug = re.sub(r"[^a-z0-9-]+", "-", str(task_id or "default").lower()).strip("-")[:32] or "task"
    return f"aitown-sbx-{slug}-{uuid.uuid4().hex[:8]}"


def config(env):
    kubeconfig, _ = credential(env, "AITOWN_K8S_SANDBOX_KUBECONFIG", "RISEON_K8S_SANDBOX_KUBECONFIG")
    if (env.get("AITOWN_K8S_SANDBOX_TOOLCHAINS_HOSTPATH") or env.get("RISEON_K8S_SANDBOX_TOOLCHAINS_HOSTPATH") or "").strip():
        raise RuntimeError(
            "AITOWN_K8S_SANDBOX_TOOLCHAINS_HOSTPATH is forbidden under PSA restricted; "
            "use toolchains_pvc (sandbox-toolchains-cache)"
        )
    namespace = env.get("AITOWN_K8S_SANDBOX_NAMESPACE") or env.get("RISEON_K8S_SANDBOX_NAMESPACE") or "sandbox"
    if not NAME.fullmatch(namespace):
        raise RuntimeError("invalid K8S_SANDBOX_NAMESPACE")
    image = env.get("AITOWN_K8S_SANDBOX_IMAGE") or env.get("RISEON_K8S_SANDBOX_IMAGE") or DEFAULT_K8S_IMAGE
    if not IMAGE_RE.fullmatch(image):
        raise RuntimeError("invalid K8S_SANDBOX_IMAGE")
    cpu_limit = env.get("AITOWN_K8S_SANDBOX_CPU_LIMIT") or env.get("RISEON_K8S_SANDBOX_CPU_LIMIT") or "2"
    if not QTY_RE.fullmatch(cpu_limit):
        raise RuntimeError("invalid K8S_SANDBOX_CPU_LIMIT")
    memory_limit = env.get("AITOWN_K8S_SANDBOX_MEMORY_LIMIT") or env.get("RISEON_K8S_SANDBOX_MEMORY_LIMIT") or "3Gi"
    if not QTY_RE.fullmatch(memory_limit):
        raise RuntimeError("invalid K8S_SANDBOX_MEMORY_LIMIT")
    try:
        deadline = int(env.get("AITOWN_K8S_SANDBOX_DEADLINE") or env.get("RISEON_K8S_SANDBOX_DEADLINE") or "3600")
        if deadline <= 0:
            raise ValueError()
    except ValueError:
        raise RuntimeError("invalid K8S_SANDBOX_DEADLINE") from None
    if not shutil.which("kubectl"):
        raise RuntimeError("kubectl not found")
    raw_pvc = env.get("AITOWN_K8S_SANDBOX_TOOLCHAINS_PVC")
    if raw_pvc is None:
        raw_pvc = env.get("RISEON_K8S_SANDBOX_TOOLCHAINS_PVC")
    if raw_pvc is None:
        toolchains_pvc = DEFAULT_TOOLCHAINS_PVC
    elif raw_pvc.strip().lower() in ("", "none"):
        toolchains_pvc = ""
    elif not NAME.fullmatch(raw_pvc):
        raise RuntimeError("invalid K8S_SANDBOX_TOOLCHAINS_PVC")
    else:
        toolchains_pvc = raw_pvc
    return {
        "kubeconfig": kubeconfig,
        "namespace": namespace,
        "image": image,
        "cpu_limit": cpu_limit,
        "memory_limit": memory_limit,
        "deadline": deadline,
        "toolchains_pvc": toolchains_pvc,
    }


class SandboxEnvironment(BaseEnvironment):
    """Ephemeral Kubernetes Pod sandbox in Spoke `sandbox` namespace (PSA restricted)."""

    uses_host_filesystem = False
    _profile_scoped_passthrough = True

    def _additional_profile_scoped_passthrough_names(self):
        return self._forward_env

    def _snapshot_excluded_passthrough_names(self):
        return tuple(sorted(set(super()._snapshot_excluded_passthrough_names()) | set(self._forward_env)))

    def __init__(self, cwd, timeout, *, task_id="default", env=None,
                 runner=subprocess.run, clock=time.monotonic, sleep=time.sleep):
        super().__init__(cwd=cwd or "/workspace", timeout=timeout)
        self._forward_env = forward_names()
        self.cfg = config(os.environ if env is None else env)
        self.runner, self.clock, self.sleep = runner, clock, sleep
        self.pod_name = _make_pod_name(task_id)
        self.created = False
        self.closed = False
        try:
            self._create_pod()
            self._wait_pod_ready()
            self._stage_passthrough(probe=True)
        except BaseException:
            self.cleanup()
            raise

    def _pod_manifest(self) -> dict:
        container_env = [
            {"name": "HOME", "value": "/home/agent"},
            {"name": "MISE_DATA_DIR", "value": "/toolchains"},
            {"name": "MISE_CACHE_DIR", "value": "/toolchains/cache"},
            {"name": "MISE_YES", "value": "1"},
            {"name": "PATH", "value": "/toolchains/shims:/usr/local/bin:/usr/bin:/bin"},
        ]
        volume_mounts = [
            {"name": "workspace", "mountPath": "/workspace"},
            {"name": "home", "mountPath": "/home/agent"},
            {"name": "tmp", "mountPath": "/tmp"},
            {"name": "var-tmp", "mountPath": "/var/tmp"},
        ]
        volumes = [
            {"name": "workspace", "emptyDir": {"sizeLimit": "4Gi"}},
            {"name": "home", "emptyDir": {"sizeLimit": "1Gi"}},
            {"name": "tmp", "emptyDir": {"sizeLimit": "1Gi"}},
            {"name": "var-tmp", "emptyDir": {"sizeLimit": "1Gi"}},
        ]
        toolchains_pvc = self.cfg.get("toolchains_pvc") or ""
        if toolchains_pvc:
            volume_mounts.append({"name": "toolchains", "mountPath": "/toolchains"})
            volumes.append({
                "name": "toolchains",
                "persistentVolumeClaim": {"claimName": toolchains_pvc},
            })
        return {
            "apiVersion": "v1",
            "kind": "Pod",
            "metadata": {
                "name": self.pod_name,
                "namespace": self.cfg["namespace"],
                "labels": {
                    "app.kubernetes.io/name": "aitown-k8s-sandbox",
                    "app.kubernetes.io/managed-by": "hermes",
                },
            },
            "spec": {
                "restartPolicy": "Never",
                "activeDeadlineSeconds": self.cfg["deadline"],
                "automountServiceAccountToken": False,
                "terminationGracePeriodSeconds": 5,
                "securityContext": {
                    "runAsNonRoot": True,
                    "runAsUser": 1000,
                    "runAsGroup": 1000,
                    "fsGroup": 1000,
                    "seccompProfile": {"type": "RuntimeDefault"},
                },
                "containers": [{
                    "name": "sandbox",
                    "image": self.cfg["image"],
                    "imagePullPolicy": "IfNotPresent",
                    "command": ["sleep", "infinity"],
                    "workingDir": "/workspace",
                    "env": container_env,
                    "securityContext": {
                        "allowPrivilegeEscalation": False,
                        "readOnlyRootFilesystem": True,
                        "capabilities": {"drop": ["ALL"]},
                    },
                    "resources": {
                        "requests": {"cpu": "200m", "memory": "256Mi"},
                        "limits": {
                            "cpu": self.cfg["cpu_limit"],
                            "memory": self.cfg["memory_limit"],
                        },
                    },
                    "volumeMounts": volume_mounts,
                }],
                "volumes": volumes,
            },
        }

    def _checked(self, argv, timeout, *, input_data=None):
        try:
            result = self.runner(
                argv,
                input=input_data,
                capture_output=True,
                text=True,
                timeout=timeout,
                stdin=subprocess.DEVNULL if input_data is None else None,
                env={"PATH": os.environ.get("PATH", ""), "HOME": os.environ.get("HOME", "/tmp")},
            )
        except (OSError, subprocess.SubprocessError) as exc:
            raise RuntimeError(f"{argv[0]} failed: {exc}") from exc
        if result.returncode:
            raise RuntimeError(f"{argv[0]} failed: {result.stderr.strip()[-300:]}")
        return result.stdout

    def _create_pod(self):
        self.created = True
        self._checked(kubectl_args(self.cfg, "create", "-f", "-"), 30, input_data=json.dumps(self._pod_manifest()))

    def _wait_pod_ready(self):
        deadline = self.clock() + 120
        while True:
            raw = self._checked(kubectl_args(self.cfg, "get", "pod", self.pod_name, "-o", "json"), 30)
            try:
                pod = json.loads(raw)
            except (ValueError, TypeError) as exc:
                raise RuntimeError("invalid pod response") from exc
            status = pod.get("status", {})
            phase = status.get("phase", "")
            conditions = status.get("conditions") or []
            ready = any(c.get("type") == "Ready" and c.get("status") == "True" for c in conditions)
            if phase == "Running" and ready:
                return
            if phase in ("Failed", "Succeeded"):
                raise RuntimeError(f"sandbox pod {self.pod_name} exited early ({phase})")
            if self.clock() >= deadline:
                raise RuntimeError(f"sandbox pod {self.pod_name} readiness timed out")
            self.sleep(1)

    def _stage_passthrough(self, *, probe=False, timeout=35):
        values, unset_names = resolve_passthrough_env(
            explicit_forward=self._forward_env, hermes_env_loader=load_hermes_env_vars)
        values = {
            name: value for name, value in values.items()
            if isinstance(name, str) and ENV_NAME.fullmatch(name) and name.upper() not in CREDENTIALS
        }
        unset_names = {
            name for name in unset_names
            if isinstance(name, str) and ENV_NAME.fullmatch(name) and name.upper() not in CREDENTIALS
        }
        if not values and not unset_names:
            return None
        path = f".aitown-env-{uuid.uuid4().hex}"
        lines = [f"unset {name}" for name in sorted(unset_names)]
        lines.extend(f"export {name}={shlex.quote(value)}" for name, value in sorted(values.items()))
        payload = "\n".join(lines) + "\n"
        target = f'"$HOME/{path}"'
        command = f"umask 077; cat > {target} && chmod 600 {target}"
        if probe:
            command += f" && rm -f {target}"
        argv = kubectl_args(self.cfg, "exec", "-i", self.pod_name, "--", "sh", "-c", command)
        try:
            result = self.runner(
                argv,
                input=payload,
                capture_output=True,
                text=True,
                timeout=max(1, min(timeout, 35)),
                env={"PATH": os.environ.get("PATH", ""), "HOME": os.environ.get("HOME", "/tmp")},
            )
            if result.returncode:
                raise RuntimeError("sandbox environment delivery failed")
        except Exception:
            raise RuntimeError("sandbox environment delivery failed") from None
        return None if probe else path

    def _run_bash(self, cmd_string, *, login=False, timeout=120, stdin_data=None):
        if self.closed:
            raise RuntimeError("sandbox environment is closed")
        command = " ".join(bash_argv(shlex.quote(cmd_string), login))
        path = self._stage_passthrough(timeout=timeout)
        if path:
            target = f'"$HOME/{path}"'
            command = f"exec 3< {target} && rm -f {target} && . /dev/fd/3 && exec 3<&- && " + command
        argv = kubectl_args(self.cfg, "exec", "-i", self.pod_name, "--", "sh", "-c", command)
        return _popen_bash(argv, stdin_data, env={"PATH": os.environ.get("PATH", ""), "HOME": os.environ.get("HOME", "/tmp")})

    def execute(self, *args, **kwargs):
        try:
            return super().execute(*args, **kwargs)
        except BaseException:
            self.cleanup()
            raise

    def cleanup(self):
        if getattr(self, "closed", True):
            return
        self.closed = True
        if self.created:
            self._checked(
                kubectl_args(self.cfg, "delete", "pod", self.pod_name, "--ignore-not-found", "--wait=false"),
                30,
            )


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
        return DockerGVisorEnvironment(cwd, timeout, task_id=task_id)


class SandboxProvider(TerminalEnvironmentProvider):
    name = "aitown-k8s-sandbox"
    display_name = "AI Town Kubernetes Ephemeral Pod Sandbox (Spoke)"
    is_remote = True
    is_container = True
    skip_container_guards = False
    default_cwd = "/workspace"
    strip_env_keys = CREDENTIALS

    def is_available(self):
        try:
            config(os.environ)
            return True
        except RuntimeError:
            return False

    def create_environment(self, *, cwd, timeout, task_id="default", image=None, container_config=None, **kwargs):
        return SandboxEnvironment(cwd, timeout, task_id=task_id)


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


class RiskRoutedSandboxProvider(TerminalEnvironmentProvider):
    name = "aitown-sandbox"
    display_name = "AI Town Risk-Routed Sandbox (gVisor + K8s)"
    strip_env_keys = CREDENTIALS

    def __init__(self, provider_resolver=None, *, execution_cfg=None, task_lookup=None):
        self.provider_resolver = provider_resolver
        self.execution_cfg = execution_cfg
        self.task_lookup = task_lookup

    def is_available(self):
        return DockerGVisorProvider().is_available() or SandboxProvider().is_available()

    def create_environment(self, *, cwd, timeout, task_id="default", image=None, container_config=None, **kwargs):
        cfg = self.execution_cfg if self.execution_cfg is not None else _load_execution_cfg()
        route = resolve_sandbox_route(task_id, env=os.environ, execution_cfg=cfg, task_lookup=self.task_lookup)
        eff_task_id = route.get("task_id") or task_id
        if route["backend"] == "k8s":
            return SandboxEnvironment("/workspace", timeout, task_id=eff_task_id)
        if self.provider_resolver:
            return self.provider_resolver("docker-gvisor").create_environment(
                cwd=cwd, timeout=timeout, task_id=eff_task_id, image=image, container_config=container_config
            )
        return DockerGVisorEnvironment(cwd, timeout, task_id=eff_task_id, exec_cfg=cfg.get("docker_gvisor") or {})


def register(ctx):
    ctx.register_terminal_environment_provider(RiskRoutedSandboxProvider())
    ctx.register_terminal_environment_provider(DockerGVisorProvider())
    ctx.register_terminal_environment_provider(SandboxProvider())
