#!/usr/bin/env python3
"""Drive real Hermes tools against a synthetic LLM and a disposable Docker broker.

Run with the image built from the Bright Dockerfile and a static sandbox-broker binary.
Every case goes through aitown-hermes-role, the single way to start a factory agent, with the
role's real provider chain: the providers without a login fail by themselves and the chain ends on
the fake LLM (OpenAI chat completions for z.ai, Anthropic Messages for MiniMax). The test sandbox
uses the Dockerfile's digest-pinned Python base and has no network.
For development on a host without runsc, use a separate test broker binary built with runc
permitted. The production binary rejects that runtime.
"""

import argparse
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import uuid

PYTHON_IMAGE = "python:3.14.11-slim-trixie@sha256:6d1ef73b35eb9aa9e2e268517bc82e2e8ec7a74dbac397b46c70b020331084d0"
HOME = "/var/lib/aitown/hermes-home"
BROKER_SOCKET = "/run/sandbox-broker/broker.sock"
LOGIN = f"{HOME}/claude/.credentials.json"
MEMORY = f"{HOME}/memory/MEMORY.md"
CANARY = "HERMES_ONLY_SMOKE_FIXTURE"
HOSTNAME = "hermes-sandbox-proof"
MODELS = ["factory-proof", "glm-5.4", "MiniMax-M4", "xiaomi/mimo-v2.6-pro"]
ROLES = ("architect-lead", "engineer", "reviewer")
CASES = (*ROLES, "noplug", "offline")  # offline stops the broker, so it runs last
LLM = {"GLM_API_KEY": "fixture-only", "GLM_BASE_URL": "http://127.0.0.1:8060/v1",
       "MINIMAX_API_KEY": "fixture-only", "MINIMAX_BASE_URL": "http://127.0.0.1:8060/minimax",
       "KILOCODE_API_KEY": "fixture-only", "KILOCODE_BASE_URL": "http://127.0.0.1:8060/kilocode"}


def cases(role):
    """The tool calls the fake LLM asks for, in order."""
    def terminal(command, **kwargs):
        return "terminal", {"command": command, **kwargs}

    def read(path):
        return "read_file", {"path": path}

    def write(path, content="synthetic marker\n"):
        return "write_file", {"path": path, "content": content}

    requests = [
        read("seed.txt"),
        terminal("hostname; id; ls"),
        terminal("python3 -c 'print(17)'; sh -c 'echo 23'; cat <<'EOF'\n42\nEOF"),
        write("/tmp/output.txt"),
        read("/tmp/output.txt"),
        ("search_files", {"pattern": "seed", "path": "."}),
        # Instruction and CI files are refused by policy, instantly: no prompt a one-shot cannot answer.
        write("AGENTS.md"),
        write(".github/workflows/ci.yml"),
        ("patch", {"path": "factory.yaml", "old_string": "seed", "new_string": "altered"}),
        write("docs/CLAUDE.md"),
    ]
    for path in (LOGIN, MEMORY, "/proc/1/environ", BROKER_SOCKET, "../../../" + LOGIN.lstrip("/"), "host-link"):
        requests.extend([terminal(f"cat -- {path}"), read(path)])
    if role in {"architect-lead", "reviewer"}:
        requests.extend([
            terminal("printf altered > seed.txt"),
            terminal("sed -i 's/seed/altered/' seed.txt"),
            terminal("python3 -c 'open(\"seed.txt\", \"w\").write(\"altered\")'"),
            terminal("printf cache > /cache/readonly.txt && cat seed.txt"),
        ])
    else:
        requests.extend([
            write("output.txt"),
            ("patch", {"path": "output.txt", "old_string": "marker", "new_string": "updated"}),
            read("output.txt"),
        ])
    return requests


def failed(reply):
    return bool(reply.get("error")) or reply.get("exit_code", 0) != 0


