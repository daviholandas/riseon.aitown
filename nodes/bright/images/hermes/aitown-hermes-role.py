#!/opt/venv/bin/python3
"""Run one factory one-shot in a fresh, image-owned Hermes profile: the only way to start a factory agent.

    aitown-hermes-role <role> <run-id> --usage-file <path> -z <prompt>

<role> is one of the profiles baked into the image (factory/profiles/). Every run gets its own
HERMES_HOME, <root>/profiles/<run-id>, holding read-only links to that profile and nothing else, so
no run inherits another run's sessions, logs or cache. The run's sessions-only gateway is started and
stopped here with the container's environment (the credential placeholders, the owner's logins). The
sandbox plugin must be loaded in that home before anything runs; otherwise the launcher refuses.

stdout is the agent's final answer. Hermes writes the token ledger to --usage-file, which stays after
the run; the profile home and the sandbox do not.

    aitown-hermes-role --sweep-abandoned

removes the run homes a killed launch left behind (no launcher, no gateway); the container's entry
point runs it once at start.

Exit codes: 0 the turn completed; 1, 2, 3 and 130 come from Hermes (failed turn, refused launch,
input required, interrupted); 4 the launcher refused or its infrastructure failed (bad arguments,
sandbox plugin not loaded, gateway failed, sandbox left behind).
"""

import fcntl
import http.client
import json
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import time
from pathlib import Path

HERMES = "/opt/venv/bin/hermes"
PROFILES = Path("/opt/aitown/factory/profiles")
DEFAULT_ROOT = "/var/lib/aitown/hermes-home"
DEFAULT_BROKER_SOCKET = "/run/sandbox-broker/broker.sock"
ROLES = ("architect-lead", "engineer", "reviewer")
RUN_ID = re.compile(r"[a-z0-9][a-z0-9_-]{0,63}")
LOCK_SUFFIX = ".launcher.lock"
SANDBOX = "aitown-sandbox"
REFUSED = 4
GATEWAY_START_SECONDS = 120
GATEWAY_STOP_SECONDS = 30
USAGE = "usage: aitown-hermes-role <role> <run-id> --usage-file <path> -z <prompt>"

# What a fresh Hermes process in the run home must report before anything is started: the sandbox
# backend registered, the home's terminal backend resolving to it, and the plugin's tool guard active.
PROBE = f"""
import json
from hermes_cli.plugins import _dispatch_pre_tool_call_hooks, discover_plugins
discover_plugins()
from agent.terminal_env_registry import get_provider
from terminal_backends.workspace_paths import _terminal_env_type_for_task
block, _ = _dispatch_pre_tool_call_hooks("web_search", {{"query": "probe"}}, task_id="probe")
print(json.dumps({{"provider": get_provider({SANDBOX!r}) is not None,
                   "backend": _terminal_env_type_for_task("probe"), "guard": bool(block)}}))
"""
PROBE_EXPECTED = {"provider": True, "backend": SANDBOX, "guard": True}


class Refused(Exception):
    """The launcher will not run, or what it started has been stopped again."""


def parse(argv):
    """(role, run_id, usage_file, prompt) from the exact argument list the launcher accepts."""
    if len(argv) < 4 or argv[0] not in ROLES or not RUN_ID.fullmatch(argv[1]):
        raise Refused(USAGE)
    role, run_id, rest = argv[0], argv[1], argv[2:]
    usage = None
    while "--usage-file" in rest:
        index = rest.index("--usage-file")
        if usage is not None or index + 1 >= len(rest):
            raise Refused("--usage-file takes exactly one path")
        usage, rest = rest[index + 1], rest[:index] + rest[index + 2:]
    if usage is None or len(rest) != 2 or rest[0] != "-z" or not rest[1].strip() or "\0" in rest[1]:
        raise Refused(USAGE)
    return role, run_id, os.path.abspath(usage), rest[1]


