"""Model selection validation, profile rendering, live catalog, and probe testing for Hermes.

Used by both `dispatcher-runner.py` (catalog endpoint, probe endpoint, run validation) and
`aitown-hermes-role.py` (rendering the per-run config.yaml from the image profile).

Security invariants:
- Provider policy per role is hardcoded here and matches `factory/config/roles.yaml` and
  `internal/dispatch/models.go` so the Reviewer stays independent from Lead and Engineer.
- Model overrides replace `model.provider`, `model.default`, and `fallback_providers`. With the agent runtime,
  the Claude login plugin is also disabled.
- Tokens, headers, URLs, and raw provider errors are never returned to callers.
"""

from __future__ import annotations

import argparse
import concurrent.futures
import copy
import datetime
import json
import os
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any

CLAUDE_PROVIDER = "claude-subscription-directsdk-experimental"
ROLE_TO_PROFILE = {
    "lead": "architect-lead",
    "architect-lead": "architect-lead",
    "engineer": "engineer",
    "reviewer": "reviewer",
}
# What the runner accepts. Z.AI for the Lead is only for the agent runtime (ADR-0016), where the dispatcher keeps the
# Reviewer away from the provider of whoever wrote the change. Without it the dispatcher never asks for that pair:
# factory/config/roles.yaml keeps the providers of the Lead and the Reviewer apart.
ROLE_PROVIDERS = {
    "architect-lead": (CLAUDE_PROVIDER, "openai-codex", "minimax", "zai"),
    "engineer": ("openai-codex", "minimax", CLAUDE_PROVIDER),
    "reviewer": ("zai", "kilo"),
}
PROVIDER_REQUIRED_PLUGIN = {
    CLAUDE_PROVIDER: CLAUDE_PROVIDER,
}
PROVIDER_LABELS = {
    CLAUDE_PROVIDER: "Claude",
    "openai-codex": "Codex",
    "minimax": "MiniMax",
    "zai": "Z.AI",
    "kilo": "Kilo",
}
CATALOG_PROVIDERS = (CLAUDE_PROVIDER, "openai-codex", "minimax", "zai", "kilo")
HERMES_CATALOG_PROVIDERS = frozenset({CLAUDE_PROVIDER, "openai-codex"})
KILO_ALLOWED_OWNERS = ("xiaomi", "qwen", "moonshotai", "google", "deepseek")
MODEL_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._:/-]{0,95}$")
CLAUDE_CONTEXT_SUFFIX_RE = re.compile(r"\[1m\]$", re.IGNORECASE)
HIDDEN_VISIBILITIES = frozenset({"hide", "hidden", "none", "internal"})
MAX_MODELS = 4
CACHE_TTL_SECONDS = 3600
REFRESH_COOLDOWN_SECONDS = 15
CATALOG_TIMEOUT_SECONDS = 20
PROBE_TIMEOUT_SECONDS = 60
PROBE_MAX_WORKERS = 2
SESSION_DELETE_TIMEOUT_SECONDS = 10
POOL_CHECK_TIMEOUT_SECONDS = 8
MAX_CATALOG_BYTES = 4 * 1024 * 1024
MAX_CATALOG_MODELS = 200
PROBE_PROMPT = "Reply with OK only."


def normalize_profile(role: str) -> str:
    profile = ROLE_TO_PROFILE.get(role)
    if profile is None:
        raise ValueError("unknown role")
    return profile


def validate_model_entry(profile: str, entry: Any) -> tuple[str, str]:
    if type(entry) is not dict or set(entry.keys()) != {"provider", "model"}:
        raise ValueError("each model entry must have exactly provider and model")
    provider, model = entry["provider"], entry["model"]
    if type(provider) is not str or type(model) is not str:
        raise ValueError("provider and model must be strings")
    if os.environ.get("AITOWN_AGENTS_ENABLED") == "1" and provider == CLAUDE_PROVIDER:
        raise ValueError("Claude login is reserved for the agent runtime")
    if provider not in ROLE_PROVIDERS[profile]:
        raise ValueError(f"provider {provider!r} is not allowed for {profile}")
    if not MODEL_ID_RE.fullmatch(model):
        raise ValueError(f"invalid model identifier {model!r}")
    if provider == "zai" and not model.lower().startswith("glm-"):
        raise ValueError("Z.AI models must start with glm-")
    if provider == "kilo":
        owner, sep, name = model.partition("/")
        if not sep or not name or owner.lower() not in KILO_ALLOWED_OWNERS:
            allowed = ", ".join(KILO_ALLOWED_OWNERS)
            raise ValueError(f"Kilo models must use owner/model with owner in: {allowed}")
    return provider, model


