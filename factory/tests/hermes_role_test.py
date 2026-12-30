#!/usr/bin/env python3
"""Host tests for aitown-hermes-role (nodes/bright/images/hermes/aitown-hermes-role.py), with Hermes faked.

Run: python3 -I factory/tests/hermes_role_test.py
"""

import importlib.util
import io
import json
import os
import signal
import subprocess
import sys
import tempfile
import time
import types
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
FAILURES = []


def check(condition, label):
    if condition:
        print(f"ok   {label}")
    else:
        print(f"FAIL {label}")
        FAILURES.append(label)


def load():
    spec = importlib.util.spec_from_file_location("aitown_hermes_role", ROOT / "nodes/bright/images/hermes/aitown-hermes-role.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    module.time = types.SimpleNamespace(monotonic=time.monotonic, sleep=lambda _seconds: None)  # no broker retries to wait for
    return module


def fake_hermes(*, gateway_state="ready", gateway_exits=None, stripped=("HERMES_YOLO_MODE", "TERMINAL_CWD")):
    """hermes_cli fakes recording what the launcher does; every discovery answers gateway_state,
    and gateway_exits makes the gateway die with that code before ever being ready."""
    calls = []
    hermes_cli = types.ModuleType("hermes_cli")
    runtime = types.ModuleType("hermes_cli.gateway_runtime")
    start = types.ModuleType("hermes_cli.gateway_runtime_start")
    hermes_cli.gateway_runtime = runtime
    hermes_cli.gateway_runtime_start = start
    sys.modules.update({"hermes_cli": hermes_cli, "hermes_cli.gateway_runtime": runtime,
                        "hermes_cli.gateway_runtime_start": start})
    start.DAEMON_STRIPPED_ENV = stripped
    runtime._ledger = calls

    def discover_gateway_endpoint(home, timeout=None):
        calls.append(("discover", str(home), timeout))
        return types.SimpleNamespace(state=gateway_state, reason_code=None)

    def spawn_unmanaged_gateway(home, *, deadline, idle_exit, sessions_only):
        calls.append(("spawn", str(home), idle_exit, sessions_only))
        return FakeGateway(gateway_exits)

    def startup_failure_report(home, offset, status, pid):
        return f"report(status={status}, offset={offset})"

    def stdio_log_size(home):
        return 7

    runtime.discover_gateway_endpoint = discover_gateway_endpoint
    start.spawn_unmanaged_gateway = spawn_unmanaged_gateway
    start.startup_failure_report = startup_failure_report
    start.stdio_log_size = stdio_log_size
    return calls


class FakeGateway:
    """Stands in for the gateway Popen: exits before ready when told to, else lives until terminated."""

    def __init__(self, exits):
        self.pid = 4242
        self.exits = exits
        self.returncode = None
        self.signals = []

    def poll(self):
        if self.exits is not None and self.returncode is None:
            self.returncode = self.exits
        return self.returncode

    def terminate(self):
        self.signals.append("TERM")
        self.returncode = 0

    def kill(self):
        self.signals.append("KILL")
        self.returncode = -9

    def wait(self, timeout=None):
        return self.returncode


def run_main(role, argv, environ, hermes, *, broker_result=True, client_exit=0, images=("config.yaml", "SOUL.md", "skills"), probe=None,
             popen=None):
    """Drive main() with everything external faked; returns (exit code, stderr, ledger, calls)."""
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp) / "root"
        profiles = Path(tmp) / "profiles"
        for name in images:
            (profiles / "engineer").mkdir(parents=True, exist_ok=True)
            if name == "skills":
                (profiles / "engineer" / name).mkdir()
            else:
                (profiles / "engineer" / name).write_text("x")
        (root / "profiles").mkdir(parents=True)
        calls = []
        role.PROFILES = profiles
        role.DEFAULT_ROOT = str(root)
        role.require_sandbox_plugin = probe or (lambda env: calls.append(("probe", env["HERMES_HOME"])))
        role.broker_delete = lambda socket_path, name: calls.append(("delete", name)) or broker_result
        role.subprocess.Popen = popen or (lambda *a, **k: calls.append(("client", a[0])) or types.SimpleNamespace(
            wait=lambda **kwargs: client_exit, poll=lambda: client_exit, terminate=lambda: None, kill=lambda: None))
        return run_main_in(role, argv, Path(tmp), environ, calls, client_exit)


