#!/usr/bin/env python3
"""Unit and integration tests for model_control.py, aitown-hermes-role.py, and dispatcher-runner.py.

Run with PyYAML available:

    uv run --no-project --with PyYAML==6.0.3 python3 nodes/bright/images/hermes/test_model_control.py
"""

from __future__ import annotations

import http.client
import importlib.util
import json
import os
import socket
import socketserver
import stat
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from unittest import mock

import yaml

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[3]
sys.path.insert(0, str(HERE))
import model_control  # noqa: E402


def load_module(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class FakeCatalogHandler(BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def do_GET(self):
        if self.path == "/zai/models":
            body = json.dumps({
                "data": [
                    {"id": "glm-5.4", "name": "GLM 5.4"},
                    {"id": "glm-5.5", "name": "GLM 5.5"},
                    {"id": "not-glm-model", "name": "Other"},
                ]
            }).encode()
        elif self.path == "/minimax/anthropic/v1/models":
            body = json.dumps({
                "data": [
                    {"id": "MiniMax-M4", "name": "MiniMax M4"},
                    {"id": "MiniMax-M4-hidden", "hidden": True},
                ]
            }).encode()
        elif self.path == "/kilo/models":
            body = json.dumps({
                "data": [
                    {"id": "xiaomi/mimo-v2.6-pro", "name": "MiMo v2.6 Pro"},
                    {"id": "qwen/qwen3.8-flash", "name": "Qwen 3.8 Flash"},
                    {"id": "openai/gpt-5", "name": "Blocked Owner"},
                    {"id": "anthropic/claude-opus", "name": "Blocked Owner"},
                    {"id": "google/gemini-3-flash", "name": "Gemini 3 Flash"},
                ]
            }).encode()
        elif self.path == "/down/models":
            self.send_response(503)
            self.end_headers()
            self.wfile.write(b"raw upstream secret body")
            return
        else:
            self.send_response(404)
            self.end_headers()
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


FAKE_HERMES_CLI = '''#!/usr/bin/env python3
import json, os, sys, time
from pathlib import Path

args = sys.argv[1:]
log_path = os.environ.get("FAKE_CALL_LOG")
if log_path:
    with open(log_path, "a", encoding="utf-8") as fh:
        fh.write(json.dumps(args) + "\\n")

if args[:3] == ["sessions", "delete", "--yes"]:
    sys.exit(0)

assert "--ignore-user-config" in args
assert "--ignore-rules" in args
assert args[args.index("-t") + 1] == "bot_room"
provider = args[args.index("--provider") + 1]
model = args[args.index("-m") + 1]
ledger = Path(args[args.index("--usage-file") + 1])

# Track concurrency to verify at most 2 probes run at once.
conc_dir = os.environ.get("FAKE_CONC_DIR")
marker = None
if conc_dir:
    cd = Path(conc_dir)
    marker = cd / f"p-{os.getpid()}"
    marker.write_text("1")
    active = len(list(cd.glob("p-*")))
    max_file = cd / "max"
    prev = int(max_file.read_text()) if max_file.exists() else 0
    if active > prev:
        max_file.write_text(str(active))

try:
    modes = json.loads(os.environ.get("FAKE_PROBE_MODES", "{}"))
    mode = modes.get(model, "ok")
    if mode == "delay_ok":
        time.sleep(0.25)
        ledger.write_text(json.dumps({
            "completed": True, "failed": False, "api_calls": 1,
            "provider": provider, "model": model, "session_id": f"sess-{model}",
        }))
        sys.exit(0)
    if mode == "ok":
        ledger.write_text(json.dumps({
            "completed": True, "failed": False, "api_calls": 1,
            "provider": provider, "model": model, "session_id": f"sess-{model}",
        }))
        sys.exit(0)
    if mode == "mismatch_model":
        ledger.write_text(json.dumps({
            "completed": True, "failed": False, "api_calls": 1,
            "provider": provider, "model": "some-other-model", "session_id": "sess-mis",
        }))
        sys.exit(0)
    if mode == "quota":
        ledger.write_text(json.dumps({
            "completed": False, "failed": True,
            "failure_reason": "rate_limit",
            "failure_resets_at": int(time.time()) + 3600,
            "session_id": "sess-quota",
        }))
        sys.exit(2)
    if mode == "login":
        ledger.write_text(json.dumps({
            "completed": False, "failed": True,
            "failure_reason": "auth_permanent",
        }))
        sys.exit(2)
    if mode == "unknown_model":
        ledger.write_text(json.dumps({
            "completed": False, "failed": True,
            "failure_reason": "model_entitlement",
        }))
        sys.exit(2)
    if mode == "sleep":
        time.sleep(10)
        sys.exit(0)
    sys.stderr.write("do not leak this raw error")
    ledger.write_text(json.dumps({"completed": False, "failed": True, "failure_reason": "server_error"}))
    sys.exit(2)
finally:
    if marker is not None:
        marker.unlink(missing_ok=True)
'''


FAKE_HERMES_PY = '''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path

code = sys.argv[2]
if "provider_model_ids" in code:
    provider = sys.argv[3]
    home = Path(os.environ["HERMES_HOME"])
    assert home.is_dir(), "must receive root HERMES_HOME"
    if provider == "openai-codex":
        print(json.dumps([
            "gpt-6.3-astra",
            "gpt-6.3-astra-900k",
            "gpt-6.2-astra",
            "gpt-6.2-astra-900k",
            "bad model!",
        ]))
    elif provider == "claude-subscription-directsdk-experimental":
        print(json.dumps([
            "claude-sonnet-5-6",
            "claude-sonnet-5-6[1m]",
            "claude-opus-5-6[1m]",
            "claude-haiku-5-5[1m]",
        ]))
    else:
        sys.exit(1)
elif "limit_state" in code:
    provider = sys.argv[3]
    model = sys.argv[4]
    raw = os.environ.get("FAKE_LIMIT_STATE", "{}")
    table = json.loads(raw)
    print(json.dumps(table.get(f"{provider}:{model}")))
else:
    sys.exit(1)
'''


class NoSandboxBroker(BaseHTTPRequestHandler):
    """A broker with no sandbox: every removal is confirmed."""

    def do_DELETE(self):
        self.send_response(404)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, *_args):
        pass

    def address_string(self):
        return "broker"


class ModelControlTest(unittest.TestCase):
    def test_runtime_never_forwards_claude_config_and_disables_plugin(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            legacy = str(root / "claude")
            env = {"HERMES_HOME": str(root), "AITOWN_AGENTS_ENABLED": "1", "CLAUDE_CONFIG_DIR": legacy,
                   "CLAUDE_CODE_OAUTH_TOKEN": "fixture", "ANTHROPIC_TOKEN": "fixture",
                   "CLAUDE_SUBSCRIPTION_DIRECTSDK_CONFIG_DIR": legacy, "ANTHROPIC_API_KEY": "fixture",
                   "ANTHROPIC_BASE_URL": "https://example.com"}
            with mock.patch.dict(os.environ, env, clear=True):
                runner = load_module("coordinator_runner_env", HERE / "dispatcher-runner.py")
                launcher = load_module("coordinator_role_env", HERE / "aitown-hermes-role.py")
                self.assertNotIn("CLAUDE_CONFIG_DIR", runner.environment())
                self.assertNotIn("CLAUDE_CONFIG_DIR", launcher.run_environment(env, root, root / "run", "architect-lead", "a" * 26))
                self.assertNotIn("CLAUDE_CONFIG_DIR", model_control._hermes_subprocess_env(root, env))
                for key in ("CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_TOKEN", "CLAUDE_SUBSCRIPTION_DIRECTSDK_CONFIG_DIR", "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"):
                    self.assertNotIn(key, runner.environment())
                    self.assertNotIn(key, launcher.run_environment(env, root, root / "run", "architect-lead", "a" * 26))
                    self.assertNotIn(key, model_control._hermes_subprocess_env(root, env))
                profile = (ROOT / "factory/profiles/architect-lead/config.yaml").read_text(encoding="utf-8")
                cfg = yaml.safe_load(model_control.render_config(profile, "lead", [{"provider": "zai", "model": "glm-5.4"}]))
                self.assertNotIn(model_control.CLAUDE_PROVIDER, cfg["plugins"]["enabled"])
                self.assertIn(model_control.CLAUDE_PROVIDER, cfg["plugins"]["disabled"])
            with mock.patch.dict(os.environ, {"HERMES_HOME": str(root), "CLAUDE_CONFIG_DIR": legacy}, clear=True):
                self.assertEqual(runner.environment()["CLAUDE_CONFIG_DIR"], legacy)
                self.assertEqual(launcher.run_environment(dict(os.environ), root, root / "run", "architect-lead", "a" * 26)["CLAUDE_CONFIG_DIR"], legacy)

    def test_agent_runtime_runner_refuses_legacy_models(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp) / "home"
            home.mkdir()
            sock = Path(tmp) / "runner.sock"
            env = {**os.environ, "HERMES_HOME": str(home),
                   "AITOWN_RUNNER_SOCKET": str(sock), "AITOWN_AGENTS_ENABLED": "1"}
            proc = subprocess.Popen([sys.executable, str(HERE / "dispatcher-runner.py")], env=env,
                                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            try:
                deadline = time.monotonic() + 5
                while not sock.exists() and time.monotonic() < deadline:
                    time.sleep(0.05)
                self.assertTrue(sock.exists())
                for models in (None, [{"provider": model_control.CLAUDE_PROVIDER, "model": "claude-sonnet-5-6"}]):
                    body = {"id": "a" * 26, "role": "lead", "prompt": "hello"}
                    if models is not None:
                        body["models"] = models
                    conn = http.client.HTTPConnection("runner", timeout=5)
                    conn.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                    conn.sock.connect(str(sock))
                    try:
                        conn.request("POST", "/runs", json.dumps(body), {"Content-Type": "application/json"})
                        response = conn.getresponse()
                        self.assertEqual(response.status, 400)
                        response.read()
                    finally:
                        conn.close()
            finally:
                proc.terminate()
                proc.wait(timeout=10)

    def test_agent_runtime_rejects_claude_and_keeps_other_models(self):
        claude = [{"provider": model_control.CLAUDE_PROVIDER, "model": "claude-sonnet-5-6"}]
        glm = [{"provider": "zai", "model": "glm-5.4"}]
        with mock.patch.dict(os.environ, {"AITOWN_AGENTS_ENABLED": "1"}):
            with self.assertRaises(ValueError):
                model_control.validate_models("lead", claude)
            self.assertEqual(model_control.validate_models("lead", glm), glm)
        with mock.patch.dict(os.environ, {"AITOWN_AGENTS_ENABLED": "0"}):
            self.assertEqual(model_control.validate_models("lead", claude), claude)

    def test_validation_rules(self):
        self.assertEqual(len(model_control.validate_models("lead", [
            {"provider": model_control.CLAUDE_PROVIDER, "model": "claude-sonnet-5-6"},
            {"provider": "openai-codex", "model": "gpt-6.3-astra-900k"},
            {"provider": "minimax", "model": "MiniMax-M4"},
        ])), 3)
        # The first choice of the Lead with the agent runtime.
        self.assertEqual(len(model_control.validate_models("lead", [{"provider": "zai", "model": "glm-5.4"}])), 1)
        self.assertEqual(len(model_control.validate_models("reviewer", [
            {"provider": "zai", "model": "glm-5.4"},
            {"provider": "kilo", "model": "deepseek/deepseek-r2"},
        ])), 2)

        invalid_cases = [
            ("unknown", [{"provider": "zai", "model": "glm-5.4"}]),
            ("lead", []),
            ("lead", [{"provider": "minimax", "model": f"MiniMax-M{i}"} for i in range(5)]),
            ("lead", [{"provider": "kilo", "model": "qwen/qwen3.8-flash"}]),
            ("engineer", [{"provider": "zai", "model": "glm-5.4"}]),
            ("lead", [{"provider": model_control.CLAUDE_PROVIDER, "model": "claude-sonnet-5-6[1m]"}]),
            ("engineer", [{"provider": "kilo", "model": "qwen/qwen3.8-flash"}]),
            ("reviewer", [{"provider": "openai-codex", "model": "gpt-6.3-astra"}]),
            ("reviewer", [{"provider": model_control.CLAUDE_PROVIDER, "model": "claude-sonnet-5-6"}]),
            ("reviewer", [{"provider": "zai", "model": "not-glm"}]),
            ("reviewer", [{"provider": "kilo", "model": "openai/gpt-5"}]),
            ("reviewer", [{"provider": "kilo", "model": "xiaomi"}]),
            ("reviewer", [{"provider": "kilo", "model": "xiaomi/"}]),
            ("reviewer", [{"provider": "zai", "model": "glm-5.4"}, {"provider": "zai", "model": "GLM-5.4"}]),
            ("engineer", [{"provider": "minimax", "model": "bad model"}]),
            ("engineer", [{"provider": "minimax", "model": "MiniMax-M4", "extra": "x"}]),
            ("engineer", None),
        ]
        for role, payload in invalid_cases:
            with self.assertRaises(ValueError, msg=f"{role}: {payload!r}"):
                model_control.validate_models(role, payload)

    def test_render_config_replaces_only_model_fields(self):
        cases = {
            "architect-lead": [
                {"provider": "minimax", "model": "MiniMax-M4"},
                {"provider": "openai-codex", "model": "gpt-6.3-astra"},
            ],
            "engineer": [
                {"provider": model_control.CLAUDE_PROVIDER, "model": "claude-opus-5-6"},
            ],
            "reviewer": [
                {"provider": "kilo", "model": "google/gemini-3-flash"},
                {"provider": "zai", "model": "glm-5.5"},
            ],
        }
        for profile, override in cases.items():
            src_path = ROOT / "factory" / "profiles" / profile / "config.yaml"
            raw = src_path.read_text(encoding="utf-8")
            original = yaml.safe_load(raw)
            rendered = model_control.render_config(raw, profile, override)
            parsed = yaml.safe_load(rendered)

            self.assertEqual(parsed["model"]["provider"], override[0]["provider"])
            self.assertEqual(parsed["model"]["default"], override[0]["model"])
            self.assertEqual(parsed["fallback_providers"], override[1:])

            orig_copy = yaml.safe_load(raw)
            orig_copy["model"].pop("provider", None)
            orig_copy["model"].pop("default", None)
            orig_copy.pop("fallback_providers", None)
            parsed_copy = yaml.safe_load(rendered)
            parsed_copy["model"].pop("provider", None)
            parsed_copy["model"].pop("default", None)
            parsed_copy.pop("fallback_providers", None)
            self.assertEqual(parsed_copy, orig_copy, f"non-model field changed for {profile}")

            self.assertEqual(parsed["approvals"], original["approvals"])
            self.assertEqual(parsed["plugins"], original["plugins"])
            self.assertEqual(parsed["terminal"], original["terminal"])
            self.assertEqual(parsed["platform_toolsets"], original["platform_toolsets"])

    def test_launcher_writes_readonly_config_only_when_overridden(self):
        role_mod = load_module("aitown_hermes_role", ROOT / "nodes/bright/images/hermes/aitown-hermes-role.py")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "root"
            (root / "profiles").mkdir(parents=True)
            role_mod.PROFILES = ROOT / "factory" / "profiles"
            fake_cli = type(sys)("hermes_cli")
            fake_rt = type(sys)("hermes_cli.gateway_runtime")
            fake_rt.discover_gateway_endpoint = lambda home, timeout=None: type("D", (), {"state": "absent"})()
            with mock.patch.dict(sys.modules, {"hermes_cli": fake_cli, "hermes_cli.gateway_runtime": fake_rt}):
                default_home = role_mod.prepare_home(root, "reviewer", "run-default")
                self.assertTrue((default_home / "config.yaml").is_symlink())
                self.assertTrue((default_home / "SOUL.md").is_symlink())

                override = [{"provider": "kilo", "model": "qwen/qwen3.8-flash"}]
                custom_home = role_mod.prepare_home(root, "reviewer", "run-custom", models=override)
                cfg_path = custom_home / "config.yaml"
                self.assertFalse(cfg_path.is_symlink())
                self.assertEqual(stat.S_IMODE(cfg_path.stat().st_mode), 0o444)
                parsed = yaml.safe_load(cfg_path.read_text(encoding="utf-8"))
                self.assertEqual(parsed["model"], {"provider": "kilo", "default": "qwen/qwen3.8-flash"})
                self.assertEqual(parsed["fallback_providers"], [])
                self.assertTrue((custom_home / "SOUL.md").is_symlink())
                self.assertTrue((custom_home / "skills").is_symlink())

    def test_catalog_real_shapes_normalization_cache_and_partial_failure(self):
        server = HTTPServer(("127.0.0.1", 0), FakeCatalogHandler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        base = f"http://127.0.0.1:{server.server_address[1]}"
        try:
            with tempfile.TemporaryDirectory() as tmp:
                tmp_path = Path(tmp)
                home = tmp_path / "home"
                home.mkdir()
                fake_py = tmp_path / "fake-python"
                fake_py.write_text(FAKE_HERMES_PY, encoding="utf-8")
                fake_py.chmod(0o755)

                # Real node auth.json shape: providers is empty, login lives in credential_pool.
                (home / "auth.json").write_text(json.dumps({
                    "providers": {},
                    "credential_pool": {
                        "openai-codex": [{"id": "c1", "access_token": "codex-fixture-token"}],
                    },
                }))
                (home / "claude").mkdir()
                (home / "claude" / ".credentials.json").write_text("{}")

                env = {
                    "CLAUDE_CONFIG_DIR": str(home / "claude"),
                    "GLM_BASE_URL": base + "/zai",
                    "ZAI_API_KEY": "fixture-zai",
                    "MINIMAX_BASE_URL": base + "/minimax/anthropic",
                    "MINIMAX_API_KEY": "fixture-minimax",
                    "KILOCODE_BASE_URL": base + "/kilo",
                    "KILOCODE_API_KEY": "fixture-kilo",
                }
                cache = model_control.CatalogCache(ttl=3600, cooldown=15)
                cat, limited = cache.get(home, env, refresh=False, python_cmd=str(fake_py), timeout=5)
                self.assertFalse(limited)
                self.assertFalse(cat["cached"])
                by_p = {p["provider"]: p for p in cat["providers"]}

                # Codex hides -900k variants and invalid ids.
                self.assertEqual([m["id"] for m in by_p["openai-codex"]["models"]], ["gpt-6.2-astra", "gpt-6.3-astra"])
                # Claude strips [1m] suffix and deduplicates.
                self.assertEqual(
                    [m["id"] for m in by_p[model_control.CLAUDE_PROVIDER]["models"]],
                    ["claude-haiku-5-5", "claude-opus-5-6", "claude-sonnet-5-6"],
                )
                # Direct gateway endpoints still work and filter properly.
                self.assertEqual([m["id"] for m in by_p["zai"]["models"]], ["glm-5.4", "glm-5.5"])
                self.assertEqual([m["id"] for m in by_p["minimax"]["models"]], ["MiniMax-M4"])
                self.assertEqual(
                    [m["id"] for m in by_p["kilo"]["models"]],
                    ["google/gemini-3-flash", "qwen/qwen3.8-flash", "xiaomi/mimo-v2.6-pro"],
                )

                # Cache hit returns cached: true.
                cat2, limited2 = cache.get(home, env, refresh=False, python_cmd=str(fake_py), timeout=5)
                self.assertTrue(cat2["cached"])
                self.assertFalse(limited2)

                # Manual refresh works once; partial failure does not break others.
                env_partial = {**env, "GLM_BASE_URL": base + "/down"}
                cat3, limited3 = cache.get(home, env_partial, refresh=True, python_cmd=str(fake_py), timeout=5)
                self.assertFalse(limited3)
                by_p3 = {p["provider"]: p for p in cat3["providers"]}
                self.assertFalse(by_p3["zai"]["ok"])
                self.assertEqual(by_p3["zai"]["error_kind"], "unavailable")
                self.assertNotIn("secret", json.dumps(cat3).lower())
                self.assertTrue(by_p3["kilo"]["ok"])

                # Second immediate manual refresh is rate limited.
                _, limited4 = cache.get(home, env_partial, refresh=True, python_cmd=str(fake_py), timeout=5)
                self.assertTrue(limited4)

                # Missing Codex pool login reports login.
                (home / "auth.json").write_text(json.dumps({"providers": {}, "credential_pool": {}}))
                cat_no_login = model_control.fetch_catalog(home, env, python_cmd=str(fake_py), timeout=5)
                codex = next(p for p in cat_no_login["providers"] if p["provider"] == "openai-codex")
                self.assertFalse(codex["ok"])
                self.assertEqual(codex["error_kind"], "login")
        finally:
            server.shutdown()
            server.server_close()

    def test_probe_flags_mismatch_cooldown_concurrency_and_session_cleanup(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            home = tmp_path / "home"
            home.mkdir()
            conc_dir = tmp_path / "conc"
            conc_dir.mkdir()
            call_log = tmp_path / "calls.log"
            fake_bin = tmp_path / "fake-hermes"
            fake_bin.write_text(FAKE_HERMES_CLI, encoding="utf-8")
            fake_bin.chmod(0o755)
            fake_py = tmp_path / "fake-python"
            fake_py.write_text(FAKE_HERMES_PY, encoding="utf-8")
            fake_py.chmod(0o755)

            reset_epoch = int(time.time()) + 5400
            env = {
                "PATH": os.environ.get("PATH", ""),
                "FAKE_CALL_LOG": str(call_log),
                "FAKE_CONC_DIR": str(conc_dir),
                "FAKE_LIMIT_STATE": json.dumps({
                    "openai-codex:gpt-6.2-astra": {"scope": "account", "resets_at": reset_epoch},
                }),
                "FAKE_PROBE_MODES": json.dumps({
                    "gpt-6.3-astra": "delay_ok",
                    "MiniMax-M4": "mismatch_model",
                    "claude-sonnet-5-6": "unknown_model",
                }),
            }
            report = model_control.test_models(
                "engineer",
                [
                    {"provider": "openai-codex", "model": "gpt-6.3-astra"},
                    {"provider": "openai-codex", "model": "gpt-6.2-astra"},
                    {"provider": "minimax", "model": "MiniMax-M4"},
                    {"provider": model_control.CLAUDE_PROVIDER, "model": "claude-sonnet-5-6"},
                ],
                home,
                env,
                hermes_cmd=str(fake_bin),
                python_cmd=str(fake_py),
                timeout=5,
            )
            self.assertFalse(report["all_ok"])
            statuses = [r["status"] for r in report["results"]]
            self.assertEqual(statuses, ["ok", "quota", "unavailable", "unknown_model"])
            self.assertEqual(report["results"][1].get("retry_at"), reset_epoch)

            calls = [json.loads(line) for line in call_log.read_text().splitlines()]
            # Cooled-down gpt-6.2-astra must not invoke Hermes CLI; session deletes run for returned session_ids.
            self.assertFalse(any("gpt-6.2-astra" in c for c in calls))
            self.assertTrue(any(c[:4] == ["sessions", "delete", "--yes", "sess-gpt-6.3-astra"] for c in calls))
            self.assertTrue(any(c[:4] == ["sessions", "delete", "--yes", "sess-mis"] for c in calls))
            max_conc = int((conc_dir / "max").read_text()) if (conc_dir / "max").exists() else 1
            self.assertLessEqual(max_conc, 2)

            # Timeout maps to unavailable.
            timeout_report = model_control.test_models(
                "reviewer",
                [{"provider": "zai", "model": "glm-9.9"}],
                home,
                {"PATH": os.environ.get("PATH", ""), "FAKE_PROBE_MODES": json.dumps({"glm-9.9": "sleep"})},
                hermes_cmd=str(fake_bin),
                python_cmd=str(fake_py),
                timeout=1.2,
            )
            self.assertEqual(timeout_report["results"][0]["status"], "unavailable")

    def test_runner_socket_models_endpoints_and_fingerprint(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            home = tmp_path / "home"
            state = tmp_path / "state"
            home.mkdir()
            state.mkdir()
            sock_path = tmp_path / "runner.sock"
            log_path = tmp_path / "role.log"
            fake_role = tmp_path / "fake-role"
            fake_role.write_text(f'''#!/usr/bin/env python3
import json, sys
from pathlib import Path
args = sys.argv[1:]
models_content = None
if "--models-file" in args:
    idx = args.index("--models-file")
    models_content = json.loads(Path(args[idx + 1]).read_text())
ledger = Path(args[args.index("--usage-file") + 1])
ledger.write_text(json.dumps({{"api_calls": 1, "input_tokens": 10, "output_tokens": 5, "provider": "zai", "model": "glm-5.5", "completed": True}}))
with open({str(log_path)!r}, "a") as f:
    f.write(json.dumps({{"argv": args, "models": models_content}}) + "\\n")
print("ok")
''', encoding="utf-8")
            fake_role.chmod(0o755)
            fake_hermes = tmp_path / "fake-hermes"
            fake_hermes.write_text(FAKE_HERMES_CLI, encoding="utf-8")
            fake_hermes.chmod(0o755)

            env = {
                **os.environ,
                "HERMES_HOME": str(home),
                "AITOWN_RUNNER_STATE": str(state),
                "AITOWN_RUNNER_SOCKET": str(sock_path),
                "AITOWN_SANDBOX_BROKER_SOCKET": str(tmp_path / "broker.sock"),
                "AITOWN_HERMES_ROLE_COMMAND": str(fake_role),
                "AITOWN_PROFILES_DIR": str(ROOT / "factory" / "profiles"),
                "AITOWN_HERMES_TEST_COMMAND": str(fake_hermes),
                "AITOWN_MODEL_TEST_COOLDOWN": "0.1",
            }
            broker = socketserver.ThreadingUnixStreamServer(str(tmp_path / "broker.sock"), NoSandboxBroker)
            threading.Thread(target=broker.serve_forever, daemon=True).start()
            self.addCleanup(broker.server_close)
            self.addCleanup(broker.shutdown)
            proc = subprocess.Popen(
                [sys.executable, str(HERE / "dispatcher-runner.py")],
                env=env,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.PIPE,
            )
            try:
                deadline = time.monotonic() + 5
                while not sock_path.exists() and time.monotonic() < deadline:
                    time.sleep(0.05)
                self.assertTrue(sock_path.exists(), "runner socket did not start")

                def call(method: str, path: str, body=None):
                    conn = http.client.HTTPConnection("runner", timeout=10)
                    conn.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                    conn.sock.settimeout(10)
                    conn.sock.connect(str(sock_path))
                    try:
                        data = json.dumps(body) if body is not None else None
                        headers = {"Content-Type": "application/json"} if body is not None else {}
                        conn.request(method, path, data, headers)
                        resp = conn.getresponse()
                        raw = resp.read()
                        return resp.status, json.loads(raw) if raw else None
                    finally:
                        conn.close()

                r1 = "a" * 26
                status, _ = call("POST", "/runs", {"id": r1, "role": "engineer", "prompt": "hello"})
                self.assertEqual(status, 202)
                for _ in range(50):
                    st, body = call("GET", f"/runs/{r1}")
                    if st == 200 and body["state"] != "running":
                        break
                    time.sleep(0.05)
                self.assertEqual(body["state"], "succeeded")

                self.assertEqual(call("POST", "/runs", {
                    "id": "b" * 26, "role": "reviewer", "prompt": "hi",
                    "models": [{"provider": "openai-codex", "model": "gpt-6.3-astra"}],
                })[0], 400)
                self.assertEqual(call("POST", "/runs", {
                    "id": "b" * 26, "role": "reviewer", "prompt": "hi", "models": None,
                })[0], 400)

                r2_lead = "e" * 26
                lead_a = [{"provider": "minimax", "model": "MiniMax-M4"}]
                lead_b = [{"provider": "openai-codex", "model": "gpt-6.3-astra"}]
                self.assertEqual(call("POST", "/runs", {"id": r2_lead, "role": "engineer", "prompt": "go", "models": lead_a})[0], 202)
                for _ in range(50):
                    st, body = call("GET", f"/runs/{r2_lead}")
                    if st == 200 and body["state"] != "running":
                        break
                    time.sleep(0.05)
                self.assertEqual(body["state"], "succeeded")
                self.assertEqual(call("POST", "/runs", {"id": r2_lead, "role": "engineer", "prompt": "go", "models": lead_a})[0], 200)
                self.assertEqual(call("POST", "/runs", {"id": r2_lead, "role": "engineer", "prompt": "go", "models": lead_b})[0], 409)
                self.assertEqual(call("POST", "/runs", {"id": r2_lead, "role": "engineer", "prompt": "go"})[0], 409)

                entries = [json.loads(line) for line in log_path.read_text().splitlines()]
                self.assertIsNone(entries[0]["models"])
                self.assertEqual(entries[1]["models"], lead_a)

                st, catalog = call("GET", "/models")
                self.assertEqual(st, 200)
                self.assertEqual(len(catalog["providers"]), 5)

                self.assertEqual(call("POST", "/models/test", {
                    "role": "reviewer", "models": [{"provider": "openai-codex", "model": "gpt-6.3-astra"}],
                })[0], 400)
            finally:
                proc.terminate()
                proc.wait(timeout=5)


if __name__ == "__main__":
    unittest.main()
