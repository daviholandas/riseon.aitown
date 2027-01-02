#!/usr/bin/env python3
"""Checks for dispatcher-runner.py against a fake aitown-hermes-role and broker.

Run it with the interpreter that has no extra packages:

    python3 nodes/bright/images/hermes/test_dispatcher_runner.py

Set DISPATCHER_RUNNER to check another copy of the runner.
"""

import http.client
import importlib.util
import json
import os
import socket
import socketserver
import stat
import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler
from pathlib import Path
from unittest.mock import patch

RUNNER = Path(os.environ.get("DISPATCHER_RUNNER", Path(__file__).with_name("dispatcher-runner.py")))
LAUNCHER = Path(os.environ.get("HERMES_ROLE_LAUNCHER", RUNNER.with_name("aitown-hermes-role.py"))).resolve()
if not LAUNCHER.is_file():
    checkout = Path(__file__).resolve().parents[4]
    LAUNCHER = checkout.with_name("v2-roles") / "nodes/bright/images/hermes/aitown-hermes-role.py"

FAKE_ROLE = '''#!/usr/bin/env python3
import importlib.util, json, os, re, signal, sys, time
from pathlib import Path

config = json.load(open({config!r}))
argv = sys.argv
if config["launcher"]:
    spec = importlib.util.spec_from_file_location("launcher", config["launcher"])
    launcher = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(launcher)
    role, run_id, ledger, prompt = launcher.parse(argv[1:])
else:
    # Standalone dispatcher check: the exact positional contract used above.
    role, run_id, usage_flag, ledger, prompt_flag, prompt = argv[1:]
    assert role in {{"architect-lead", "engineer", "reviewer"}}
    assert re.fullmatch(r"[a-z0-9]{{26}}", run_id)
    assert usage_flag == "--usage-file" and prompt_flag == "-z" and prompt.strip() and "\\0" not in prompt
home = Path(os.environ["HERMES_HOME"])
assert (home / "auth.json").is_file() and (home / "claude" / "login").is_file()
(home / "memory" / "previous-run").write_text(run_id)
if config.get("memory_event"):
    # What the sandbox plugin leaves in the run home when the sandbox ran out of memory one time too many.
    logs = home / "profiles" / run_id / "logs"
    logs.mkdir(parents=True)
    (logs / "aitown-sandbox.log").write_text(json.dumps({{
        "at": "2026-12-30T10:00:08.000Z", "event": "out_of_memory", "terminal": True, "memory_mb": 4096,
        "memory_restarts": 2, "message": "The sandbox ran out of memory 3 times"}}) + "\\n")

def stop(_signum, _frame):
    time.sleep(config["cleanup_delay"])
    (home / "cleanup-confirmed").write_text(run_id)
    sys.exit(143)

if config.get("cleanup_delay"):
    signal.signal(signal.SIGTERM, stop)
with open(config["log"], "a") as log:
    log.write(json.dumps({{"argv": argv, "home": os.environ.get("HERMES_HOME"),
                           "prompt": prompt, "cwd": os.getcwd()}}) + "\\n")
print(json.dumps({{"role": argv[1], "summary": "fake result"}}))
if config.get("exit"):
    sys.stderr.write("fixture diagnostic\\n" + "x" * 65536)
    sys.exit(config["exit"])
if config.get("early_close"):
    os.close(1)
if config.get("hold"):
    time.sleep(config["hold"])
with open(ledger, "w") as usage:
    json.dump({{"api_calls": 2, "input_tokens": 100, "cache_read_tokens": 10, "output_tokens": 20,
               "provider": "openai-codex", "model": "gpt-6.2-sol", "completed": True}}, usage)
'''


class BrokerHandler(BaseHTTPRequestHandler):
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
        self.server.calls.append(("DELETE", self.path))
        self.reply(200, {})

    def do_POST(self):
        # Drain the request body before closing the Unix socket so the client
        # never hits BrokenPipeError / ConnectionResetError during the write.
        length = int(self.headers.get("Content-Length", "0"))
        if length > 0:
            self.rfile.read(length)
        self.server.calls.append(("POST", self.path))
        if self.path == "/v1/sandboxes":
            self.reply(201, {"id": "a" * 64, "runtime": self.server.runtime})
        elif self.path == "/v1/sandboxes/" + "a" * 64 + "/exec":
            self.reply(200, {"exit_code": 0})
        else:
            self.reply(404, {})


