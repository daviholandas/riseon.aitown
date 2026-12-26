"""Shared runtime core of the AI Town Factory Control Panel.

`FactoryContext`, Hermes root resolution, lazy YAML helpers (PyYAML or `ruamel.yaml`, never imported at
module top level), `plugin/panel.yaml` loading, in-memory secret reads and platform env scoping.
Secrets are never returned.
"""
from __future__ import annotations

import base64
import datetime as dt
import io
import json
import os
import re
import subprocess
import sys
import tempfile
import threading
import time
from contextlib import contextmanager
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Callable

_PLUGIN_DIR = Path(__file__).resolve().parent

try:
    from . import factory_platform as fp
    from .policy import engine as policy_engine
except ImportError:  # loaded outside package context (direct path import)
    if str(_PLUGIN_DIR) not in sys.path:
        sys.path.append(str(_PLUGIN_DIR))
    import factory_platform as fp  # type: ignore
    from policy import engine as policy_engine  # type: ignore

__all__ = [
    "BOARD_SLUG_RE", "TEMPLATE_ID_RE", "REPO_RE", "WORKER_PROFILES", "MANAGED_PROFILES",
    "PROFILE_ENV_EXPECTED_KEYS", "_CONFIG_EDIT_ROOT", "CONFIG_PR_LINKS", "_ENV_LOCK", "_ACTOR_RE",
    "_HOST_RE", "_normalize_actor", "resolve_hermes_root", "resolve_internal_domain", "build_service_links",
    "FactoryContext", "_yaml_safe_load", "_yaml_safe_dump", "_plain", "_read_yaml_rt",
    "_atomic_write_text", "_write_yaml_rt", "_normalize_workflow_step", "normalize_workflow_template",
    "load_panel_config", "_read_env_keys", "_read_env_secret_in_memory", "_resolve_github_read_token",
    "_resolve_observer_kubeconfig", "_with_platform_env", "_kubeconfig_jwt_expiry",
    "_resolve_telegram_notify_target", "_auth_providers", "_detect_claude_oauth",
    "_detect_profile_oauth_providers", "_clear_repo_cache", "discover_tracked_repos",
    "_PLUGIN_COMMENT_AUTHORS", "_is_plugin_comment", "_sandbox_mode_from_repo",
]


BOARD_SLUG_RE = re.compile(r"^[a-z0-9](?:[a-z0-9_-]{0,62}[a-z0-9])?$")
TEMPLATE_ID_RE = re.compile(r"^[a-z0-9](?:[a-z0-9_-]{0,62}[a-z0-9])?$")
REPO_RE = re.compile(r"^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$")

WORKER_PROFILES = ("engineer", "reviewer")
MANAGED_PROFILES = ("architect-lead", "engineer", "reviewer")
PROFILE_ENV_EXPECTED_KEYS: dict[str, tuple[str, ...]] = {
    "architect-lead": ("TELEGRAM_BOT_TOKEN", "FIRECRAWL_API_KEY", "KILOCODE_API_KEY", "GITHUB_TOKEN"),
    "engineer": ("GITHUB_TOKEN", "RISEON_GITHUB_TOKEN", "FIRECRAWL_API_KEY", "KILOCODE_API_KEY"),
    "reviewer": ("GITHUB_TOKEN", "RISEON_GITHUB_READ_TOKEN", "FIRECRAWL_API_KEY", "KILOCODE_API_KEY"),
}

_CONFIG_EDIT_ROOT = "https://github.com/daviholandas/riseon.aitown/edit/main/factory/"
CONFIG_PR_LINKS = {
    "dispatcher": _CONFIG_EDIT_ROOT + "config/home.yaml",
    "templates": _CONFIG_EDIT_ROOT + "plugin/panel.yaml",
    "sandbox": _CONFIG_EDIT_ROOT + "config/execution.yaml",
    "lead_model": _CONFIG_EDIT_ROOT + "config/config-policy/architect-lead.yaml",
    "policy": _CONFIG_EDIT_ROOT + "plugin/policy/projects.yaml",
    "tracked_repos": _CONFIG_EDIT_ROOT + "plugin/panel.yaml",
}