def run_main_in(role, argv, tmp, environ, calls, client_exit):
    """The environment is exactly the caller's while main() runs, as in a fresh container."""
    ledger = sys.modules["hermes_cli.gateway_runtime"]._ledger
    with mock.patch.dict(os.environ, environ, clear=True), mock.patch.object(sys, "stderr", new_callable=io.StringIO) as err:
        code = role.main([*argv[:2], "--usage-file", str(tmp / "usage.json"), "-z", "do the thing"])
    return code, err.getvalue(), calls, ledger, tmp / "root"


def test_parse(role):
    good = ["engineer", "run_1", "--usage-file", "u.json", "-z", "hello"]
    check(role.parse(good) == ("engineer", "run_1", os.path.abspath("u.json"), "hello"), "parse accepts role, run id, --usage-file and -z")
    check(role.parse(["reviewer", "0123456789abcdefghijklmnopqr", "-z", "x", "--usage-file", "u"])[:2] == ("reviewer", "0123456789abcdefghijklmnopqr"), "parse accepts a 26-character run id and any flag order")
    bad = [
        ["lead", "r", "--usage-file", "u", "-z", "x"],
        ["engineer", "Run", "--usage-file", "u", "-z", "x"],
        ["engineer", "run/1", "--usage-file", "u", "-z", "x"],
        ["engineer", "run/../1", "--usage-file", "u", "-z", "x"],
        ["engineer", "-r", "--usage-file", "u", "-z", "x"],
        ["engineer", "r", "-z", "x"],
        ["engineer", "r", "--usage-file", "u", "-z", "  "],
        ["engineer", "r", "--usage-file", "u", "-z", "a\0b"],
        ["engineer", "r", "--usage-file", "u", "--provider", "zai", "-z", "x"],
        ["engineer", "r", "--usage-file", "u", "--usage-file", "v", "-z", "x"],
        ["engineer", "r", "--usage-file", "u", "-z", "x", "--yolo"],
        ["engineer", "r", "--usage-file", "u", "-c", "x"],
        ["engineer", "r", "--usage-file"],
        ["engineer", "r", "--usage-file", "u", "-z"],
    ]
    refusals = 0
    for argv in bad:
        try:
            role.parse(argv)
        except role.Refused:
            refusals += 1
    check(refusals == len(bad), f"parse refuses {len(bad)} other argument lists (other roles, flags, empty or NUL prompt)")
    check(all(role.parse([r, "r1", "--usage-file", "u", "-z", "x"])[0] == r for r in role.ROLES), "parse accepts exactly the three image roles")


def test_run_environment(role):
    env = role.run_environment({"PATH": "/bin", "GLM_API_KEY": "placeholder", "CLAUDE_CONFIG_DIR": "/state/claude",
                                "HERMES_BUNDLED_PLUGINS": "/elsewhere", "HERMES_PROFILE": "someone"},
                               Path("/state"), Path("/state/profiles/r1"), "engineer", "r1")
    check(env["HERMES_HOME"] == "/state/profiles/r1" and env["AITOWN_SANDBOX_ROLE"] == "engineer" and env["AITOWN_SANDBOX_TASK_ID"] == "r1",
          "run environment names the per-run home and the run identity")
    check(env["TERMINAL_ENV"] == "aitown-sandbox" and env["HERMES_ENABLE_PROJECT_PLUGINS"] == "0", "run environment selects the sandbox backend and no project plugins")
    check(env["GLM_API_KEY"] == "placeholder" and env["CLAUDE_CONFIG_DIR"] == "/state/claude", "run environment keeps the container's credentials and Claude login directory")
    check("HERMES_BUNDLED_PLUGINS" not in env and env["AITOWN_SANDBOX_BROKER_SOCKET"] == role.DEFAULT_BROKER_SOCKET, "run environment ignores a caller's plugin tree and defaults the broker socket")
    env = role.run_environment({"AITOWN_SANDBOX_BROKER_SOCKET": "/elsewhere/broker.sock"}, Path("/state"), Path("/state/profiles/r1"), "engineer", "r1")
    check(env["AITOWN_SANDBOX_BROKER_SOCKET"] == "/elsewhere/broker.sock" and env["CLAUDE_CONFIG_DIR"] == "/state/claude", "run environment honours the broker socket and defaults the Claude login directory")


