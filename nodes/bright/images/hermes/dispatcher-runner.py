"""Run bounded Hermes one-shots on a private Unix socket.

Every run goes through the image's own launcher, `aitown-hermes-role`, which
builds the role profile with its sandbox backend and plugins. This runner adds
only what the dispatcher needs: a usage ledger, a time
and output limit, and a durable receipt.
"""

import contextlib
import fcntl
import hashlib
import http.client
import json
import os
import re
import selectors
import shutil
import signal
import socket
import socketserver
import stat
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler
from pathlib import Path

for _candidate in (Path(__file__).resolve().parent, Path("/usr/local/lib/aitown")):
    if (_candidate / "run_trace.py").is_file():
        if str(_candidate) not in sys.path:
            sys.path.insert(0, str(_candidate))
        break
import model_control  # noqa: E402
import run_trace  # noqa: E402

HOME = Path(os.environ["HERMES_HOME"])
STATE = Path(os.getenv("AITOWN_RUNNER_STATE", str(HOME / "dispatcher-runs")))
SOCKET = Path(os.getenv("AITOWN_RUNNER_SOCKET", "/run/hermes-runner/runner.sock"))
BROKER = os.getenv("AITOWN_SANDBOX_BROKER_SOCKET", "/run/sandbox-broker/broker.sock")
ROLE_COMMAND = os.getenv("AITOWN_HERMES_ROLE_COMMAND", "/usr/local/bin/aitown-hermes-role")
PROFILES = Path(os.getenv("AITOWN_PROFILES_DIR", "/opt/aitown/factory/profiles"))
TIMEOUT = int(os.getenv("AITOWN_RUNNER_TIMEOUT", "3600"))
CONCURRENCY = int(os.getenv("AITOWN_RUNNER_CONCURRENCY", "1"))
# The dispatcher speaks "lead"; the image-owned profile is the Architect Lead.
ROLES = {"lead": "architect-lead", "engineer": "engineer", "reviewer": "reviewer"}
READ_ONLY_ROLES = {"lead", "reviewer"}
RUN_ID = re.compile(r"[a-z0-9]{26}")
SANDBOX_ID = re.compile(r"[0-9a-f]{64}")
MAX_PROMPT_BYTES = 120 * 1024
MAX_INPUT = 6 * MAX_PROMPT_BYTES + 1024  # JSON can expand a byte to a six-byte escape.
MAX_OUTPUT = 128 * 1024
MAX_STDERR = 16 * 1024
# Read a small overlap past MAX_STDERR so a secret split by the cap is redacted in full before trimming.
STDERR_CAPTURE_MARGIN = 4096
TOKEN_CHECK_INTERVAL = 1.0
MAX_TOKEN_LIMIT = 10**12
# The launcher can spend 40 seconds on the client and gateway and up to
# 102 seconds on broker retries and backoff.
STOP_GRACE = 150
# The broker has to confirm the sandbox is gone before files are handed back. A broker that cannot confirm
# within the budget fails the run instead of outliving the container's stop grace period.
SANDBOX_REMOVAL_SECONDS = 120
DRAIN_REMOVAL_SECONDS = 20
CLEANUP_INITIAL_BACKOFF = 1
CLEANUP_MAX_BACKOFF = 30
ACTIVE = {}
PENDING_CLEANUP = {}
LOCK = threading.Lock()
DRAINING = threading.Event()
CATALOG_CACHE = model_control.CatalogCache()
LAST_TEST_AT = 0.0
TEST_ACTIVE = False
TEST_COOLDOWN_SECONDS = float(os.getenv("AITOWN_MODEL_TEST_COOLDOWN", "3"))