_ENV_LOCK = threading.RLock()
_REPO_CACHE_LOCK = threading.Lock()
_REPO_CACHE: dict[str, Any] = {"key": None, "expires_at": 0.0, "repos": []}
_ACTOR_RE = re.compile(r"^[A-Za-z0-9._:@ ()-]{1,64}$")
_HOST_RE = re.compile(r"^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$")


def resolve_internal_domain() -> str | None:
    """Return validated internal Tailnet domain from `AITOWN_INTERNAL_DOMAIN`, or None."""
    domain = os.environ.get("AITOWN_INTERNAL_DOMAIN", "").strip().lower()
    if domain and ".." not in domain and _HOST_RE.fullmatch(domain):
        return domain
    return None


def build_service_links() -> dict[str, str]:
    """Build internal Tailnet console URLs and in-app navigation links."""
    links: dict[str, str] = {"kanban": "/kanban"}
    fj_url = os.environ.get("AITOWN_FORGEJO_URL", "").strip().rstrip("/")
    if fj_url.startswith(("https://", "http://")):
        links["forgejo"] = fj_url
    domain = resolve_internal_domain()
    if domain:
        links["hermes"] = f"https://hermes.{domain}"
        links["komodo"] = f"https://komodo.{domain}"
        links.setdefault("forgejo", f"https://forge.{domain}")
        links["woodpecker"] = f"https://ci.{domain}"
        links["argocd"] = f"https://argocd.{domain}"
        links["grafana"] = f"https://grafana.{domain}"
    return links


def _normalize_actor(actor: str | None) -> str:
    clean = str(actor or "").strip()
    if clean and _ACTOR_RE.fullmatch(clean):
        return clean
    return "operator"


def resolve_hermes_root(explicit: str | Path | None = None) -> Path:
    """Resolve root HERMES_HOME (`/var/lib/homelab/hermes-home`, never `/profiles/<name>`)."""
    if explicit is not None:
        return Path(explicit)
    env_root = os.environ.get("RISEON_HERMES_ROOT", "").strip()
    if env_root:
        return Path(env_root)
    try:
        from hermes_constants import get_default_hermes_root  # type: ignore

        return Path(get_default_hermes_root())
    except Exception:
        pass
    hh = os.environ.get("HERMES_HOME", "").strip()
    if hh:
        p = Path(hh)
        return p.parent.parent if p.parent.name == "profiles" else p
    return Path.home() / ".hermes"


@dataclass
class FactoryContext:
    """Paths and injectable adapters for the Factory Control Panel."""

    hermes_root: Path = field(default_factory=resolve_hermes_root)
    governance_repo_dir: Path = field(
        default_factory=lambda: Path(os.environ.get("AITOWN_FACTORY_DIR", os.environ.get("RISEON_GOVERNANCE_REPO", str(Path(__file__).resolve().parent.parent))))
    )
    policy_dir: Path = field(default_factory=lambda: Path(__file__).resolve().parent / "policy")
    workspaces_dir: Path = field(
        default_factory=lambda: Path(os.environ.get("AITOWN_WORKSPACES_DIR", os.environ.get("RISEON_WORKSPACES_DIR", "/workspaces")))
    )
    toolchains_dir: Path = field(
        default_factory=lambda: Path(os.environ.get("AITOWN_TOOLCHAINS_DIR", os.environ.get("RISEON_TOOLCHAINS_DIR", "/toolchains")))
    )
    kube_dir: Path = field(
        default_factory=lambda: Path(os.environ.get("AITOWN_KUBE_DIR", os.environ.get("RISEON_KUBE_DIR", "/var/lib/aitown/hermes-home/kube")))
    )
    victoriametrics_url: str | None = None
    panel_config_path: Path = field(default_factory=lambda: Path(__file__).resolve().parent / "panel.yaml")
    kanban_backend: Any | None = None
    runner: Callable[..., subprocess.CompletedProcess] = subprocess.run

    def __post_init__(self) -> None:
        self.hermes_root = Path(self.hermes_root)
        self.governance_repo_dir = Path(self.governance_repo_dir)
        self.policy_dir = Path(self.policy_dir)
        self.workspaces_dir = Path(self.workspaces_dir)
        self.toolchains_dir = Path(self.toolchains_dir)
        self.kube_dir = Path(self.kube_dir)
        self.panel_config_path = Path(self.panel_config_path)

    def profile_dir(self, name: str) -> Path:
        return self.hermes_root if name == "default" else self.hermes_root / "profiles" / name

    @property
    def root_config_path(self) -> Path:
        return self.hermes_root / "config.yaml"


