"""Client for the Housekeeper defect API using the poller token (never the agent or writer token)."""
from __future__ import annotations

from urllib.parse import quote

from .http import TransportError, request_json


class ApiUnavailable(Exception):
    """The API did not durably accept or answer the request; the caller must not advance any offset."""

    def __init__(self, reason: str) -> None:
        super().__init__(reason)
        self.reason = reason


class ApiRejected(Exception):
    """The API answered definitively with a 4xx for this specific request; retrying cannot help."""

    def __init__(self, status: int) -> None:
        super().__init__(f"HTTP {status}")
        self.status = status


# 401/403 mean the poller token or operator allowlist is misconfigured: fail closed and keep the update queued.
_RETRYABLE_4XX = frozenset({401, 403, 408, 425, 429})


class ApiClient:
    def __init__(self, base_url: str, token: str, timeout: float) -> None:
        self._base = base_url
        self._headers = {"Authorization": f"Bearer {token}"}
        self._timeout = timeout

    def _call(self, method: str, path: str, body: object | None = None) -> object:
        try:
            status, payload = request_json(
                method, self._base + path, headers=self._headers, body=body, timeout=self._timeout
            )
        except TransportError as exc:
            raise ApiUnavailable(str(exc)) from None
        if 200 <= status < 300:
            return payload
        if status >= 500 or status in _RETRYABLE_4XX or status < 200 or 300 <= status < 400:
            raise ApiUnavailable(f"HTTP {status}")
        raise ApiRejected(status)

    def list_defects(self) -> dict:
        payload = self._call("GET", "/v1/defects")
        if not isinstance(payload, dict):
            raise ApiUnavailable("malformed response")
        return payload

    def operator_input(self, defect_id: str, *, update_id: int, chat_id: int, user_id: int, action: str) -> None:
        self._call(
            "POST",
            f"/v1/defects/{quote(defect_id, safe='')}/operator-input",
            {"update_id": update_id, "telegram_chat_id": chat_id, "telegram_user_id": user_id, "action": action},
        )

    def control(self, *, update_id: int, chat_id: int, user_id: int, action: str) -> None:
        self._call(
            "POST",
            "/v1/control",
            {"update_id": update_id, "telegram_chat_id": chat_id, "telegram_user_id": user_id, "action": action},
        )