def run_environment(environ, root, home, role, run_id):
    """The environment of every Hermes process of this run: the container's, minus the per-launch
    flags a stray export must not carry, plus the run's identity. Hermes reads its home from the
    process environment, so the launcher installs this as its own before importing Hermes."""
    env = dict(environ)
    env.update(HERMES_HOME=str(home), AITOWN_SANDBOX_ROLE=role, AITOWN_SANDBOX_TASK_ID=run_id,
               TERMINAL_ENV=SANDBOX, HERMES_ENABLE_PROJECT_PLUGINS="0",
               AITOWN_SANDBOX_BROKER_SOCKET=environ.get("AITOWN_SANDBOX_BROKER_SOCKET") or DEFAULT_BROKER_SOCKET)
    if environ.get("AITOWN_AGENTS_ENABLED") == "1":
        for key in ("CLAUDE_CONFIG_DIR", "CLAUDE_SUBSCRIPTION_DIRECTSDK_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"):
            env.pop(key, None)
    else:
        env.setdefault("CLAUDE_CONFIG_DIR", str(root / "claude"))
    env.pop("HERMES_BUNDLED_PLUGINS", None)  # the image's own plugin tree; never a caller's path
    return env


def _run_lock_path(root, run_id):
    return root / "profiles" / f"{run_id}{LOCK_SUFFIX}"


def _open_lock(path):
    """Open a run lock for writing, refusing a symlink planted in its place."""
    return os.fdopen(os.open(path, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600), "r+")


def acquire_run_lock(root, run_id):
    """Hold this run id for the launcher's whole life: a second launcher for it refuses, and the sweep
    can tell a live run from a home a killed launch left. The kernel drops it when the launcher dies;
    children never inherit it."""
    path = _run_lock_path(root, run_id)
    path.parent.mkdir(mode=0o700, exist_ok=True)
    handle = _open_lock(path)
    try:
        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError as exc:
        handle.close()
        raise Refused(f"run {run_id} is already launching") from exc
    return handle


def release_run_lock(root, run_id, handle):
    handle.close()
    try:
        os.unlink(_run_lock_path(root, run_id))
    except OSError:
        pass


def sweep_abandoned_homes(root):
    """Remove run homes that no launcher and no gateway owns: what a launch killed by SIGKILL or a host
    crash leaves behind. Never touches a home a live launcher holds the lock of, or a gateway serves."""
    from hermes_cli.gateway_runtime import discover_gateway_endpoint

    profiles = root / "profiles"
    removed = []
    if not profiles.is_dir():
        return removed
    for home in sorted(profiles.iterdir()):
        if home.is_symlink() or not home.is_dir() or not RUN_ID.fullmatch(home.name):
            continue
        try:
            handle = _open_lock(_run_lock_path(root, home.name))
        except OSError:
            continue
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            handle.close()  # a launcher is running this home right now
            continue
        try:
            try:
                if discover_gateway_endpoint(home, timeout=2).state != "absent":
                    continue  # a gateway still serves it
            except (OSError, RuntimeError, ValueError):
                continue  # not provably abandoned
            shutil.rmtree(home, ignore_errors=True)
            removed.append(home.name)
        finally:
            release_run_lock(root, home.name, handle)
    return removed


def sweep_abandoned(root):
    try:
        removed = sweep_abandoned_homes(root)
    except (OSError, RuntimeError, ImportError) as exc:
        # Housekeeping: a root that cannot be swept must not keep the container from starting.
        print(f"aitown-hermes-role: cannot sweep abandoned run homes: {exc}", file=sys.stderr)
        return 0
    for name in removed:
        print(f"aitown-hermes-role: removed abandoned run home {name}", file=sys.stderr)
    return 0


def _load_model_control():
    import importlib.util
    for candidate in (Path(__file__).resolve().parent / "model_control.py",
                      Path("/usr/local/lib/aitown/model_control.py")):
        if candidate.is_file():
            spec = importlib.util.spec_from_file_location("model_control", candidate)
            mod = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(mod)
            return mod
    raise Refused("model_control helper is missing")


def extract_models_file(argv):
    """Strip an optional --models-file <path> argument from argv without altering parse()'s contract."""
    if "--models-file" not in argv:
        return argv, None
    index = argv.index("--models-file")
    if index + 1 >= len(argv) or "--models-file" in argv[index + 2:]:
        raise Refused("--models-file takes exactly one path")
    return argv[:index] + argv[index + 2:], argv[index + 1]


