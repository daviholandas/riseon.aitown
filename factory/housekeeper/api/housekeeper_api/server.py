"""HTTP transport: bearer-token scope resolution (constant time, header only) and JSON request/response handling."""
from __future__ import annotations

import hashlib
import hmac
import json
import sys
import traceback
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any
from urllib.parse import unquote, urlsplit

from .config import Config
from .service import ApiError, Service


def resolve_scope(config: Config, header: str | None) -> str | None:
    """Return the scope whose stored SHA-256 digest matches the presented bearer token, or None.

    Every configured digest is compared (no early exit) so timing does not reveal which scope a token is near.
    """
    if not header:
        return None
    scheme, _, token = header.partition(" ")
    token = token.strip()
    if scheme.lower() != "bearer" or not token:
        return None
    presented = hashlib.sha256(token.encode("utf-8", "ignore")).hexdigest()
    found: str | None = None
    for scope, digest in config.token_digests.items():
        if hmac.compare_digest(presented, digest):
            found = scope
    return found


class _Handler(BaseHTTPRequestHandler):
    server_version = "housekeeper-api"
    sys_version = ""
    protocol_version = "HTTP/1.1"
    service: Service

    def log_message(self, format: str, *args: Any) -> None:  # noqa: A002 - signature fixed by the base class
        # Never log the query string or headers: a mistaken `?token=` must not reach the logs.
        sys.stderr.write(f"{self.command} {urlsplit(self.path).path} -> {args[1] if len(args) > 1 else '-'}\n")

    def _send(self, status: int, payload: dict[str, Any], *, close: bool = False) -> None:
        data = json.dumps(payload, separators=(",", ":")).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        if status == 401:
            self.send_header("WWW-Authenticate", "Bearer")
        if close:
            self.send_header("Connection", "close")
            self.close_connection = True
        self.end_headers()
        self.wfile.write(data)

    def _read_body(self) -> dict[str, Any] | None:
        raw_len = self.headers.get("Content-Length")
        if raw_len is None:
            return None
        try:
            length = int(raw_len)
        except ValueError:
            raise ApiError(400, "invalid_length") from None
        if length < 0 or length > self.service.config.max_body_bytes:
            raise ApiError(413, "payload_too_large")
        if length == 0:
            return None
        try:
            body = json.loads(self.rfile.read(length))
        except (ValueError, UnicodeDecodeError):
            raise ApiError(400, "invalid_json") from None
        if not isinstance(body, dict):
            raise ApiError(400, "invalid_json", "body must be a JSON object")
        return body

    def _dispatch(self) -> None:
        path = urlsplit(self.path).path
        try:
            if path == "/healthz" and self.command == "GET":
                self._send(200, {"ok": True})
                return
            # Authentication comes from the Authorization header only; a query string is never consulted.
            scope = resolve_scope(self.service.config, self.headers.get("Authorization"))
            if scope is None:
                self._send(401, {"error": "unauthorized"}, close=True)
                return
            segments = [unquote(p) for p in path.strip("/").split("/")]
            status, payload = self.service.handle(scope, self.command, segments, self._read_body())
            self._send(status, payload)
        except ApiError as exc:
            self._send(exc.status, {"error": exc.code, **({"detail": exc.detail} if exc.detail else {})}, close=exc.status in (400, 413))
        except Exception:  # noqa: BLE001 - never leak internals to the caller
            sys.stderr.write(f"internal error on {self.command} {path}\n{traceback.format_exc()}")
            self._send(500, {"error": "internal_error"}, close=True)

    do_GET = do_POST = do_PUT = do_DELETE = _dispatch


def make_server(service: Service, host: str, port: int) -> ThreadingHTTPServer:
    handler = type("Handler", (_Handler,), {"service": service})
    server = ThreadingHTTPServer((host, port), handler)
    server.daemon_threads = True
    return server
