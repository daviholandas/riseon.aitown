"""Metrics and health for the AI Town Factory: VictoriaMetrics, flow and DORA+Sec, probes, delivery, workspaces.
"""
from __future__ import annotations

import datetime as dt
import json
import os
import re
import shutil
import statistics
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any

try:
    from . import factory_platform as fp
    from . import gates_and_blockers as gb
    from . import project_contract as pc
    from .guards import redact
    from .policy import engine as policy_engine
    from .panel_core import (
        BOARD_SLUG_RE, CONFIG_PR_LINKS, FactoryContext, MANAGED_PROFILES, PROFILE_ENV_EXPECTED_KEYS, REPO_RE,
        WORKER_PROFILES, _auth_providers, _detect_profile_oauth_providers, _kubeconfig_jwt_expiry,
        _read_env_keys, _read_yaml_rt, _resolve_github_read_token, _sandbox_mode_from_repo,
        _with_platform_env, build_service_links, discover_tracked_repos, load_panel_config,
        resolve_internal_domain,
    )
    from .boards import (
        MESO_CI_FIX_MAX, MESO_REVIEW_ROUNDS_MAX, _kanban, _read_dispatcher_config, card_devsecops_state,
        get_executor_capabilities, get_workflows, summarize_devsecops_loops, with_devsecops_state,
    )
    from .decisions import (
        _factory_board_tasks, get_budgets,
    )
    from .sandboxes_panel import get_sandboxes, probe_broker_health
except ImportError:  # loaded outside package context (control_panel.py imported by path)
    import factory_platform as fp  # type: ignore
    import gates_and_blockers as gb  # type: ignore
    import project_contract as pc  # type: ignore
    from guards import redact  # type: ignore
    from policy import engine as policy_engine  # type: ignore
    from panel_core import (  # type: ignore
        BOARD_SLUG_RE, CONFIG_PR_LINKS, FactoryContext, MANAGED_PROFILES, PROFILE_ENV_EXPECTED_KEYS, REPO_RE,
        WORKER_PROFILES, _auth_providers, _detect_profile_oauth_providers, _kubeconfig_jwt_expiry,
        _read_env_keys, _read_yaml_rt, _resolve_github_read_token, _sandbox_mode_from_repo,
        _with_platform_env, build_service_links, discover_tracked_repos, load_panel_config,
        resolve_internal_domain,
    )
    from boards import (  # type: ignore
        MESO_CI_FIX_MAX, MESO_REVIEW_ROUNDS_MAX, _kanban, _read_dispatcher_config, card_devsecops_state,
        get_executor_capabilities, get_workflows, summarize_devsecops_loops, with_devsecops_state,
    )
    from decisions import (  # type: ignore
        _factory_board_tasks, get_budgets,
    )
    from sandboxes_panel import get_sandboxes, probe_broker_health  # type: ignore

__all__ = [
    "_holographic_info", "get_agents", "run_probes", "_compute_drift", "get_governance", "simulate_classify",
    "get_delivery", "get_ci_status", "_dir_size_kb", "_disk_usage_info", "get_workspaces", "_resolve_vm_url",
    "_vm_instant_query", "_vm_scalar", "_collect_victoriametrics", "_collect_host_metrics",
    "_build_metrics_history", "_read_tokeneconomizer_status", "get_metrics", "get_overview",
    "DORA_WINDOW_DAYS", "compute_dora_sec", "DELIVERY_ENVIRONMENTS", "delivery_environment",
    "split_delivery_environments", "get_monitor_signals", "run_monitor_triage",
]

try:
    from .monitor_loop import collect_monitor_signals as get_monitor_signals, run_monitor_cycle as run_monitor_triage
except ImportError:
    from monitor_loop import collect_monitor_signals as get_monitor_signals, run_monitor_cycle as run_monitor_triage


def _holographic_info(ctx: FactoryContext, cfg: dict[str, Any]) -> dict[str, Any] | None:
    plugins_cfg = cfg.get("plugins") if isinstance(cfg.get("plugins"), dict) else {}
    store_cfg = plugins_cfg.get("hermes-memory-store") if isinstance(plugins_cfg.get("hermes-memory-store"), dict) else {}
    raw_path = str(store_cfg.get("db_path") or "").strip()
    if not raw_path:
        return None
    expanded = os.path.expandvars(raw_path.replace("$HERMES_HOME", str(ctx.hermes_root)))
    db_path = Path(expanded)
    return {
        "db_path": str(db_path),
        "scope": store_cfg.get("scope") or "profile",
        "embeddings": store_cfg.get("embeddings") or "off",
        "rerank": store_cfg.get("rerank") or "off",
        "exists": db_path.is_file(),
    }



def _profile_env_readiness(name: str, env_map: dict[str, bool], *, hub_forgejo_mode: bool) -> dict[str, bool]:
    if not hub_forgejo_mode:
        expected = PROFILE_ENV_EXPECTED_KEYS.get(name, ())
        return {k: env_map.get(k, False) for k in expected}

    token_var = f"AITOWN_FORGEJO_{'LEAD' if name == 'architect-lead' else name.upper()}_TOKEN"
    has_role_tok = bool(fp.resolve_forgejo_token(name)[0]) or bool(env_map.get(token_var))
    has_forge_url = bool(os.environ.get("AITOWN_FORGEJO_URL", "").strip() or env_map.get("AITOWN_FORGEJO_URL"))
    has_firecrawl = bool(
        os.environ.get("FIRECRAWL_API_URL", "").strip()
        or os.environ.get("FIRECRAWL_API_KEY", "").strip()
        or env_map.get("FIRECRAWL_API_KEY")
    )
    readiness: dict[str, bool] = {
        token_var: has_role_tok,
        "AITOWN_FORGEJO_URL": has_forge_url,
        "FIRECRAWL_GATEWAY": has_firecrawl,
    }
    if name == "architect-lead":
        readiness["TELEGRAM_GATEWAY"] = bool(
            os.environ.get("AITOWN_TELEGRAM_BOT_API_URL", "").strip()
            or os.environ.get("TELEGRAM_BOT_TOKEN", "").strip()
            or env_map.get("TELEGRAM_BOT_TOKEN")
        )
        readiness["WOODPECKER_GATEWAY"] = bool(
            os.environ.get("AITOWN_WOODPECKER_URL", "").strip()
            or os.environ.get("AITOWN_WOODPECKER_TOKEN", "").strip()
            or env_map.get("AITOWN_WOODPECKER_TOKEN")
        )
    return readiness