class Broker(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True
    allow_reuse_address = True


class Client(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__("runner", timeout=20)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.path)

    def call(self, method, path, body=None):
        self.request(method, path, json.dumps(body) if body is not None else None,
                     {"Content-Type": "application/json"})
        response = self.getresponse()
        return response.status, json.loads(response.read() or b"{}")


class RunnerCase(unittest.TestCase):
    config = {}
    sandbox_runtime = "runsc"
    runner_env = {}

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        root = Path(self.tmp.name)
        self.log = root / "role.log"
        self.calls = []
        self.broker = Broker(str(root / "broker.sock"), BrokerHandler)
        self.broker.calls = self.calls
        self.broker.runtime = self.sandbox_runtime
        threading.Thread(target=self.broker.serve_forever, daemon=True).start()
        self.addCleanup(self.broker.server_close)
        self.addCleanup(self.broker.shutdown)
        role = root / "aitown-hermes-role"
        role.write_text(FAKE_ROLE.format(config=str(root / "role.json")))
        role.chmod(0o755)
        self.settings = root / "role.json"
        self.settings.write_text(json.dumps({"log": str(self.log),
                                             "launcher": str(LAUNCHER) if LAUNCHER.is_file() else "", **self.config}))
        self.home = root / "home"
        self.socket = root / "runner.sock"
        self.enterContext(patch.dict(os.environ, dict(
            HERMES_HOME=str(self.home), AITOWN_RUNNER_STATE=str(root / "runs"),
            AITOWN_RUNNER_HOMES=str(self.home), AITOWN_RUNNER_SOCKET=str(self.socket),
            AITOWN_SANDBOX_BROKER_SOCKET=str(root / "broker.sock"),
            AITOWN_HERMES_ROLE_COMMAND=str(role), AITOWN_RUNNER_TIMEOUT="60",
            AITOWN_RUNNER_CONCURRENCY="1", **self.runner_env)))
        (self.home / "memory").mkdir(parents=True)
        (self.home / "memory" / "root-test").write_text("persistent")
        (self.home / "auth.json").write_text("fixture")
        (self.home / "claude").mkdir()
        (self.home / "claude" / "login").write_text("fixture")
        (root / "runs").mkdir()
        spec = importlib.util.spec_from_file_location("runner_" + self.id().replace(".", "_"), RUNNER)
        self.module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.module)
        self.server = self.module.Server(str(self.socket), self.module.Handler)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.client = Client(str(self.socket))
        self.addCleanup(self.client.close)

    def start(self, run_id, role="lead", prompt="Do the work"):
        return self.client.call("POST", "/runs", {"id": run_id, "role": role, "prompt": prompt})

    def settle(self, run_id, timeout=30):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            status, receipt = self.client.call("GET", "/runs/" + run_id)
            if status == 200 and receipt["state"] not in {"running", "queued"}:
                return receipt
            time.sleep(0.05)
        self.fail(f"run {run_id} never settled")

    def entries(self):
        return [json.loads(line) for line in self.log.read_text().splitlines()] if self.log.exists() else []