def test_prepare_home(role):
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp) / "root"
        (root / "profiles").mkdir(parents=True)
        calls = fake_hermes(gateway_state="absent")
        images = Path(tmp) / "image"
        for name in ("config.yaml", "SOUL.md"):
            (images / "engineer").mkdir(parents=True, exist_ok=True)
            (images / "engineer" / name).write_text("x")
        (images / "engineer/skills").mkdir()
        (images / "architect-lead").mkdir()
        for name in ("config.yaml", "SOUL.md"):
            (images / "architect-lead" / name).write_text("x")
        (images / "architect-lead/skills").mkdir()
        role.PROFILES = images
        home = role.prepare_home(root, "engineer", "r1")
        check(home == root / "profiles/r1" and oct(home.stat().st_mode & 0o777) == "0o700", "prepare_home creates a private profile home under <root>/profiles/<run-id>")
        check((home / "config.yaml").is_symlink() and (home / "config.yaml").readlink() == images / "engineer/config.yaml"
              and (home / "skills").is_symlink() and (home / "SOUL.md").is_symlink(), "prepare_home links config, SOUL and skills to the image, never copies")
        check(sorted(p.name for p in home.iterdir()) == ["SOUL.md", "config.yaml", "skills"], "prepare_home adds nothing a run did not ask for (no sessions, plugins or credentials)")
        lead = role.prepare_home(root, "architect-lead", "r2")
        check((lead / "memory").is_symlink() and (lead / "memory").readlink() == root / "memory" and (root / "memory").is_dir(),
              "prepare_home gives the Lead the owner's shared memory and nothing else")
        # A stale home from a killed launch goes; a home a gateway still serves stays.
        calls.clear()
        home = role.prepare_home(root, "engineer", "r1")
        check(calls == [("discover", str(home), 2)] and (home / "config.yaml").is_symlink(), "prepare_home removes a stale home when no gateway serves it")
        fake_hermes(gateway_state="ready")
        try:
            role.prepare_home(root, "engineer", "r1")
            check(False, "prepare_home refuses a run id whose gateway still runs")
        except role.Refused:
            check(True, "prepare_home refuses a run id whose gateway still runs")
        fake_hermes(gateway_state="absent")
        (root / "profiles/r3").symlink_to(root / "memory")
        try:
            role.prepare_home(root, "engineer", "r3")
            check(False, "prepare_home refuses a symlinked home")
        except role.Refused:
            check(True, "prepare_home refuses a symlinked home")
        role.PROFILES = Path(tmp) / "missing"
        try:
            role.prepare_home(root, "engineer", "r4")
            check(False, "prepare_home refuses when the image profile is incomplete")
        except role.Refused:
            check(True, "prepare_home refuses when the image profile is incomplete")


def test_require_sandbox_plugin(role):
    def probe(stdout, returncode=0, error=None):
        record = {}

        def run(*a, **k):
            record.update(argv=a[0], env=k["env"])
            if error is not None:
                raise error
            return types.SimpleNamespace(stdout=stdout, stderr="traceback", returncode=returncode)

        role.subprocess.run = run
        try:
            role.require_sandbox_plugin({"HERMES_HOME": "/h"})
            return "accepted", record
        except role.Refused as exc:
            return str(exc), record

    verdict, record = probe(json.dumps(role.PROBE_EXPECTED) + "\n")
    check(verdict == "accepted" and record["argv"][1] == "-c" and "aitown-sandbox" in record["argv"][2] and record["env"] == {"HERMES_HOME": "/h"},
          "the plugin check runs the probe in the run environment")
    for report in ({"provider": False, "backend": "aitown-sandbox", "guard": True},
                   {"provider": True, "backend": "local", "guard": True},
                   {"provider": True, "backend": "aitown-sandbox", "guard": False}):
        verdict, _ = probe(json.dumps(report) + "\n")
        check("not loaded" in verdict, f"the plugin check refuses {report}")
    verdict, _ = probe("", returncode=1)
    check("not loaded" in verdict and "traceback" in verdict, "the plugin check refuses a probe that crashed and shows why")
    verdict, _ = probe("not json")
    check("not loaded" in verdict, "the plugin check refuses a probe that answered something else")
    verdict, _ = probe("", error=OSError("exec format error"))
    check("cannot verify" in verdict, "the plugin check refuses when the probe cannot run")


