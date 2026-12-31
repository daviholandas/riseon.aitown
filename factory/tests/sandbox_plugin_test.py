#!/usr/bin/env python3
"""Host tests for the sandbox plugin (factory/sandbox/__init__.py) against a fake broker, with Hermes faked.

Run: python3 -I factory/tests/sandbox_plugin_test.py
"""

import http.client
import importlib.util
import json
import os
import socket
import socketserver
import sys
import tempfile
import time
import types
from http.server import BaseHTTPRequestHandler
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
FAILURES = []
SANDBOX_LOG = "logs/aitown-sandbox.log"


def check(condition, label):
    if condition:
        print(f"ok   {label}")
    else:
        print(f"FAIL {label}")
        FAILURES.append(label)


class FakeBrokerHandler(BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def reply(self, status, data):
        body = json.dumps(data).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_DELETE(self):
        self.server.calls.append(("DELETE", self.path, None))
        self.reply(200, {"removed": True})

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        payload = json.loads(self.rfile.read(length) or b"{}") if length else {}
        self.server.calls.append(("POST", self.path, payload))
        if self.path == "/v1/sandboxes":
            if self.server.create_status != 201:
                self.reply(self.server.create_status, {"error": "docker unavailable"})
                return
            self.server.sequence += 1
            number = self.server.sequence
            ttl = payload.get("ttl_seconds", self.server.ttl)
            self.reply(201, {"id": f"{number:064x}", "runtime": "runsc", "memory_mb": self.server.memory_mb,
                             "expires_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + ttl), )})
            return
        if self.path.endswith("/exec"):
            self.server.execs += 1
            answer = self.server.answers.pop(0) if self.server.answers else ("ok", 0)
            if answer[0] == "ok":
                self.reply(200, {"exit_code": answer[1], "stdout": "done\n", "stderr": ""})
            elif answer[0] == "gone":
                self.reply(410, {"error": "sandbox ran out of memory", "code": answer[1], "memory_mb": self.server.memory_mb})
            else:
                self.reply(answer[1], {"error": "boom"})
            return
        self.reply(404, {})


class FakeBroker(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, path):
        self.calls = []
        self.answers = []  # one per exec: ("ok", exit) | ("gone", code) | ("refused", status)
        self.sequence = 0
        self.execs = 0
        self.ttl = 3900
        self.memory_mb = 4096
        self.create_status = 201
        super().__init__(path, FakeBrokerHandler)

    def creates(self):
        return [payload for method, path, payload in self.calls if method == "POST" and path == "/v1/sandboxes"]

    def deletes(self):
        return [path for method, path, _ in self.calls if method == "DELETE"]


class Client(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__("plugin", timeout=10)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.path)


def load():
    """The plugin with Hermes' two base modules faked: only BaseEnvironment's constructor is exercised."""
    agent = types.ModuleType("agent")
    providers = types.ModuleType("agent.terminal_env_provider")
    backends = types.ModuleType("terminal_backends")
    environment = types.ModuleType("terminal_backends.environment")

    class TerminalEnvironmentProvider:
        pass

    class BaseEnvironment:
        def __init__(self, cwd, timeout, persist_env):
            self.cwd, self.timeout = cwd, timeout

    providers.TerminalEnvironmentProvider = TerminalEnvironmentProvider
    environment.BaseEnvironment = BaseEnvironment
    sys.modules.update({"agent": agent, "agent.terminal_env_provider": providers,
                        "terminal_backends": backends, "terminal_backends.environment": environment})
    spec = importlib.util.spec_from_file_location("aitown_sandbox_plugin", ROOT / "factory/sandbox/__init__.py",
                                                  submodule_search_locations=[str(ROOT / "factory/sandbox")])
    module = importlib.util.module_from_spec(spec)
    # Registered as a package before it runs: the plugin imports its sibling modules relatively, as in Hermes.
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


class Fixture:
    def __init__(self, module, home=None):
        self.tmp = tempfile.TemporaryDirectory()
        root = Path(self.tmp.name)
        self.broker = FakeBroker(str(root / "broker.sock"))
        import threading
        threading.Thread(target=self.broker.serve_forever, daemon=True).start()
        self.home = root / "home" if home is None else home
        self.home.mkdir(parents=True, exist_ok=True)
        os.environ["HERMES_HOME"] = str(self.home)
        self.module = module
        self.events_file = self.home / SANDBOX_LOG
        self.environments = []

    def environment(self, role="engineer", task="run1"):
        env = self.module.SandboxEnvironment(60, role=role, task=task, socket_path=str(self.tmp.name + "/broker.sock"))
        self.environments.append(env)
        return env

    def events(self):
        if not self.events_file.exists():
            return []
        return [json.loads(line) for line in self.events_file.read_text().splitlines()]

    def close(self):
        for env in self.environments:
            env.cleanup()
        self.broker.shutdown()
        self.broker.server_close()
        os.environ.pop("HERMES_HOME", None)
        self.tmp.cleanup()


def expect_error(env, *fragments):
    try:
        env.execute("make test")
    except RuntimeError as exc:
        text = str(exc)
        return all(fragment in text for fragment in fragments), text
    return False, "no error"


def test_gone_answer(module):
    fixture = Fixture(module)
    env = fixture.environment()
    check(isinstance(env, module.SandboxEnvironment), "the plugin creates a sandbox through the broker")
    fixture.broker.answers = [("refused", 410)]
    # A 410 without the stable code is not an end the plugin can act on.
    ok, text = expect_error(env, "HTTP 410")
    check(ok, f"a 410 without a code stays a plain refusal: {text}")
    fixture.broker.answers = [("ok", 0)]
    check(env.execute("true")["returncode"] == 0, "an ordinary command still runs")
    fixture.close()


def test_memory_restart(module):
    fixture = Fixture(module)
    env = fixture.environment()
    first = env.route
    # The sandbox is killed under the first command, twice.
    fixture.broker.answers = [("gone", "out_of_memory"), ("ok", 0), ("gone", "out_of_memory"), ("ok", 0)]
    before = time.time()
    result = env.execute("make test")
    output = result["output"]
    check(result["returncode"] != 0 and "4096 MB" in output and "NOT rerun" in output and "less parallelism" in output
          and "restart 1 of 2" in output and "files are intact" in output and "/tmp" in output and "background process" in output,
          f"the tool message names the cause, the limit, what was lost and what to do: {output!r}")
    second = env.route
    check(first != second, "the sandbox was recreated with a new ID")
    check(fixture.broker.execs == 1, "the failed command was not rerun by the plugin")
    creates = fixture.broker.creates()
    check(len(creates) == 2 and creates[0]["task_id"] == creates[1]["task_id"] == "run1", "the replacement is the same task")
    check(creates[1].get("workspace_read_only") is False, "the replacement keeps the workspace mode")
    check("ttl_seconds" not in creates[0] and 0 < creates[1]["ttl_seconds"] <= 3900, "the replacement keeps the original deadline")
    check(env.expires_at is not None and env.expires_at <= before + 3900 + 1, "the deadline is the one of the first sandbox")
    check(env.execute("ls")["returncode"] == 0 and fixture.broker.calls[-1][1] == second + "/exec", "commands after the restart go to the replacement")
    events = fixture.events()
    check(len(events) == 1 and events[0]["event"] == "out_of_memory" and events[0]["terminal"] is False
          and events[0]["restart"] == 1 and events[0]["max_restarts"] == 2 and events[0]["memory_mb"] == 4096,
          f"the restart is recorded for the run history: {events}")
    # Second kill: restart 2 of 2.
    result = env.execute("make test")
    check("restart 2 of 2" in result["output"] and len(fixture.broker.creates()) == 3, "the second kill gets the last restart")
    check(fixture.broker.creates()[2]["ttl_seconds"] <= creates[1]["ttl_seconds"], "each restart keeps shrinking the remaining time")
    current = env.route
    env.cleanup()
    check(fixture.broker.deletes() == [current], "cleanup removes the current sandbox")
    fixture.close()


def test_read_only_restart(module):
    fixture = Fixture(module)
    env = fixture.environment(role="reviewer")
    fixture.broker.answers = [("gone", "out_of_memory"), ("ok", 0)]
    env.execute("true")
    creates = fixture.broker.creates()
    check(len(creates) == 2 and all(c["workspace_read_only"] is True for c in creates), "a read-only run is recreated read-only")
    fixture.close()


def test_terminal_after_last_restart(module):
    fixture = Fixture(module)
    env = fixture.environment()
    fixture.broker.answers = [("gone", "out_of_memory"), ("gone", "out_of_memory"), ("gone", "out_of_memory")]
    env.execute("make test")
    env.execute("make test")
    ok, text = expect_error(env, "ran out of memory 3 times", "4096 MB", "even after 2 restarts", "Stop here", "do not run more commands")
    check(ok, f"the third kill is a terminal error that tells the agent to stop: {text}")
    check(env.route is None and len(fixture.broker.creates()) == 3, "no fourth sandbox is created")
    calls = len(fixture.broker.calls)
    ok, text = expect_error(env, "Stop here")
    check(ok and len(fixture.broker.calls) == calls, f"every later command fails at once with the same message, without the broker: {text}")
    events = fixture.events()
    check(len(events) == 3 and events[-1]["terminal"] is True and events[-1]["event"] == "out_of_memory"
          and events[-1]["memory_restarts"] == 2 and "Stop here" in events[-1]["message"],
          f"the terminal event is recorded for the run history: {events[-1:]}")
    env.cleanup()
    check(fixture.broker.deletes() == [], "nothing is left to remove after the terminal error")
    fixture.close()


def test_other_ends_are_terminal(module):
    for code, fragment in (("expired", "expired"), ("removed", "no longer exists"), ("unknown", "no longer exists")):
        fixture = Fixture(module)
        env = fixture.environment()
        fixture.broker.answers = [("gone", code)]
        ok, text = expect_error(env, fragment, "Stop here")
        check(ok and env.route is None and len(fixture.broker.creates()) == 1, f"{code}: terminal without a restart ({text[:60]})")
        check(fixture.events()[-1]["event"] == code and fixture.events()[-1]["terminal"] is True, f"{code}: recorded as itself")
        fixture.close()


def test_restart_edge_cases(module):
    # The run's time ran out while the sandbox was dead: no replacement, the run ends.
    fixture = Fixture(module)
    env = fixture.environment()
    env.expires_at = time.time() - 1
    fixture.broker.answers = [("gone", "out_of_memory")]
    ok, text = expect_error(env, "expired", "Stop here")
    check(ok and len(fixture.broker.creates()) == 1 and fixture.events()[-1]["terminal"] is True, f"no restart past the deadline: {text}")
    fixture.close()
    # The broker cannot create the replacement: the run ends with a clear error, recorded as memory.
    fixture = Fixture(module)
    env = fixture.environment()
    fixture.broker.answers = [("gone", "out_of_memory")]
    fixture.broker.create_status = 502
    ok, text = expect_error(env, "could not be recreated", "HTTP 502", "Stop here")
    check(ok and fixture.events()[-1]["event"] == "out_of_memory" and fixture.events()[-1]["terminal"] is True,
          f"a failed recreation ends the run with the cause: {text}")
    fixture.close()
    # Without a run home there is no event log, and nothing breaks.
    fixture = Fixture(module)
    os.environ.pop("HERMES_HOME", None)
    env = fixture.environment()
    fixture.broker.answers = [("gone", "out_of_memory"), ("ok", 0)]
    restarted = env.execute("true")
    check("restart 1 of 2" in restarted["output"] and env.execute("true")["returncode"] == 0
          and not fixture.events_file.exists(), "no HERMES_HOME: no event log, the restart still works")
    fixture.close()


def main():
    module = load()
    test_gone_answer(module)
    test_memory_restart(module)
    test_read_only_restart(module)
    test_terminal_after_last_restart(module)
    test_other_ends_are_terminal(module)
    test_restart_edge_cases(module)
    if FAILURES:
        print(f"\n{len(FAILURES)} check(s) failed", file=sys.stderr)
        sys.exit(1)
    print("\nall sandbox plugin checks passed")


if __name__ == "__main__":
    main()