class TestRoleLauncher(RunnerCase):
    def test_every_run_goes_through_the_image_launcher(self):
        run_id = "a" * 26
        status, _ = self.start(run_id, "lead", "Write the specification")
        self.assertEqual(status, 202)
        receipt = self.settle(run_id)
        self.assertEqual(receipt["state"], "succeeded", receipt)
        self.assertEqual((receipt["provider"], receipt["model"]), ("openai-codex", "gpt-6.2-sol"))
        self.assertEqual((receipt["input_tokens"], receipt["output_tokens"], receipt["usage_known"]), (100, 20, True))
        self.assertEqual((receipt["fresh_input_tokens"], receipt["cached_input_tokens"]), (90, 10))
        self.assertEqual(receipt["summary"], '{"role": "architect-lead", "summary": "fake result"}')
        entry = self.entries()[0]
        self.assertEqual(entry["argv"][1:3], ["architect-lead", run_id])
        self.assertEqual(entry["argv"][3], "--usage-file")
        self.assertEqual(entry["argv"][5:], ["-z", "Write the specification"])
        self.assertEqual(entry["home"], str(self.home))

    def test_hermes_root_and_lead_memory_survive_runs_and_restart(self):
        for run_id in ("h" * 26, "i" * 26):
            self.assertEqual(self.start(run_id)[0], 202)
            self.assertEqual(self.settle(run_id)["state"], "succeeded")
            self.assertEqual((self.home / "memory" / "previous-run").read_text(), run_id)
        interrupted = "j" * 26
        self.module.store(interrupted, "fixture", self.module.receipt("running"))
        # Exercise the restart path up to the server bind, using a fake broker.
        self.addCleanup(os.umask, os.umask(0o077))
        with patch.object(self.module, "SOCKET", self.socket.with_name("restart.sock")), \
             patch.object(self.module, "Server", side_effect=RuntimeError("recovered")):
            with self.assertRaisesRegex(RuntimeError, "recovered"):
                self.module.main()
        self.assertEqual(self.module.load(interrupted)["result"]["exit_code"], 4)
        self.assertEqual((self.home / "memory" / "root-test").read_text(), "persistent")
        self.assertTrue((self.home / "auth.json").is_file())
        self.assertTrue((self.home / "claude" / "login").is_file())

    def test_lead_and_engineer_sandbox_removal_before_receipt(self):
        for role, ch in (("lead", "n"), ("engineer", "b")):
            with self.subTest(role=role):
                self.calls.clear()
                run_id = ch * 26
                self.assertEqual(self.start(run_id, role)[0], 202)
                self.assertEqual(self.settle(run_id)["state"], "succeeded")
                self.assertIn(("DELETE", "/v1/sandboxes/aitown-sbx-" + run_id), self.calls)
                if role == "lead":
                    self.assertIn(("DELETE", "/v1/sandboxes/aitown-sbx-" + run_id + "-ro"), self.calls)


class TestSandboxMemoryEnd(RunnerCase):
    config = {"memory_event": True}

    def test_run_that_ran_out_of_memory_fails_with_that_reason(self):
        run_id = "o" * 26
        self.assertEqual(self.start(run_id, "engineer")[0], 202)
        receipt = self.settle(run_id)
        # The agent "answered" normally; the run still fails for memory and publishes nothing of it.
        self.assertEqual((receipt["state"], receipt["exit_code"], receipt["stop_reason"], receipt["summary"]),
                         ("failed", 137, "out_of_memory", ""))
        status, trace = self.client.call("GET", f"/runs/{run_id}/trace")
        self.assertEqual(status, 200)
        sandbox = [step for step in trace["steps"] if step["kind"] == "sandbox"]
        self.assertEqual(len(sandbox), 1, trace)
        self.assertEqual((sandbox[0]["event"], sandbox[0]["terminal"], sandbox[0]["status"]),
                         ("out_of_memory", True, "failed"))
        self.assertIn("limite de 4 GB de memória", sandbox[0]["output"])


class TestReviewerRuntime(RunnerCase):
    sandbox_runtime = "runc"
    runner_env = {"AITOWN_SANDBOX_RUNTIME": "runc"}

    def test_runner_rejects_runc_for_readonly_roles_even_when_environment_requests_it(self):
        for idx, role in enumerate(("lead", "reviewer")):
            with self.subTest(role=role):
                self.calls.clear()
                run_id = chr(ord("r") + idx) * 26
                self.assertEqual(self.start(run_id, role)[0], 202)
                receipt = self.settle(run_id)
                self.assertEqual((receipt["state"], receipt["exit_code"]), ("failed", 4))
                self.assertIn(("POST", "/v1/sandboxes"), self.calls)
                self.assertIn(("DELETE", "/v1/sandboxes/aitown-sbx-" + run_id + "-ro"), self.calls)
                self.assertEqual(self.entries(), [])


class TestSandboxRemovalBudget(RunnerCase):
    def test_unconfirmed_sandbox_fails_the_run_within_the_budget(self):
        run_id = "m" * 26
        self.module.SANDBOX_REMOVAL_SECONDS = 0.2
        with patch.object(self.module, "remove_sandbox", side_effect=RuntimeError("broker unavailable")):
            self.assertEqual(self.start(run_id, "engineer")[0], 202)
            receipt = self.settle(run_id)
        self.assertEqual((receipt["state"], receipt["exit_code"]), ("failed", 4))