def test_main_refusals(role):
    hermes = fake_hermes()
    code, err, calls, *_ = run_main(role, ["lead", "r1"], {}, hermes)
    check(code == role.REFUSED and "usage" in err, "main refuses a role or run id outside the contract")
    calls.clear()
    code, err, calls, *_ = run_main(role, ["engineer", "r1"], {}, hermes, images=("config.yaml",))
    check(code == role.REFUSED and not any(c[0] in {"spawn", "client"} for c in calls), "main refuses before starting anything when the image profile is incomplete")

    # The sandbox plugin missing: nothing is started.
    calls.clear()
    def refuse(env):
        raise role.Refused("the aitown-sandbox plugin is not loaded in this Hermes home; refusing to run")
    code, err, calls, hermes, root = run_main(role, ["engineer", "r1"], {}, hermes, probe=refuse)
    check(code == role.REFUSED and "not loaded" in err and not any(c[0] in {"spawn", "client"} for c in calls), "main refuses to run without the sandbox plugin")
    check(("delete", "aitown-sbx-r1") in calls and not (root / "profiles/r1").exists(), "main still asks the broker to drop the run's sandbox and removes the home")

    # The gateway dies at startup: no client runs.
    hermes = fake_hermes(gateway_exits=1)
    calls.clear()
    code, err, calls, hermes, root = run_main(role, ["engineer", "r1"], {}, hermes)
    check(code == role.REFUSED and "failed to start: report(status=1, offset=7)" in err and not any(c[0] == "client" for c in calls), "main refuses when the gateway dies at startup and reports why")
    hermes = fake_hermes(gateway_state="starting")
    calls.clear()
    original_seconds = role.GATEWAY_START_SECONDS
    role.GATEWAY_START_SECONDS = 0
    try:
        code, err, calls, hermes, root = run_main(role, ["engineer", "r1"], {}, hermes)
    finally:
        role.GATEWAY_START_SECONDS = original_seconds
    check(code == role.REFUSED and "gateway starting" in err and not any(c[0] == "client" for c in calls), "main refuses when the gateway never becomes ready")
    check(not (root / "profiles/r1").exists(), "main removes the run home after a refusal")


def test_main_success(role):
    hermes = fake_hermes()
    code, err, calls, ledger, root = run_main(role, ["engineer", "r1"], {"HERMES_YOLO_MODE": "1", "TERMINAL_CWD": "/elsewhere"}, hermes)
    spawned = [c for c in ledger if c[0] == "spawn"]
    client = [c for c in calls if c[0] == "client"]
    check(code == 0 and err == "", "main exits 0 when the one-shot succeeds and prints nothing on stderr")
    check(len(spawned) == 1 and spawned[0][2:] == (True, True) and spawned[0][1] == str(root / "profiles/r1"),
          "main starts one sessions-only idle-exit gateway for the run home")
    check(len(client) == 1 and client[0][1][:2] == [role.HERMES, "--usage-file"] and client[0][1][-2:] == ["-z", "do the thing"],
          "main runs exactly hermes --usage-file <ledger> -z <prompt>")
    check(("delete", "aitown-sbx-r1") in calls and not (root / "profiles/r1").exists(), "main removes the sandbox by name and the home afterwards")
    probe_env = [c for c in calls if c[0] == "probe"][0][1]
    check(probe_env == str(root / "profiles/r1"), "the plugin check sees the run home, not the caller's")
    # A client failure is Hermes' exit code, not the launcher's.
    code, err, calls, *_ = run_main(role, ["engineer", "r2"], {}, hermes, client_exit=2)
    check(code == 2 and not (root / "profiles/r2").exists(), "main passes Hermes' exit code through and still cleans up")
    # A sandbox the broker will not confirm gone fails the launch.
    code, err, calls, *_ = run_main(role, ["engineer", "r3"], {}, hermes, broker_result=False)
    check(code == role.REFUSED and "could not be confirmed removed" in err, "main fails when the broker cannot confirm the sandbox is gone")