# ------------------------------------------------------------------ YAML I/O

def _yaml_safe_load(text: str) -> Any:
    try:
        from ruamel.yaml import YAML

        return YAML(typ="safe", pure=True).load(text)
    except ImportError:
        import yaml  # type: ignore

        return yaml.safe_load(text)


def _yaml_safe_dump(data: Any) -> str:
    try:
        from ruamel.yaml import YAML

        rt = YAML()
        rt.preserve_quotes = True
        buf = io.StringIO()
        rt.dump(data, buf)
        return buf.getvalue()
    except ImportError:
        import yaml  # type: ignore

        return yaml.safe_dump(_plain(data), sort_keys=False, allow_unicode=True)


def _plain(value: Any) -> Any:
    if isinstance(value, dict):
        return {str(k): _plain(v) for k, v in value.items()}
    if isinstance(value, list):
        return [_plain(v) for v in value]
    return value


def _read_yaml_rt(path: Path) -> tuple[Any, dict[str, Any]]:
    if not path.is_file():
        return {}, {}
    text = path.read_text(encoding="utf-8")
    if not text.strip():
        return {}, {}
    try:
        from ruamel.yaml import YAML

        rt = YAML()
        rt.preserve_quotes = True
        data = rt.load(text) or {}
        return data, _plain(data) if isinstance(data, dict) else {}
    except ImportError:
        loaded = _yaml_safe_load(text) or {}
        return loaded, loaded if isinstance(loaded, dict) else {}


def _atomic_write_text(path: Path, text: str, mode: int = 0o600) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp_name = tempfile.mkstemp(prefix=f".{path.name}.", dir=str(path.parent))
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(text)
        os.chmod(tmp_name, mode)
        os.replace(tmp_name, path)
    except Exception:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise


def _write_yaml_rt(path: Path, data: Any, mode: int = 0o600) -> None:
    _atomic_write_text(path, _yaml_safe_dump(data), mode=mode)


# ------------------------------------------------------------------ packaged panel configuration