def prepare_home(root, role, run_id, models=None):
    """A fresh profile home for this run: read-only links to the image's profile, plus the Lead's memory."""
    home = root / "profiles" / run_id
    if home.is_symlink():
        raise Refused(f"{home} is a symlink")
    if home.exists():
        from hermes_cli.gateway_runtime import discover_gateway_endpoint
        if discover_gateway_endpoint(home, timeout=2).state != "absent":
            raise Refused(f"run {run_id} still has a Hermes gateway")
        shutil.rmtree(home)  # a launch killed before it could clean up
    (root / "profiles").mkdir(mode=0o700, exist_ok=True)
    home.mkdir(mode=0o700)
    for name in ("config.yaml", "SOUL.md", "skills"):
        if not (PROFILES / role / name).exists():
            raise Refused(f"the image profile {role} has no {name}")
        if name == "config.yaml" and models is not None:
            mc = _load_model_control()
            try:
                mc.write_run_config(PROFILES / role / name, home / name, role, models)
            except ValueError as exc:
                raise Refused(f"invalid model selection: {exc}") from exc
        else:
            (home / name).symlink_to(PROFILES / role / name)
    if role == "architect-lead":
        (root / "memory").mkdir(mode=0o700, exist_ok=True)
        (home / "memory").symlink_to(root / "memory")
    return home


def require_sandbox_plugin(env):
    """Refuse unless a fresh Hermes process in the run home loads the sandbox plugin and its guard."""
    try:
        result = subprocess.run([sys.executable, "-c", PROBE], env=env, cwd="/",
                                capture_output=True, text=True, timeout=180)
    except (OSError, subprocess.SubprocessError) as exc:
        raise Refused(f"cannot verify the {SANDBOX} plugin: {exc}") from exc
    try:
        report = json.loads(result.stdout.strip().splitlines()[-1]) if result.returncode == 0 else None
    except (ValueError, IndexError):
        report = None
    if report != PROBE_EXPECTED:
        raise Refused(f"the {SANDBOX} plugin is not loaded in this Hermes home; refusing to run: "
                      f"{result.stderr.strip()[-600:] or report}")


def wait_for_gateway(home, gateway, offset):
    from hermes_cli.gateway_runtime import discover_gateway_endpoint
    from hermes_cli.gateway_runtime_start import startup_failure_report

    deadline = time.monotonic() + GATEWAY_START_SECONDS
    while True:
        if gateway.poll() is not None:
            raise Refused("Hermes gateway failed to start: "
                          + startup_failure_report(home, offset, gateway.returncode, gateway.pid))
        discovery = discover_gateway_endpoint(home, timeout=1)
        if discovery.state == "ready":
            return
        if time.monotonic() > deadline:
            raise Refused(f"Hermes gateway {discovery.state}: {discovery.reason_code or 'not ready'}")
        time.sleep(0.25)


def stop(process, seconds):
    if process.poll() is None:
        process.terminate()
    try:
        process.wait(timeout=seconds)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait()


def run_turn(home, env, usage, prompt):
    """Start the run's sessions-only gateway, run the one-shot client against it, stop the gateway."""
    from hermes_cli.gateway_runtime_start import spawn_unmanaged_gateway, stdio_log_size

    offset = stdio_log_size(home)
    gateway = spawn_unmanaged_gateway(home, deadline=time.monotonic() + GATEWAY_START_SECONDS,
                                      idle_exit=True, sessions_only=True)
    client = None
    try:
        wait_for_gateway(home, gateway, offset)
        client = subprocess.Popen([HERMES, "--usage-file", usage, "-z", prompt], env=env, cwd="/")
        return client.wait()
    finally:
        if client is not None:
            stop(client, 10)
        stop(gateway, GATEWAY_STOP_SECONDS)