def test_run_lock_and_sweep(role):
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp) / "root"
        profiles = root / "profiles"
        profiles.mkdir(parents=True)
        for name in ("abandoned", "launching", "served", "planted", "not-a-run.id"):
            (profiles / name).mkdir()
        (profiles / "abandoned" / "sessions").mkdir()
        (profiles / "linked").symlink_to(profiles / "abandoned")
        (profiles / "planted.launcher.lock").symlink_to(profiles / "abandoned" / "sessions")
        fake_hermes()
        runtime = sys.modules["hermes_cli.gateway_runtime"]
        asked = []

        def discover(home, timeout=None):
            asked.append(Path(home).name)
            return types.SimpleNamespace(state="ready" if Path(home).name == "served" else "absent", reason_code=None)

        runtime.discover_gateway_endpoint = discover
        held = role.acquire_run_lock(root, "launching")
        try:
            role.acquire_run_lock(root, "launching")
            check(False, "a second launcher for the same run id refuses")
        except role.Refused:
            check(True, "a second launcher for the same run id refuses")
        removed = role.sweep_abandoned_homes(root)
        check(removed == ["abandoned"], "the sweep removes only the abandoned home")
        check(not (profiles / "abandoned").exists() and (profiles / "launching").is_dir() and (profiles / "served").is_dir(),
              "the sweep keeps a home a launcher holds and a home a gateway serves")
        check((profiles / "not-a-run.id").is_dir() and (profiles / "linked").is_symlink() and (profiles / "planted").is_dir(),
              "the sweep leaves foreign names, symlinked homes and homes whose lock is a symlink alone")
        check(not (profiles / "abandoned.launcher.lock").exists() and not (profiles / "served.launcher.lock").exists(),
              "the sweep leaves no lock file behind")
        check(sorted(asked) == ["abandoned", "served"], "the sweep never asks about a home a live launcher holds")
        role.release_run_lock(root, "launching", held)
        check(not (profiles / "launching.launcher.lock").exists(), "releasing the run lock removes its file")
        check(role.sweep_abandoned_homes(root) == ["launching"], "the sweep removes a home whose launcher is gone")
        check(role.sweep_abandoned_homes(Path(tmp) / "missing") == [], "the sweep tolerates a root without profiles")

        (profiles / "gone").mkdir()
        with mock.patch.dict(os.environ, {"HERMES_HOME": str(root)}, clear=True), \
                mock.patch.object(sys, "stderr", new_callable=io.StringIO) as err:
            code = role.main(["--sweep-abandoned"])
        check(code == 0 and "removed abandoned run home gone" in err.getvalue() and not (profiles / "gone").exists(),
              "the entry point's sweep mode exits 0 and reports what it removed")
        try:
            role.acquire_run_lock(root, "planted")
            check(False, "the launcher refuses a run id whose lock file is a symlink")
        except OSError:
            check(True, "the launcher refuses a run id whose lock file is a symlink")


def test_sigterm(role):
    hermes = fake_hermes()
    gateways = []
    real_spawn = sys.modules["hermes_cli.gateway_runtime_start"].spawn_unmanaged_gateway
    def spawn(*a, **k):
        gateway = real_spawn(*a, **k)
        gateways.append(gateway)
        return gateway
    sys.modules["hermes_cli.gateway_runtime_start"].spawn_unmanaged_gateway = spawn

    def popen(*a, **k):  # the dispatcher stops the launcher while the client runs
        os.kill(os.getpid(), signal.SIGTERM)
        raise AssertionError("the client kept running after SIGTERM")
    code = None
    try:
        run_main(role, ["engineer", "r1"], {}, hermes, popen=popen)
    except SystemExit as exc:
        code = exc.code
    finally:
        sys.modules["hermes_cli.gateway_runtime_start"].spawn_unmanaged_gateway = real_spawn
    check(code == 143 and [g.signals for g in gateways] == [["TERM"]], "SIGTERM stops the gateway and exits 143")


def main():
    role = load()
    test_parse(role)
    test_run_environment(role)
    test_prepare_home(role)
    test_require_sandbox_plugin(role)
    test_main_refusals(role)
    test_main_success(role)
    test_run_lock_and_sweep(role)
    test_sigterm(role)
    if FAILURES:
        print(f"\n{len(FAILURES)} check(s) failed", file=sys.stderr)
        return 1
    print("\naitown-hermes-role tests passed")
    return 0


if __name__ == "__main__":
    sys.exit(main())