def _normalize_workflow_step(raw: dict[str, Any], idx: int) -> dict[str, Any]:
    if not isinstance(raw, dict):
        raise ValueError(f"workflow step #{idx + 1} deve ser um objeto")
    title = str(raw.get("title") or "").strip()
    if not title:
        raise ValueError(f"workflow step #{idx + 1}: title obrigatório")
    assignee = str(raw.get("assignee") or "engineer").strip()
    if assignee not in WORKER_PROFILES and not BOARD_SLUG_RE.match(assignee):
        raise ValueError(f"workflow step #{idx + 1}: assignee inválido {assignee!r}")
    step_id = str(raw.get("id") or f"step-{idx + 1}").strip().lower()
    if not TEMPLATE_ID_RE.match(step_id):
        raise ValueError(f"workflow step #{idx + 1}: id inválido {step_id!r}")
    if not isinstance(raw.get("depends_on_previous", idx > 0), bool):
        raise ValueError(f"workflow step #{idx + 1}: depends_on_previous deve ser booleano")
    prio = int(raw.get("priority", 1))
    if prio < 0 or prio > 5:
        raise ValueError(f"workflow step #{idx + 1}: priority deve ser entre 0 e 5")
    step: dict[str, Any] = {
        "id": step_id,
        "title": title,
        "assignee": assignee,
        "priority": prio,
        "depends_on_previous": bool(raw.get("depends_on_previous", idx > 0)),
        "instructions": str(raw.get("instructions") or "").strip(),
    }
    if "goal_mode" in raw and raw["goal_mode"] is not None:
        if not isinstance(raw["goal_mode"], bool):
            raise ValueError(f"workflow step #{idx + 1}: goal_mode deve ser booleano")
        step["goal_mode"] = raw["goal_mode"]
    if "goal_max_turns" in raw and raw["goal_max_turns"] is not None:
        raw_turns = raw["goal_max_turns"]
        if isinstance(raw_turns, bool) or not isinstance(raw_turns, int) or raw_turns < 1:
            raise ValueError(f"workflow step #{idx + 1}: goal_max_turns deve ser inteiro >= 1")
        step["goal_max_turns"] = int(raw_turns)
    if "risk_class" in raw and raw["risk_class"] is not None:
        risk_cls = str(raw["risk_class"]).strip().lower()
        if risk_cls not in policy_engine.RISK_ORDER:
            raise ValueError(
                f"workflow step #{idx + 1}: risk_class inválido {risk_cls!r} "
                f"(use {'|'.join(policy_engine.RISK_ORDER)})"
            )
        step["risk_class"] = risk_cls
    if "requires_spec" in raw and raw["requires_spec"] is not None:
        if not isinstance(raw["requires_spec"], bool):
            raise ValueError(f"workflow step #{idx + 1}: requires_spec deve ser booleano")
        step["requires_spec"] = raw["requires_spec"]
    return step


def normalize_workflow_template(raw: dict[str, Any]) -> dict[str, Any]:
    if not isinstance(raw, dict):
        raise ValueError("template deve ser um objeto")
    tid = str(raw.get("id") or "").strip().lower()
    if not TEMPLATE_ID_RE.match(tid):
        raise ValueError("id do template inválido (use slug [a-z0-9_-])")
    name = str(raw.get("name") or "").strip()
    if not name:
        raise ValueError("nome do template obrigatório")
    steps_raw = raw.get("steps")
    if not isinstance(steps_raw, list) or not steps_raw:
        raise ValueError("template precisa de ao menos 1 step")
    if len(steps_raw) > 12:
        raise ValueError("máximo de 12 steps por template")
    steps = [_normalize_workflow_step(s, i) for i, s in enumerate(steps_raw)]
    tpl: dict[str, Any] = {
        "id": tid,
        "name": name,
        "description": str(raw.get("description") or "").strip(),
        "steps": steps,
    }
    if "risk_class" in raw and raw["risk_class"] is not None:
        risk_cls = str(raw["risk_class"]).strip().lower()
        if risk_cls not in policy_engine.RISK_ORDER:
            raise ValueError(
                f"template {tid!r}: risk_class inválido {risk_cls!r} "
                f"(use {'|'.join(policy_engine.RISK_ORDER)})"
            )
        tpl["risk_class"] = risk_cls
    if "requires_spec" in raw and raw["requires_spec"] is not None:
        if not isinstance(raw["requires_spec"], bool):
            raise ValueError(f"template {tid!r}: requires_spec deve ser booleano")
        tpl["requires_spec"] = raw["requires_spec"]
    return tpl


def load_panel_config(ctx: FactoryContext) -> dict[str, Any]:
    data = _yaml_safe_load(ctx.panel_config_path.read_text(encoding="utf-8"))
    if not isinstance(data, dict):
        raise ValueError("configuração do painel deve ser um objeto")
    templates = data.get("workflow_templates")
    repos = data.get("tracked_repos")
    if not isinstance(templates, list) or not templates:
        raise ValueError("workflow_templates deve ser uma lista não vazia")
    if not isinstance(repos, list):
        raise ValueError("tracked_repos deve ser uma lista")
    normalized = [normalize_workflow_template(template) for template in templates]
    ids = [template["id"] for template in normalized]
    if len(ids) != len(set(ids)):
        raise ValueError("ids de templates duplicados")
    clean_repos = []
    seen = set()
    for repo in repos:
        if not isinstance(repo, str) or not REPO_RE.fullmatch(repo.strip()):
            raise ValueError(f"repositório inválido: {repo!r}")
        repo = repo.strip()
        if repo.lower() in seen:
            raise ValueError(f"repositório duplicado: {repo!r}")
        seen.add(repo.lower())
        clean_repos.append(repo)
    return {"workflow_templates": normalized, "tracked_repos": clean_repos}


