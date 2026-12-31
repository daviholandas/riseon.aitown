#!/usr/bin/env python3
"""Unit and integration tests for run_trace.py, aitown-hermes-role.py, and dispatcher-runner.py tracing.

Run: python3 nodes/bright/images/hermes/test_run_trace.py
"""

import http.client
import importlib.util
import json
import os
import socket
import socketserver
import sqlite3
import stat
import sys
import tempfile
import threading
import time
import types
import unittest
from http.server import BaseHTTPRequestHandler
from pathlib import Path
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
if str(HERE) not in sys.path:
    sys.path.insert(0, str(HERE))

import run_trace  # noqa: E402


def _make_fake_secrets():
    """Construct synthetic secret fixtures at runtime so static secret scanners stay quiet."""
    return {
        "anthropic": "sk-" + "ant-" + "api03-" + "AbCdEf1234567890XyZ",
        "openai": "sk-" + "proj-" + "9876543210aBcDeFgHiJkLmN",
        "github": "gh" + "p_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8",
        "gh_pat": "github_" + "pat_" + "11ABCDEFG_0123456789abcdef012345",
        "aws": "AK" + "IA" + "IOSFODNN7EXAMPLE",
        "slack": "xo" + "xb-" + "1234567890-abcdef123456",
        "google": "AI" + "za" + "SyA1234567890abcdefghijklmnopqrstuv",
        "jwt": "eyJ" + "hbGciOiJIUzI1NiJ9." + "eyJ" + "zdWIiOiIxMjM0NTY3ODkwIn0." + "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
        "pem": (
            "-----BEGIN " + "PRIVATE KEY-----\n"
            "MIIEvgIBADANBgkqhkiG9w0BAQEFAASCBKgwggSkAgEA\n"
            "-----END " + "PRIVATE KEY-----"
        ),
        "pem_partial": (
            "-----BEGIN " + "RSA PRIVATE KEY-----\n"
            "MIIEowIBAAKCAQEA0123456789abcdef"
        ),
        "url_pass": "mySecretPass99",
        "env_val": "super_secret_env_value_42",
        "header_val": "bearer_token_header_value_99",
    }


def _create_synthetic_db(path: Path, *, wal: bool = False):
    conn = sqlite3.connect(str(path))
    if wal:
        conn.execute("PRAGMA journal_mode=WAL")
    conn.execute(
        """CREATE TABLE messages (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            session_id TEXT,
            role TEXT,
            content TEXT,
            tool_calls TEXT,
            tool_call_id TEXT,
            tool_name TEXT,
            timestamp REAL,
            finish_reason TEXT,
            provider TEXT,
            model TEXT
        )"""
    )
    conn.execute(
        "CREATE TABLE tool_attempts (request_row INTEGER NOT NULL, call_uid TEXT NOT NULL, attempt_uid TEXT NOT NULL)"
    )
    conn.execute(
        """CREATE TABLE session_model_usage (
            session_id TEXT,
            model TEXT,
            billing_provider TEXT,
            input_tokens INTEGER,
            output_tokens INTEGER,
            cache_read_tokens INTEGER,
            cache_write_tokens INTEGER,
            api_call_count INTEGER,
            first_seen REAL,
            last_seen REAL
        )"""
    )
    conn.commit()
    return conn


