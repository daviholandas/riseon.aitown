"""Check the local Lead gateway and the optional dispatcher runner."""

import http.client
import os
import socket
from pathlib import Path

from hermes_cli.gateway_runtime_discovery import query_identify


def check_gateway():
    identity = query_identify(Path(os.environ["HERMES_HOME"]), timeout=1)
    # The control loop can answer while a messaging adapter is still connecting.
    if identity.get("sessions_only") or identity.get("state") not in {"starting", "ready", "draining"}:
        raise ValueError("unexpected gateway identity")


def check_runner():
    path = os.getenv("AITOWN_RUNNER_SOCKET", "/run/hermes-runner/runner.sock")
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
        client.settimeout(1)
        client.connect(path)
        # An empty run ID returns 404 before taking the lock or reading a receipt.
        client.sendall(b"GET /runs/ HTTP/1.0\r\nHost: localhost\r\n\r\n")
        with http.client.HTTPResponse(client) as response:
            response.begin()
            if response.status != 404:
                raise ValueError("unexpected runner response")
            # Let the runner finish writing its JSON response before closing the socket.
            response.read(16)


if __name__ == "__main__":
    try:
        check_gateway()
    except (OSError, ValueError):
        raise SystemExit("Lead gateway control socket did not respond")
    if os.getenv("AITOWN_DISPATCH_RUNNER") == "1":
        try:
            check_runner()
        except (OSError, ValueError, http.client.HTTPException):
            raise SystemExit("dispatcher runner socket did not respond")