# ------------------------------------------------------------------ secrets / env helpers

def _read_env_keys(env_path: Path) -> dict[str, bool]:
    """Return ONLY key names present (non-empty value); never return values."""
    found: dict[str, bool] = {}
    if not env_path.is_file():
        return found
    try:
        for line in env_path.read_text(encoding="utf-8", errors="replace").splitlines():
            s = line.strip()
            if not s or s.startswith("#") or "=" not in s:
                continue
            key, val = s.split("=", 1)
            key = key.strip()
            if key.startswith("export "):
                key = key[7:].strip()
            if re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", key):
                found[key] = bool(val.strip().strip("\"'"))
    except OSError:
        pass
    return found


def _read_env_secret_in_memory(env_path: Path, keys: tuple[str, ...]) -> str:
    """Strictly in-memory lookup for outbound GitHub read calls; NEVER return to callers."""
    if not env_path.is_file():
        return ""
    try:
        parsed: dict[str, str] = {}
        for line in env_path.read_text(encoding="utf-8", errors="replace").splitlines():
            s = line.strip()
            if not s or s.startswith("#") or "=" not in s:
                continue
            k, v = s.split("=", 1)
            k = k.strip()
            if k.startswith("export "):
                k = k[7:].strip()
            parsed[k] = v.strip().strip("\"'")
        for k in keys:
            if parsed.get(k):
                return parsed[k]
    except OSError:
        pass
    return ""


def _resolve_github_read_token(ctx: FactoryContext) -> str:
    for env_name in ("RISEON_GITHUB_READ_TOKEN", "RISEON_GITHUB_TOKEN", "GITHUB_TOKEN"):
        val = os.environ.get(env_name, "").strip()
        if val:
            return val
    for profile in ("architect-lead", "reviewer", "engineer"):
        tok = _read_env_secret_in_memory(
            ctx.profile_dir(profile) / ".env",
            ("RISEON_GITHUB_READ_TOKEN", "RISEON_GITHUB_TOKEN", "GITHUB_TOKEN"),
        )
        if tok:
            return tok
    return ""


def _resolve_observer_kubeconfig(ctx: FactoryContext) -> Path | None:
    env_kc = os.environ.get("RISEON_OBSERVER_KUBECONFIG", "").strip()
    if env_kc and Path(env_kc).is_file():
        return Path(env_kc)
    default_obs = ctx.kube_dir / "observer.yaml"
    if default_obs.is_file():
        return default_obs
    return None


@contextmanager
def _with_platform_env(ctx: FactoryContext):
    """Temporarily provide in-memory GitHub read token and observer kubeconfig for platform calls."""
    with _ENV_LOCK:
        old_gh = os.environ.get("RISEON_GITHUB_READ_TOKEN")
        old_kc = os.environ.get("RISEON_OBSERVER_KUBECONFIG")
        tok = _resolve_github_read_token(ctx)
        kc = _resolve_observer_kubeconfig(ctx)
        try:
            if not old_gh and tok:
                os.environ["RISEON_GITHUB_READ_TOKEN"] = tok
            if not old_kc and kc is not None:
                os.environ["RISEON_OBSERVER_KUBECONFIG"] = str(kc)
            yield
        finally:
            if old_gh is None:
                os.environ.pop("RISEON_GITHUB_READ_TOKEN", None)
            else:
                os.environ["RISEON_GITHUB_READ_TOKEN"] = old_gh
            if old_kc is None:
                os.environ.pop("RISEON_OBSERVER_KUBECONFIG", None)
            else:
                os.environ["RISEON_OBSERVER_KUBECONFIG"] = old_kc