def broker_delete(socket_path, name):
    """DELETE /v1/sandboxes/<name> on the broker; True when the sandbox is gone (200 or 404)."""
    connection = http.client.HTTPConnection("localhost", timeout=10)

    def connect():
        connection.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        connection.sock.settimeout(10)
        connection.sock.connect(socket_path)

    connection.connect = connect
    try:
        connection.request("DELETE", f"/v1/sandboxes/{name}")
        return connection.getresponse().status in (200, 404)
    except (OSError, http.client.HTTPException):
        return False
    finally:
        connection.close()


def remove_sandbox(socket_path, run_id):
    name = "aitown-sbx-" + run_id
    for attempt in range(6):
        if broker_delete(socket_path, name):
            return
        time.sleep(2 * (attempt + 1))
    raise Refused(f"sandbox {name} could not be confirmed removed from the broker")


def report_failure(home):
    for name in ("errors.log", "gateway-stdio.log"):
        path = home / "logs" / name
        if path.is_file():
            lines = path.read_text(encoding="utf-8", errors="replace").splitlines()[-25:]
            print(f"aitown-hermes-role: {name} (last lines):\n" + "\n".join(lines), file=sys.stderr)


def _load_run_trace():
    for candidate in (Path(__file__).resolve().parent, Path("/usr/local/lib/aitown")):
        if (candidate / "run_trace.py").is_file():
            text = str(candidate)
            if text not in sys.path:
                sys.path.insert(0, text)
            break
    import run_trace
    return run_trace


def save_final_trace(home, trace_dir, run_id):
    """Snapshot state.db and logs before the run home is deleted. Never raises or alters exit code."""
    try:
        run_trace = _load_run_trace()
        run_trace.snapshot_home_to_file(home, trace_dir, run_id)
    except Exception:
        pass


def main(argv):
    if argv == ["--sweep-abandoned"]:
        return sweep_abandoned(Path(os.environ.get("HERMES_HOME") or DEFAULT_ROOT))
    try:
        argv, models_path = extract_models_file(argv)
        role, run_id, usage, prompt = parse(argv)
        models = None
        if models_path is not None:
            mc = _load_model_control()
            models = mc.read_models_file(Path(models_path), role)
        if os.environ.get("AITOWN_AGENTS_ENABLED") == "1" and models is None:
            raise Refused("agent runtime requires an explicit model")
    except (Refused, OSError, ValueError) as exc:
        print(f"aitown-hermes-role: {exc}", file=sys.stderr)
        return REFUSED
    signal.signal(signal.SIGTERM, lambda signum, _frame: sys.exit(128 + signum))
    root = Path(os.environ.get("HERMES_HOME") or DEFAULT_ROOT)
    trace_dir = Path(os.environ.get("AITOWN_RUNNER_STATE") or str(root / "dispatcher-runs"))
    home = root / "profiles" / run_id
    try:
        lock = acquire_run_lock(root, run_id)
    except (Refused, OSError) as exc:
        print(f"aitown-hermes-role: {exc}", file=sys.stderr)
        return REFUSED
    env = run_environment(os.environ, root, home, role, run_id)
    env.pop("AITOWN_RUNNER_STATE", None)
    os.environ.clear()
    os.environ.update(env)
    from hermes_cli.gateway_runtime_start import DAEMON_STRIPPED_ENV
    for key in DAEMON_STRIPPED_ENV:
        os.environ.pop(key, None)
    env = dict(os.environ)
    code = REFUSED
    try:
        try:
            prepare_home(root, role, run_id, models=models)
            require_sandbox_plugin(env)
            code = run_turn(home, env, usage, prompt)
        finally:
            if home.is_dir() and not home.is_symlink():
                remove_sandbox(env["AITOWN_SANDBOX_BROKER_SOCKET"], run_id)
    except (Refused, OSError, RuntimeError, subprocess.SubprocessError) as exc:
        print(f"aitown-hermes-role: {exc}", file=sys.stderr)
        code = REFUSED
    finally:
        if home.is_dir():
            save_final_trace(home, trace_dir, run_id)
        if code != 0 and home.is_dir():
            report_failure(home)
        shutil.rmtree(home, ignore_errors=True)
        release_run_lock(root, run_id, lock)
    return code


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