def get_agents(ctx: FactoryContext) -> dict[str, Any]:
    forge_provider = fp.forge_provider_name()
    gateway_mode = bool(
        os.environ.get("AITOWN_TELEGRAM_BOT_API_URL", "").strip()
        or os.environ.get("AITOWN_WOODPECKER_URL", "").strip()
        or os.environ.get("FIRECRAWL_API_URL", "").strip()
    )
    hub_forgejo_mode = bool(
        os.environ.get("AITOWN_FORGE_PROVIDER", "").strip().lower() == "forgejo"
        or os.environ.get("AITOWN_FORGEJO_URL", "").strip()
        or os.environ.get("AITOWN_FORGEJO_LEAD_TOKEN", "").strip()
        or gateway_mode
    )
    profiles_out: list[dict[str, Any]] = []
    for name in MANAGED_PROFILES:
        pdir = ctx.profile_dir(name)
        _, cfg = _read_yaml_rt(pdir / "config.yaml")
        model_cfg = cfg.get("model") if isinstance(cfg.get("model"), dict) else {}
        plugins_cfg = cfg.get("plugins") if isinstance(cfg.get("plugins"), dict) else {}
        term_cfg = cfg.get("terminal") if isinstance(cfg.get("terminal"), dict) else {}
        mem_cfg = cfg.get("memory") if isinstance(cfg.get("memory"), dict) else {}
        dist_path = pdir / "distribution.yaml"
        _, dist = _read_yaml_rt(dist_path)
        env_map = _read_env_keys(pdir / ".env")
        env_readiness = _profile_env_readiness(name, env_map, hub_forgejo_mode=hub_forgejo_mode)
        fallbacks = [
            {"provider": fb.get("provider"), "model": fb.get("model")}
            for fb in (cfg.get("fallback_providers") or [])
            if isinstance(fb, dict) and fb.get("model")
        ]
        del_cfg = cfg.get("delegation") if isinstance(cfg.get("delegation"), dict) else {}
        mm_cfg = ((del_cfg.get("backends") or {}).get("model_map") or {}) if isinstance(del_cfg.get("backends"), dict) else {}
        routes = [
            {
                "name": str(opt.get("name")),
                "provider": opt.get("provider"),
                "model": opt.get("model"),
                "description": str(opt.get("description") or ""),
                "fallbacks": [
                    {"provider": fb.get("provider"), "model": fb.get("model")}
                    for fb in (opt.get("fallback_providers") or [])
                    if isinstance(fb, dict) and fb.get("model")
                ],
            }
            for opt in (mm_cfg.get("options") or [])
            if isinstance(opt, dict) and opt.get("name")
        ]
        env_keys_present = sorted({
            *(k for k, present in env_map.items() if present),
            *(k for k, ok in env_readiness.items() if ok),
        })
        profiles_out.append({
            "name": name,
            "exists": pdir.is_dir(),
            "immutable": name in WORKER_PROFILES,
            "role": "Lead conversacional" if name == "architect-lead" else ("Implementação paralela" if name == "engineer" else "Revisão independente"),
            "distribution_version": dist.get("version"),
            "model": {
                "provider": model_cfg.get("provider"),
                "default": model_cfg.get("default"),
            },
            "fallback_providers": fallbacks,
            "delegation": {
                "backend": del_cfg.get("backend") or "default",
                "default_route": mm_cfg.get("default"),
                "max_concurrent_children": del_cfg.get("max_concurrent_children"),
                "routes": routes,
            },
            "terminal": {
                "backend": term_cfg.get("backend"),
                "cwd": term_cfg.get("cwd"),
                "degraded_mode": term_cfg.get("degraded_mode"),
            },
            "memory_provider": mem_cfg.get("provider") or "builtin",
            "memory_store": _holographic_info(ctx, cfg),
            "plugins": {
                "enabled": list(plugins_cfg.get("enabled") or []),
                "disabled": list(plugins_cfg.get("disabled") or []),
            },
            "env_readiness": env_readiness,
            "env_keys_present": env_keys_present,
            "oauth_providers": _detect_profile_oauth_providers(ctx, name),
        })

    kube_info = {
        "observer": _kubeconfig_jwt_expiry(ctx.kube_dir / "observer.yaml"),
    }
    execution = _sandbox_mode_from_repo(ctx)
    return {
        "profiles": profiles_out,
        "execution": execution,
        "kubeconfigs": kube_info,
        "forge_provider": forge_provider,
        "credential_gateway_active": gateway_mode,
        "config_pr_links": CONFIG_PR_LINKS,
    }




_OBSERVER_MISSING = "observer do Spoke não configurado (AITOWN_OBSERVER_TOKEN no credential gateway)"