def _kubeconfig_jwt_expiry(kubeconfig_path: Path) -> dict[str, Any]:
    """Decode only numeric JWT `exp` claim from kubeconfig; never return the raw token."""
    if not kubeconfig_path.is_file():
        return {"present": False}
    info: dict[str, Any] = {"present": True, "path": str(kubeconfig_path)}
    try:
        doc = _yaml_safe_load(kubeconfig_path.read_text(encoding="utf-8")) or {}
        users = doc.get("users") or []
        token = ""
        if isinstance(users, list) and users:
            token = str(((users[0] or {}).get("user") or {}).get("token") or "")
        parts = token.split(".")
        if len(parts) == 3:
            b64 = parts[1] + "=" * ((4 - len(parts[1]) % 4) % 4)
            claims = json.loads(base64.urlsafe_b64decode(b64).decode("utf-8"))
            exp = claims.get("exp")
            if isinstance(exp, (int, float)):
                now_ts = dt.datetime.now(dt.timezone.utc).timestamp()
                exp_dt = dt.datetime.fromtimestamp(exp, tz=dt.timezone.utc)
                days = round((exp - now_ts) / 86400.0, 1)
                info["expires_at"] = exp_dt.strftime("%Y-%m-%dT%H:%M:%SZ")
                info["days_remaining"] = days
                info["expired"] = days <= 0
    except Exception:
        info["parse_warning"] = "não foi possível ler exp do token"
    return info


def _resolve_telegram_notify_target(hermes_root: Path) -> tuple[str, str] | None:
    """Resolve (chat_id, user_id) for active Telegram Kanban notifications without exposing tokens."""
    chat_id = ""
    user_id = ""
    for candidate in (hermes_root / "profiles" / "architect-lead" / ".env", hermes_root / ".env"):
        if not candidate.is_file():
            continue
        ch = _read_env_secret_in_memory(candidate, ("TELEGRAM_HOME_CHANNEL",))
        au = _read_env_secret_in_memory(candidate, ("TELEGRAM_ALLOWED_USERS",))
        if ch and not chat_id:
            chat_id = ch.split(",")[0].strip()
        if au and not user_id:
            user_id = au.split(",")[0].strip()
    if not chat_id and user_id:
        chat_id = user_id
    if not chat_id:
        return None
    return chat_id, (user_id or chat_id)


def _auth_providers(auth_path: Path) -> list[str]:
    if not auth_path.is_file():
        return []
    try:
        data = json.loads(auth_path.read_text(encoding="utf-8"))
        if not isinstance(data, dict):
            return []
        providers: set[str] = set()
        # Hermes auth.json may hold {"providers": {...}} or top-level provider dicts
        src = data.get("providers") if isinstance(data.get("providers"), dict) else data
        for k, v in src.items():
            if k in {"version", "_meta", "active_provider", "credential_pool", "updated_at"}:
                continue
            if isinstance(v, dict) and any(bool(val) for val in v.values()):
                providers.add(str(k))
            elif v:
                providers.add(str(k))
        # Hermes v1.0+ stores OAuth sessions inside credential_pool entries with auth_type == "oauth".
        pool = data.get("credential_pool")
        if isinstance(pool, dict):
            for k, entries in pool.items():
                if not isinstance(entries, list):
                    continue
                for entry in entries:
                    if not isinstance(entry, dict):
                        continue
                    if (
                        str(entry.get("auth_type") or "").lower() == "oauth"
                        or bool(entry.get("access_token"))
                        or bool(entry.get("refresh_token"))
                    ):
                        providers.add(str(k))
                        break
        return sorted(providers)
    except Exception:
        return []


def _detect_claude_oauth(ctx: FactoryContext) -> bool:
    """Return True when Claude subscription OAuth credentials exist cleanly on disk."""
    raw_dir = os.environ.get("CLAUDE_CONFIG_DIR", "").strip()
    cfg_dir = Path(raw_dir) if raw_dir else (ctx.hermes_root / "claude")
    if not cfg_dir.is_dir():
        return False
    for fname in (".credentials.json", "credentials.json"):
        cred = cfg_dir / fname
        if not cred.is_file():
            continue
        try:
            data = json.loads(cred.read_text(encoding="utf-8"))
            if isinstance(data, dict) and any(bool(v) for v in data.values()):
                return True
        except (OSError, ValueError):
            continue
    return False


