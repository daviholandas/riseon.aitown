"""API configuration from the environment (name contract of ADR-0013 addendum). Caps are configuration, never constants."""
from __future__ import annotations

import os
import re
from collections.abc import Mapping
from dataclasses import dataclass

_SHA256_HEX = re.compile(r"\A[0-9a-f]{64}\Z")

SCOPES = ("agent", "poller", "writer")


class ConfigError(ValueError):
    pass


def _int(env: Mapping[str, str], name: str, default: int, *, minimum: int = 0) -> int:
    raw = (env.get(name) or "").strip()
    if not raw:
        return default
    try:
        value = int(raw)
    except ValueError:
        raise ConfigError(f"{name} must be an integer") from None
    if value < minimum:
        raise ConfigError(f"{name} must be >= {minimum}")
    return value


def _digest(env: Mapping[str, str], name: str) -> str | None:
    raw = (env.get(name) or "").strip().lower()
    if not raw:
        return None
    if not _SHA256_HEX.match(raw):
        raise ConfigError(f"{name} must be a 64-character hex SHA-256 digest")
    return raw


@dataclass(frozen=True)
class Config:
    token_digests: Mapping[str, str]  # scope -> sha256 hex; a scope without a digest rejects every request
    operator_user_ids: frozenset[str]
    db_path: str = "/var/lib/housekeeper/state.db"
    listen_host: str = "0.0.0.0"
    listen_port: int = 8080
    max_leases_per_fingerprint: int = 3
    max_leases_per_day: int = 12
    max_concurrent: int = 1
    comment_max_chars: int = 4000
    lease_ttl_max_s: int = 1800
    max_body_bytes: int = 1_048_576
    forge_repo: str = ""
    forge_read_token: str = ""
    # Path prefixes whose change on the merged commit means the fix needs deployment, whatever the run claims.
    deploy_path_prefixes: tuple[str, ...] = ("hub/", "spoke/", "terraform/", "ansible/")

    @classmethod
    def from_env(cls, env: Mapping[str, str] | None = None) -> Config:
        env = os.environ if env is None else env
        digests: dict[str, str] = {}
        for scope in SCOPES:
            value = _digest(env, f"HOUSEKEEPER_{scope.upper()}_TOKEN_SHA256")
            if value:
                digests[scope] = value
        if len(set(digests.values())) != len(digests):
            raise ConfigError("agent, poller and writer token digests must be mutually distinct")
        raw_ids = [p.strip() for p in (env.get("HOUSEKEEPER_OPERATOR_USER_IDS") or "").split(",") if p.strip()]
        if not all(uid.isdigit() for uid in raw_ids):
            raise ConfigError("HOUSEKEEPER_OPERATOR_USER_IDS must be a comma-separated list of numeric user ids")
        operators = frozenset(str(int(uid)) for uid in raw_ids)
        listen = (env.get("HOUSEKEEPER_LISTEN") or "0.0.0.0:8080").strip()
        host, _, port = listen.rpartition(":")
        if not host or not port.isdigit():
            raise ConfigError("HOUSEKEEPER_LISTEN must be host:port")
        prefixes = tuple(p.strip() for p in (env.get("HOUSEKEEPER_DEPLOY_PATH_PREFIXES") or "").split(",") if p.strip())
        return cls(
            token_digests=digests,
            operator_user_ids=operators,
            db_path=(env.get("HOUSEKEEPER_DB_PATH") or cls.db_path).strip(),
            listen_host=host,
            listen_port=int(port),
            max_leases_per_fingerprint=_int(env, "HOUSEKEEPER_MAX_LEASES_PER_FINGERPRINT", 3),
            max_leases_per_day=_int(env, "HOUSEKEEPER_MAX_LEASES_PER_DAY", 12),
            max_concurrent=_int(env, "HOUSEKEEPER_MAX_CONCURRENT", 1),
            comment_max_chars=_int(env, "HOUSEKEEPER_COMMENT_MAX_CHARS", 4000, minimum=1),
            lease_ttl_max_s=_int(env, "HOUSEKEEPER_LEASE_TTL_MAX_S", 1800, minimum=1),
            forge_repo=(env.get("HOUSEKEEPER_FORGE_REPO") or "").strip(),
            forge_read_token=(env.get("HOUSEKEEPER_FORGE_READ_TOKEN") or "").strip(),
            **({"deploy_path_prefixes": prefixes} if prefixes else {}),
        )