def validate_models(role: str, models: Any) -> list[dict[str, str]]:
    profile = normalize_profile(role)
    if type(models) is not list or not 1 <= len(models) <= MAX_MODELS:
        raise ValueError(f"models must be a list of 1 to {MAX_MODELS} entries")
    seen: set[tuple[str, str]] = set()
    cleaned: list[dict[str, str]] = []
    for entry in models:
        provider, model = validate_model_entry(profile, entry)
        key = (provider, model.lower())
        if key in seen:
            raise ValueError("duplicate provider and model in list")
        seen.add(key)
        cleaned.append({"provider": provider, "model": model})
    return cleaned


def fingerprint_models(models: list[dict[str, str]] | None) -> list[list[str]] | None:
    if models is None:
        return None
    return [[entry["provider"], entry["model"]] for entry in models]


def _check_required_plugins(cfg: dict[str, Any], models: list[dict[str, str]]) -> None:
    plugins = cfg.get("plugins") or {}
    enabled = set(plugins.get("enabled") or [])
    disabled = set(plugins.get("disabled") or [])
    for entry in models:
        required = PROVIDER_REQUIRED_PLUGIN.get(entry["provider"])
        if required and (required not in enabled or required in disabled):
            raise ValueError(f"required provider plugin {required!r} is not enabled for this profile")


def render_config(profile_yaml_text: str, role: str, models: list[dict[str, str]]) -> str:
    """Render the model selection and enforce the agent runtime's plugin policy."""
    import yaml

    profile = normalize_profile(role)
    cleaned = validate_models(profile, models)
    cfg = yaml.safe_load(profile_yaml_text)
    if not isinstance(cfg, dict):
        raise ValueError("image profile config.yaml is not a mapping")
    _check_required_plugins(cfg, cleaned)
    if os.environ.get("AITOWN_AGENTS_ENABLED") == "1":
        plugins = cfg.setdefault("plugins", {})
        plugins["enabled"] = [p for p in plugins.get("enabled", []) if p != CLAUDE_PROVIDER]
        disabled = plugins.setdefault("disabled", [])
        if CLAUDE_PROVIDER not in disabled:
            disabled.append(CLAUDE_PROVIDER)
    model_section = cfg.get("model")
    if not isinstance(model_section, dict):
        model_section = {}
        cfg["model"] = model_section
    model_section["provider"] = cleaned[0]["provider"]
    model_section["default"] = cleaned[0]["model"]
    cfg["fallback_providers"] = [
        {"provider": entry["provider"], "model": entry["model"]} for entry in cleaned[1:]
    ]
    return yaml.safe_dump(cfg, sort_keys=False, allow_unicode=True)