def _detect_profile_oauth_providers(ctx: FactoryContext, profile_name: str) -> list[str]:
    """Combine profile auth.json, root auth.json, and Hub Claude subscription credentials."""
    found = set(_auth_providers(ctx.profile_dir(profile_name) / "auth.json"))
    found.update(_auth_providers(ctx.hermes_root / "auth.json"))
    if profile_name in {"architect-lead", "engineer", "default"} and _detect_claude_oauth(ctx):
        found.add("claude-subscription-directsdk-experimental")
    return sorted(found)


def _clear_repo_cache() -> None:
    """Invalidate Forgejo repository discovery after a repository import."""
    with _REPO_CACHE_LOCK:
        _REPO_CACHE["key"] = None
        _REPO_CACHE["expires_at"] = 0.0
        _REPO_CACHE["repos"] = []


def discover_tracked_repos(ctx: FactoryContext, *, ttl_seconds: float = 60.0) -> tuple[list[str], list[str]]:
    """Return `(merged_repos, discovered_repos)` combining `panel.yaml` and live Forgejo discovery."""
    configured = list(load_panel_config(ctx)["tracked_repos"])
    discovered: list[str] = []
    if fp.forge_provider_name() == "forgejo" and fp.forge_available():
        fj_url = os.environ.get("AITOWN_FORGEJO_URL", "").strip().rstrip("/")
        cache_key = ("forgejo", fj_url)
        now = time.monotonic()
        with _REPO_CACHE_LOCK:
            if _REPO_CACHE.get("key") == cache_key and now < float(_REPO_CACHE.get("expires_at") or 0.0):
                discovered = list(_REPO_CACHE.get("repos") or [])
            else:
                try:
                    discovered = list(fp.list_repos(limit=50))
                except Exception:
                    discovered = []
                _REPO_CACHE["key"] = cache_key
                _REPO_CACHE["expires_at"] = now + max(0.0, float(ttl_seconds))
                _REPO_CACHE["repos"] = list(discovered)
    merged: list[str] = []
    seen: set[str] = set()
    for repo in [*configured, *discovered]:
        clean = str(repo or "").strip()
        if not clean or not REPO_RE.fullmatch(clean):
            continue
        lowered = clean.lower()
        if lowered in seen:
            continue
        seen.add(lowered)
        merged.append(clean)
    return merged, discovered


_PLUGIN_COMMENT_AUTHORS = frozenset({"factory-routing", "recovery-engine", "meso-loop"})


def _is_plugin_comment(author: Any, body: Any) -> bool:
    """Marker/recovery comments written by this plugin; they must never feed blocker classification or interviews."""
    text = str(body or "").lstrip()
    return (
        str(author or "") in _PLUGIN_COMMENT_AUTHORS
        or text.startswith("[factory-")
        or text.startswith("Auto-recovery (")
        or text.startswith("<!-- riseon-meso-loop")
    )


# ------------------------------------------------------------------ Module 2: Agents & Health

def _sandbox_mode_from_repo(ctx: FactoryContext) -> dict[str, Any]:
    cand_config = ctx.governance_repo_dir / "config" / "execution.yaml"
    cand_legacy = ctx.governance_repo_dir / "factory" / "execution.yaml"
    path = cand_config if cand_config.is_file() else cand_legacy
    repo_cfg = _yaml_safe_load(path.read_text(encoding="utf-8"))
    if not isinstance(repo_cfg, dict) or repo_cfg.get("sandbox_mode") != "docker-gvisor":
        raise ValueError("execution.yaml contains invalid sandbox_mode (only docker-gvisor is supported)")
    return {
        "sandbox_mode": "docker-gvisor",
        "docker_gvisor": repo_cfg.get("docker_gvisor", {}),
        "source": str(path),
    }
