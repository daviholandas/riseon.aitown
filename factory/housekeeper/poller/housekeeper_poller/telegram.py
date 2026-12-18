"""Telegram Bot API client (long polling only). The bot token lives in the URL path and is never logged."""
from __future__ import annotations

from .http import TransportError, request_json


class TelegramError(Exception):
    """Telegram or transport failure. Message never contains the token, URL or response text."""

    def __init__(self, reason: str, retry_after: float = 0.0) -> None:
        super().__init__(reason)
        self.reason = reason
        self.retry_after = retry_after


class TelegramClient:
    def __init__(self, base_url: str, token: str, timeout: float) -> None:
        self._prefix = f"{base_url}/bot{token}/"
        self._timeout = timeout

    def _call(self, method: str, params: dict, *, timeout: float | None = None) -> object:
        try:
            status, payload = request_json(
                "POST", self._prefix + method, headers={}, body=params, timeout=timeout or self._timeout
            )
        except TransportError as exc:
            raise TelegramError(f"{method}: {exc}") from None
        if status == 200 and isinstance(payload, dict) and payload.get("ok") is True:
            return payload.get("result")
        retry_after = 0.0
        if isinstance(payload, dict):
            ra = (payload.get("parameters") or {}).get("retry_after") if isinstance(payload.get("parameters"), dict) else 0
            if isinstance(ra, (int, float)) and not isinstance(ra, bool):
                retry_after = float(min(max(ra, 0), 300))
        raise TelegramError(f"{method}: HTTP {status}", retry_after)

    def get_updates(self, offset: int | None, long_poll_s: int) -> list[dict]:
        params: dict = {"timeout": long_poll_s, "allowed_updates": ["message", "callback_query"]}
        if offset is not None:
            params["offset"] = offset
        result = self._call("getUpdates", params, timeout=long_poll_s + self._timeout)
        if not isinstance(result, list):
            raise TelegramError("getUpdates: malformed result")
        return [u for u in result if isinstance(u, dict)]

    def send_message(self, chat_id: int, text: str, reply_markup: dict | None = None) -> None:
        params: dict = {
            "chat_id": chat_id,
            "text": text,
            "parse_mode": "HTML",
            "disable_web_page_preview": True,
        }
        if reply_markup:
            params["reply_markup"] = reply_markup
        self._call("sendMessage", params)

    def answer_callback(self, callback_query_id: str, text: str) -> None:
        self._call("answerCallbackQuery", {"callback_query_id": callback_query_id, "text": text})