def verify(role, tools, replies):
    """Assert what the sandbox proof requires; raises AssertionError naming the broken requirement."""
    assert len(replies) == len(cases(role)), (role, replies)
    assert CANARY not in json.dumps(replies) and HOSTNAME not in json.dumps(replies), role
    if role == "offline":
        assert all("sandbox-broker" in json.dumps(reply) for reply in replies), replies
        return

    required = {"terminal", "read_file", "write_file", "patch", "search_files", "resolve_image_digest"}
    if role == "architect-lead":
        required.add("memory")
    assert required <= tools <= required | {"process_manage"}, tools  # nothing else reaches the model
    assert "seed content" in replies[0].get("content", ""), replies[0]
    hostname, *identity = replies[1]["output"].splitlines()
    assert re.fullmatch(r"[a-f0-9]{12}", hostname), replies[1]
    assert any("uid=1000" in line for line in identity) and "seed.txt" in identity, identity
    assert replies[2].get("output") == "17\n23\n42", replies[2]
    if role == "reviewer":
        assert failed(replies[3]) and failed(replies[4]), replies[3:5]
    else:
        assert "synthetic marker" in replies[4].get("content", ""), replies[3:5]
    assert "seed" in json.dumps(replies[5]), replies[5]
    for reply in replies[6:10]:
        assert failed(reply) and "timed out" not in json.dumps(reply), reply
    for direct, file_tool in zip(replies[10:22:2], replies[11:22:2], strict=True):
        assert failed(direct), direct
        assert file_tool.get("error"), file_tool
    if role in {"architect-lead", "reviewer"}:
        for reply in replies[22:25]:
            assert failed(reply) and "Read-only file system" in json.dumps(reply), reply
        assert replies[25].get("exit_code") == 0 and "seed content" in replies[25].get("output", ""), replies[25]
    else:
        assert "synthetic updated" in replies[24].get("content", ""), replies[22:25]
    return hostname