def write_run_config(profile_config: Path, dest_path: Path, role: str, models: list[dict[str, str]]) -> None:
    rendered = render_config(profile_config.read_text(encoding="utf-8"), role, models)
    fd, tmp_name = tempfile.mkstemp(prefix=".config-", dir=dest_path.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(rendered)
            handle.flush()
            os.fsync(handle.fileno())
        os.chmod(tmp_name, 0o444)
        os.replace(tmp_name, dest_path)
    finally:
        if os.path.exists(tmp_name):
            os.unlink(tmp_name)


def read_models_file(path: Path, role: str) -> list[dict[str, str]]:
    raw = path.read_text(encoding="utf-8")
    data = json.loads(raw)
    return validate_models(role, data)


def write_models_file(directory: Path, models: list[dict[str, str]]) -> Path:
    fd, tmp_name = tempfile.mkstemp(prefix="models-", suffix=".json", dir=directory)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            json.dump(models, handle)
            handle.flush()
            os.fsync(handle.fileno())
        os.chmod(tmp_name, 0o444)
        return Path(tmp_name)
    except BaseException:
        if os.path.exists(tmp_name):
            os.unlink(tmp_name)
        raise


def classify_failure_reason(reason: Any) -> str:
    if reason in ("rate_limit", "upstream_rate_limit", "billing"):
        return "quota"
    if reason in ("auth", "auth_permanent", "claude_code_refresh_blocked", "launch_credentials_unavailable"):
        return "login"
    if reason in ("overloaded", "server_error", "timeout", "local_runtime_unavailable"):
        return "unavailable"
    if reason in ("model_not_found", "model_entitlement"):
        return "unknown_model"
    return "other"


def valid_retry_at(reset: Any, now: float | None = None) -> int | None:
    current = time.time() if now is None else now
    if type(reset) in (int, float) and current <= reset <= current + 366 * 86400:
        return int(reset)
    return None


def _utc_iso(ts: float | None = None) -> str:
    val = time.time() if ts is None else ts
    return datetime.datetime.fromtimestamp(val, tz=datetime.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def _http_get_json(url: str, headers: dict[str, str], timeout: float = CATALOG_TIMEOUT_SECONDS) -> Any:
    req = urllib.request.Request(url, headers={"Accept": "application/json", **headers}, method="GET")
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        data = resp.read(MAX_CATALOG_BYTES + 1)
        if len(data) > MAX_CATALOG_BYTES:
            raise ValueError("oversized catalog response")
        return json.loads(data.decode("utf-8"))


def _http_status_error_kind(code: int) -> str:
    if code in (401, 403):
        return "login"
    if code == 429:
        return "quota"
    return "unavailable"


def _is_hidden_entry(entry: dict[str, Any]) -> bool:
    if entry.get("hidden") is True or entry.get("deprecated") is True or entry.get("internal") is True:
        return True
    vis = entry.get("visibility")
    if isinstance(vis, str) and vis.strip().lower() in HIDDEN_VISIBILITIES:
        return True
    status = entry.get("status")
    if isinstance(status, str) and status.strip().lower() in {"deprecated", "internal", "hidden", "retired"}:
        return True
    return False


def _normalize_catalog_id(provider: str, model_id: str) -> str:
    cleaned = model_id.strip()
    if provider == CLAUDE_PROVIDER:
        cleaned = CLAUDE_CONTEXT_SUFFIX_RE.sub("", cleaned)
    return cleaned


def _filter_catalog_entries(provider: str, raw_entries: list[Any]) -> list[dict[str, str]]:
    seen: set[str] = set()
    out: list[dict[str, str]] = []
    for item in raw_entries:
        if isinstance(item, str):
            raw_id = item.strip()
            display = ""
        elif isinstance(item, dict):
            if _is_hidden_entry(item):
                continue
            raw_id = str(item.get("slug") or item.get("id") or "").strip()
            display = str(item.get("display_name") or item.get("name") or "").strip()
        else:
            continue
        model_id = _normalize_catalog_id(provider, raw_id)
        if provider == CLAUDE_PROVIDER and display:
            display = CLAUDE_CONTEXT_SUFFIX_RE.sub("", display).strip()
        if provider == "openai-codex" and model_id.lower().endswith("-900k"):
            continue
        if not model_id or not MODEL_ID_RE.fullmatch(model_id):
            continue
        if provider == "zai" and not model_id.lower().startswith("glm-"):
            continue
        if provider == "kilo":
            owner, sep, name = model_id.partition("/")
            if not sep or not name or owner.lower() not in KILO_ALLOWED_OWNERS:
                continue
        key = model_id.lower()
        if key in seen:
            continue
        seen.add(key)
        final_name = display or model_id
        if len(final_name) > 120:
            final_name = final_name[:120]
        out.append({"id": model_id, "name": final_name})
        if len(out) >= MAX_CATALOG_MODELS:
            break
    out.sort(key=lambda m: m["id"].lower())
    return out


def _extract_models_list(payload: Any) -> list[Any]:
    if isinstance(payload, list):
        return payload
    if isinstance(payload, dict):
        for key in ("models", "data"):
            val = payload.get(key)
            if isinstance(val, list):
                return val
    raise ValueError("unexpected catalog payload shape")


def _provider_result(provider: str, ok: bool, models: list[dict[str, str]] | None = None,
                     error_kind: str = "", fetched_at: str | None = None) -> dict[str, Any]:
    return {
        "provider": provider,
        "label": PROVIDER_LABELS.get(provider, provider),
        "ok": ok,
        "error_kind": error_kind,
        "fetched_at": fetched_at or _utc_iso(),
        "models": models or [],
    }


def _codex_login_present(home: Path) -> bool:
    """True when root auth.json holds a Codex login in credential_pool (real shape) or providers."""
    auth_path = home / "auth.json"
    if not auth_path.is_file():
        return False
    try:
        data = json.loads(auth_path.read_text(encoding="utf-8"))
    except (OSError, ValueError, TypeError):
        return False
    if not isinstance(data, dict):
        return False
    pool = (data.get("credential_pool") or {}).get("openai-codex")
    if isinstance(pool, list):
        for row in pool:
            if isinstance(row, dict) and isinstance(row.get("access_token"), str) and row["access_token"]:
                return True
    tokens = (((data.get("providers") or {}).get("openai-codex") or {}).get("tokens") or {})
    return isinstance(tokens, dict) and isinstance(tokens.get("access_token"), str) and bool(tokens["access_token"])


def _claude_login_present(home: Path, env: dict[str, str]) -> bool:
    config_dir = Path(env.get("CLAUDE_CONFIG_DIR") or str(home / "claude"))
    return (config_dir / ".credentials.json").is_file()


def _hermes_subprocess_env(home: Path, env: dict[str, str]) -> dict[str, str]:
    sub_env = dict(env)
    sub_env["HERMES_HOME"] = str(home)
    if env.get("AITOWN_AGENTS_ENABLED") == "1":
        for key in ("CLAUDE_CONFIG_DIR", "CLAUDE_SUBSCRIPTION_DIRECTSDK_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"):
            sub_env.pop(key, None)
    else:
        sub_env.setdefault("CLAUDE_CONFIG_DIR", str(home / "claude"))
    sub_env.pop("HERMES_BUNDLED_PLUGINS", None)
    return sub_env


def _run_provider_model_ids(provider: str, home: Path, env: dict[str, str],
                            *, python_cmd: str | None = None,
                            timeout: float = CATALOG_TIMEOUT_SECONDS) -> list[str]:
    """Run Hermes' verified `provider_model_ids(provider, force_refresh=True)` in a bounded subprocess."""
    script = (
        "import json, sys; "
        "from hermes_cli.models import provider_model_ids; "
        "print(json.dumps(provider_model_ids(sys.argv[1], force_refresh=True)))"
    )
    py = python_cmd or sys.executable
    proc = subprocess.run(
        [py, "-c", script, provider],
        env=_hermes_subprocess_env(home, env),
        cwd="/",
        stdin=subprocess.DEVNULL,
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    if proc.returncode != 0:
        raise RuntimeError("provider_model_ids failed")
    lines = [line.strip() for line in proc.stdout.splitlines() if line.strip()]
    if not lines:
        raise ValueError("empty catalog output")
    parsed = json.loads(lines[-1])
    if not isinstance(parsed, list) or not all(isinstance(x, str) for x in parsed):
        raise ValueError("unexpected catalog output")
    return parsed


def _fetch_hermes_catalog(provider: str, home: Path, env: dict[str, str],
                          *, python_cmd: str | None = None,
                          timeout: float = CATALOG_TIMEOUT_SECONDS) -> dict[str, Any]:
    if provider == "openai-codex" and not _codex_login_present(home):
        return _provider_result(provider, False, error_kind="login")
    if provider == CLAUDE_PROVIDER and not _claude_login_present(home, env):
        return _provider_result(provider, False, error_kind="login")
    try:
        ids = _run_provider_model_ids(provider, home, env, python_cmd=python_cmd, timeout=timeout)
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError):
        return _provider_result(provider, False, error_kind="unavailable")
    models = _filter_catalog_entries(provider, ids)
    if not models:
        return _provider_result(provider, False, error_kind="unavailable")
    return _provider_result(provider, True, models)


def _fetch_openai_compat_catalog(provider: str, url: str, key: str,
                                 *, extra_headers: dict[str, str] | None = None,
                                 timeout: float = CATALOG_TIMEOUT_SECONDS) -> dict[str, Any]:
    if not url or not key:
        return _provider_result(provider, False, error_kind="not_configured")
    headers = {"Authorization": f"Bearer {key}"}
    if extra_headers:
        headers.update(extra_headers)
    try:
        payload = _http_get_json(url, headers, timeout=timeout)
        entries = _extract_models_list(payload)
        return _provider_result(provider, True, _filter_catalog_entries(provider, entries))
    except urllib.error.HTTPError as exc:
        return _provider_result(provider, False, error_kind=_http_status_error_kind(exc.code))
    except (urllib.error.URLError, TimeoutError, OSError, ValueError):
        return _provider_result(provider, False, error_kind="unavailable")


def _join_models_url(base_url: str, *, with_v1: bool) -> str:
    base = base_url.strip().rstrip("/")
    if not base:
        return ""
    if with_v1 and not base.endswith("/v1"):
        return f"{base}/v1/models"
    return f"{base}/models"


def fetch_catalog(home: Path, env: dict[str, str], *,
                  python_cmd: str | None = None,
                  timeout: float = CATALOG_TIMEOUT_SECONDS) -> dict[str, Any]:
    """Query every provider catalog in parallel with per-provider timeouts."""
    def query(provider: str) -> dict[str, Any]:
        if env.get("AITOWN_AGENTS_ENABLED") == "1" and provider == CLAUDE_PROVIDER:
            return _provider_result(provider, False, error_kind="not_configured")
        if provider in HERMES_CATALOG_PROVIDERS:
            return _fetch_hermes_catalog(provider, home, env, python_cmd=python_cmd, timeout=timeout)
        if provider == "zai":
            url = _join_models_url(env.get("GLM_BASE_URL", ""), with_v1=False)
            key = env.get("ZAI_API_KEY") or env.get("GLM_API_KEY") or ""
            return _fetch_openai_compat_catalog("zai", url, key, timeout=timeout)
        if provider == "minimax":
            url = _join_models_url(env.get("MINIMAX_BASE_URL", ""), with_v1=True)
            key = env.get("MINIMAX_API_KEY") or ""
            return _fetch_openai_compat_catalog(
                "minimax", url, key, extra_headers={"x-api-key": key} if key else None, timeout=timeout
            )
        if provider == "kilo":
            url = _join_models_url(env.get("KILOCODE_BASE_URL", ""), with_v1=False)
            key = env.get("KILOCODE_API_KEY") or ""
            return _fetch_openai_compat_catalog("kilo", url, key, timeout=timeout)
        return _provider_result(provider, False, error_kind="not_configured")

    by_provider: dict[str, dict[str, Any]] = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=len(CATALOG_PROVIDERS)) as pool:
        futures = {pool.submit(query, p): p for p in CATALOG_PROVIDERS}
        for future in concurrent.futures.as_completed(futures):
            provider = futures[future]
            try:
                by_provider[provider] = future.result()
            except Exception:
                by_provider[provider] = _provider_result(provider, False, error_kind="unavailable")
    return {
        "fetched_at": _utc_iso(),
        "cached": False,
        "providers": [by_provider[p] for p in CATALOG_PROVIDERS],
    }


class CatalogCache:
    """Thread-safe 1-hour catalog cache with manual refresh cooldown."""

    def __init__(self, ttl: float = CACHE_TTL_SECONDS, cooldown: float = REFRESH_COOLDOWN_SECONDS):
        self.ttl = ttl
        self.cooldown = cooldown
        self._lock = threading.Lock()
        self._data: dict[str, Any] | None = None
        self._fetched_mono = 0.0
        self._last_refresh_mono = 0.0

    def get(self, home: Path, env: dict[str, str], *, refresh: bool = False,
            python_cmd: str | None = None,
            timeout: float = CATALOG_TIMEOUT_SECONDS) -> tuple[dict[str, Any], bool]:
        """Return (catalog_dict, rate_limited)."""
        now = time.monotonic()
        with self._lock:
            if not refresh and self._data is not None and (now - self._fetched_mono) < self.ttl:
                cached = copy.deepcopy(self._data)
                cached["cached"] = True
                return cached, False
            if refresh and self._data is not None and self._last_refresh_mono > 0 and (now - self._last_refresh_mono) < self.cooldown:
                cached = copy.deepcopy(self._data)
                cached["cached"] = True
                return cached, True
            if refresh:
                self._last_refresh_mono = now
        fresh = fetch_catalog(home, env, python_cmd=python_cmd, timeout=timeout)
        with self._lock:
            self._data = fresh
            self._fetched_mono = time.monotonic()
            return copy.deepcopy(fresh), False


def _stop_process(proc: subprocess.Popen[bytes], grace: float = 5.0) -> None:
    if proc.poll() is None:
        try:
            os.killpg(proc.pid, signal.SIGTERM)
        except ProcessLookupError:
            return
        try:
            proc.wait(timeout=grace)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                return
            proc.wait()


def _check_pool_cooldown(provider: str, model: str, home: Path, env: dict[str, str],
                         *, python_cmd: str | None = None,
                         timeout: float = POOL_CHECK_TIMEOUT_SECONDS) -> tuple[bool, int | None]:
    """Read-only check via Hermes' CredentialPool.limit_state([model]).

    Returns (is_quota_cooled, retry_at_epoch_or_None). Never clears or persists a cooldown.
    """
    script = (
        "import json, sys; "
        "from agent.credential_pool import load_pool; "
        "print(json.dumps(load_pool(sys.argv[1]).limit_state([sys.argv[2]])))"
    )
    py = python_cmd or sys.executable
    try:
        proc = subprocess.run(
            [py, "-c", script, provider, model],
            env=_hermes_subprocess_env(home, env),
            cwd="/",
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            timeout=timeout,
        )
        if proc.returncode != 0:
            return False, None
        lines = [line.strip() for line in proc.stdout.splitlines() if line.strip()]
        if not lines:
            return False, None
        state = json.loads(lines[-1])
    except (OSError, ValueError, subprocess.SubprocessError):
        return False, None
    if not isinstance(state, dict):
        return False, None
    scope = state.get("scope")
    if scope == "account":
        return True, valid_retry_at(state.get("resets_at"))
    if scope == "models":
        models_map = state.get("models")
        if isinstance(models_map, dict) and model in models_map:
            return True, valid_retry_at(models_map[model])
    return False, None


def _delete_probe_session(binary: str, session_id: Any, env: dict[str, str]) -> None:
    """Remove a probe session through Hermes' own CLI; never touches state.db directly."""
    if not isinstance(session_id, str) or not session_id.strip():
        return
    try:
        subprocess.run(
            [binary, "sessions", "delete", "--yes", session_id.strip()],
            env=env,
            cwd="/",
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            timeout=SESSION_DELETE_TIMEOUT_SECONDS,
        )
    except (OSError, subprocess.SubprocessError):
        pass


def _parse_probe_ledger(ledger: Path, code: int, expected_provider: str,
                        expected_model: str) -> tuple[str, int | None, str | None]:
    try:
        report = json.loads(ledger.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return "unavailable", None, None
    if not isinstance(report, dict):
        return "unavailable", None, None
    session_id = report.get("session_id") if isinstance(report.get("session_id"), str) else None
    if code == 0 and report.get("completed") is True and not report.get("failed"):
        actual_provider = report.get("provider")
        actual_model = report.get("model")
        if actual_provider != expected_provider or actual_model != expected_model:
            return "unavailable", None, session_id
        return "ok", None, session_id
    category = classify_failure_reason(report.get("failure_reason"))
    if category == "quota":
        return "quota", valid_retry_at(report.get("failure_resets_at")), session_id
    if category in ("login", "unknown_model", "unavailable"):
        return category, None, session_id
    return "unavailable", None, session_id


def _run_probe_once(entry: dict[str, str], home: Path, base_env: dict[str, str],
                    *, hermes_cmd: str | None = None,
                    python_cmd: str | None = None,
                    timeout: float = PROBE_TIMEOUT_SECONDS) -> dict[str, Any]:
    started = time.monotonic()
    provider, model = entry["provider"], entry["model"]
    env = _hermes_subprocess_env(home, base_env)

    # Check active pool cooldown before spending a probe call (e.g. Codex 429 cooldown window).
    cooled, cooled_reset = _check_pool_cooldown(provider, model, home, env, python_cmd=python_cmd)
    if cooled:
        result: dict[str, Any] = {
            "provider": provider,
            "model": model,
            "status": "quota",
            "latency_ms": int(max(0.0, (time.monotonic() - started) * 1000)),
        }
        if cooled_reset is not None:
            result["retry_at"] = cooled_reset
        return result

    override_cmd = hermes_cmd if hermes_cmd is not None else os.getenv("AITOWN_HERMES_TEST_COMMAND")
    binary = override_cmd or "/opt/venv/bin/hermes"
    status = "unavailable"
    retry_at: int | None = None
    session_id: str | None = None
    client: subprocess.Popen[bytes] | None = None
    try:
        with tempfile.TemporaryDirectory(prefix="aitown-probe-") as tmp:
            ledger = Path(tmp) / "usage.json"
            argv = [
                binary,
                "--ignore-user-config",
                "--ignore-rules",
                "-t", "bot_room",  # an empty toolset; Hermes refuses an unknown name such as "none"
                "--provider", provider,
                "-m", model,
                "--usage-file", str(ledger),
                "-z", PROBE_PROMPT,
            ]
            client = subprocess.Popen(
                argv,
                cwd=tmp,
                env=env,
                start_new_session=True,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            try:
                code = client.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                _stop_process(client)
                status, retry_at = "unavailable", None
            else:
                status, retry_at, session_id = _parse_probe_ledger(ledger, code, provider, model)
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError):
        status, retry_at = "unavailable", None
    finally:
        if client is not None:
            _stop_process(client)
        if session_id:
            _delete_probe_session(binary, session_id, env)

    if status == "unavailable" or (status == "quota" and retry_at is None):
        # A quota error may have recorded its reset time in the credential pool instead of the ledger.
        cooled, cooled_reset = _check_pool_cooldown(provider, model, home, env, python_cmd=python_cmd)
        if cooled:
            status = "quota"
            retry_at = cooled_reset

    latency_ms = int(max(0.0, (time.monotonic() - started) * 1000))
    result = {
        "provider": provider,
        "model": model,
        "status": status,
        "latency_ms": latency_ms,
    }
    if status == "quota" and retry_at is not None:
        result["retry_at"] = retry_at
    return result


def test_models(role: str, models: list[dict[str, str]], home: Path, base_env: dict[str, str],
                profiles_dir: Path | None = None, *, hermes_cmd: str | None = None,
                python_cmd: str | None = None,
                timeout: float = PROBE_TIMEOUT_SECONDS) -> dict[str, Any]:
    del profiles_dir  # Kept for signature compatibility; probes run against the always-on gateway.
    profile = normalize_profile(role)
    cleaned = validate_models(profile, models)
    results_by_index: dict[int, dict[str, Any]] = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=min(PROBE_MAX_WORKERS, len(cleaned))) as pool:
        futures = {
            pool.submit(
                _run_probe_once,
                entry,
                home,
                base_env,
                hermes_cmd=hermes_cmd,
                python_cmd=python_cmd,
                timeout=timeout,
            ): idx
            for idx, entry in enumerate(cleaned)
        }
        for future in concurrent.futures.as_completed(futures):
            idx = futures[future]
            try:
                results_by_index[idx] = future.result()
            except Exception:
                results_by_index[idx] = {
                    "provider": cleaned[idx]["provider"],
                    "model": cleaned[idx]["model"],
                    "status": "unavailable",
                    "latency_ms": 0,
                }
    results = [results_by_index[i] for i in range(len(cleaned))]
    return {
        "role": role,
        "tested_at": _utc_iso(),
        "all_ok": all(item["status"] == "ok" for item in results),
        "results": results,
    }


def _cli_check(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Check live provider catalogs and optionally probe one model.")
    parser.add_argument("--check", action="store_true", help="run catalog (and optional probe) self-check")
    parser.add_argument("--role", choices=("lead", "engineer", "reviewer"))
    parser.add_argument("--provider")
    parser.add_argument("--model")
    args = parser.parse_args(argv)
    if not args.check:
        parser.print_help()
        return 2
    home = Path(os.environ["HERMES_HOME"])
    env = dict(os.environ)
    report: dict[str, Any] = {"catalog": fetch_catalog(home, env)}
    if args.role or args.provider or args.model:
        if not (args.role and args.provider and args.model):
            parser.error("--role, --provider, and --model must be passed together")
        report["probe"] = test_models(args.role, [{"provider": args.provider, "model": args.model}], home, env)
    print(json.dumps(report, indent=2, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    sys.exit(_cli_check())