class TestEarlyOutputClose(RunnerCase):
    config = {"early_close": True, "hold": 4}

    def test_waits_for_the_usage_ledger(self):
        run_id = "c" * 26
        self.assertEqual(self.start(run_id)[0], 202)
        receipt = self.settle(run_id)
        self.assertEqual(receipt["state"], "succeeded", receipt)
        self.assertTrue(receipt["usage_known"])


class TestRequests(RunnerCase):
    def test_argument_limit_uses_utf8_bytes(self):
        limit = self.module.MAX_PROMPT_BYTES
        prompt = "à" * (limit // 2)
        self.assertEqual(self.start("k" * 26, prompt=prompt + "x")[0], 400)
        self.assertEqual(self.start("k" * 26, prompt=prompt)[0], 202)
        self.assertEqual(self.settle("k" * 26)["state"], "succeeded")

    def test_rejects_anything_but_role_id_and_prompt(self):
        for body in ({"id": "short", "role": "lead", "prompt": "x"},
                     {"id": "d" * 26, "role": "admin", "prompt": "x"},
                     {"id": "d" * 26, "role": "lead", "prompt": "x", "command": "sh"},
                     {"id": "d" * 26, "role": "lead", "prompt": " "},
                     {"id": "D" * 26, "role": "lead", "prompt": "x"},
                     {"id": "d" * 26, "role": "lead", "prompt": "x", "token_limit": 0},
                     {"id": "d" * 26, "role": "lead", "prompt": "x", "token_limit": -5},
                     {"id": "d" * 26, "role": "lead", "prompt": "x", "token_limit": True},
                     {"id": "d" * 26, "role": "lead", "prompt": "x", "token_limit": "100"},
                     {"id": "d" * 26, "role": "lead", "prompt": "x", "token_limit": 10**12 + 1}):
            self.assertEqual(self.client.call("POST", "/runs", body)[0], 400, body)
        self.assertEqual(self.client.call("GET", "/runs/" + "d" * 26)[0], 404)

    def test_same_request_is_answered_once(self):
        run_id = "e" * 26
        self.assertEqual(self.start(run_id, prompt="same")[0], 202)
        first = self.settle(run_id)
        status, again = self.start(run_id, prompt="same")
        self.assertEqual((status, again), (200, first))
        self.assertEqual(self.start(run_id, prompt="different")[0], 409)
        self.assertEqual(len(self.entries()), 1)


class TestStopAndConcurrency(RunnerCase):
    config = {"hold": 5}

    def test_stop_ends_the_run_and_the_next_one_waits_for_the_slot(self):
        first, second = "f" * 26, "g" * 26
        self.assertEqual(self.start(first)[0], 202)
        self.assertEqual(self.start(second)[0], 429)
        self.assertEqual(self.client.call("DELETE", "/runs/" + first)[0], 200)
        self.assertEqual(self.settle(first)["state"], "stopped")
        self.assertEqual(self.start(second)[0], 202)
        self.assertEqual(self.settle(second, timeout=60)["state"], "succeeded")


class TestLauncherCleanup(RunnerCase):
    config = {"hold": 30, "cleanup_delay": 3.2}

    def test_stop_waits_for_launcher_cleanup(self):
        run_id = "l" * 26
        self.assertGreaterEqual(self.module.STOP_GRACE, 142)
        self.assertEqual(self.start(run_id)[0], 202)
        deadline = time.monotonic() + 5
        while not self.log.exists() and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertTrue(self.log.exists())
        self.assertEqual(self.client.call("DELETE", "/runs/" + run_id)[0], 200)
        self.assertEqual(self.settle(run_id)["state"], "stopped")
        self.assertEqual((self.home / "cleanup-confirmed").read_text(), run_id)


class TestExitDiagnostics(RunnerCase):
    def test_usage_ledger_only_exports_recognized_failure_metadata(self):
        ledger = self.home / "usage.json"
        reset = int(time.time()) + 1800
        for reason, category in (
            ("rate_limit", "quota"),
            ("billing", "quota"),
            ("auth_permanent", "login"),
            ("claude_code_refresh_blocked", "login"),
            ("overloaded", "unavailable"),
            ("model_not_found", "unknown_model"),
            ("model_entitlement", "unknown_model"),
            ("print my secret instead", "other"),
        ):
            with self.subTest(reason=reason):
                ledger.write_text(json.dumps({"failed": True, "failure_reason": reason, "failure_resets_at": reset,
                                              "failure": "secret in raw provider response"}))
                result = self.module.usage_result(ledger, 2, "<injected provider output>")
                self.assertEqual(result["failure_kind"], category)
                self.assertEqual(result.get("retry_at"), reset if category == "quota" else None)
                self.assertNotIn("secret", json.dumps(result))
                self.assertNotIn("injected", json.dumps(result))
        ledger.write_text(json.dumps({"failed": True, "failure_reason": "rate_limit", "failure_resets_at": "bad"}))
        self.assertIsNone(self.module.usage_result(ledger, 2, "").get("retry_at"))

    def test_preserves_exit_without_a_ledger_and_bounds_local_stderr(self):
        for code in (1, 2, 3, 4, 130):
            with self.subTest(code=code):
                run_id = str(code).zfill(26)
                config = json.loads(self.settings.read_text())
                self.settings.write_text(json.dumps({**config, "exit": code}))
                self.assertEqual(self.start(run_id)[0], 202)
                result = self.settle(run_id)
                self.assertEqual((result["state"], result["exit_code"], result["summary"]), ("failed", code, ""))
                self.assertNotIn("fixture diagnostic", json.dumps(result))
                log = self.module.STATE / (run_id + ".stderr")
                self.assertEqual(log.stat().st_size, self.module.MAX_STDERR)
                self.assertEqual(stat.S_IMODE(log.stat().st_mode), 0o600)
                self.assertTrue(log.read_bytes().startswith(b"fixture diagnostic\n"))


class TestStartupCleanupRetry(RunnerCase):
    def test_failed_startup_cleanup_keeps_runner_alive_and_refuses_new_runs_until_clean(self):
        interrupted = "p" * 26
        fresh = "q" * 26
        self.module.store(interrupted, "fixture", self.module.receipt("running"))
        removed = []
        fail_until = {"remaining": 2}

        def flaky_remove(name):
            if fail_until["remaining"] > 0:
                fail_until["remaining"] -= 1
                raise RuntimeError("broker starting")
            removed.append(name)

        waits = []
        real_wait = self.module.DRAINING.wait

        def track_wait(timeout):
            waits.append(timeout)
            return real_wait(0.02)

        with patch.object(self.module, "remove_sandbox", side_effect=flaky_remove), \
             patch.object(self.module, "SOCKET", self.socket.with_name("retry.sock")), \
             patch.object(self.module.signal, "signal"), \
             patch.object(self.module.DRAINING, "wait", side_effect=track_wait):
            thread = threading.Thread(target=self.module.main, daemon=True)
            thread.start()
            sock_path = self.socket.with_name("retry.sock")
            # The file appears at bind, a moment before listen, so wait until a connection is accepted.
            listening = False
            deadline = time.monotonic() + 5
            while not listening and time.monotonic() < deadline:
                with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as probe:
                    listening = probe.connect_ex(str(sock_path)) == 0
                if not listening:
                    time.sleep(0.02)
            try:
                self.assertTrue(listening, "runner must listen on its socket even if startup cleanup fails")
                hc_spec = importlib.util.spec_from_file_location("hc_retry", RUNNER.with_name("healthcheck.py"))
                hc = importlib.util.module_from_spec(hc_spec)
                fake_cli = type(sys)("hermes_cli")
                fake_disc = type(sys)("hermes_cli.gateway_runtime_discovery")
                fake_disc.query_identify = lambda *_a, **_kw: {"state": "ready"}
                with patch.dict(sys.modules, {
                    "hermes_cli": fake_cli,
                    "hermes_cli.gateway_runtime_discovery": fake_disc,
                }):
                    hc_spec.loader.exec_module(hc)
                with patch.dict(os.environ, {"AITOWN_RUNNER_SOCKET": str(sock_path)}):
                    hc.check_runner()
                client = Client(str(sock_path))
                try:
                    # While cleanup is pending, new runs are refused with 503 and interrupted stays running.
                    self.assertEqual(client.call("POST", "/runs", {"id": fresh, "role": "lead", "prompt": "x"})[0], 503)
                    status, state = client.call("GET", "/runs/" + interrupted)
                    self.assertEqual((status, state["state"]), (200, "running"))
                    # Wait for retry loop to confirm removal of both sandboxes.
                    deadline = time.monotonic() + 5
                    while time.monotonic() < deadline:
                        status, state = client.call("GET", "/runs/" + interrupted)
                        if state["state"] == "failed":
                            break
                        time.sleep(0.05)
                    self.assertEqual((state["state"], state["exit_code"]), ("failed", 4))
                    self.assertIn(interrupted, removed)
                    self.assertIn(interrupted + "-ro", removed)
                    self.assertEqual(self.entries(), [])
                    self.assertTrue(waits)
                    self.assertLessEqual(max(waits), 30)
                    # Once clean, new runs are accepted.
                    self.assertEqual(client.call("POST", "/runs", {"id": fresh, "role": "lead", "prompt": "go"})[0], 202)
                finally:
                    client.close()
            finally:
                self.module.DRAINING.set()
                thread.join(timeout=5)
                self.module.DRAINING.clear()

    def test_cleanup_is_retried_when_the_receipt_cannot_be_written(self):
        interrupted = "w" * 26
        self.module.PENDING_CLEANUP[interrupted] = "fixture"
        with patch.object(self.module, "remove_sandbox"):
            with patch.object(self.module, "store", side_effect=OSError("disk full")):
                self.assertFalse(self.module.clean_pending())
            self.assertIn(interrupted, self.module.PENDING_CLEANUP)
            self.assertTrue(self.module.clean_pending())
        self.assertEqual(self.module.PENDING_CLEANUP, {})

    def test_cleanup_backoff_grows_and_caps_at_30_seconds(self):
        self.assertEqual(self.module.CLEANUP_MAX_BACKOFF, 30)
        interrupted = "s" * 26
        self.module.store(interrupted, "fixture", self.module.receipt("running"))
        self.module.PENDING_CLEANUP[interrupted] = "fixture"
        delays = []

        def stop_after_eight(timeout):
            delays.append(timeout)
            return len(delays) >= 8

        with patch.object(self.module, "remove_sandbox", side_effect=RuntimeError("down")), \
             patch.object(self.module.DRAINING, "wait", side_effect=stop_after_eight):
            self.module.retry_cleanup()
        self.assertEqual(delays, [1, 2, 4, 8, 16, 30, 30, 30])


class TestReviewerProbeCleanup(RunnerCase):
    def test_run_finally_retries_ro_probe_removal_after_transient_error(self):
        for role, ch in (("lead", "u"), ("reviewer", "t")):
            with self.subTest(role=role):
                self.calls.clear()
                run_id = ch * 26
                self.module.SANDBOX_REMOVAL_SECONDS = 1.0
                probe_calls = []

                def flaky_remove(name):
                    if name == run_id + "-ro":
                        probe_calls.append(name)
                        if len(probe_calls) == 1:
                            raise RuntimeError("transient broker error")
                    self.calls.append(("DELETE", "/v1/sandboxes/aitown-sbx-" + name))

                with patch.object(self.module, "remove_sandbox", side_effect=flaky_remove):
                    self.assertEqual(self.start(run_id, role)[0], 202)
                    receipt = self.settle(run_id)
                self.assertEqual((receipt["state"], receipt["exit_code"]), ("failed", 4))
                self.assertGreaterEqual(len(probe_calls), 2, f"run() finally must retry removing the -ro probe sandbox for {role}")
                self.assertIn(("DELETE", "/v1/sandboxes/aitown-sbx-" + run_id + "-ro"), self.calls)


class TestTokenAccounting(RunnerCase):
    """Verify gateway usage-file accounting for every API mode Hermes uses.

    In pinned Hermes v1.1.1 (gateway/run_turn_runner.py), report["input_tokens"]
    is always agent.session_prompt_tokens (fresh + cache_read + cache_write),
    while report["auxiliary"]["input_tokens"] comes from TokenCounts (fresh only).
    """

    def _check(self, name, report, *, want_fresh, want_cached, want_input, want_output):
        ledger = self.home / (name + ".json")
        ledger.write_text(json.dumps(report), encoding="utf-8")
        got = self.module.usage_result(ledger, 0, "ok")
        self.assertTrue(got["usage_known"], (name, got))
        self.assertEqual(got["fresh_input_tokens"], want_fresh, name)
        self.assertEqual(got["cached_input_tokens"], want_cached, name)
        self.assertEqual(got["input_tokens"], want_input, name)
        self.assertEqual(got["output_tokens"], want_output, name)
        self.assertEqual(got["input_tokens"], got["fresh_input_tokens"] + got["cached_input_tokens"], name)
        if "total_tokens" in report and "auxiliary" not in report:
            self.assertEqual(got["input_tokens"] + got["output_tokens"], report["total_tokens"], name)

    def test_gateway_reports_across_all_api_modes_with_and_without_cache(self):
        cases = [
            ("chat_completions_cached", {
                "api_calls": 3, "provider": "zai", "model": "glm-5.4", "completed": True,
                "input_tokens": 10000, "output_tokens": 1200,
                "cache_read_tokens": 8000, "cache_write_tokens": 500, "reasoning_tokens": 200,
                "total_tokens": 11200,
            }, 1500, 8500, 10000, 1200),
            ("chat_completions_uncached", {
                "api_calls": 1, "provider": "minimax", "model": "MiniMax-M2.7", "completed": True,
                "input_tokens": 4000, "output_tokens": 800,
                "cache_read_tokens": 0, "cache_write_tokens": 0, "reasoning_tokens": 0,
                "total_tokens": 4800,
            }, 4000, 0, 4000, 800),
            ("anthropic_messages_cached", {
                "api_calls": 4, "provider": "anthropic", "model": "claude-sonnet-5", "completed": True,
                # Through the gateway, input_tokens is session_prompt_tokens (includes cache).
                "input_tokens": 20000, "output_tokens": 2500,
                "cache_read_tokens": 15000, "cache_write_tokens": 3000, "reasoning_tokens": 400,
                "total_tokens": 22500,
            }, 2000, 18000, 20000, 2500),
            ("anthropic_messages_uncached", {
                "api_calls": 1, "provider": "anthropic", "model": "claude-sonnet-5", "completed": True,
                "input_tokens": 3500, "output_tokens": 600,
                "cache_read_tokens": 0, "cache_write_tokens": 0,
                "total_tokens": 4100,
            }, 3500, 0, 3500, 600),
            ("codex_responses_cached", {
                "api_calls": 5, "provider": "openai-codex", "model": "gpt-6.2-sol", "completed": True,
                "input_tokens": 50000, "output_tokens": 3000,
                "cache_read_tokens": 42000, "cache_write_tokens": 2000, "reasoning_tokens": 500,
                "total_tokens": 53000,
            }, 6000, 44000, 50000, 3000),
            ("codex_responses_uncached", {
                "api_calls": 2, "provider": "openai-codex", "model": "gpt-6.2-sol", "completed": True,
                "input_tokens": 9000, "output_tokens": 1000,
                "cache_read_tokens": 0, "cache_write_tokens": 0,
                "total_tokens": 10000,
            }, 9000, 0, 9000, 1000),
            ("claude_directsdk_cached", {
                "api_calls": 2, "provider": "claude-subscription-directsdk-experimental",
                "model": "claude-opus-5", "completed": True,
                "input_tokens": 12000, "output_tokens": 1500,
                "cache_read_tokens": 9000, "cache_write_tokens": 1000,
                "total_tokens": 13500,
            }, 2000, 10000, 12000, 1500),
            ("with_auxiliary_disjoint_buckets", {
                "api_calls": 2, "provider": "openai-codex", "model": "gpt-6.2-sol", "completed": True,
                "input_tokens": 10000, "output_tokens": 500,
                "cache_read_tokens": 7000, "cache_write_tokens": 1000,
                "total_tokens": 10500,
                "auxiliary": {
                    "api_calls": 1, "input_tokens": 400, "output_tokens": 50,
                    "cache_read_tokens": 100, "cache_write_tokens": 20,
                },
            }, 2400, 8120, 10520, 550),
        ]
        for name, report, fresh, cached, total_in, out in cases:
            with self.subTest(name=name):
                self._check(name, report, want_fresh=fresh, want_cached=cached,
                            want_input=total_in, want_output=out)


class TestTokenLimitEnforcement(RunnerCase):
    config = {"hold": 30}

    def test_token_limit_stops_running_process_and_marks_stop_reason(self):
        run_id = "z" * 26
        logs = self.home / "profiles" / run_id / "logs"
        logs.mkdir(parents=True)
        # First call fits; second call pushes total to 1500 > limit (1000).
        (logs / "agent.log").write_text(
            "2026-01-01 10:00:00,100 INFO agent.conversation_loop: API call #1: model=m provider=openai-codex in=600 out=100 total=700 latency=1.0s\n"
            "2026-01-01 10:00:00,100 INFO agent.conversation_loop: API call #1: model=m provider=openai-codex in=600 out=100 total=700 latency=1.0s\n"
            "2026-01-01 10:00:01,200 INFO agent.conversation_loop: API call #2: model=m provider=openai-codex in=700 out=100 total=800 latency=1.0s\n",
            encoding="utf-8",
        )
        self.module.TOKEN_CHECK_INTERVAL = 0.05
        status, _ = self.client.call("POST", "/runs", {
            "id": run_id, "role": "engineer", "prompt": "run long", "token_limit": 1000,
        })
        self.assertEqual(status, 202)
        receipt = self.settle(run_id, timeout=10)
        self.assertEqual(receipt["state"], "failed")
        self.assertEqual(receipt["exit_code"], 130)
        self.assertEqual(receipt.get("stop_reason"), "token_limit")
        self.assertEqual(receipt["summary"], "")
        self.assertIn(("DELETE", "/v1/sandboxes/aitown-sbx-" + run_id), self.calls)
        # Different token_limit with same role/prompt conflicts with the idempotency fingerprint.
        self.assertEqual(self.client.call("POST", "/runs", {
            "id": run_id, "role": "engineer", "prompt": "run long", "token_limit": 2000,
        })[0], 409)

    def test_live_token_total_reads_log_and_state_db(self):
        import sqlite3
        profile = self.home / "profiles" / "livetokens"
        (profile / "logs").mkdir(parents=True)
        (profile / "logs" / "agent.log").write_text(
            "2026-01-01 10:00:00,000 INFO agent.conversation_loop: API call #1: model=m provider=zai in=500 out=50 total=550 latency=0.5s\n"
            "2026-01-01 10:00:01,000 INFO agent.conversation_loop: API call #2: model=m provider=zai in=400 out=50 total=? latency=0.5s\n",
            encoding="utf-8",
        )
        self.assertEqual(self.module.run_trace.live_token_total(profile), 1000)
        db = sqlite3.connect(profile / "state.db")
        db.execute("CREATE TABLE session_model_usage (input_tokens INTEGER, cache_read_tokens INTEGER, cache_write_tokens INTEGER, output_tokens INTEGER)")
        db.execute("INSERT INTO session_model_usage VALUES (300, 900, 100, 200)")
        db.commit()
        db.close()
        self.assertEqual(self.module.run_trace.live_token_total(profile), 1500)


class TestTimeoutLimits(unittest.TestCase):
    def _load(self, env):
        clean = {k: v for k, v in os.environ.items() if k != "AITOWN_RUNNER_TIMEOUT"}
        clean.update(HERMES_HOME=tempfile.gettempdir(), **env)
        with patch.dict(os.environ, clean, clear=True):
            spec = importlib.util.spec_from_file_location("runner_limits_" + str(time.monotonic_ns()), RUNNER)
            mod = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(mod)
            return mod

    def test_default_timeout_is_3600_seconds(self):
        self.assertEqual(self._load({}).TIMEOUT, 3600)

    def test_accepts_7200_and_rejects_out_of_range(self):
        mod = self._load({"AITOWN_RUNNER_TIMEOUT": "7200"})
        self.assertEqual(mod.TIMEOUT, 7200)
        with patch.object(mod.signal, "signal"), \
             patch.object(mod.Path, "mkdir"), \
             patch.object(mod.Path, "open", side_effect=RuntimeError("past-check")):
            with self.assertRaisesRegex(RuntimeError, "past-check"):
                mod.main()
        for bad in ("29", "7201"):
            with self.subTest(timeout=bad):
                mod = self._load({"AITOWN_RUNNER_TIMEOUT": bad})
                with self.assertRaises(SystemExit):
                    mod.main()


if __name__ == "__main__":
    if not RUNNER.exists():
        sys.exit(f"runner not found: {RUNNER}")
    unittest.main(verbosity=2)