class TestRedaction(unittest.TestCase):
    def test_redacts_all_contract_patterns(self):
        sec = _make_fake_secrets()
        sample = "\n".join([
            f"anthropic={sec['anthropic']}",
            f"openai={sec['openai']}",
            f"gh={sec['github']}",
            f"pat={sec['gh_pat']}",
            f"aws={sec['aws']}",
            f"slack={sec['slack']}",
            f"google={sec['google']}",
            f"jwt={sec['jwt']}",
            sec["pem"],
            f"https://alice:{sec['url_pass']}@git.example.com/octo-org/example.git",
            f"Authorization: Bearer {sec['header_val']}",
            f"MY_API_KEY={sec['env_val']}",
            f"SERVICE_TOKEN={sec['env_val']}",
            f"APP_SECRET={sec['env_val']}",
            f"DB_PASSWORD={sec['env_val']}",
            f'{{"api_key": "{sec["env_val"]}", "input_tokens": 123, "output_tokens": 45}}',
        ])
        redacted = run_trace.redact_text(sample)
        for name, value in sec.items():
            if name == "pem_partial":
                continue
            self.assertNotIn(value, redacted, f"secret {name} leaked")
        self.assertIn("https://alice:[REDACTED]@git.example.com/octo-org/example.git", redacted)
        self.assertIn('"api_key": "[REDACTED]"', redacted)
        self.assertIn('"input_tokens": 123', redacted)
        self.assertIn('"output_tokens": 45', redacted)
        self.assertIn("api_calls=2", run_trace.redact_text("api_calls=2"))
        # Idempotent and preserves JSON quotes around secret values.
        json_sample = f'{{"secret":"{sec["github"]}"}}'
        once = run_trace.redact_text(json_sample)
        self.assertEqual(once, '{"secret":"[REDACTED]"}')
        self.assertEqual(run_trace.redact_text(once), once)

    def test_redacts_truncated_pem_block(self):
        sec = _make_fake_secrets()
        redacted = run_trace.redact_text("before\n" + sec["pem_partial"])
        self.assertNotIn("MIIEowIBAAKCAQEA0123456789abcdef", redacted)
        self.assertIn(run_trace.REDACTED, redacted)

    def test_secret_split_across_middle_truncation_boundary_does_not_leak(self):
        sec = _make_fake_secrets()
        token = sec["github"]
        for limit in (run_trace.MAX_COMMAND_BYTES, run_trace.MAX_OUTPUT_BYTES):
            with self.subTest(limit=limit):
                # Place the secret right across the middle cut point (head_budget).
                total_len = limit + 2000
                pad_left = (total_len // 2) - (len(token) // 2)
                raw = ("a" * pad_left) + token + ("b" * (total_len - pad_left - len(token)))
                sanitized, truncated = run_trace.sanitize_field(raw, limit)
                self.assertTrue(truncated)
                self.assertLessEqual(len(sanitized.encode("utf-8")), limit)
                # Neither the secret nor any substantial prefix/suffix of it may appear.
                self.assertNotIn(token, sanitized)
                self.assertNotIn(token[:12], sanitized)
                self.assertNotIn(token[-12:], sanitized)

    def test_secret_split_across_stderr_cap_does_not_leak(self):
        sec = _make_fake_secrets()
        token = sec["anthropic"]
        pad_len = run_trace.MAX_STDERR_BYTES - 8
        raw = (b"fixture diagnostic\n" + b"x" * pad_len)[:pad_len] + token.encode("utf-8") + b"\ntail"
        cleaned = run_trace.sanitize_stderr(raw, run_trace.MAX_STDERR_BYTES)
        self.assertLessEqual(len(cleaned.encode("utf-8")), run_trace.MAX_STDERR_BYTES)
        self.assertTrue(cleaned.startswith("fixture diagnostic\n"))
        self.assertNotIn(token, cleaned)
        self.assertNotIn(token[:10], cleaned)

    def test_middle_truncation_preserves_valid_utf8(self):
        text = "á" * 10000
        out, cut = run_trace.truncate_middle_utf8(text, run_trace.MAX_COMMAND_BYTES)
        self.assertTrue(cut)
        self.assertLessEqual(len(out.encode("utf-8")), run_trace.MAX_COMMAND_BYTES)
        self.assertIn("[... truncated ...]", out)
        self.assertNotIn("\ufffd", out)


class TestStateDBAndLogs(unittest.TestCase):
    def test_reads_live_wal_state_db_without_blocking_writer(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp) / "profile"
            home.mkdir()
            db_path = home / "state.db"
            sec = _make_fake_secrets()
            writer = _create_synthetic_db(db_path, wal=True)
            try:
                now = 1767000000.0
                calls = json.dumps([
                    {
                        "id": "call_1",
                        "function": {
                            "name": "terminal",
                            "arguments": json.dumps({"command": f"TOKEN={sec['env_val']} echo hi"}),
                        },
                    },
                    {
                        "id": "call_2",
                        "function": {
                            "name": "read_file",
                            "arguments": json.dumps({"path": "README.md"}),
                        },
                    },
                ])
                writer.execute(
                    "INSERT INTO messages (role, content, tool_calls, timestamp, provider, model) VALUES (?,?,?,?,?,?)",
                    ("assistant", "Checking repo", calls, now, "anthropic", "claude-sonnet"),
                )
                writer.execute(
                    "INSERT INTO messages (role, content, tool_call_id, tool_name, timestamp) VALUES (?,?,?,?,?)",
                    ("tool", json.dumps({"output": f"ok {sec['github']}", "exit_code": 0}), "call_1", "terminal", now + 1),
                )
                # Unknown exit_code must be omitted (never a false 0).
                writer.execute(
                    "INSERT INTO messages (role, content, tool_call_id, tool_name, timestamp) VALUES (?,?,?,?,?)",
                    ("tool", "plain text without exit code", "call_2", "read_file", now + 2),
                )
                writer.execute(
                    "INSERT INTO tool_attempts VALUES (?,?,?)", (1, "call_1", "attempt_1"),
                )
                writer.execute(
                    "INSERT INTO session_model_usage VALUES (?,?,?,?,?,?,?,?,?,?)",
                    ("sess-1", "claude-sonnet", "anthropic", 100, 50, 20, 10, 1, now, now + 3),
                )
                writer.commit()

                # Write another row while leaving writer open in WAL mode.
                writer.execute(
                    "INSERT INTO messages (role, content, timestamp, finish_reason) VALUES (?,?,?,?)",
                    ("assistant", f"Final answer {sec['openai']}", now + 4, "stop"),
                )
                writer.commit()

                trace = run_trace.build_trace(home, live=True)
                self.assertTrue(trace["live"])
                self.assertTrue(trace["available"])
                serialized = json.dumps(trace)
                self.assertNotIn(sec["env_val"], serialized)
                self.assertNotIn(sec["github"], serialized)
                self.assertNotIn(sec["openai"], serialized)

                steps = trace["steps"]
                model_steps = [s for s in steps if s["kind"] == "model"]
                self.assertEqual(len(model_steps), 1)
                self.assertEqual(model_steps[0]["input_tokens"], 130)
                self.assertEqual(model_steps[0]["output_tokens"], 50)

                term_steps = [s for s in steps if s.get("tool") == "terminal"]
                self.assertEqual(len(term_steps), 1)
                self.assertEqual(term_steps[0]["exit_code"], 0)
                self.assertEqual(term_steps[0]["duration_ms"], 1000)

                read_steps = [s for s in steps if s.get("tool") == "read_file"]
                self.assertEqual(len(read_steps), 1)
                self.assertTrue(all(s.get("tool") for s in steps if s["kind"] == "tool"), steps)
                self.assertNotIn("exit_code", read_steps[0], "unknown exit_code must be omitted")

                messages = [s for s in steps if s["kind"] == "message"]
                self.assertGreaterEqual(len(messages), 2)
                self.assertIn("Final answer [REDACTED]", messages[-1]["output"])
            finally:
                writer.close()

    def test_real_fallback_chain_names_both_providers_once(self):
        """The lines Hermes 1.1.1 wrote when Claude hit its quota, Codex had no login and MiniMax answered."""
        failed = ("2026-12-30 10:00:01,149 WARNING agent.conversation_loop: API call failed (attempt 1/1) "
                  "error_type=RateLimitError provider=anthropic model=claude-sonnet-5-6 summary=HTTP 429: rate_limit_error")
        skipped = "2026-12-30 10:00:01,181 WARNING agent.chat_completion_helpers: Fallback to openai-codex failed: provider not configured"
        with tempfile.TemporaryDirectory() as tmp:
            logs = Path(tmp) / "logs"
            logs.mkdir()
            (logs / "agent.log").write_text("\n".join([
                failed, skipped,
                "2026-12-30 10:00:01,298 INFO agent.chat_completion_helpers: Fallback activated: claude-sonnet-5-6 → MiniMax-M4 (minimax)",
                "2026-12-30 10:00:01,386 INFO agent.conversation_loop: API call #1: model=MiniMax-M4 provider=minimax in=120 out=40 total=160 latency=0.1s",
            ]) + "\n", encoding="utf-8")
            (logs / "errors.log").write_text(failed + "\n" + skipped + "\n", encoding="utf-8")
            steps = run_trace.build_trace(Path(tmp), live=False)["steps"]
        self.assertEqual([s["title"] for s in steps], [
            "Falha na chamada ao modelo", "Falha ao trocar de provedor", "Troca de provedor", "Chamada ao modelo"])
        self.assertIn("anthropic/claude-sonnet-5-6 -> minimax/MiniMax-M4", steps[2]["output"])
        self.assertIn("429", steps[2]["output"])

    def test_parses_fallback_provider_switch_with_reason_and_deduplicates(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp) / "profile"
            logs = home / "logs"
            logs.mkdir(parents=True)
            sec = _make_fake_secrets()
            (logs / "agent.log").write_text(
                "\n".join([
                    f"2026-12-30 10:00:01,100 WARNING agent.conversation_loop: API call failed (attempt 1/3, not retryable) error_type=RateLimitError provider=anthropic model=claude-opus summary=HTTP 429 quota exceeded key={sec['anthropic']}",
                    "2026-12-30 10:00:01,250 WARNING agent.chat_completion_helpers: Profile architect-lead: claude-opus via anthropic refused for billing/credits — using fallback gpt-6.2-sol via openai-codex. Top up credits.",
                    "2026-12-30 10:00:04,300 INFO agent.conversation_loop: API call #1: model=gpt-6.2-sol provider=openai-codex in=500 out=120 total=620 latency=2.9s",
                    "2026-12-30 10:00:05,100 WARNING agent.tool_executor: Tool terminal returned error (0.28s): {\"error\": \"boom\"}",
                    "2026-12-30 10:00:06,000 INFO agent.conversation_loop: Turn ended: reason=provider_error model=gpt-6.2-sol api_calls=1/10",
                ]) + "\n",
                encoding="utf-8",
            )
            (logs / "gateway-stdio.log").write_text(
                "2026-12-30 10:00:01,300 WARNING gateway: ⚠️ Model fallback: claude-opus via anthropic could not respond (billing or quota exhausted: HTTP 429 quota exceeded); using gpt-6.2-sol via openai-codex.\n",
                encoding="utf-8",
            )
            trace = run_trace.build_trace(home, live=False)
            self.assertTrue(trace["available"])
            serialized = json.dumps(trace)
            self.assertNotIn(sec["anthropic"], serialized)

            switches = [s for s in trace["steps"] if s["kind"] == "provider_switch"]
            self.assertEqual(len(switches), 1, switches)
            self.assertEqual(switches[0]["provider"], "openai-codex")
            self.assertEqual(switches[0]["from_provider"], "anthropic")
            self.assertEqual(switches[0]["reason_class"], "quota")
            self.assertEqual(switches[0]["model"], "gpt-6.2-sol")
            self.assertIn("429", switches[0]["output"])
            self.assertIn("anthropic", switches[0]["output"])

            calls = [s for s in trace["steps"] if s["kind"] == "model"]
            self.assertEqual(len(calls), 1)
            self.assertEqual(calls[0]["duration_ms"], 2900)
            self.assertEqual(calls[0]["input_tokens"], 500)
            self.assertEqual(calls[0]["output_tokens"], 120)

            tool_errs = [s for s in trace["steps"] if s["kind"] == "tool"]
            self.assertEqual(len(tool_errs), 1)
            self.assertEqual(tool_errs[0]["status"], "failed")
            self.assertEqual(tool_errs[0]["duration_ms"], 280)

            turn_errs = [s for s in trace["steps"] if s["kind"] == "error" and "Turno encerrado" in s["title"]]
            self.assertEqual(len(turn_errs), 1)

    def test_classifies_login_and_unavailable_provider_switches(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp) / "profile"
            logs = home / "logs"
            logs.mkdir(parents=True)
            (logs / "agent.log").write_text(
                "\n".join([
                    "2026-12-30 10:00:01,100 WARNING agent.conversation_loop: API call failed (attempt 1/3) error_type=AuthenticationError provider=openai-codex model=gpt-6.2-sol summary=HTTP 401 unauthorized token expired",
                    "2026-12-30 10:00:01,200 INFO agent.chat_completion_helpers: Fallback activated: gpt-6.2-sol → MiniMax-M4 (minimax)",
                    "2026-12-30 10:00:02,100 INFO agent.conversation_loop: API call #1: model=MiniMax-M4 provider=minimax in=100 out=50 total=150 latency=1.0s",
                    "2026-12-30 10:00:10,100 WARNING agent.conversation_loop: API call failed (attempt 1/3) error_type=ServerError provider=minimax model=MiniMax-M4 summary=HTTP 503 service unavailable",
                    "2026-12-30 10:00:10,200 INFO agent.chat_completion_helpers: Fallback activated: MiniMax-M4 → claude-sonnet-5-6 (anthropic)",
                ]) + "\n",
                encoding="utf-8",
            )
            trace = run_trace.build_trace(home, live=False)
            switches = [s for s in trace["steps"] if s["kind"] == "provider_switch"]
            self.assertEqual(len(switches), 2, switches)
            self.assertEqual(switches[0]["from_provider"], "openai-codex")
            self.assertEqual(switches[0]["reason_class"], "login")
            self.assertEqual(switches[1]["from_provider"], "minimax")
            self.assertEqual(switches[1]["reason_class"], "unavailable")

    def test_sandbox_events_become_steps_and_mark_memory_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp) / "profile"
            logs = home / "logs"
            logs.mkdir(parents=True)
            (logs / "agent.log").write_text(
                "2026-12-30 10:00:01,100 INFO agent.conversation_loop: API call #1: model=gpt-6.2-sol provider=openai-codex in=500 out=120 total=620 latency=2.9s\n",
                encoding="utf-8",
            )
            (logs / run_trace.SANDBOX_LOG).write_text("\n".join([
                "not json at all",
                json.dumps({"at": "2026-12-30T10:00:02.500Z", "event": "out_of_memory", "restart": 1, "max_restarts": 2,
                            "memory_mb": 4096, "terminal": False}),
                json.dumps({"at": "2026-12-30T10:00:05.000Z", "event": "out_of_memory", "restart": 2, "max_restarts": 2,
                            "memory_mb": 4096, "terminal": False}),
                json.dumps({"no_event": True}),
                json.dumps({"at": "2026-12-30T10:00:08.000Z", "event": "out_of_memory", "terminal": True,
                            "memory_mb": 4096, "memory_restarts": 2, "message": "The sandbox ran out of memory 3 times"}),
            ]) + "\n", encoding="utf-8")
            trace = run_trace.build_trace(home, live=False)
            self.assertTrue(trace["available"])
            steps = trace["steps"]
            kinds = [s["kind"] for s in steps]
            self.assertEqual(kinds, ["model", "sandbox", "sandbox", "sandbox"], steps)
            sandbox = [s for s in steps if s["kind"] == "sandbox"]
            self.assertEqual([s["terminal"] for s in sandbox], [False, False, True])
            self.assertTrue(all(s["status"] == "failed" and s["title"] == "Ambiente de trabalho sem memória" for s in sandbox))
            self.assertIn("limite de 4 GB de memória", sandbox[0]["output"])
            self.assertIn("tentativa 1 de 2", sandbox[0]["output"])
            self.assertIn("não foi repetido", sandbox[0]["output"])
            self.assertIn("pela 3ª vez, mesmo após 2 recriações", sandbox[2]["output"])
            self.assertIn("menos paralelismo", sandbox[2]["output"])
            # The agent's English message never reaches the owner's history; only the pt-BR summary does.
            self.assertNotIn("Stop here", json.dumps(steps, ensure_ascii=False))
            self.assertTrue(run_trace.sandbox_memory_exhausted(trace))
            self.assertTrue(all(s["seq"] == i + 1 for i, s in enumerate(steps)))
            # A run that recovered (no terminal event) did not fail for memory.
            (logs / run_trace.SANDBOX_LOG).write_text(
                json.dumps({"at": "2026-12-30T10:00:02.500Z", "event": "out_of_memory", "restart": 1, "max_restarts": 2,
                            "memory_mb": 4096, "terminal": False}) + "\n", encoding="utf-8")
            recovered = run_trace.build_trace(home, live=False)
            self.assertFalse(run_trace.sandbox_memory_exhausted(recovered))
            self.assertFalse(run_trace.sandbox_memory_exhausted(None))
            # The fields survive the on-disk bounding.
            (logs / run_trace.SANDBOX_LOG).write_text(
                json.dumps({"at": "2026-12-30T10:00:08.000Z", "event": "expired", "terminal": True}) + "\n", encoding="utf-8")
            state = Path(tmp) / "state"
            self.assertTrue(run_trace.save_trace(state, "run1", run_trace.build_trace(home, live=False)))
            saved = run_trace.load_trace(state, "run1")
            expired = [s for s in saved["steps"] if s["kind"] == "sandbox"]
            self.assertEqual(expired[0]["title"], "Ambiente de trabalho expirado")
            self.assertEqual((expired[0]["event"], expired[0]["terminal"]), ("expired", True))
            self.assertFalse(run_trace.sandbox_memory_exhausted(saved))

    def test_corrupt_state_db_never_raises(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp) / "profile"
            home.mkdir()
            (home / "state.db").write_bytes(b"not a sqlite database")
            trace = run_trace.build_trace(home, live=False)
            self.assertFalse(trace["available"])
            self.assertEqual(trace["steps"], [])

    def test_step_limit_keeps_first_100_and_last_400(self):
        raw = [
            {
                "at": f"2026-12-30T10:00:00.{i % 1000:03d}Z",
                "kind": "tool",
                "status": "ok",
                "title": "Comando no terminal",
                "output": f"step-{i}",
            }
            for i in range(650)
        ]
        bounded, truncated = run_trace.bound_steps(raw)
        self.assertTrue(truncated)
        self.assertEqual(len(bounded), 500)
        self.assertEqual(bounded[0]["output"], "step-0")
        self.assertEqual(bounded[99]["output"], "step-99")
        self.assertEqual(bounded[100]["output"], "step-250")
        self.assertEqual(bounded[-1]["output"], "step-649")
        self.assertEqual([s["seq"] for s in bounded], list(range(1, 501)))

    def test_retention_age_and_total_bytes(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            now = 1767000000.0
            old = d / ("a" * 26 + ".trace.json")
            older = d / ("b" * 26 + ".trace.json")
            newer = d / ("c" * 26 + ".trace.json")
            for p, age, size in (
                (old, 31 * 86400, 100),
                (older, 2 * 86400, 1000),
                (newer, 1 * 86400, 1000),
            ):
                p.write_bytes(b"x" * size)
                os.utime(p, (now - age, now - age))
            removed = run_trace.prune_traces(d, now=now, max_age_seconds=30 * 86400, max_total_bytes=1200)
            self.assertEqual(removed, 2)
            self.assertFalse(old.exists())
            self.assertFalse(older.exists())
            self.assertTrue(newer.exists())


class TestLauncherAndRunnerIntegration(unittest.TestCase):
    def test_launcher_saves_trace_before_deleting_home_including_sigterm(self):
        spec = importlib.util.spec_from_file_location("launcher_trace_test", HERE / "aitown-hermes-role.py")
        role = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(role)
        sec = _make_fake_secrets()

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "root"
            state = Path(tmp) / "state"
            profiles = Path(tmp) / "profiles"
            for name in ("config.yaml", "SOUL.md"):
                (profiles / "engineer").mkdir(parents=True, exist_ok=True)
                (profiles / "engineer" / name).write_text("x")
            (profiles / "engineer" / "skills").mkdir()
            (root / "profiles").mkdir(parents=True)

            hermes_cli = types.ModuleType("hermes_cli")
            runtime = types.ModuleType("hermes_cli.gateway_runtime")
            start = types.ModuleType("hermes_cli.gateway_runtime_start")
            runtime.discover_gateway_endpoint = lambda home, timeout=None: types.SimpleNamespace(state="absent", reason_code=None)
            start.DAEMON_STRIPPED_ENV = ()
            start.stdio_log_size = lambda home: 0
            start.startup_failure_report = lambda *_a: "err"

            def fake_spawn(home, **_kw):
                logs = home / "logs"
                logs.mkdir(parents=True, exist_ok=True)
                (logs / "agent.log").write_text(
                    f"2026-12-30 12:00:01,000 WARNING agent.chat_completion_helpers: Fallback activated: claude → gpt-6.2-sol (openai-codex)\n"
                    f"2026-12-30 12:00:02,000 INFO agent.conversation_loop: API call #1: model=gpt-6.2-sol provider=openai-codex in=10 out=5 total=15 latency=1.2s\n"
                    f"2026-12-30 12:00:03,000 WARNING agent.conversation_loop: API call failed (attempt 1/3) error_type=AuthError provider=anthropic model=claude summary=key={sec['anthropic']}\n",
                    encoding="utf-8",
                )
                return types.SimpleNamespace(poll=lambda: None, terminate=lambda: None, kill=lambda: None, wait=lambda **_k: 0, returncode=0, pid=1)

            start.spawn_unmanaged_gateway = fake_spawn
            runtime.discover_gateway_endpoint = lambda home, timeout=None: types.SimpleNamespace(state="ready", reason_code=None)
            role.PROFILES = profiles
            role.require_sandbox_plugin = lambda _env: None
            role.broker_delete = lambda *_a: True
            with patch.dict(sys.modules, {
                "hermes_cli": hermes_cli,
                "hermes_cli.gateway_runtime": runtime,
                "hermes_cli.gateway_runtime_start": start,
            }), patch.dict(os.environ, {"HERMES_HOME": str(root), "AITOWN_RUNNER_STATE": str(state)}, clear=True), \
                patch.object(role.subprocess, "Popen", lambda *_a, **_k: types.SimpleNamespace(wait=lambda **_kw: 2, poll=lambda: 2, terminate=lambda: None, kill=lambda: None)):
                code = role.main(["engineer", "r" * 26, "--usage-file", str(Path(tmp) / "usage.json"), "-z", "do work"])

            self.assertEqual(code, 2)
            self.assertFalse((root / "profiles" / ("r" * 26)).exists(), "home must be deleted")
            saved = run_trace.load_trace(state, "r" * 26)
            self.assertIsNotNone(saved)
            self.assertTrue(saved["available"])
            self.assertNotIn(sec["anthropic"], json.dumps(saved))
            self.assertTrue(any(s["kind"] == "provider_switch" for s in saved["steps"]))
            self.assertEqual(stat.S_IMODE(run_trace.trace_path(state, "r" * 26).stat().st_mode), 0o600)

    def test_runner_serves_live_and_final_trace_including_failed_answer(self):
        sec = _make_fake_secrets()
        fake_launcher = r"""#!/usr/bin/env python3
import json, os, sqlite3, sys, time
from pathlib import Path

home = Path(os.environ["HERMES_HOME"]) / "profiles" / sys.argv[2]
(home / "logs").mkdir(parents=True, exist_ok=True)
conn = sqlite3.connect(str(home / "state.db"))
conn.execute("PRAGMA journal_mode=WAL")
conn.execute("CREATE TABLE messages (id INTEGER PRIMARY KEY, role TEXT, content TEXT, tool_calls TEXT, tool_call_id TEXT, tool_name TEXT, timestamp REAL)")
conn.execute("INSERT INTO messages (role, content, timestamp) VALUES (?, ?, ?)", ("assistant", "Live partial thought", time.time()))
conn.commit()
(home / "logs" / "agent.log").write_text(
    "2026-12-30 12:00:01,000 WARNING agent.conversation_loop: API call failed (attempt 1/3) error_type=RateLimitError provider=anthropic model=claude summary=HTTP 429\n"
    "2026-12-30 12:00:01,100 INFO agent.chat_completion_helpers: Fallback activated: claude → gpt-6.2-sol (openai-codex)\n",
    encoding="utf-8",
)
time.sleep(0.8)
conn.close()
sys.stdout.write("rejected final answer " + {secret!r})
sys.stderr.write("stderr boom " + {secret!r})
sys.exit(2)
"""

        class BrokerHandler(BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def do_DELETE(self):
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b"{}")

        class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
            daemon_threads = True

        class Client(http.client.HTTPConnection):
            def __init__(self, path):
                super().__init__("runner", timeout=10)
                self.path = path

            def connect(self):
                self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                self.sock.settimeout(self.timeout)
                self.sock.connect(self.path)

            def call(self, method, path, body=None):
                self.request(method, path, json.dumps(body) if body is not None else None, {"Content-Type": "application/json"})
                resp = self.getresponse()
                return resp.status, json.loads(resp.read() or b"{}")

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            broker_sock = root / "broker.sock"
            broker = Server(str(broker_sock), BrokerHandler)
            threading.Thread(target=broker.serve_forever, daemon=True).start()
            self.addCleanup(broker.server_close)
            self.addCleanup(broker.shutdown)

            launcher = root / "fake-launcher"
            launcher.write_text(fake_launcher.format(secret=sec["github"]), encoding="utf-8")
            launcher.chmod(0o755)
            sock = root / "runner.sock"
            state = root / "runs"
            state.mkdir()
            home = root / "home"
            home.mkdir()

            with patch.dict(os.environ, {
                "HERMES_HOME": str(home),
                "AITOWN_RUNNER_STATE": str(state),
                "AITOWN_RUNNER_SOCKET": str(sock),
                "AITOWN_SANDBOX_BROKER_SOCKET": str(broker_sock),
                "AITOWN_HERMES_ROLE_COMMAND": str(launcher),
                "AITOWN_RUNNER_TIMEOUT": "60",
                "AITOWN_RUNNER_CONCURRENCY": "1",
            }):
                spec = importlib.util.spec_from_file_location("runner_trace_test", HERE / "dispatcher-runner.py")
                runner_mod = importlib.util.module_from_spec(spec)
                spec.loader.exec_module(runner_mod)
                server = runner_mod.Server(str(sock), runner_mod.Handler)
                threading.Thread(target=server.serve_forever, daemon=True).start()
                self.addCleanup(server.server_close)
                self.addCleanup(server.shutdown)
                client = Client(str(sock))
                self.addCleanup(client.close)

                self.assertEqual(client.call("GET", "/runs/" + "z" * 26 + "/trace")[0], 404)
                run_id = "t" * 26
                self.assertEqual(client.call("POST", "/runs", {"id": run_id, "role": "engineer", "prompt": "go"})[0], 202)

                # Poll live trace until DB step shows up.
                saw_live = False
                last_trace = None
                deadline = time.monotonic() + 5
                while time.monotonic() < deadline:
                    st, tr = client.call("GET", f"/runs/{run_id}/trace")
                    last_trace = (st, tr)
                    if st == 200 and tr.get("live") and any(s.get("output") == "Live partial thought" for s in tr.get("steps", [])):
                        saw_live = True
                        break
                    time.sleep(0.05)
                self.assertTrue(saw_live, f"live trace must return WAL DB content while run is active; last={last_trace} state_files={list(state.iterdir())} receipt={runner_mod.load(run_id)}")

                # Wait for completion.
                deadline = time.monotonic() + 10
                while time.monotonic() < deadline:
                    st, receipt = client.call("GET", f"/runs/{run_id}")
                    if st == 200 and receipt["state"] == "failed":
                        break
                    time.sleep(0.05)
                self.assertEqual(receipt["state"], "failed")
                self.assertEqual(receipt["summary"], "")

                st, final = client.call("GET", f"/runs/{run_id}/trace")
                self.assertEqual(st, 200)
                self.assertFalse(final["live"])
                self.assertTrue(final["available"])
                serialized = json.dumps(final)
                self.assertNotIn(sec["github"], serialized)
                self.assertIn("rejected final answer [REDACTED]", serialized)
                self.assertIn("stderr boom [REDACTED]", final["diagnostics"])
                self.assertTrue(any(s["kind"] == "provider_switch" for s in final["steps"]))


if __name__ == "__main__":
    unittest.main(verbosity=2)