class UnixConnection(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(BROKER)


def broker(method, suffix, body=None):
    connection = UnixConnection("localhost", timeout=40)
    try:
        connection.request(method, "/v1/sandboxes" + suffix,
                           body=json.dumps(body) if body is not None else None,
                           headers={"Content-Type": "application/json"})
        response = connection.getresponse()
        if method == "DELETE" and response.status == 404:
            return {}
        if response.status not in {200, 201}:
            raise RuntimeError("sandbox broker rejected request")
        data = response.read(65537)
        if len(data) > 65536:
            raise RuntimeError("oversized sandbox broker response")
        return json.loads(data)
    finally:
        connection.close()


def require_readonly(run_id):
    # Fail closed with a broker version that accepts the request field but
    # ignores it. Probe a scratch mount before giving a read-only role its checkout.
    probe = run_id + "-ro"
    try:
        spec = {"task_id": probe, "ttl_seconds": 60, "workspace_read_only": True}
        instance = broker("POST", "", spec)
        sandbox_id = instance.get("id", "")
        if not SANDBOX_ID.fullmatch(sandbox_id) or instance.get("runtime") != "runsc":
            raise RuntimeError("sandbox broker did not confirm the runsc runtime")
        mountpoint = "/workspaces/" + probe
        result = broker("POST", "/" + sandbox_id + "/exec", {
            "command": ["awk", "-v", "target=" + mountpoint,
                        '$5 == target && $6 ~ /^ro(,|$)/ { ok=1 } END { exit !ok }',
                        "/proc/self/mountinfo"],
            "timeout_seconds": 5,
        })
        if result.get("exit_code") != 0:
            raise RuntimeError("sandbox broker did not enforce a read-only workspace")
    finally:
        remove_sandbox(probe)
        shutil.rmtree(Path("/workspaces") / probe, ignore_errors=True)


def remove_sandbox(run_id):
    # A stable name also covers an interrupted or ambiguous create request.
    broker("DELETE", "/aitown-sbx-" + run_id)


def receipt(state, **values):
    return {
        "state": state,
        "provider": "",
        "model": "",
        "input_tokens": 0,
        "fresh_input_tokens": 0,
        "cached_input_tokens": 0,
        "output_tokens": 0,
        "usage_known": False,
        "summary": "",
        "exit_code": 0,
        **values,
    }


def store(run_id, fingerprint, result):
    with tempfile.NamedTemporaryFile(mode="w", dir=STATE, delete=False) as f:
        try:
            json.dump({"fingerprint": fingerprint, "result": result}, f)
            f.flush()
            os.fsync(f.fileno())
            os.replace(f.name, STATE / (run_id + ".json"))
            fd = os.open(STATE, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(fd)
            finally:
                os.close(fd)
        finally:
            Path(f.name).unlink(missing_ok=True)


def load(run_id):
    try:
        return json.loads((STATE / (run_id + ".json")).read_text(encoding="utf-8"))
    except FileNotFoundError:
        return None


def environment():
    prefixes = ("HERMES_RUNTIME_DIR", "HERMES_DISABLE_LAZY_INSTALLS", "AITOWN_SANDBOX_BROKER_SOCKET", "AITOWN_AGENTS_ENABLED")
    allowed = {
        "PATH", "HOME", "LANG", "LC_ALL", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
        "http_proxy", "https_proxy", "no_proxy", "CLAUDE_CONFIG_DIR",
        "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "OPENAI_API_KEY", "OPENAI_BASE_URL",
        "MINIMAX_API_KEY", "MINIMAX_BASE_URL", "ZAI_API_KEY", "GLM_API_KEY", "GLM_BASE_URL",
        "KILOCODE_API_KEY", "KILOCODE_BASE_URL",
    }
    env = {key: value for key, value in os.environ.items() if key in allowed or key in prefixes}
    if os.environ.get("AITOWN_AGENTS_ENABLED") == "1":
        for key in ("CLAUDE_CONFIG_DIR", "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"):
            env.pop(key, None)
    # The launcher uses the root for logins and Lead memory and owns profiles/<run-id>.
    # AITOWN_RUNNER_STATE tells the launcher where to snapshot the run trace before deleting the profile.
    env.update(HERMES_HOME=str(HOME), AITOWN_RUNNER_STATE=str(STATE), PYTHONUNBUFFERED="1")
    return env


def capture(child, deadline, stopped, diagnostics, *,
            token_limit=None, profile_home=None, limit_exceeded=None):
    output = bytearray()
    stderr_limit = MAX_STDERR + STDERR_CAPTURE_MARGIN
    stop_at = None
    next_token_check = time.monotonic() + TOKEN_CHECK_INTERVAL
    with selectors.DefaultSelector() as selector:
        selector.register(child.stdout, selectors.EVENT_READ)
        selector.register(child.stderr, selectors.EVENT_READ)
        while True:
            now = time.monotonic()
            code = child.poll()
            if (code is None and stop_at is None and token_limit is not None
                    and profile_home is not None and limit_exceeded is not None
                    and not limit_exceeded.is_set() and now >= next_token_check):
                next_token_check = now + TOKEN_CHECK_INTERVAL
                if run_trace.live_token_total(profile_home) > token_limit:
                    limit_exceeded.set()
            if code is None and stop_at is None and (
                    stopped.is_set() or (limit_exceeded is not None and limit_exceeded.is_set())
                    or DRAINING.is_set() or now >= deadline or len(output) > MAX_OUTPUT):
                child.terminate()
                stop_at = now + STOP_GRACE
            if code is None and stop_at is not None and now >= stop_at:
                with contextlib.suppress(ProcessLookupError):
                    os.killpg(child.pid, signal.SIGKILL)
                code = child.wait()
            events = selector.select(timeout=0 if code is not None else 0.2)
            if code is not None and not events:
                raw_output = output.decode("utf-8", errors="replace").strip()
                if stop_at is not None or len(output) > MAX_OUTPUT:
                    return 130, "", raw_output
                return code, output.decode("utf-8").strip() if code == 0 else "", raw_output
            for key, _ in events:
                data = os.read(key.fd, 8192)
                if not data:
                    selector.unregister(key.fileobj)
                elif key.fileobj is child.stderr:
                    if len(diagnostics) < stderr_limit:
                        diagnostics.extend(data[:stderr_limit - len(diagnostics)])
                elif len(output) <= MAX_OUTPUT:
                    output.extend(data)


def usage_result(ledger, code, output):
    report = json.loads(ledger.read_text(encoding="utf-8"))
    auxiliary = report.get("auxiliary") or {}
    # Verified against pinned Hermes v1.1.1 (4f19896848cf7d09d934ec99c12f1c2e6c7de6ec):
    # - In agent/usage_pricing.py (normalize_usage), chat_completions, anthropic_messages,
    #   and codex_responses all normalize to CanonicalUsage with disjoint fresh input,
    #   cache_read, and cache_write buckets (prompt_tokens = sum of all three).
    # - For every run through the gateway (hermes -z -> gateway/run_turn_runner.py),
    #   report["input_tokens"] is agent.session_prompt_tokens, which ALREADY includes
    #   cache_read_tokens and cache_write_tokens across all API modes (including
    #   claude-subscription-directsdk).
    # - report["auxiliary"] comes from agent/aux_accounting.py (TokenCounts), where
    #   auxiliary["input_tokens"] is uncached input and disjoint from cache buckets.
    # Output includes reasoning/thinking tokens.
    def count(part, name):
        return int(part.get(name) or 0)
    main_prompt = count(report, "input_tokens")
    main_cached = count(report, "cache_read_tokens") + count(report, "cache_write_tokens")
    main_fresh = max(0, main_prompt - main_cached)
    main_out = count(report, "output_tokens")
    aux_fresh = count(auxiliary, "input_tokens")
    aux_cached = count(auxiliary, "cache_read_tokens") + count(auxiliary, "cache_write_tokens")
    aux_out = count(auxiliary, "output_tokens")
    fresh_inp = main_fresh + aux_fresh
    cached_inp = main_cached + aux_cached
    inp = main_prompt + aux_fresh + aux_cached
    out = main_out + aux_out
    known = type(report.get("api_calls")) is int and report["api_calls"] > 0 and inp + out > 0
    success = code == 0 and report.get("completed") is True and not report.get("failed") and known
    metadata = {}
    if code == 2 and report.get("failed") is True:
        category = model_control.classify_failure_reason(report.get("failure_reason"))
        metadata["failure_kind"] = category
        reset = model_control.valid_retry_at(report.get("failure_resets_at"))
        if category == "quota" and reset is not None:
            metadata["retry_at"] = reset
    return receipt("succeeded" if success else "failed",
                   exit_code=code,
                   provider=report.get("provider") or "",
                   model=report.get("model") or "",
                   input_tokens=inp, fresh_input_tokens=fresh_inp, cached_input_tokens=cached_inp,
                   output_tokens=out, usage_known=known,
                   summary=output if success else "", **metadata)


def clean_pending():
    with LOCK:
        pending = list(PENDING_CLEANUP.items())
    for run_id, fingerprint in pending:
        try:
            remove_sandbox(run_id)
            remove_sandbox(run_id + "-ro")
            # A receipt that cannot be written is retried too: the thread must outlive a full disk.
            with LOCK:
                store(run_id, fingerprint, receipt("failed", exit_code=4))
                PENDING_CLEANUP.pop(run_id, None)
        except (OSError, ValueError, RuntimeError, http.client.HTTPException):
            return False
    return True


def retry_cleanup():
    delay = CLEANUP_INITIAL_BACKOFF
    while True:
        if DRAINING.wait(delay):
            return
        if clean_pending():
            return
        delay = min(delay * 2, CLEANUP_MAX_BACKOFF)


def read_stderr(run_id):
    try:
        raw = (STATE / (run_id + ".stderr")).read_bytes()
    except OSError:
        return ""
    return run_trace.sanitize_stderr(raw, MAX_STDERR)


def run(run_id, role, prompt, fingerprint, stopped, models=None, token_limit=None):
    result = receipt("failed", exit_code=4)
    diagnostics = bytearray()
    raw_output = ""
    limit_exceeded = threading.Event()
    deadline = time.monotonic() + TIMEOUT
    try:
        with tempfile.TemporaryDirectory(prefix="aitown-turn-") as directory:
            cwd = Path(directory)
            ledger = cwd / "usage.json"
            if DRAINING.is_set() or stopped.is_set():
                raise RuntimeError("stopped")
            if role in READ_ONLY_ROLES:
                require_readonly(run_id)
            if DRAINING.is_set() or stopped.is_set():
                raise RuntimeError("stopped")
            argv = [ROLE_COMMAND, ROLES[role], run_id, "--usage-file", str(ledger), "-z", prompt]
            if models is not None:
                models_file = model_control.write_models_file(cwd, models)
                argv.extend(["--models-file", str(models_file)])
            with subprocess.Popen(argv, cwd=cwd, env=environment(), start_new_session=True,
                                  stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as child:
                code, output, raw_output = capture(
                    child, deadline, stopped, diagnostics,
                    token_limit=token_limit,
                    profile_home=HOME / "profiles" / run_id,
                    limit_exceeded=limit_exceeded,
                )
            result["exit_code"] = code
            result = usage_result(ledger, code, output)
    except (OSError, ValueError, KeyError, TypeError, RuntimeError,
            http.client.HTTPException, subprocess.SubprocessError):
        pass
    finally:
        # Do not hand files back or release the slot while a sandbox may still exist.
        # Include the read-only probe so a transient DELETE error in require_readonly
        # cannot leave the single slot occupied until TTL.
        remaining = [run_id, run_id + "-ro"] if role in READ_ONLY_ROLES else [run_id]
        budget = DRAIN_REMOVAL_SECONDS if (DRAINING.is_set() or stopped.is_set()) else SANDBOX_REMOVAL_SECONDS
        deadline = time.monotonic() + budget
        while remaining:
            for target in list(remaining):
                try:
                    remove_sandbox(target)
                    remaining.remove(target)
                except (OSError, ValueError, RuntimeError, http.client.HTTPException):
                    pass
            if remaining:
                left = deadline - time.monotonic()
                if left <= 0:
                    # Unconfirmed: nothing may be published from this checkout.
                    result = receipt("failed", exit_code=4)
                    break
                time.sleep(min(5, left))
        diagnostics_text = run_trace.sanitize_stderr(bytes(diagnostics), MAX_STDERR) if diagnostics else ""
        if diagnostics_text:
            with contextlib.suppress(OSError):
                path = STATE / (run_id + ".stderr")
                fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
                with os.fdopen(fd, "wb") as f:
                    f.write(diagnostics_text.encode("utf-8"))
        # Persist the final trace (from the launcher snapshot or live profile if launcher died)
        # together with the final answer (even on failure) and redacted stderr.
        memory_exhausted = False
        with contextlib.suppress(Exception):
            saved = run_trace.load_trace(STATE, run_id)
            if saved is None and (HOME / "profiles" / run_id).is_dir():
                saved = run_trace.build_trace(HOME / "profiles" / run_id, live=False)
            final_trace = run_trace.append_final_output(saved or {}, raw_output, diagnostics_text)
            if final_trace.get("available") or diagnostics_text:
                run_trace.save_trace(STATE, run_id, final_trace)
            # The sandbox plugin ends a run whose sandbox ran out of memory one time too many; whatever the
            # agent answered afterwards, the run failed for memory (128+SIGKILL, the kill the agent saw).
            memory_exhausted = run_trace.sandbox_memory_exhausted(final_trace)
        if stopped.is_set():
            result.update(state="stopped", summary="")
        elif limit_exceeded.is_set():
            result.update(state="failed", exit_code=130, stop_reason="token_limit", summary="")
        elif memory_exhausted:
            result.update(state="failed", exit_code=137, stop_reason="out_of_memory", summary="")
        elif DRAINING.is_set() and result["state"] != "succeeded":
            result = receipt("failed", exit_code=4)
        with LOCK:
            store(run_id, fingerprint, result)
            ACTIVE.pop(run_id, None)


class Handler(BaseHTTPRequestHandler):
    def setup(self):
        self.request.settimeout(10)
        super().setup()

    def log_message(self, *_args):
        pass

    def reply(self, status, data=None):
        body = json.dumps(data or {}, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        if self.path == "/models/refresh":
            catalog, limited = CATALOG_CACHE.get(HOME, environment(), refresh=True)
            self.reply(429 if limited else 200, {**catalog, "rate_limited": limited})
            return
        if self.path == "/models/test" and self.headers.get_content_type() == "application/json":
            self.test_models()
            return
        if self.path != "/runs" or self.headers.get_content_type() != "application/json":
            self.reply(404)
            return
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if not 0 < size <= MAX_INPUT:
                raise ValueError()
            args = json.loads(self.rfile.read(size))
            if type(args) is not dict:
                raise ValueError()
            required_keys = {"id", "role", "prompt"}
            allowed_keys = required_keys | {"models", "token_limit"}
            if not required_keys.issubset(args) or not set(args).issubset(allowed_keys):
                raise ValueError()
            if any(type(args[k]) is not str for k in ("id", "role", "prompt")):
                raise ValueError()
            run_id, role, prompt = args["id"], args["role"], args["prompt"]
            if not RUN_ID.fullmatch(run_id) or role not in ROLES or not prompt.strip() or "\0" in prompt:
                raise ValueError()
            if len(prompt.encode("utf-8")) > MAX_PROMPT_BYTES:
                raise ValueError()
            models = model_control.validate_models(role, args["models"]) if "models" in args else None
            if os.getenv("AITOWN_AGENTS_ENABLED") == "1" and models is None:
                raise ValueError("agent runtime requires an explicit model")
            token_limit = None
            if "token_limit" in args:
                token_limit = args["token_limit"]
                if type(token_limit) is not int or not 1 <= token_limit <= MAX_TOKEN_LIMIT:
                    raise ValueError()
            fp_payload = [role, prompt]
            if models is not None:
                fp_payload.append(model_control.fingerprint_models(models))
            if token_limit is not None:
                fp_payload.append(["token_limit", token_limit])
            fingerprint = hashlib.sha256(json.dumps(fp_payload).encode()).hexdigest()
        except (ValueError, OSError):
            self.reply(400)
            return
        with LOCK:
            if DRAINING.is_set() or PENDING_CLEANUP:
                self.reply(503)
                return
            old = load(run_id)
            if old:
                if old["fingerprint"] == fingerprint:
                    self.reply(200, old["result"])
                else:
                    self.reply(409)
                return
            if len(ACTIVE) >= CONCURRENCY or TEST_ACTIVE:
                self.reply(429)
                return
            stopped = threading.Event()
            queued = receipt("running")
            store(run_id, fingerprint, queued)
            ACTIVE[run_id] = stopped
            threading.Thread(target=run, args=(run_id, role, prompt, fingerprint, stopped, models, token_limit), daemon=True).start()
        self.reply(202, queued)

    def test_models(self):
        global LAST_TEST_AT, TEST_ACTIVE
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if not 0 < size <= 8192:
                raise ValueError("invalid body size")
            args = json.loads(self.rfile.read(size))
            if type(args) is not dict or set(args) != {"role", "models"} or type(args["role"]) is not str:
                raise ValueError("invalid request body")
            role = args["role"]
            if role not in ROLES:
                raise ValueError("unknown role")
            models = model_control.validate_models(role, args["models"])
        except (ValueError, OSError) as exc:
            self.reply(400, {"error": str(exc)})
            return
        with LOCK:
            if DRAINING.is_set() or PENDING_CLEANUP:
                self.reply(503, {"error_kind": "unavailable"})
                return
            if len(ACTIVE) >= CONCURRENCY:
                self.reply(409, {"error_kind": "busy"})
                return
            now = time.monotonic()
            if TEST_ACTIVE:
                self.reply(409, {"error_kind": "busy"})
                return
            if LAST_TEST_AT > 0 and (now - LAST_TEST_AT) < TEST_COOLDOWN_SECONDS:
                self.reply(429, {"error_kind": "rate_limited"})
                return
            TEST_ACTIVE = True
            LAST_TEST_AT = now
        try:
            report = model_control.test_models(role, models, HOME, environment(), PROFILES)
            self.reply(200, report)
        finally:
            with LOCK:
                TEST_ACTIVE = False

    def do_GET(self):
        if self.path.startswith("/runs/") and self.path.endswith("/trace"):
            self.trace()
            return
        if self.path == "/models":
            catalog, _ = CATALOG_CACHE.get(HOME, environment(), refresh=False)
            self.reply(200, catalog)
            return
        self.item(False)

    def do_DELETE(self):
        self.item(True)

    def trace(self):
        run_id = self.path.removeprefix("/runs/").removesuffix("/trace")
        if not RUN_ID.fullmatch(run_id):
            self.reply(404)
            return
        with LOCK:
            is_active = run_id in ACTIVE
            old = load(run_id)
        saved = run_trace.load_trace(STATE, run_id)
        if not is_active and old is None and saved is None:
            self.reply(404)
            return
        diag = read_stderr(run_id)
        if is_active:
            payload = run_trace.build_trace(HOME / "profiles" / run_id, live=True, diagnostics=diag)
            self.reply(200, payload)
            return
        if saved is not None:
            saved["live"] = False
            if diag and not saved.get("diagnostics"):
                saved["diagnostics"] = diag
            self.reply(200, saved)
            return
        self.reply(200, {
            "live": False,
            "available": bool(diag),
            "truncated": False,
            "steps": [],
            "diagnostics": diag,
        })

    def item(self, stop):
        run_id = self.path.removeprefix("/runs/")
        if not self.path.startswith("/runs/") or not RUN_ID.fullmatch(run_id):
            self.reply(404)
            return
        with LOCK:
            old = load(run_id)
            if stop and run_id in ACTIVE:
                ACTIVE[run_id].set()
        if old is None:
            self.reply(404)
        else:
            self.reply(200, old["result"])


class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True
    request_queue_size = 16


def main():
    if not 30 <= TIMEOUT <= 7200 or not 1 <= CONCURRENCY <= 16:
        raise SystemExit("invalid Hermes runner limits")
    signal.signal(signal.SIGTERM, lambda *_: DRAINING.set())
    signal.signal(signal.SIGINT, lambda *_: DRAINING.set())
    os.umask(0o077)
    STATE.mkdir(mode=0o700, parents=True, exist_ok=True)
    with (STATE / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        with LOCK:
            PENDING_CLEANUP.clear()
            for entry in STATE.glob("*.json"):
                run_id = entry.stem
                if RUN_ID.fullmatch(run_id):
                    previous = load(run_id)
                    if previous["result"]["state"] == "running":
                        PENDING_CLEANUP[run_id] = previous["fingerprint"]
        if PENDING_CLEANUP and not clean_pending():
            threading.Thread(target=retry_cleanup, daemon=True).start()
        if SOCKET.exists():
            if not stat.S_ISSOCK(SOCKET.lstat().st_mode):
                raise SystemExit("runner socket path is occupied")
            SOCKET.unlink()
        with Server(str(SOCKET), Handler) as server:
            os.chmod(SOCKET, 0o600)
            server.timeout = 0.25
            while not DRAINING.is_set():
                server.handle_request()
            # Keep the process alive until launchers have cleaned up and saved their receipts.
            while True:
                with LOCK:
                    if not ACTIVE:
                        break
                time.sleep(0.25)


if __name__ == "__main__":
    main()
