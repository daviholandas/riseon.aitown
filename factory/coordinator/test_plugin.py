#!/usr/bin/env python3
"""Tests for the coordinator's private client and tool registration."""

import importlib.util
import json
import os
import socketserver
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler
from pathlib import Path
from unittest import mock

spec = importlib.util.spec_from_file_location("coordinator", Path(__file__).with_name("__init__.py"))
plugin = importlib.util.module_from_spec(spec)
spec.loader.exec_module(plugin)


class Context:
    def __init__(self):
        self.tools = []

    def register_tool(self, **kwargs):
        self.tools.append(kwargs)


class Handler(BaseHTTPRequestHandler):
    calls = []

    def log_message(self, *_args):
        pass

    def do_GET(self):
        self.answer()

    def do_POST(self):
        self.answer()

    def answer(self):
        size = int(self.headers.get("Content-Length", 0))
        body = self.rfile.read(size)
        self.calls.append((self.command, self.path, self.headers.get("Authorization"), body))
        data = b'{"status":"applied"}'
        self.send_response(200)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


class Tests(unittest.TestCase):
    def test_registers_only_on_interactive_gateway(self):
        for env, expected in (({}, 0), ({"AITOWN_COORDINATOR_ENABLED": "1"}, 4),
                              ({"AITOWN_COORDINATOR_ENABLED": "1", "AITOWN_DISPATCH_RUNNER": "1"}, 0),
                              ({"AITOWN_COORDINATOR_ENABLED": "1", "AITOWN_SANDBOX_TASK_ID": "run"}, 0)):
            ctx = Context()
            with mock.patch.dict(os.environ, env, clear=True):
                plugin.register(ctx)
            self.assertEqual(len(ctx.tools), expected)
            for tool in ctx.tools:
                self.assertEqual(tool["toolset"], "terminal")
                self.assertTrue(tool["strict_args"])
                self.assertFalse(tool["schema"]["parameters"]["additionalProperties"])

    def test_socket_requests_and_bad_paths(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "caller-key").write_text("a" * 64, encoding="ascii")
            Handler.calls = []
            server = socketserver.UnixStreamServer(str(root / "coordinator.sock"), Handler)
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                with mock.patch.object(plugin, "ROOT", root):
                    self.assertEqual(json.loads(plugin.board({}))["status"], "applied")
                    self.assertEqual(json.loads(plugin.item({"repo": "octo-org/example", "number": 12}))["status"], "applied")
                    self.assertEqual(json.loads(plugin.capacity({}))["status"], "applied")
                    self.assertEqual(json.loads(plugin.action({"id": "a", "action": "refine", "repo": "octo-org/example", "number": 12}))["status"], "applied")
                    self.assertIn("error", json.loads(plugin.item({"repo": "x/../../secret", "number": 12})))
                self.assertEqual([call[1] for call in Handler.calls], ["/v1/board", "/v1/items/octo-org/example/12", "/v1/capacity", "/v1/actions"])
                self.assertTrue(all(call[2] == "Bearer " + "a" * 64 for call in Handler.calls))
                self.assertEqual(json.loads(Handler.calls[-1][3])["action"], "refine")
            finally:
                server.shutdown()
                server.server_close()
                thread.join()

    def test_missing_key_does_not_call_socket(self):
        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(plugin, "ROOT", Path(tmp)):
            self.assertIn("error", plugin.request("GET", "/v1/board"))


if __name__ == "__main__":
    unittest.main()
