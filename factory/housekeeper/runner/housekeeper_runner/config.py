"""Runner configuration: read once from the environment the trusted scheduler hands the container."""
from __future__ import annotations

import re
from collections.abc import Mapping
from dataclasses import dataclass, field
from pathlib import Path
from urllib.parse import urlsplit

_SAFE_ID = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")
_REPO = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$")
_PROVIDER = re.compile(r"^[a-z0-9][a-z0-9-]{0,40}$")
_MODEL = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._:/-]{0,100}$")

# Paths the operator owns (ADR-0013 §1, CODEOWNERS): a change touching them is never presented as ready.
DEFAULT_PROTECTED_PATHS = (
    "factory/housekeeper/",
    "hub/images/housekeeper/",
    "hub/images/housekeeper-hub/",
    "hub/housekeeper/",
    "hub/credential-gateway/",
    "hub/sandbox/egress-allowlist.yaml",
    "hub/compose.yaml",
    "internal/sandboxbroker/",
    "internal/housekeeper/",
    "cmd/housekeeper-scheduler/",
    ".github/",
    "CODEOWNERS",
    "AGENTS.md",
)
# Focused checks the runner is willing to execute itself, limited to the toolchain the runner image ships (Python and
# pytest); anything else the agent proposes is refused and the fix stays unverified (heavyweight checks belong to CI).
DEFAULT_CHECK_ALLOW = ("python -m pytest", "python3 -m pytest", "pytest")

_REQUIRED = (
    "HOUSEKEEPER_API_URL",
    "HOUSEKEEPER_AGENT_TOKEN",
    "HOUSEKEEPER_RUN_ID",
    "HOUSEKEEPER_DEFECT_ID",
    "HOUSEKEEPER_FORGE_TOKEN",
    "HOUSEKEEPER_FORGE_REPO",
    "HOUSEKEEPER_LLM_BASE_URL",
    "HOUSEKEEPER_MODEL",
    "HOUSEKEEPER_MAX_TIME_S",
    "HOUSEKEEPER_MAX_COST_USD",
)


class ConfigError(ValueError):
    """The container was started with a missing or malformed setting."""


def _csv(value: str | None, default: tuple[str, ...]) -> tuple[str, ...]:
    if value is None or not value.strip():
        return default
    return tuple(item.strip() for item in value.split(",") if item.strip())


def _number(env: Mapping[str, str], name: str, default: float | None, low: float, high: float) -> float:
    raw = env.get(name, "").strip()
    if not raw:
        if default is None:
            raise ConfigError(f"{name} is required")
        return default
    try:
        value = float(raw)
    except ValueError as exc:
        raise ConfigError(f"{name} must be a number") from exc
    if not low <= value <= high:
        raise ConfigError(f"{name} must be between {low:g} and {high:g}")
    return value


def _url(env: Mapping[str, str], name: str, default: str | None = None, *, allow_file: bool = False) -> str:
    raw = env.get(name, "").strip() or (default or "")
    parts = urlsplit(raw)
    if parts.scheme not in ({"http", "https", "file"} if allow_file else {"http", "https"}) or (
            parts.scheme != "file" and not parts.hostname):
        raise ConfigError(f"{name} must be an http(s) URL")
    if parts.username or parts.password:
        raise ConfigError(f"{name} must not embed credentials")
    return raw.rstrip("/")


