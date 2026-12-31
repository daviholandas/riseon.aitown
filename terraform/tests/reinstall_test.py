#!/usr/bin/env python3
"""Tests terraform/reinstall-vps.sh against a fake local Hostinger API.

No real account, server or token is used. Every refused case asserts that no
POST /recreate request was sent.
"""

from __future__ import annotations

import http.server
import json
import os
import pathlib
import subprocess
import tempfile
import threading

ROOT = pathlib.Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "reinstall-vps.sh"
SSH_KEY = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDUMMY test@example"
VM_ID = "42"
ACTION_ID = "77"


class FakeAPI:
    def __init__(self, *, templates=None, vm=None, fail_get=False, fail_post=False, action_states=None, after_ipv4=None):
        self.requests = []
        self.auth_headers = []
        self.templates = templates if templates is not None else [
            {"id": 1214, "name": "Ubuntu 24.04 LTS"},
            {"id": 1215, "name": "Ubuntu 26.04 LTS"},
        ]
        self.vm = vm if vm is not None else {
            "id": int(VM_ID),
            "hostname": "node-a.example.com",
            "plan": "KVM 4",
            "cpus": 4,
            "memory": 8192,
            "state": "running",
            "actions_lock": "unlocked",
            "ipv4": [{"id": 1, "address": "203.0.113.10"}],
            "template": {"id": 1214, "name": "Ubuntu 24.04 LTS"},
        }
        self.fail_get = fail_get
        self.fail_post = fail_post
        self.action_states = list(action_states or ["success"])
        self.after_ipv4 = after_ipv4
        self.after = None

    def start(self):
        api = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def reply(self, code, payload):
                body = json.dumps(payload).encode()
                self.send_response(code)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def do_GET(self):
                api.requests.append(("GET", self.path))
                api.auth_headers.append(self.headers.get("Authorization"))
                if self.path == f"/api/vps/v1/virtual-machines/{VM_ID}":
                    if api.fail_get:
                        self.reply(500, {"error": "boom"})
                    elif api.after is not None:
                        self.reply(200, api.after)
                    else:
                        self.reply(200, api.vm)
                elif self.path == "/api/vps/v1/templates":
                    self.reply(200, api.templates)
                elif self.path == f"/api/vps/v1/virtual-machines/{VM_ID}/actions/{ACTION_ID}":
                    state = api.action_states.pop(0) if len(api.action_states) > 1 else api.action_states[0]
                    if state == "unavailable":
                        self.reply(503, {"error": "try again"})
                        return
                    self.reply(200, {"id": int(ACTION_ID), "state": state})
                else:
                    self.reply(404, {"error": "not found"})

            def do_POST(self):
                length = int(self.headers.get("Content-Length", "0"))
                raw = self.rfile.read(length)
                body = json.loads(raw) if raw else None
                api.requests.append(("POST", self.path, body))
                api.auth_headers.append(self.headers.get("Authorization"))
                if self.path == f"/api/vps/v1/virtual-machines/{VM_ID}/recreate":
                    if api.fail_post:
                        self.reply(500, {"error": "recreate failed"})
                        return
                    if api.after is None:
                        ipv4 = api.vm["ipv4"]
                        if api.after_ipv4 is not None:
                            ipv4 = [{"id": 1, "address": api.after_ipv4}]
                        api.after = {**api.vm, "state": "running", "ipv4": ipv4}
                    self.reply(200, {"id": int(ACTION_ID), "state": "created"})
                else:
                    self.reply(404, {"error": "not found"})

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}"
        return self

    def stop(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join()

    def posts(self, path):
        return [r for r in self.requests if r[0] == "POST" and r[1] == path]


def run_reinstall(api, args, answer, name="node-a.example.com"):
    with tempfile.TemporaryDirectory() as tmp:
        key = pathlib.Path(tmp) / "key.pub"
        key.write_text(SSH_KEY + "\n")
        env = {
            **os.environ,
            "HOSTINGER_API_TOKEN": "fixture-token",
            "HOSTINGER_API_URL": api.url,
            "REINSTALL_POLL_SECONDS": "0",
        }
        return subprocess.run(
            ["bash", str(SCRIPT), "--id", VM_ID, "--name", name, *args, "--ssh-key-file", str(key)],
            input=answer + "\n",
            text=True,
            capture_output=True,
            env=env,
            timeout=30,
        )


def test_success():
    api = FakeAPI(action_states=["started", "success"]).start()
    try:
        result = run_reinstall(api, [], "203.0.113.10")
        assert result.returncode == 0, result.stderr
        out = result.stdout
        for want in [
            "hostname: node-a.example.com",
            "plan: KVM 4",
            "CPUs: 4, memory: 8192 MB",
            "IPv4: 203.0.113.10",
            "installed template: Ubuntu 24.04 LTS",
            "Recreate action 77 succeeded.",
            "state=running IPv4=203.0.113.10",
            "IPv4 address is unchanged: 203.0.113.10.",
        ]:
            assert want in out, (want, out)
        posts = api.posts(f"/api/vps/v1/virtual-machines/{VM_ID}/recreate")
        assert len(posts) == 1
        assert posts[0][2] == {"template_id": 1215, "ssh_keys": [SSH_KEY]}
        assert all(h == "Bearer fixture-token" for h in api.auth_headers)
    finally:
        api.stop()


def test_success_reports_changed_address():
    api = FakeAPI(after_ipv4="203.0.113.99").start()
    try:
        result = run_reinstall(api, [], "203.0.113.10")
        assert result.returncode == 0, result.stderr
        assert "WARNING: the IPv4 address changed from 203.0.113.10 to 203.0.113.99" in result.stdout
        assert "state=running IPv4=203.0.113.99" in result.stdout
    finally:
        api.stop()


def test_name_mismatch_refused():
    api = FakeAPI().start()
    try:
        result = run_reinstall(api, [], "203.0.113.10", name="other.example.com")
        assert result.returncode != 0
        assert "does not match the real hostname 'node-a.example.com'" in result.stderr
        assert "hostname: node-a.example.com" in result.stdout
        assert api.posts(f"/api/vps/v1/virtual-machines/{VM_ID}/recreate") == []
    finally:
        api.stop()


def test_action_error_reported():
    api = FakeAPI(action_states=["error"]).start()
    try:
        result = run_reinstall(api, [], "203.0.113.10")
        assert result.returncode != 0
        assert "ended with state 'error'" in result.stderr
        assert "state=running IPv4=203.0.113.10" in result.stdout
    finally:
        api.stop()


def test_wrong_confirmation_refused():
    api = FakeAPI().start()
    try:
        result = run_reinstall(api, [], "203.0.113.99")
        assert result.returncode != 0
        assert "typed IPv4 address did not match" in result.stderr
        assert api.posts(f"/api/vps/v1/virtual-machines/{VM_ID}/recreate") == []
    finally:
        api.stop()


def test_locked_server_refused():
    vm = {
        "id": int(VM_ID),
        "hostname": "node-a.example.com",
        "plan": "KVM 4",
        "cpus": 4,
        "memory": 8192,
        "state": "recreating",
        "actions_lock": "locked",
        "ipv4": [{"id": 1, "address": "203.0.113.10"}],
        "template": {"id": 1214, "name": "Ubuntu 24.04 LTS"},
    }
    api = FakeAPI(vm=vm).start()
    try:
        result = run_reinstall(api, [], "203.0.113.10")
        assert result.returncode != 0
        assert "actions_lock=locked" in result.stderr
        assert api.posts(f"/api/vps/v1/virtual-machines/{VM_ID}/recreate") == []
    finally:
        api.stop()


def test_no_template_match_refused():
    api = FakeAPI().start()
    try:
        result = run_reinstall(api, ["--template-name", "Ubuntu 99.04 LTS"], "203.0.113.10")
        assert result.returncode != 0
        assert "expected exactly one template named 'Ubuntu 99.04 LTS', found 0" in result.stderr
        assert api.posts(f"/api/vps/v1/virtual-machines/{VM_ID}/recreate") == []
    finally:
        api.stop()


def test_duplicate_template_match_refused():
    templates = [
        {"id": 1215, "name": "Ubuntu 26.04 LTS"},
        {"id": 1216, "name": "Ubuntu 26.04 LTS"},
    ]
    api = FakeAPI(templates=templates).start()
    try:
        result = run_reinstall(api, [], "203.0.113.10")
        assert result.returncode != 0
        assert "found 2" in result.stderr
        assert api.posts(f"/api/vps/v1/virtual-machines/{VM_ID}/recreate") == []
    finally:
        api.stop()


def test_api_error_on_read_refused():
    api = FakeAPI(fail_get=True).start()
    try:
        result = run_reinstall(api, [], "203.0.113.10")
        assert result.returncode != 0
        assert "Hostinger API GET" in result.stderr
        assert api.posts(f"/api/vps/v1/virtual-machines/{VM_ID}/recreate") == []
    finally:
        api.stop()


def test_api_error_on_recreate_reported():
    api = FakeAPI(fail_post=True).start()
    try:
        result = run_reinstall(api, [], "203.0.113.10")
        assert result.returncode != 0
        assert "Hostinger API POST" in result.stderr
        assert len(api.posts(f"/api/vps/v1/virtual-machines/{VM_ID}/recreate")) == 1
        assert not any("/actions/" in request[1] for request in api.requests)
    finally:
        api.stop()


def test_failed_read_while_waiting_is_retried():
    api = FakeAPI(action_states=["started", "unavailable", "success"]).start()
    try:
        result = run_reinstall(api, [], "203.0.113.10")
        assert result.returncode == 0, result.stderr
        assert len(api.posts(f"/api/vps/v1/virtual-machines/{VM_ID}/recreate")) == 1
    finally:
        api.stop()


def main():
    tests = [value for name, value in sorted(globals().items()) if name.startswith("test_")]
    for test in tests:
        test()
        print(f"ok: {test.__name__}")


if __name__ == "__main__":
    main()
