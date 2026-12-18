"""Defect API client (ADR-0013 §2): agent token, fencing version and an idempotency key on every mutation."""
from __future__ import annotations

import json
import threading
import time
import urllib.error
import urllib.request
from dataclasses import dataclass
from typing import Any

from .redact import redact, truncate


class ApiError(Exception):
    def __init__(self, status: int, message: str):
        super().__init__(f"HTTP {status}: {message}")
        self.status = status
        self.message = message


class LeaseUnavailable(ApiError):
    """The lease was refused: another run holds it (409) or the factory is paused / capped / handed off (423)."""


class LeaseLost(ApiError):
    """The fencing version is no longer current (409): this run must stop writing."""


@dataclass(frozen=True)
class Lease:
    run_id: str
    version: int
    expires_at: int | None


class ApiClient:
    def __init__(self, base_url: str, token: str, run_id: str, defect_id: str, *, comment_max_chars: int = 4000,
                 timeout_s: float = 30.0, retries: int = 3, backoff_s: float = 0.5, secrets: tuple[str, ...] = ()):
        self.base_url = base_url.rstrip("/")
        self._token = token
        self.run_id = run_id
        self.defect_id = defect_id
        self.comment_max_chars = comment_max_chars
        self._timeout = timeout_s
        self._retries = retries
        self._backoff = backoff_s
        self._secrets = (token, *secrets)
        self._lock = threading.Lock()
        self._seq = 0
        self._lease: Lease | None = None
        self.lost = False

    # --- transport -----------------------------------------------------------------------------------------
    def _request(self, method: str, path: str, body: dict[str, Any] | None) -> dict[str, Any]:
        data = None if body is None else json.dumps(body).encode()
        request = urllib.request.Request(self.base_url + path, data=data, method=method)
        request.add_header("Authorization", "Bearer " + self._token)
        request.add_header("Accept", "application/json")
        if data is not None:
            request.add_header("Content-Type", "application/json")
        last: Exception | None = None
        for attempt in range(self._retries):
            try:
                with urllib.request.urlopen(request, timeout=self._timeout) as resp:  # noqa: S310 - fixed Hub URL
                    raw = resp.read()
                return json.loads(raw) if raw.strip() else {}
            except urllib.error.HTTPError as exc:
                text = exc.read().decode("utf-8", "replace")
                if exc.code < 500:
                    raise ApiError(exc.code, redact(truncate(text, 500), self._secrets)) from None
                last = ApiError(exc.code, redact(truncate(text, 500), self._secrets))
            except (urllib.error.URLError, TimeoutError, ConnectionError, json.JSONDecodeError) as exc:
                last = ApiError(0, f"{type(exc).__name__}")
            if attempt + 1 < self._retries:
                time.sleep(self._backoff * (2**attempt))
        assert last is not None
        raise last

    def _key(self, action: str, key: str | None) -> str:
        if key:
            return f"{self.run_id}:{key}"
        with self._lock:
            self._seq += 1
            return f"{self.run_id}:{action}:{self._seq}"

    def _fenced(self, method: str, path: str, action: str, payload: dict[str, Any], key: str | None) -> dict[str, Any]:
        if self.lost:
            raise LeaseLost(409, "lease already lost")
        if self._lease is None:
            raise RuntimeError("no lease held")
        body = {"run_id": self.run_id, "lease_version": self._lease.version,
                "idempotency_key": self._key(action, key), **payload}
        try:
            return self._request(method, path, body)
        except ApiError as exc:
            if exc.status == 409:
                self.lost = True
                raise LeaseLost(exc.status, exc.message) from None
            raise

    # --- routes --------------------------------------------------------------------------------------------
    @property
    def lease(self) -> Lease | None:
        return self._lease

    def acquire_lease(self, ttl_s: int) -> Lease:
        body = {"run_id": self.run_id, "ttl_s": ttl_s, "idempotency_key": self._key("lease", "lease")}
        try:
            resp = self._request("POST", f"/v1/defects/{self.defect_id}/lease", body)
        except ApiError as exc:
            if exc.status in (409, 423):
                raise LeaseUnavailable(exc.status, exc.message) from None
            raise
        raw = resp.get("lease", resp)
        self._lease = Lease(str(raw.get("run_id", self.run_id)), int(raw["version"]), raw.get("expires_at"))
        return self._lease

    def get_defect(self) -> dict[str, Any]:
        resp = self._request("GET", f"/v1/defects/{self.defect_id}", None)
        return resp.get("defect", resp)

    def comment(self, kind: str, text: str, *, next_check_after: int | None = None, key: str | None = None) -> None:
        if kind not in ("progress", "checkpoint"):
            raise ValueError("comment kind must be progress or checkpoint")
        payload: dict[str, Any] = {"kind": kind, "text": truncate(redact(text, self._secrets), self.comment_max_chars)}
        if next_check_after is not None:
            payload["next_check_after"] = int(next_check_after)
        self._fenced("POST", f"/v1/defects/{self.defect_id}/comments", "comment", payload, key)

    def handoff(self, reason: str, *, key: str | None = None) -> None:
        payload = {"reason": truncate(redact(reason, self._secrets), self.comment_max_chars)}
        self._fenced("POST", f"/v1/defects/{self.defect_id}/handoff", "handoff", payload, key or "handoff")

    def close(self, evidence: dict[str, Any], *, key: str | None = None) -> dict[str, Any]:
        return self._fenced("POST", f"/v1/defects/{self.defect_id}/close", "close", {"evidence": evidence},
                            key or "close")

    def release(self, *, key: str | None = None) -> None:
        self._fenced("DELETE", f"/v1/defects/{self.defect_id}/lease", "release", {}, key or "release")