def run_probes(ctx: FactoryContext) -> dict[str, Any]:
    probes: dict[str, Any] = {}

    # 1. docker-gvisor sandbox-broker probe
    probes["docker_gvisor"] = probe_broker_health()

    # 2. Holographic local SQLite memory store health
    _, lead_cfg = _read_yaml_rt(ctx.profile_dir("architect-lead") / "config.yaml")
    ms = _holographic_info(ctx, lead_cfg)
    if ms and ms.get("db_path"):
        db_p = Path(ms["db_path"])
        exists = db_p.is_file()
        parent_writable = db_p.parent.is_dir() and os.access(db_p.parent, os.W_OK)
        readable = exists and os.access(db_p, os.R_OK)
        ok = readable or parent_writable
        detail = "sqlite ready" if readable else ("memory directory writable (db not yet initialized)" if parent_writable else "db_path parent missing or unwritable")
        probes["holographic"] = {
            "ok": ok,
            "db_path": ms["db_path"],
            "exists": exists,
            "detail": detail,
        }
    else:
        probes["holographic"] = {"ok": False, "detail": "Holographic hermes-memory-store db_path not configured"}

    # 3. Forge read probe (Forgejo or GitHub)
    forge_url = os.environ.get("AITOWN_FORGEJO_URL", "").strip()
    forge_tok = fp.resolve_forgejo_token()[0]
    if forge_url and forge_tok:
        try:
            st, _ = fp._http_json("GET", forge_url.rstrip("/") + "/api/v1/version", forge_tok, timeout=5)
            probes["forge"] = {"ok": st == 200, "provider": "forgejo", "status_code": st}
        except Exception as exc:
            probes["forge"] = {"ok": False, "provider": "forgejo", "detail": redact(str(exc))}
        # The sandbox roles need tokens whose scopes reach /api/v1/user, not only a reachable server.
        for role in ("engineer", "reviewer"):
            if not probes["forge"]["ok"]:
                break
            role_tok = fp.resolve_forgejo_token(role)[0]
            if not role_tok:
                continue
            try:
                st, _ = fp._http_json("GET", forge_url.rstrip("/") + "/api/v1/user", role_tok, timeout=5)
            except Exception as exc:
                probes["forge"] = {"ok": False, "provider": "forgejo", "detail": redact(str(exc))}
                continue
            if st == 200:
                continue
            detail = f"{role} token: HTTP {st} on /api/v1/user"
            if st == 403:
                detail += (" (missing read:user/read:organization scopes). Run `aitown configure secrets "
                           "bootstrap-forgejo`, then `aitown configure secrets apply --target hub`.")
            probes["forge"] = {"ok": False, "provider": "forgejo", "status_code": st, "detail": detail}
    else:
        tok = _resolve_github_read_token(ctx)
        if tok:
            try:
                st, body = fp._http_json("GET", "https://api.github.com/rate_limit", tok, timeout=5)
                core = ((body or {}).get("resources") or {}).get("core") or {}
                probes["forge"] = {
                    "ok": st == 200,
                    "provider": "github",
                    "status_code": st,
                    "remaining": core.get("remaining"),
                    "limit": core.get("limit"),
                }
            except Exception as exc:
                probes["forge"] = {"ok": False, "provider": "github", "detail": redact(str(exc))}
        else:
            probes["forge"] = {"ok": False, "detail": "no Forgejo or GitHub read token configured"}

    # 4. K3s observer probe
    with _with_platform_env(ctx):
        if fp.observer_available():
            try:
                res = fp.deploy_status(None, "argocd")
                probes["k8s_observer"] = {"ok": True, "applications": len(res)}
            except Exception as exc:
                probes["k8s_observer"] = {"ok": False, "detail": redact(str(exc))}
        else:
            probes["k8s_observer"] = {"ok": False, "status": "not_configured", "detail": _OBSERVER_MISSING}

    # 5. VictoriaMetrics probe
    vm = _collect_victoriametrics(ctx)
    probes["victoriametrics"] = {
        "ok": bool(vm.get("available")),
        "url": vm.get("url"),
        "targets_up": vm.get("targets_up"),
        "targets_total": vm.get("targets_total"),
        "vm_rows": vm.get("vm_rows"),
        "detail": vm.get("error") or (f"{vm.get('targets_up')}/{vm.get('targets_total')} targets · {vm.get('vm_rows') or 0} rows" if vm.get("available") else "indisponível"),
    }

    return {"checked_at": dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"), "probes": probes}


# ------------------------------------------------------------------ Module 3: Governance, Policy & Drift

def _compute_drift(ctx: FactoryContext) -> dict[str, Any]:
    if (ctx.governance_repo_dir / "config").is_dir():
        repo_root = ctx.governance_repo_dir
        cfg_subdir = "config"
    elif (ctx.governance_repo_dir / "factory").is_dir():
        repo_root = ctx.governance_repo_dir
        cfg_subdir = "factory"
    else:
        repo_root = Path(__file__).resolve().parent.parent
        cfg_subdir = "config"
    items: list[dict[str, Any]] = []

    def add(area: str, key: str, git_val: Any, runtime_val: Any, note: str = "") -> None:
        items.append({
            "area": area,
            "key": key,
            "git_value": git_val,
            "runtime_value": runtime_val,
            "drifted": git_val != runtime_val,
            "note": note,
        })

    # home.yaml vs root config.yaml
    home_file = repo_root / cfg_subdir / "home.yaml"
    if home_file.is_file():
        _, want_home = _read_yaml_rt(home_file)
        _, live_home = _read_yaml_rt(ctx.root_config_path)
        for k, want_v in (want_home.get("kanban") or {}).items():
            live_v = (live_home.get("kanban") or {}).get(k)
            add("dispatcher", f"kanban.{k}", want_v, live_v, "Controllable live from the Control Panel")

    # execution.yaml vs engineer runtime
    exec_cfg = _sandbox_mode_from_repo(ctx)
    mode = exec_cfg.get("sandbox_mode", "docker-gvisor")
    _, eng_cfg = _read_yaml_rt(ctx.profile_dir("engineer") / "config.yaml")
    want_backend = "aitown-sandbox"
    add("sandbox", "engineer.terminal.backend", want_backend, (eng_cfg.get("terminal") or {}).get("backend"),
        "Toggle via factory/config/execution.yaml + Git PR")

    # Worker instruction-file guard settings vs Git profiles (ADR-0014)
    for role in ("engineer", "reviewer"):
        want_profile_path = (
            repo_root / "profiles" / role / "config.yaml"
            if cfg_subdir == "config"
            else repo_root / "factory" / "profiles" / role / "config.yaml"
        )
        if want_profile_path.is_file():
            _, want_cfg = _read_yaml_rt(want_profile_path)
            _, live_cfg = _read_yaml_rt(ctx.profile_dir(role) / "config.yaml")
            want_pif = (want_cfg.get("security") or {}).get("protected_instruction_files")
            live_pif = (live_cfg.get("security") or {}).get("protected_instruction_files")
            add("security", f"{role}.security.protected_instruction_files", want_pif, live_pif,
                "Governed via Git PR + aitown factory sync (ADR-0014)")
    add(
        "security",
        "engineer.plugins.aitown-governance",
        True,
        "aitown-governance" in ((eng_cfg.get("plugins") or {}).get("enabled") or []),
        "Required for scoped instruction-file write guard (ADR-0014)",
    )

    # architect-lead model vs policy
    lead_policy_path = repo_root / cfg_subdir / "config-policy" / "architect-lead.yaml"
    if lead_policy_path.is_file():
        _, lead_pol = _read_yaml_rt(lead_policy_path)
        _, live_lead = _read_yaml_rt(ctx.profile_dir("architect-lead") / "config.yaml")
        add("agent", "architect-lead.model.default", ((lead_pol.get("enforce") or {}).get("model") or {}).get("default"),
            (live_lead.get("model") or {}).get("default"))

    drifted_count = sum(1 for i in items if i["drifted"])
    return {
        "repo_dir": str(repo_root),
        "drifted_count": drifted_count,
        "items": items,
    }


def get_governance(ctx: FactoryContext) -> dict[str, Any]:
    policy = policy_engine.Policy.load(ctx.policy_dir)
    return {
        "effective_policy": policy.data,
        "effective_digest": policy.digest,
        "config_pr_links": CONFIG_PR_LINKS,
        "execution": _sandbox_mode_from_repo(ctx),
        "drift": _compute_drift(ctx),
    }




def simulate_classify(
    ctx: FactoryContext,
    *,
    repo: str,
    paths: list[str],
    additions: int = 0,
    deletions: int = 0,
    requested_risk: str | None = None,
) -> dict[str, Any]:
    repo = str(repo or "").strip()
    if not REPO_RE.match(repo):
        raise ValueError(f"repositório inválido: {repo!r}")
    clean_paths = [str(p).strip() for p in (paths or []) if str(p).strip()][:300]
    files: list[policy_engine.FileChange] = []
    for idx, p in enumerate(clean_paths):
        add_n = int(additions) if idx == 0 else 0
        del_n = int(deletions) if idx == 0 else 0
        files.append(policy_engine.FileChange(path=p, additions=max(0, add_n), deletions=max(0, del_n)))
    pol = policy_engine.Policy.load(ctx.policy_dir)
    klass = pol.classify(repo, files, requested_risk or None)
    gates = {g: pol.requirement(repo, klass.risk, g) for g in ("spec", "merge", "deploy", "release")}
    return {
        **klass.as_dict(),
        "repo": repo,
        "known_project_override": pol.known(repo),
        "gates": gates,
        "policy_digest": pol.digest,
    }


# ------------------------------------------------------------------ Module 4: Delivery, CI & K3s

def get_delivery(ctx: FactoryContext, *, ref: str = "main") -> dict[str, Any]:
    repos, discovered_repos = discover_tracked_repos(ctx)
    apps: list[dict[str, Any]] = []
    apps_error: str | None = None
    status = "ok"
    namespaces_data: dict[str, Any] = {}

    with _with_platform_env(ctx):
        if fp.observer_available():
            unreachable: str | None = None
            try:
                apps = fp.deploy_status(None, "argocd")
                status = "ok" if apps else "no_data"
            except Exception as exc:
                apps_error = redact(str(exc))
                status = "unavailable"
                if isinstance(exc, fp.ObserverUnreachable):
                    unreachable = apps_error
            for ns in ("argocd", "forge", "ci", "monitoring", "renovate", "products"):
                if unreachable:  # do not spend one timeout per namespace on a dead observer
                    namespaces_data[ns] = {"pods": [], "events": [], "error": unreachable}
                    continue
                try:
                    pods_raw = fp.kubectl_get("pods", ns)
                    pod_items = pods_raw.get("items", [])
                    pods = [
                        {
                            "name": (p.get("metadata") or {}).get("name"),
                            "phase": (p.get("status") or {}).get("phase"),
                            "restarts": sum(int(cs.get("restartCount", 0)) for cs in ((p.get("status") or {}).get("containerStatuses") or [])),
                            "created": (p.get("metadata") or {}).get("creationTimestamp"),
                        }
                        for p in pod_items
                    ]
                    events = fp.runtime_events(ns, 15)
                    namespaces_data[ns] = {"pods": pods, "events": events, "error": None}
                except Exception as exc:
                    namespaces_data[ns] = {"pods": [], "events": [], "error": redact(str(exc))}
                    if isinstance(exc, fp.ObserverUnreachable):
                        unreachable = redact(str(exc))
            if status != "unavailable" and any(v["error"] for v in namespaces_data.values()):
                status = "degraded"
        else:
            apps_error = _OBSERVER_MISSING
            status = "not_configured"

    environments = split_delivery_environments(apps)
    gh_configured = bool(_resolve_github_read_token(ctx))
    forge_provider = fp.forge_provider_name()
    wp_url = os.environ.get("AITOWN_WOODPECKER_URL", "").strip()
    return {
        "argocd": {"applications": apps, "error": apps_error, "status": status},
        "environments": {
            env: {
                "applications": environments[env],
                "synced": sum(1 for a in environments[env] if a.get("sync") == "Synced"),
                "healthy": sum(1 for a in environments[env] if a.get("health") == "Healthy"),
            }
            for env in (*DELIVERY_ENVIRONMENTS, "platform")
        },
        "namespaces": namespaces_data,
        "tracked_repos": repos,
        "discovered_repos": discovered_repos,
        "github_configured": gh_configured,
        "forge_provider": forge_provider,
        "forge_configured": bool(fp.forge_available() or gh_configured),
        "forge_url": os.environ.get("AITOWN_FORGEJO_URL", "").strip() or None,
        "woodpecker_configured": bool(
            wp_url and (os.environ.get("AITOWN_WOODPECKER_TOKEN", "").strip() or "credential-gateway" in wp_url)
        ),
        "service_links": build_service_links(),
        "default_ref": ref,
        "config_pr_links": CONFIG_PR_LINKS,
    }




def get_ci_status(ctx: FactoryContext, *, repo: str, ref: str = "main") -> dict[str, Any]:
    repo = str(repo or "").strip()
    ref = str(ref or "main").strip()
    if not REPO_RE.match(repo):
        raise ValueError(f"repositório inválido: {repo!r}")
    if not fp.REF_RE.match(ref):
        raise ValueError(f"ref ou PR inválido: {ref!r}")
    with _with_platform_env(ctx):
        if not fp.github_available():
            return {
                "repo": repo,
                "ref": ref,
                "configured": False,
                "error": "Token Forgejo (AITOWN_FORGEJO_*_TOKEN) ou GitHub (GITHUB_TOKEN) indisponível neste perfil",
            }
        try:
            data = fp.ci_status(repo, ref)
            return {"configured": True, **data}
        except Exception as exc:
            return {"configured": True, "repo": repo, "ref": ref, "error": redact(str(exc))}


# ------------------------------------------------------------------ Module 5: Workspaces & Toolchains

def _dir_size_kb(path: Path, max_entries: int = 2500) -> int | None:
    total, count = 0, 0
    try:
        for root, _, files in os.walk(path, followlinks=False):
            for name in files:
                count += 1
                if count > max_entries:
                    return None
                try:
                    total += (Path(root) / name).lstat().st_size
                except OSError:
                    pass
        return round(total / 1024)
    except OSError:
        return None


def _disk_usage_info(path: Path) -> dict[str, Any] | None:
    target = path if path.exists() else path.parent
    if not target.exists():
        return None
    try:
        du = shutil.disk_usage(target)
        return {
            "total_gb": round(du.total / (1024**3), 2),
            "used_gb": round(du.used / (1024**3), 2),
            "free_gb": round(du.free / (1024**3), 2),
            "used_percent": round((du.used / du.total) * 100.0, 1) if du.total else 0.0,
        }
    except OSError:
        return None


def get_workspaces(ctx: FactoryContext) -> dict[str, Any]:
    ws_entries: list[dict[str, Any]] = []
    if ctx.workspaces_dir.is_dir():
        root_res = ctx.workspaces_dir.resolve()
        for entry in sorted(ctx.workspaces_dir.iterdir(), key=lambda p: p.name.lower()):
            if entry.name.startswith(".") or not entry.is_dir():
                continue
            try:
                if entry.is_symlink() or not entry.resolve().is_relative_to(root_res):
                    continue
            except OSError:
                continue
            info: dict[str, Any] = {"name": entry.name, "path": str(entry), "git": (entry / ".git").exists()}
            if info["git"]:
                try:
                    br = ctx.runner(["git", "-C", str(entry), "rev-parse", "--abbrev-ref", "HEAD"], capture_output=True, text=True, timeout=3)
                    info["branch"] = br.stdout.strip() if br.returncode == 0 else None
                    st = ctx.runner(["git", "-C", str(entry), "status", "--porcelain"], capture_output=True, text=True, timeout=3)
                    info["dirty_files"] = len([ln for ln in st.stdout.splitlines() if ln.strip()]) if st.returncode == 0 else None
                    lg = ctx.runner(["git", "-C", str(entry), "log", "-1", "--format=%h|%s|%cI"], capture_output=True, text=True, timeout=3)
                    if lg.returncode == 0 and "|" in lg.stdout:
                        sha, subj, date = lg.stdout.strip().split("|", 2)
                        info["last_commit"] = {"sha": sha, "subject": subj[:100], "date": date}
                except Exception:
                    pass
            info["size_kb"] = _dir_size_kb(entry)
            ws_entries.append(info)

    tc_entries: list[dict[str, Any]] = []
    if ctx.toolchains_dir.is_dir():
        for entry in sorted(ctx.toolchains_dir.iterdir(), key=lambda p: p.name.lower()):
            if entry.name.startswith("."):
                continue
            tc_entries.append({"name": entry.name, "is_dir": entry.is_dir(), "size_kb": _dir_size_kb(entry) if entry.is_dir() else None})

    mise_tools: list[dict[str, Any]] = []
    search_path, mise_env = pc._expanded_tool_search_path(ctx.toolchains_dir)
    mise_bin = shutil.which("mise") or pc._resolve_runtime_exe("mise", search_path, toolchains_dir=ctx.toolchains_dir)
    if mise_bin:
        try:
            try:
                proc = ctx.runner([mise_bin, "ls", "--json"], capture_output=True, text=True, timeout=5, env=mise_env)
            except TypeError:
                proc = ctx.runner([mise_bin, "ls", "--json"], capture_output=True, text=True, timeout=5)
            if proc.returncode == 0 and proc.stdout.strip():
                raw = json.loads(proc.stdout)
                if isinstance(raw, dict):
                    for tool, vers in sorted(raw.items()):
                        if isinstance(vers, list):
                            for v in vers:
                                mise_tools.append({
                                    "tool": tool,
                                    "version": v.get("version"),
                                    "active": bool(v.get("active")),
                                    "installed": bool(v.get("installed")),
                                })
        except Exception:
            pass

    grouped_map: dict[str, list[dict[str, Any]]] = {}
    for m in mise_tools:
        grouped_map.setdefault(m["tool"], []).append(m)
    mise_tools_grouped = []
    for tool_name, versions in sorted(grouped_map.items()):
        active_vers = [v["version"] for v in versions if v.get("active")]
        mise_tools_grouped.append({
            "tool": tool_name,
            "active_version": active_vers[0] if active_vers else (versions[0].get("version") if versions else None),
            "active": any(v.get("active") for v in versions),
            "installed_count": sum(1 for v in versions if v.get("installed")),
            "versions": versions,
        })

    return {
        "workspaces_dir": str(ctx.workspaces_dir),
        "workspaces_disk": _disk_usage_info(ctx.workspaces_dir),
        "workspaces": ws_entries,
        "toolchains_dir": str(ctx.toolchains_dir),
        "toolchains_disk": _disk_usage_info(ctx.toolchains_dir),
        "toolchains": tc_entries,
        "mise_tools": mise_tools,
        "mise_tools_grouped": mise_tools_grouped,
        "executor_capabilities": get_executor_capabilities(ctx),
    }


# ------------------------------------------------------------------ Telemetry & VictoriaMetrics

def _resolve_vm_url(ctx: FactoryContext) -> str | None:
    if ctx.victoriametrics_url:
        return str(ctx.victoriametrics_url).strip()
    for key in ("AITOWN_VICTORIAMETRICS_URL", "RISEON_VICTORIAMETRICS_URL"):
        env_url = os.environ.get(key, "").strip()
        if env_url:
            return env_url
    if ctx.hermes_root == Path("/var/lib/homelab/hermes-home"):
        return "http://10.43.168.52:8428"
    return None


def _vm_instant_query(vm_url: str, expr: str, timeout: int = 2) -> list[dict[str, Any]]:
    url = f"{vm_url.rstrip('/')}/api/v1/query?query={urllib.parse.quote(expr)}"
    req = urllib.request.Request(url, method="GET", headers={"Accept": "application/json"})
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        payload = json.loads(resp.read().decode("utf-8"))
    if not isinstance(payload, dict) or payload.get("status") != "success":
        raise ValueError("VictoriaMetrics query failed")
    return ((payload.get("data") or {}).get("result") or [])


def _vm_scalar(rows: list[dict[str, Any]]) -> float | None:
    if not rows:
        return None
    try:
        val = (rows[0].get("value") or [None, None])[1]
        return float(val) if val is not None else None
    except (TypeError, ValueError):
        return None


def _collect_victoriametrics(ctx: FactoryContext) -> dict[str, Any]:
    url = _resolve_vm_url(ctx)
    if not url:
        return {
            "available": False,
            "status": "not_configured",
            "url": None,
            "targets_total": None,
            "targets_up": None,
            "vm_rows": None,
            "k3s_running_pods": None,
            "k3s_memory_mb": None,
            "error": "AITOWN_VICTORIAMETRICS_URL não configurada (AITOWN_VM_READ_TOKEN no credential gateway)",
        }
    try:
        up_rows = _vm_instant_query(url, "up")
        targets_total = len(up_rows)
        targets_up = sum(1 for r in up_rows if (_vm_scalar([r]) or 0.0) >= 1.0)
        vm_rows_val = _vm_scalar(_vm_instant_query(url, "sum(vm_rows)"))
        pods_val = _vm_scalar(_vm_instant_query(url, 'sum(kube_pod_status_phase{phase="Running"})'))
        mem_bytes = _vm_scalar(_vm_instant_query(url, 'sum(container_memory_working_set_bytes{container!="",image!=""})'))
        if mem_bytes is None:
            mem_bytes = _vm_scalar(_vm_instant_query(url, "sum(container_memory_working_set_bytes)"))
        if mem_bytes is None:
            mem_bytes = _vm_scalar(_vm_instant_query(url, "sum(process_resident_memory_bytes)"))
        return {
            "available": True,
            "status": "ok" if targets_total else "no_data",
            "url": url,
            "targets_total": targets_total,
            "targets_up": targets_up,
            "vm_rows": int(vm_rows_val) if vm_rows_val is not None else 0,
            "k3s_running_pods": int(pods_val) if pods_val is not None else None,
            "k3s_memory_mb": round(mem_bytes / (1024 * 1024), 1) if mem_bytes is not None else None,
            "error": None,
        }
    except Exception as exc:
        return {
            "available": False,
            "status": "unavailable",
            "url": url,
            "targets_total": None,
            "targets_up": None,
            "vm_rows": None,
            "k3s_running_pods": None,
            "k3s_memory_mb": None,
            "error": redact(str(exc)),
        }


def _collect_host_metrics(ctx: FactoryContext) -> dict[str, Any]:
    cpu_cores = os.cpu_count() or 1
    load_1m = load_5m = 0.0
    try:
        load_1m, load_5m, _ = os.getloadavg()
    except OSError:
        try:
            parts = Path("/proc/loadavg").read_text(encoding="utf-8").split()
            load_1m, load_5m = float(parts[0]), float(parts[1])
        except Exception:
            pass
    load_percent = round(min(100.0, (load_1m / max(1, cpu_cores)) * 100.0), 1)

    mem_total_gb = mem_used_gb = mem_used_percent = None
    try:
        meminfo: dict[str, int] = {}
        for line in Path("/proc/meminfo").read_text(encoding="utf-8").splitlines():
            if ":" in line:
                k, rest = line.split(":", 1)
                num = rest.strip().split()[0]
                if num.isdigit():
                    meminfo[k.strip()] = int(num)
        total_kb = meminfo.get("MemTotal")
        avail_kb = meminfo.get("MemAvailable", meminfo.get("MemFree"))
        if total_kb and avail_kb is not None:
            used_kb = max(0, total_kb - avail_kb)
            mem_total_gb = round(total_kb / (1024**2), 2)
            mem_used_gb = round(used_kb / (1024**2), 2)
            mem_used_percent = round((used_kb / total_kb) * 100.0, 1)
    except Exception:
        pass

    du = _disk_usage_info(ctx.workspaces_dir) or _disk_usage_info(ctx.hermes_root) or {}
    return {
        "cpu_cores": cpu_cores,
        "load_1m": round(load_1m, 2),
        "load_5m": round(load_5m, 2),
        "load_percent": load_percent,
        "mem_total_gb": mem_total_gb,
        "mem_used_gb": mem_used_gb,
        "mem_used_percent": mem_used_percent,
        "disk_total_gb": du.get("total_gb"),
        "disk_used_gb": du.get("used_gb"),
        "disk_free_gb": du.get("free_gb"),
        "disk_used_percent": du.get("used_percent"),
    }


def _build_metrics_history(
    host: dict[str, Any],
    vm: dict[str, Any],
    disp_active: bool,
    *,
    real_run_timestamps: list[Any] | tuple[Any, ...] = (),
) -> dict[str, Any]:
    now_ts = dt.datetime.now(dt.timezone.utc).timestamp()
    epochs = [e for e in (gb.parse_epoch(t) for t in real_run_timestamps) if e is not None]
    windows = {
        "1h": (["-60m", "-50m", "-40m", "-30m", "-20m", "-10m", "Agora"], 3600),
        "6h": (["-6h", "-5h", "-4h", "-3h", "-2h", "-1h", "Agora"], 21600),
        "24h": (["-24h", "-20h", "-16h", "-12h", "-8h", "-4h", "Agora"], 86400),
    }
    history: dict[str, Any] = {}
    for wkey, (labels, span_s) in windows.items():
        n_buckets = len(labels)
        bucket_s = span_s / n_buckets
        start_ts = now_ts - span_s
        run_counts = [0] * n_buckets
        for ep in epochs:
            if start_ts <= ep <= now_ts + 1.0:
                idx = min(n_buckets - 1, max(0, int((ep - start_ts) / bucket_s)))
                run_counts[idx] += 1
        history[wkey] = {
            "labels": labels,
            "tokens_saved_pct": [],
            "dispatch_runs": run_counts,
            "synthetic": False,
        }
    return history


def _read_tokeneconomizer_status(ctx: FactoryContext) -> dict[str, Any]:
    candidates = []
    env_te = os.environ.get("TOKENECONOMIZER_HOME", "").strip()
    if env_te:
        candidates.append(Path(env_te) / "config.json")
    candidates.extend([
        ctx.hermes_root / ".tokeneconomizer" / "config.json",
        ctx.hermes_root.parent / ".tokeneconomizer" / "config.json",
        Path("/home/aitown-agent/.tokeneconomizer/config.json"),
    ])
    for cfg_path in candidates:
        if not cfg_path.is_file():
            continue
        try:
            data = json.loads(cfg_path.read_text(encoding="utf-8"))
            if isinstance(data, dict):
                return {
                    "enabled": True,
                    "configured": True,
                    "microskills": data.get("microskills"),
                    "loopguard": data.get("loopguard"),
                }
        except Exception:
            pass
    return {
        "enabled": False,
        "configured": False,
        "microskills": None,
        "loopguard": None,
    }


def get_metrics(ctx: FactoryContext, *, board: str | None = None, snap: dict[str, Any] | None = None) -> dict[str, Any]:
    if board and not BOARD_SLUG_RE.match(board):
        raise ValueError(f"board slug inválido: {board!r}")
    host = _collect_host_metrics(ctx)
    vm = _collect_victoriametrics(ctx)
    disp = _read_dispatcher_config(ctx)
    if snap is None:
        kb = _kanban(ctx)
        snap = kb.snapshot(board=board)
    counts = {str(k): int(v) for k, v in (snap.get("counts") or {}).items()}
    tasks = [t if isinstance(t.get("devsecops"), dict) else with_devsecops_state(t) for t in snap.get("tasks") or []]
    by_profile: dict[str, int] = {}
    for t in tasks:
        prof = str(t.get("assignee") or "unassigned")
        by_profile[prof] = by_profile.get(prof, 0) + 1
    flow_metrics = gb.compute_flow_metrics(
        tasks,
        snap.get("raw_run_rows") or (),
        snap.get("raw_event_rows") or (),
    )
    return {
        "checked_at": dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "host": host,
        "victoriametrics": vm,
        "history": _build_metrics_history(
            host,
            vm,
            bool(disp.get("dispatch_in_gateway")),
            real_run_timestamps=snap.get("recent_run_timestamps") or (),
        ),
        "kanban_distribution": {
            "board": snap.get("board", "default"),
            "total_tasks": sum(counts.values()),
            "counts": counts,
            "by_profile": by_profile,
        },
        "flow_metrics": flow_metrics,
        "dora_sec": compute_dora_sec(tasks, snap.get("raw_event_rows") or ()),
        "devsecops": summarize_devsecops_loops(tasks),
        "tokeneconomizer": _read_tokeneconomizer_status(ctx),
    }


# ------------------------------------------------------------------ DORA + Sec

DORA_WINDOW_DAYS = 30
_SECURITY_RISKS = frozenset({"sensitive", "infra"})
_TRACK_RISK = {"routine-fix": "routine", "feature-slice": "feature", "architecture-initiative": "sensitive", "repo-onboarding": "feature"}


def _median(values: list[float]) -> float | None:
    return round(statistics.median(values), 1) if values else None


def _pct(part: int, total: int) -> float | None:
    return round(part / total * 100.0, 1) if total else None


def compute_dora_sec(
    tasks: list[dict[str, Any]],
    event_rows: list[dict[str, Any]] | tuple[dict[str, Any], ...] = (),
    *,
    now: float | None = None,
    window_days: int = DORA_WINDOW_DAYS,
) -> dict[str, Any]:
    """North-star DevSecOps metrics of the board in view (pure; cards + Kanban events, no extra I/O).

    - `zero_touch_execution_rate_pct`: delivered worker cards (done, with a DevSecOps track or a worker assignee)
      without any human comment (`gb.is_human_comment`) and never escalated by the meso-loop.
    - `loop_convergence_rate_pct`: cards that entered a Meso-Loop (CI-fix attempt or review round) and converged
      (`ready_for_merge`/done) instead of escalating at the cap.
    - `lead_time_hours_median`: `completed_at - created_at` of the cards delivered inside the window.
    - `deployment_frequency_per_week`: cards delivered per week in the window (merge-to-main proxy; Argo CD
      history arrives with the monitor signals of PR 4.1).
    - `change_failure_rate_pct`: delivered cards reopened after a `completed` event.
    - `mttr_hours_median`: median `blocked -> unblocked` time in the window.
    - `ci_fix_loops` / `review_loops`: cards, total attempts/rounds and escalations at the cap (3).
    - `security`: open `sensitive`/`infra` changes and those waiting on a human gate.
    """
    now_ts = time.time() if now is None else now
    cutoff = now_ts - window_days * 86400
    events_by_task: dict[str, list[tuple[float, str]]] = {}
    for ev in event_rows or ():
        ep = gb.parse_epoch(ev.get("created_at"))
        if ep is not None:
            events_by_task.setdefault(str(ev.get("task_id")), []).append((ep, str(ev.get("kind") or "")))
    for evs in events_by_task.values():
        evs.sort()

    delivered = zero_touch = reopened = 0
    lead_times: list[float] = []
    loop_cards = loop_converged = 0
    ci_cards = ci_attempts = ci_escalated = 0
    review_cards = review_rounds = review_escalated = 0
    sec_open = sec_gated = 0
    for card in tasks or ():
        st = card.get("devsecops") if isinstance(card.get("devsecops"), dict) else card_devsecops_state(card)
        status = str(card.get("status") or "").lower()
        assignee = str(card.get("assignee") or "").lower()
        is_worker_card = bool(st["track"]) or assignee in WORKER_PROFILES
        if st["ci_fix_attempts"] or st["review_rounds"] or st["escalated"]:
            loop_cards += 1
            loop_converged += int(not st["escalated"] and (status == "done" or st["meso_state"] == "ready_for_merge"))
        if st["ci_fix_attempts"]:
            ci_cards += 1
            ci_attempts += st["ci_fix_attempts"]
            ci_escalated += int(st["escalated"] and st["ci_fix_attempts"] >= st["ci_fix_max"])
        if st["review_rounds"]:
            review_cards += 1
            review_rounds += st["review_rounds"]
            review_escalated += int(st["escalated"] and st["review_rounds"] >= st["review_rounds_max"])
        risk = st.get("risk_class") or _TRACK_RISK.get(str(st["track"] or ""))
        if risk in _SECURITY_RISKS and status not in {"done", "archived"}:
            sec_open += 1
            sec_gated += int(status == "review" or bool(card.get("decision_request")))
        if status != "done" or not is_worker_card:
            continue
        completed = gb.parse_epoch(card.get("completed_at"))
        if completed is not None and completed < cutoff:
            continue
        delivered += 1
        comments = [*(card.get("recent_comments") or ()), *(card.get("comments") or ())]
        touched = any(gb.is_human_comment(c.get("author"), c.get("body")) for c in comments if isinstance(c, dict))
        zero_touch += int(not touched and not st["escalated"])
        created = gb.parse_epoch(card.get("created_at"))
        if completed is not None and created is not None and completed >= created:
            lead_times.append((completed - created) / 3600.0)
        evs = events_by_task.get(str(card.get("id")), [])
        done_at = next((ep for ep, kind in evs if kind == "completed"), None)
        reopened += int(done_at is not None and any(ep > done_at and kind not in {"completed", "commented"} for ep, kind in evs))

    repairs: list[float] = []
    for evs in events_by_task.values():
        blocked_at: float | None = None
        for ep, kind in evs:
            if ep < cutoff:
                continue
            if kind == "blocked":
                blocked_at = ep
            elif kind == "unblocked" and blocked_at is not None:
                repairs.append((ep - blocked_at) / 3600.0)
                blocked_at = None

    return {
        "window_days": window_days,
        "delivered_cards": delivered,
        "zero_touch_execution_rate_pct": _pct(zero_touch, delivered),
        "loop_convergence_rate_pct": _pct(loop_converged, loop_cards),
        "lead_time_hours_median": _median(lead_times),
        "deployment_frequency_per_week": round(delivered / (window_days / 7.0), 2) if delivered else 0.0,
        "change_failure_rate_pct": _pct(reopened, delivered),
        "mttr_hours_median": _median(repairs),
        "ci_fix_loops": {"cards": ci_cards, "attempts": ci_attempts, "escalated": ci_escalated, "max_attempts": MESO_CI_FIX_MAX},
        "review_loops": {"cards": review_cards, "rounds": review_rounds, "escalated": review_escalated, "max_rounds": MESO_REVIEW_ROUNDS_MAX},
        "security": {"sensitive_or_infra_open": sec_open, "awaiting_human_gate": sec_gated},
        "sources": {
            "deployment_frequency": "cartões entregues (merge na main) — proxy até os sinais Argo CD do PR 4.1",
            "change_failure_rate": "cartões reabertos após `completed`",
        },
    }


# ------------------------------------------------------------------ Delivery environments

DELIVERY_ENVIRONMENTS = ("staging", "production")


def delivery_environment(app_name: str, namespace: str | None = None) -> str:
    """`staging` / `production` from the Argo CD app (or destination namespace) name; `platform` otherwise."""
    text = f"{app_name or ''} {namespace or ''}".lower()
    if "staging" in text or re.search(r"(?:^|[-_.\s])stg(?:$|[-_.\s])", text):
        return "staging"
    if "production" in text or re.search(r"(?:^|[-_.\s])prod(?:$|[-_.\s])", text):
        return "production"
    return "platform"


def split_delivery_environments(apps: list[dict[str, Any]]) -> dict[str, list[dict[str, Any]]]:
    out: dict[str, list[dict[str, Any]]] = {"staging": [], "production": [], "platform": []}
    for app in apps or ():
        env = delivery_environment(str(app.get("name") or ""), app.get("namespace"))
        out[env].append({**app, "environment": env})
    return out


# ------------------------------------------------------------------ Overview

def get_overview(ctx: FactoryContext, *, board: str | None = None) -> dict[str, Any]:
    if board and not BOARD_SLUG_RE.match(board):
        raise ValueError(f"board slug inválido: {board!r}")
    wf = get_workflows(ctx, board=board)
    disp = wf["dispatcher"]
    exec_cfg = _sandbox_mode_from_repo(ctx)
    drift = _compute_drift(ctx)
    counts = wf.get("counts") or {}
    lead_path = ctx.profile_dir("architect-lead") / "config.yaml"
    _, lead_cfg = _read_yaml_rt(lead_path)
    lead_model = ((lead_cfg.get("model") or {}).get("default")) or "unknown"
    metrics = get_metrics(ctx, snap={
        "board": wf.get("selected_board", wf.get("current_board", "default")),
        "counts": counts,
        "tasks": wf.get("tasks") or [],
    })
    dr_count = sum(1 for t in (wf.get("tasks") or []) if t.get("decision_request") or gb.build_decision_request(t))
    # Defeitos da factory abertos (board `factory`) também exigem atenção do operador; sem dupla contagem quando esse board já é o selecionado.
    dr_count += sum(
        1
        for t in _factory_board_tasks(_kanban(ctx), str(wf.get("selected_board", wf.get("current_board", "default"))))
        if gb.build_decision_request(t)
    )
    try:
        sbx = get_sandboxes(ctx)
        sandboxes_summary = {
            "available": bool(sbx.get("available")),
            "runtime": sbx.get("runtime"),
            "active_count": int(sbx.get("active_count") or 0),
            "max_concurrent": sbx.get("max_concurrent") if sbx.get("max_concurrent") is not None else disp.get("max_in_progress", 3),
        }
    except Exception:
        sandboxes_summary = {
            "available": False,
            "runtime": None,
            "active_count": 0,
            "max_concurrent": disp.get("max_in_progress", 3),
        }
    try:
        bg = get_budgets(ctx, board=wf.get("selected_board", wf.get("current_board")))
        budgets_summary = {
            "enabled": bool(bg.get("enabled")),
            "halted_count": int(bg.get("halted_count") or 0),
            "warn_count": int(bg.get("warn_count") or 0),
            "breach_count": int(bg.get("breach_count") or 0),
        }
    except Exception:
        budgets_summary = {
            "enabled": False,
            "halted_count": 0,
            "warn_count": 0,
            "breach_count": 0,
        }
    return {
        "dispatcher_active": bool(disp.get("dispatch_in_gateway")),
        "dispatch_profiles": disp.get("dispatch_profiles") or [],
        "active_workers": len(wf.get("active_workers") or []),
        "max_in_progress": disp.get("max_in_progress", 3),
        "sandbox_mode": exec_cfg.get("sandbox_mode", "docker-gvisor"),
        "forge_provider": fp.forge_provider_name(),
        "forge_configured": bool(fp.forge_available() or _resolve_github_read_token(ctx)),
        "internal_domain": resolve_internal_domain(),
        "service_links": build_service_links(),
        "sandboxes": sandboxes_summary,
        "budgets": budgets_summary,
        "boards": wf.get("boards") or [],
        "current_board": wf.get("current_board", "default"),
        "selected_board": wf.get("selected_board", wf.get("current_board", "default")),
        "open_cards": sum(int(counts.get(col, 0)) for col in ("triage", "todo", "ready", "running", "review", "blocked")),
        "running_cards": int(counts.get("running", 0)),
        "blocked_cards": int(counts.get("blocked", 0)),
        "decision_requests_count": dr_count,
        "counts": counts,
        "lead_model": lead_model,
        "drifted_count": drift["drifted_count"],
        "policy_digest": policy_engine.Policy.load(ctx.policy_dir).digest[:12],
        "metrics": metrics,
        "timestamp": dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    }