@dataclass(frozen=True)
class Config:
    api_url: str
    agent_token: str = field(repr=False)
    run_id: str
    defect_id: str
    forge_token: str = field(repr=False)
    forge_repo: str
    llm_base_url: str
    model: str
    max_time_s: int
    max_cost_usd: float
    llm_provider: str = "anthropic"
    forge_api_url: str = "https://api.github.com"
    forge_git_url: str = "https://github.com"
    base_branch: str = "main"
    work_dir: Path = Path("/work")
    home_dir: Path = Path("/tmp/housekeeper-home")
    omp_bin: str = "omp"
    lease_ttl_s: int = 0
    heartbeat_s: int = 0
    kill_grace_s: int = 60
    comment_max_chars: int = 4000
    check_timeout_s: int = 300
    max_checks: int = 5
    max_diff_bytes: int = 1_000_000
    pr_recheck_s: int = 3600
    check_allow: tuple[str, ...] = DEFAULT_CHECK_ALLOW
    protected_paths: tuple[str, ...] = DEFAULT_PROTECTED_PATHS

    @property
    def branch(self) -> str:
        return f"housekeeper/{self.defect_id}"

    @property
    def pristine_dir(self) -> Path:
        return self.work_dir / "pristine"

    @property
    def repo_dir(self) -> Path:
        return self.work_dir / "repo"

    @property
    def task_path(self) -> Path:
        return self.work_dir / "task.md"

    @property
    def schema_path(self) -> Path:
        return self.work_dir / "output-schema.json"

    @property
    def events_path(self) -> Path:
        return self.work_dir / "omp-events.jsonl"

    @property
    def omp_agent_dir(self) -> Path:
        return self.home_dir / "omp-agent"

    @property
    def secret_values(self) -> tuple[str, ...]:
        return (self.agent_token, self.forge_token)

    @classmethod
    def from_env(cls, env: Mapping[str, str]) -> Config:
        missing = [name for name in _REQUIRED if not env.get(name, "").strip()]
        if missing:
            raise ConfigError("missing required settings: " + ", ".join(missing))
        run_id, defect_id = env["HOUSEKEEPER_RUN_ID"].strip(), env["HOUSEKEEPER_DEFECT_ID"].strip()
        for name, value in (("HOUSEKEEPER_RUN_ID", run_id), ("HOUSEKEEPER_DEFECT_ID", defect_id)):
            if not _SAFE_ID.match(value):
                raise ConfigError(f"{name} must match {_SAFE_ID.pattern}")
        repo = env["HOUSEKEEPER_FORGE_REPO"].strip()
        if not _REPO.match(repo):
            raise ConfigError("HOUSEKEEPER_FORGE_REPO must be <owner>/<name>")
        model = env["HOUSEKEEPER_MODEL"].strip()
        provider = env.get("HOUSEKEEPER_LLM_PROVIDER", "").strip() or "anthropic"
        if "/" in model:  # an explicit `provider/model` wins over the default provider
            provider, _, model = model.partition("/")
        if not _PROVIDER.match(provider) or not _MODEL.match(model):
            raise ConfigError("HOUSEKEEPER_MODEL / HOUSEKEEPER_LLM_PROVIDER are malformed")
        base = env.get("HOUSEKEEPER_BASE_BRANCH", "").strip() or "main"
        if not re.match(r"^[A-Za-z0-9][A-Za-z0-9._/-]{0,80}$", base) or ".." in base:
            raise ConfigError("HOUSEKEEPER_BASE_BRANCH is malformed")
        max_time = int(_number(env, "HOUSEKEEPER_MAX_TIME_S", None, 1, 7200))
        lease_ttl = int(_number(env, "HOUSEKEEPER_LEASE_TTL_S", max_time + 600, 30, 14400))
        heartbeat = int(_number(env, "HOUSEKEEPER_HEARTBEAT_S", max(lease_ttl // 3, 1), 1, 14400))
        return cls(
            api_url=_url(env, "HOUSEKEEPER_API_URL"),
            agent_token=env["HOUSEKEEPER_AGENT_TOKEN"].strip(),
            run_id=run_id,
            defect_id=defect_id,
            forge_token=env["HOUSEKEEPER_FORGE_TOKEN"].strip(),
            forge_repo=repo,
            llm_base_url=_url(env, "HOUSEKEEPER_LLM_BASE_URL"),
            model=model,
            max_time_s=max_time,
            max_cost_usd=_number(env, "HOUSEKEEPER_MAX_COST_USD", None, 0.01, 1000),
            llm_provider=provider,
            forge_api_url=_url(env, "HOUSEKEEPER_FORGE_API_URL", "https://api.github.com"),
            forge_git_url=_url(env, "HOUSEKEEPER_FORGE_GIT_URL", "https://github.com", allow_file=True),
            base_branch=base,
            work_dir=Path(env.get("HOUSEKEEPER_WORK_DIR", "").strip() or "/work"),
            home_dir=Path(env.get("HOUSEKEEPER_HOME", "").strip() or "/tmp/housekeeper-home"),
            omp_bin=env.get("HOUSEKEEPER_OMP_BIN", "").strip() or "omp",
            lease_ttl_s=lease_ttl,
            heartbeat_s=heartbeat,
            kill_grace_s=int(_number(env, "HOUSEKEEPER_KILL_GRACE_S", 60, 0, 600)),
            comment_max_chars=int(_number(env, "HOUSEKEEPER_COMMENT_MAX_CHARS", 4000, 200, 65536)),
            check_timeout_s=int(_number(env, "HOUSEKEEPER_CHECK_TIMEOUT_S", 300, 1, 3600)),
            max_checks=int(_number(env, "HOUSEKEEPER_MAX_CHECKS", 5, 0, 20)),
            max_diff_bytes=int(_number(env, "HOUSEKEEPER_MAX_DIFF_BYTES", 1_000_000, 1024, 50_000_000)),
            pr_recheck_s=int(_number(env, "HOUSEKEEPER_PR_RECHECK_S", 3600, 60, 604800)),
            check_allow=_csv(env.get("HOUSEKEEPER_CHECK_ALLOW"), DEFAULT_CHECK_ALLOW),
            protected_paths=_csv(env.get("HOUSEKEEPER_PROTECTED_PATHS"), DEFAULT_PROTECTED_PATHS),
        )
