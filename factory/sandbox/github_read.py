"""Read-only GitHub tool: the dispatcher reads the repository of this run and no other one.

The tool has no credential and no network route. It sends the arguments and the id of the run to the private socket of
the dispatcher (docs/v2/agent-github.md), which checks them and answers.
"""

import http.client
import json
import os
import socket
from pathlib import Path

DEFAULT_SOCKET = "/run/aitown-github/github.sock"
TIMEOUT = 30
MAX_RESPONSE_BYTES = 2 * 1024 * 1024


def _schema():
    # The image has a copy beside this file; the repository keeps it with the other schemas.
    here = Path(__file__).resolve().parent
    for path in (here / "github-read.tool.json", here.parent / "schemas" / "github-read.tool.json"):
        if path.is_file():
            return json.loads(path.read_text(encoding="utf-8"))
    raise RuntimeError("github-read.tool.json is missing")


TOOL_SCHEMA = _schema()
GITHUB_TOOL = TOOL_SCHEMA["name"]


def socket_path():
    return os.environ.get("AITOWN_GITHUB_SOCKET", DEFAULT_SOCKET)


class _Connection(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__("dispatcher", timeout=TIMEOUT)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.path)


def read_github(args):
    """Return the answer of the dispatcher as JSON text."""
    run = os.environ.get("AITOWN_SANDBOX_TASK_ID", "")
    if not isinstance(args, dict) or not run:
        return json.dumps({"error": "arguments must be an object with action."})
    conn = _Connection(socket_path())
    try:
        conn.request("POST", "/v1/github", body=json.dumps({"run": run, "args": args}).encode("utf-8"),
                     headers={"Content-Type": "application/json"})
        with conn.getresponse() as response:
            raw = response.read(MAX_RESPONSE_BYTES + 1)
            if len(raw) > MAX_RESPONSE_BYTES:
                return json.dumps({"error": "the answer is too large; read less."})
            text = raw.decode("utf-8", "replace")
            if isinstance(json.loads(text), dict):
                return text
    except (OSError, ValueError, http.client.HTTPException):
        pass
    finally:
        conn.close()
    return json.dumps({"error": "could not read GitHub now; wait briefly and try again."})


def register_github_tool(ctx):
    """Register the tool for the three roles, only where the dispatcher gives the socket."""
    if not os.path.exists(socket_path()):
        return
    ctx.register_tool(
        name=GITHUB_TOOL,
        toolset="terminal",
        schema=TOOL_SCHEMA,
        handler=lambda args, **_kwargs: read_github(args),
    )