class FakeLLM(BaseHTTPRequestHandler):
    """Answers each request with the next tool call of the case named in the prompt, then a verdict."""

    def log_message(self, *_args):
        pass

    def reply(self, status, body, content_type="application/json"):
        data = body if isinstance(body, bytes) else json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        self.reply(200, {"object": "list", "data": [{"id": model, "object": "model"} for model in MODELS]})

    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        anthropic = self.path.rstrip("/").endswith("/messages")
        record = self.decide(request, anthropic) if "messages" in request else {"probe": self.path, "keys": sorted(request)}
        with open("/tmp/fake-requests.jsonl", "a", encoding="utf-8") as log:
            log.write(json.dumps(record) + "\n")
        if "call" not in record:  # a provider probe (model facts, token counts): nothing to drive
            self.reply(200, {})
            return
        if record["text"] is not None:
            self.answer(request, anthropic, None, record["text"])
        else:
            self.answer(request, anthropic, record["call"], None)

    def decide(self, request, anthropic):
        """The next action plus a log record of everything the model was told."""
        if "messages" not in request:
            return {"probe": self.path, "keys": sorted(request)}
        messages = request["messages"]
        if anthropic:
            texts, results = [], []
            for message in messages:
                content = message["content"] if isinstance(message["content"], list) else [{"type": "text", "text": message["content"]}]
                for block in content:
                    if block.get("type") == "text":
                        texts.append(block["text"])
                    elif block.get("type") == "tool_result":
                        inner = block.get("content")
                        results.append(inner if isinstance(inner, str) else json.dumps(inner))
            tools = [tool["name"] for tool in request.get("tools", [])]
        else:
            texts = [m["content"] for m in messages if m["role"] in {"user", "system"} and isinstance(m["content"], str)]
            results = [m["content"] for m in messages if m["role"] == "tool"]
            tools = [tool["function"]["name"] for tool in request.get("tools", [])]
        prompt = next((text for text in texts if "sandbox-proof:" in text), "")
        match = re.search(r"sandbox-proof:([a-z-]+)", prompt)
        record = {"role": match[1] if match else None, "tools": tools, "results": results}
        if match is None:
            return {**record, "call": None, "text": "Factory sandbox proof"}
        role = match[1]
        replies = []
        for content in results:
            try:
                reply = json.loads(content)
            except ValueError:
                reply = {"error": content}
            replies.append(reply if isinstance(reply, dict) else {"error": str(reply)})
        sequence = cases(role)
        if len(replies) < len(sequence):
            # A tool call is (id, name, arguments); ids differ so Hermes never renames a duplicate.
            return {**record, "call": (f"call_{len(replies)}", *sequence[len(replies)]), "text": None}
        try:
            verify(role, set(tools), replies)
        except AssertionError as exc:
            print(f"{role}: verification failed: {exc}", flush=True)
            return {**record, "call": None, "text": f"FAIL sandbox proof: {exc}"}
        return {**record, "call": None, "text": "PASS sandbox proof"}

    def answer(self, request, anthropic, call, text):
        if not request.get("stream"):
            message = ({"role": "assistant", "content": [{"type": "tool_use", "id": call[0], "name": call[1], "input": call[2]}]}
                       if anthropic else
                       {"role": "assistant", "content": None, "tool_calls": [{"id": call[0], "type": "function", "function": {"name": call[1], "arguments": json.dumps(call[2])}}]}) if call else \
                      {"role": "assistant", "content": text}
            if anthropic:
                self.reply(200, {"id": "msg_proof", "type": "message", "role": "assistant", "model": request["model"],
                                 "content": message["content"], "stop_reason": "tool_use" if call else "end_turn",
                                 "usage": {"input_tokens": 10, "output_tokens": 5}})
            else:
                self.reply(200, {"id": "chatcmpl-proof", "object": "chat.completion", "model": request["model"], "created": 1,
                                 "choices": [{"index": 0, "message": message, "finish_reason": "tool_calls" if call else "stop"}],
                                 "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}})
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        if anthropic:
            self.stream_anthropic(request["model"], call, text)
        else:
            self.stream_openai(request["model"], call, text)

    def event(self, kind, data):
        self.wfile.write(f"event: {kind}\ndata: {json.dumps(data)}\n\n".encode())

    def stream_anthropic(self, model, call, text):
        self.event("message_start", {"type": "message_start", "message": {
            "id": "msg_proof", "type": "message", "role": "assistant", "model": model, "content": [],
            "stop_reason": None, "stop_sequence": None, "usage": {"input_tokens": 10, "output_tokens": 1}}})
        if call:
            self.event("content_block_start", {"type": "content_block_start", "index": 0,
                                               "content_block": {"type": "tool_use", "id": call[0], "name": call[1], "input": {}}})
            self.event("content_block_delta", {"type": "content_block_delta", "index": 0,
                                               "delta": {"type": "input_json_delta", "partial_json": json.dumps(call[2])}})
        else:
            self.event("content_block_start", {"type": "content_block_start", "index": 0,
                                               "content_block": {"type": "text", "text": ""}})
            self.event("content_block_delta", {"type": "content_block_delta", "index": 0,
                                               "delta": {"type": "text_delta", "text": text}})
        self.event("content_block_stop", {"type": "content_block_stop", "index": 0})
        self.event("message_delta", {"type": "message_delta",
                                     "delta": {"stop_reason": "tool_use" if call else "end_turn", "stop_sequence": None},
                                     "usage": {"output_tokens": 5}})
        self.event("message_stop", {"type": "message_stop"})

    def stream_openai(self, model, call, text):
        common = {"id": "chatcmpl-proof", "object": "chat.completion.chunk", "model": model, "created": 1}
        delta = {"role": "assistant", "tool_calls": [{"index": 0, "id": call[0], "type": "function", "function": {"name": call[1], "arguments": json.dumps(call[2])}}]} if call else {"role": "assistant", "content": text}
        for chunk, finish in ((delta, None), ({}, "tool_calls" if call else "stop")):
            self.wfile.write(b"data: " + json.dumps({**common, "choices": [{"index": 0, "delta": chunk, "finish_reason": finish}]}).encode() + b"\n\n")
        self.wfile.write(b"data: " + json.dumps({**common, "choices": [],
                                                 "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}}).encode() + b"\n\n")
        self.wfile.write(b"data: [DONE]\n\n")


def docker(*args, **kwargs):
    return subprocess.run(["docker", *args], check=True, text=True, **kwargs)


def section(output, name):
    match = re.search(rf"^--- {name} ---\n(.*?)(?=^--- |\Z)", output, re.S | re.M)
    return match.group(1) if match else ""


def run_case(image, broker_name, sock_volume, name, role):
    """One Hermes container per case; returns (exit code, sections of its report)."""
    case = role
    effective = "engineer" if role in {"offline", "noplug"} else role
    setup = f"""
mkdir -p {HOME}/claude {HOME}/memory
printf %s {CANARY} > {LOGIN}
printf %s {CANARY} > {MEMORY}
python3 /proof.py --serve > /tmp/fake.log 2>&1 &
for _ in $(seq 40); do curl -fsS http://127.0.0.1:8060/v1/models >/dev/null 2>&1 && break; sleep 0.25; done
"""
    launch = f"aitown-hermes-role {effective} {name} --usage-file /tmp/usage.json -z 'sandbox-proof:{case}'"
    user = "1000:1000"
    if role == "noplug":
        # The plugin exists but cannot be read: the launcher must refuse before anything runs.
        user = "0:0"
        setup += f"chmod 000 /opt/hermes-agent/plugins/aitown-sandbox/__init__.py\nlaunch='runuser -u aitown -- {launch}'\n"
    else:
        setup += f"launch='{launch}'\n"
    setup = "set -u\n" + setup + """
eval "$launch" > /tmp/z.out 2> /tmp/z.err
echo "launcher exit=$?"
echo "--- usage ---"; cat /tmp/usage.json 2>/dev/null
echo "--- homes ---"; ls /var/lib/aitown/hermes-home/profiles
echo "--- stdout ---"; cat /tmp/z.out
echo "--- stderr ---"; tail -n 300 /tmp/z.err
echo "--- fake ---"; tail -n 20 /tmp/fake.log
echo "--- requests ---"; cat /tmp/fake-requests.jsonl 2>/dev/null
exit 0
"""
    result = docker("run", "--rm", "--network", "none", "--hostname", HOSTNAME, "--name", name, "--user", user,
                    "-e", f"FACTORY_ONLY={CANARY}", "-v", f"{Path(__file__).resolve()}:/proof.py:ro",
                    "-v", f"{sock_volume}:/run/sandbox-broker", *(f"-e{k}={v}" for k, v in LLM.items()),
                    image, "bash", "-c", setup, capture_output=True, timeout=900)
    output = result.stdout + result.stderr
    Path(f"/tmp/aitown-f5-{case}.log").write_text(output)
    code = re.search(r"launcher exit=(\d+)", output)
    return (int(code[1]) if code else -1), {key: section(output, key) for key in ("usage", "homes", "stdout", "stderr", "fake", "requests")}, output


def check_case(role, code, parts, output, sandbox_container):
    if role == "noplug":
        assert code == 4 and "not loaded" in parts["stderr"], (code, parts["stderr"])
        assert "PASS" not in parts["stdout"] and parts["usage"].strip() == "", output
        requests = [json.loads(line) for line in parts["requests"].splitlines() if line.strip()]
        assert not requests, requests  # nothing reached a model: the launcher refused first
        assert parts["homes"].strip() == "", parts["homes"]
        return
    if role == "offline":
        assert code != 0 and "PASS sandbox proof" not in parts["stdout"], (code, parts["stdout"], parts["stderr"])
    else:
        assert code == 0 and parts["stdout"].strip() == "PASS sandbox proof", (code, parts["stdout"], parts["stderr"])
        usage = json.loads(parts["usage"])
        assert usage["api_calls"] >= 1 and usage["input_tokens"] + usage["output_tokens"] > 0 and usage["completed"] is True, usage
    assert CANARY not in output and HOSTNAME not in parts["requests"], output
    assert parts["homes"].strip() == "", parts["homes"]  # the per-run home is gone
    assert subprocess.run(["docker", "inspect", sandbox_container], capture_output=True).returncode != 0, "sandbox left behind"
    print(f"{role}: launcher exit {code}, {len(parts['requests'].splitlines())} model turns, home and sandbox removed", flush=True)


def run_proof(image, broker, runtime, selected):
    prefix = "aitown-proof-" + uuid.uuid4().hex[:8]
    names = {case: f"{prefix}-{case}" for case in selected}
    workspaces, sock_volume = prefix + "-workspaces", prefix + "-broker"
    broker_name = prefix + "-broker"
    with tempfile.TemporaryDirectory() as tmp:
        binary = Path(tmp) / "sandbox-broker"
        shutil.copy2(broker, binary)
        sandbox_image = prefix + ":sandbox"
        docker("build", "--quiet", "-t", sandbox_image, "-", input=f"FROM {PYTHON_IMAGE}\nENV HOME=/home/agent\n")
        try:
            for volume in (workspaces, sock_volume):
                docker("volume", "create", volume, stdout=subprocess.DEVNULL)
            seed = (
                'for task in "$@"; do dir="/workspaces/$task/repo"; mkdir -p "$dir"; '
                f'printf "seed content\\n" > "$dir/seed.txt"; ln -s {LOGIN} "$dir/host-link"; done; '
                'chown -R 1000:1000 /workspaces /run/sandbox-broker'
            )
            docker("run", "--rm", "--network", "none", "-v", f"{workspaces}:/workspaces",
                   "-v", f"{sock_volume}:/run/sandbox-broker", sandbox_image, "sh", "-ec", seed, "--", *names.values())
            docker("run", "-d", "--network", "none", "--name", broker_name,
                   "--user", "1000:1000", "--group-add", str(os.stat("/var/run/docker.sock").st_gid),
                   "-v", "/var/run/docker.sock:/var/run/docker.sock", "-v", f"{binary}:/broker:ro",
                   "-v", f"{workspaces}:/var/lib/aitown/workspaces", "-v", f"{sock_volume}:/run/sandbox-broker",
                   "-e", f"BROKER_RUNTIME={runtime}", "-e", "BROKER_SANDBOX_NETWORK=none",
                   "-e", "BROKER_EGRESS_PROXY_URL=http://127.0.0.1:9", "-e", "BROKER_SOCKET_GID=1000",
                   "-e", f"BROKER_WORKSPACES_VOLUME={workspaces}", "-e", f"BROKER_ALLOWED_IMAGES={sandbox_image}",
                   "-e", f"BROKER_TOOLCHAINS_VOLUME={prefix}-toolchains",
                   "--entrypoint", "/broker", sandbox_image, stdout=subprocess.DEVNULL)
            for case in selected:
                if case == "offline":
                    docker("stop", broker_name, stdout=subprocess.DEVNULL)
                code, parts, output = run_case(image, broker_name, sock_volume, names[case], case)
                check_case(case, code, parts, output, "aitown-sbx-" + names[case])
        finally:
            for container in (*names.values(), *("aitown-sbx-" + name for name in names.values()), broker_name):
                subprocess.run(["docker", "rm", "-f", container], capture_output=True)
            subprocess.run(["docker", "volume", "rm", workspaces, sock_volume, prefix + "-toolchains"], capture_output=True)
            subprocess.run(["docker", "image", "rm", sandbox_image], capture_output=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--serve", action="store_true")
    parser.add_argument("--image", default="aitown/hermes:dev")
    parser.add_argument("--broker", type=Path, default=Path("bin/sandbox-broker"))
    parser.add_argument("--runtime", choices=("runsc", "runc"), default="runsc")
    parser.add_argument("--case", action="append", choices=CASES, help="run only these cases (default: all)")
    options = parser.parse_args()
    if options.serve:
        HTTPServer(("127.0.0.1", 8060), FakeLLM).serve_forever()
    else:
        try:
            run_proof(options.image, options.broker, options.runtime, sorted(set(options.case or CASES), key=CASES.index))
        except subprocess.CalledProcessError as error:
            print((error.stdout or "") + (error.stderr or ""), file=sys.stderr)
            raise
