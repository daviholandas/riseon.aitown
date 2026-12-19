"""Poller configuration read from the environment. Secrets are held in memory only and never rendered."""
from __future__ import annotations

import os
from dataclasses import dataclass, field
from urllib.parse import urlsplit

DEFAULT_TELEGRAM_API_BASE = "https://api.telegram.org"
DEFAULT_STATE_DIR = "/var/lib/housekeeper-poller"


class ConfigError(ValueError):
    """Configuration problem. The message names variables, never values."""


def _parse_int(name: str, raw: str) -> int:
    try:
        return int(raw.strip(), 10)
    except ValueError:
        raise ConfigError(f"{name} must be an integer") from None


def _parse_id_list(name: str, raw: str) -> frozenset[int]:
    out: set[int] = set()
    for part in raw.replace(";", ",").split(","):
        part = part.strip()
        if part:
            out.add(_parse_int(name, part))
    if not out:
        raise ConfigError(f"{name} must list at least one id")
    return frozenset(out)


def _http_url(name: str, raw: str) -> str:
    parts = urlsplit(raw.strip())
    if parts.scheme not in ("http", "https") or not parts.hostname:
        raise ConfigError(f"{name} must be an http(s) URL")
    if parts.username or parts.password or parts.query or parts.fragment:
        raise ConfigError(f"{name} must not carry credentials, a query or a fragment")
    return raw.strip().rstrip("/")


def _float(env: dict[str, str], name: str, default: float, low: float, high: float) -> float:
    raw = env.get(name, "").strip()
    if not raw:
        return default
    try:
        value = float(raw)
    except ValueError:
        raise ConfigError(f"{name} must be a number") from None
    if not low <= value <= high:
        raise ConfigError(f"{name} must be within [{low}, {high}]")
    return value


@dataclass(frozen=True)
class Config:
    bot_token: str = field(repr=False)
    api_token: str = field(repr=False)
    chat_id: int
    user_ids: frozenset[int]
    api_url: str
    telegram_base: str = DEFAULT_TELEGRAM_API_BASE
    state_dir: str = DEFAULT_STATE_DIR
    long_poll_s: int = 25
    http_timeout_s: float = 10.0
    notify_interval_s: float = 60.0
    backoff_min_s: float = 1.0
    backoff_max_s: float = 60.0

    @classmethod
    def from_env(cls, env: dict[str, str] | None = None) -> "Config":
        env = dict(os.environ if env is None else env)

        def need(name: str) -> str:
            value = env.get(name, "").strip()
            if not value:
                raise ConfigError(f"{name} is required")
            return value

        return cls(
            bot_token=need("TELEGRAM_BOT_TOKEN"),
            api_token=need("HOUSEKEEPER_POLLER_TOKEN"),
            chat_id=_parse_int("TELEGRAM_OPERATOR_CHAT_ID", need("TELEGRAM_OPERATOR_CHAT_ID")),
            user_ids=_parse_id_list("TELEGRAM_OPERATOR_USER_IDS", need("TELEGRAM_OPERATOR_USER_IDS")),
            api_url=_http_url("HOUSEKEEPER_API_URL", need("HOUSEKEEPER_API_URL")),
            telegram_base=_http_url(
                "TELEGRAM_API_BASE", env.get("TELEGRAM_API_BASE", "").strip() or DEFAULT_TELEGRAM_API_BASE
            ),
            state_dir=env.get("HOUSEKEEPER_POLLER_STATE_DIR", "").strip() or DEFAULT_STATE_DIR,
            long_poll_s=int(_float(env, "HOUSEKEEPER_POLLER_LONG_POLL_S", 25, 0, 50)),
            http_timeout_s=_float(env, "HOUSEKEEPER_POLLER_HTTP_TIMEOUT_S", 10.0, 1, 120),
            notify_interval_s=_float(env, "HOUSEKEEPER_POLLER_NOTIFY_INTERVAL_S", 60.0, 1, 86400),
            backoff_min_s=_float(env, "HOUSEKEEPER_POLLER_BACKOFF_MIN_S", 1.0, 0.01, 600),
            backoff_max_s=_float(env, "HOUSEKEEPER_POLLER_BACKOFF_MAX_S", 60.0, 0.01, 3600),
        )
