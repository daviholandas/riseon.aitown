"""Read-only platform access for the Architect Lead and workers.

Supports pluggable Git Forge & CI observation (Forgejo + Woodpecker CI default,
GitHub optional) and read-only Spoke Kubernetes observation via the
`hermes-observer` ServiceAccount: on the Hub through the credential gateway
(`AITOWN_OBSERVER_URL`, token never enters Hermes), elsewhere through `kubectl`
and `AITOWN_OBSERVER_KUBECONFIG`.
"""
from __future__ import annotations

import datetime as dt
import inspect
import json
import os
import re
import shutil
import subprocess
import urllib.error
import urllib.request
from pathlib import Path

try:
    from .forge import ForgeError, ForgejoClient, GitHubClient, get_forge_client
    from .forge.base import PR_URL_RE, REF_RE, REPO_RE, http_json, parse_pr_url
    from .forge.credentials import resolve_forgejo_token
    from .forge.github import (
        _APP_TOKEN_CACHE,
        _mint_app_token_from_config,
        _read_dotenv_keys,
        build_github_app_jwt as _build_github_app_jwt,
        resolve_github_token_with_source as _resolve_github_token_with_source,
    )
except ImportError:  # standalone import via importlib.spec_from_file_location
    from forge import ForgeError, ForgejoClient, GitHubClient, get_forge_client  # type: ignore
    from forge.base import PR_URL_RE, REF_RE, REPO_RE, http_json, parse_pr_url  # type: ignore
    from forge.credentials import resolve_forgejo_token  # type: ignore
    from forge.github import (  # type: ignore
        _APP_TOKEN_CACHE,
        _mint_app_token_from_config,
        _read_dotenv_keys,
        build_github_app_jwt as _build_github_app_jwt,
        resolve_github_token_with_source as _resolve_github_token_with_source,
    )

K8S_NAME_RE = re.compile(r"^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$")
OBSERVABLE_KINDS = {
    "applications.argoproj.io",
    "deployments",
    "statefulsets",
    "cronjobs",
    "replicasets",
    "pods",
    "jobs",
    "events",
}


class PlatformError(ForgeError):
    pass


class SourceNotConfigured(PlatformError):
    """An observation source has no endpoint or credential provisioned."""


class ObserverUnreachable(PlatformError):
    """The observer as a whole failed (transport or authentication); further calls would fail the same way."""


# Kinds the credential gateway route `kube` exposes (hub/credential-gateway/routes.yaml).
_GATEWAY_KIND_PREFIX = {
    "applications.argoproj.io": ("/apis/argoproj.io/v1alpha1", "applications"),
    "pods": ("/api/v1", "pods"),
    "events": ("/api/v1", "events"),
    "cronjobs": ("/apis/batch/v1", "cronjobs"),
    "jobs": ("/apis/batch/v1", "jobs"),
}
OBSERVER_TIMEOUT_SECONDS = 8
_OBSERVER_MAX_BYTES = 16 << 20


def _http_json(method: str, url: str, token: str, payload: dict | None = None, timeout: int = 20):
    try:
        return http_json(method, url, headers={"Authorization": f"Bearer {token}"}, payload=payload, timeout=timeout)
    except ForgeError as exc:
        raise PlatformError(str(exc)) from exc


def forge_provider_name(provider: str | None = None) -> str:
    try:
        return get_forge_client(provider).provider_name
    except ForgeError:
        return "forgejo"


def is_forgejo_runtime() -> bool:
    """True when Forgejo is explicitly active (AITOWN_FORGE_PROVIDER=forgejo or AITOWN_FORGEJO_URL set without github override)."""
    prov = os.environ.get("AITOWN_FORGE_PROVIDER", "").strip().lower()
    if prov == "github":
        return False
    if prov == "forgejo":
        return True
    return bool(os.environ.get("AITOWN_FORGEJO_URL", "").strip())


def forge_available(provider: str | None = None) -> bool:
    try:
        return get_forge_client(provider).is_available()
    except ForgeError:
        return False


def forge_auth_mode(provider: str | None = None) -> str:
    """Return the active Forge client's authentication mode safely."""
    try:
        return _select_client(provider).auth_mode()
    except ForgeError:
        return "unconfigured"


def github_auth_mode() -> str:
    return GitHubClient(requester=lambda m, u, h: _http_json(m, u, h.get("Authorization", "").removeprefix("Bearer ").strip())).auth_mode()


def github_available() -> bool:
    return bool(_resolve_github_token_with_source()[0]) or forge_available()


def _github_token(token: str | None = None) -> str:
    val, _ = _resolve_github_token_with_source(token)
    return val


def github_get(path: str, *, token: str | None = None):
    tok = _github_token(token)
    if not tok:
        raise PlatformError("AITOWN_GITHUB_READ_TOKEN not set")
    status, body = _http_json("GET", "https://api.github.com" + path, tok)
    if status != 200:
        raise PlatformError(f"GitHub {status}: {(body or {}).get('message', '')}")
    return body


def _github_requester(token: str | None = None):
    def _req(method: str, url: str, headers: dict[str, str]):
        if method.upper() == "GET" and url.startswith("https://api.github.com"):
            path = url.removeprefix("https://api.github.com")
            tok = (headers.get("Authorization") or "").removeprefix("Bearer ").strip() or token
            try:
                sig = inspect.signature(github_get)
                body = github_get(path, token=tok) if "token" in sig.parameters else github_get(path)
                return 200, body
            except PlatformError as exc:
                msg = str(exc)
                m = re.match(r"^GitHub (\d+):\s*(.*)$", msg)
                if m:
                    return int(m.group(1)), {"message": m.group(2)}
                raise
        tok = (headers.get("Authorization") or "").removeprefix("Bearer ").strip() or token or ""
        return _http_json(method, url, tok)

    return _req


def _select_client(provider: str | None = None):
    if provider:
        if provider.strip().lower() == "github":
            return GitHubClient(requester=_github_requester())
        return get_forge_client(provider)
    env_prov = os.environ.get("AITOWN_FORGE_PROVIDER", "").strip().lower()
    if env_prov == "forgejo":
        return ForgejoClient()
    if env_prov == "github":
        return GitHubClient(requester=_github_requester())
    if os.environ.get("AITOWN_FORGEJO_URL", "").strip() and resolve_forgejo_token()[0]:
        return ForgejoClient()
    return GitHubClient(requester=_github_requester())


def pr_files(repo: str, pr: int, *, token: str | None = None, provider: str | None = None) -> list[dict]:
    try:
        return _select_client(provider).pr_files(repo, pr, token=token)
    except ForgeError as exc:
        raise PlatformError(str(exc)) from exc


def ci_status(repo: str, ref: str, *, token: str | None = None, provider: str | None = None, include_logs: bool = False) -> dict:
    try:
        return _select_client(provider).ci_status(repo, ref, token=token, include_logs=include_logs)
    except ForgeError as exc:
        raise PlatformError(str(exc)) from exc


def pr_info(repo: str, pr: int, *, token: str | None = None, provider: str | None = None) -> dict:
    try:
        return _select_client(provider).pr_info(repo, pr, token=token)
    except ForgeError as exc:
        raise PlatformError(str(exc)) from exc


def woodpecker_repo_active(repo: str, *, provider: str | None = None) -> bool | None:
    """Woodpecker activation state for `repo`; None when the Forge has no such notion or it cannot be determined."""
    try:
        probe = getattr(_select_client(provider), "woodpecker_repo_active", None)
        return probe(repo) if probe else None
    except Exception:
        return None


def list_open_prs(
    repo: str,
    *,
    author_filter=("renovate[bot]", "app/renovate", "renovate-bot", "renovate", "dependabot[bot]"),
    limit: int = 30,
    token: str | None = None,
    provider: str | None = None,
) -> list[dict]:
    try:
        return _select_client(provider).list_open_prs(repo, author_filter=author_filter, limit=limit, token=token)
    except ForgeError as exc:
        raise PlatformError(str(exc)) from exc


def list_repos(*, limit: int = 50, token: str | None = None, provider: str | None = None) -> list[str]:
    """List repositories visible to the active Forge client."""
    try:
        return _select_client(provider).list_repos(limit=limit, token=token)
    except ForgeError as exc:
        raise PlatformError(str(exc)) from exc


# ------------------------------------------------------------------ cluster (read)
def _resolve_kubeconfig(kubeconfig: str | Path | None = None) -> Path | None:
    if kubeconfig is not None:
        p = Path(kubeconfig)
        return p if p.is_file() else None
    for env_key in ("AITOWN_OBSERVER_KUBECONFIG", "RISEON_OBSERVER_KUBECONFIG"):
        env_kc = os.environ.get(env_key, "").strip()
        if env_kc and Path(env_kc).is_file():
            return Path(env_kc)
    for dir_key in ("AITOWN_KUBE_DIR", "RISEON_KUBE_DIR"):
        kube_dir = os.environ.get(dir_key, "").strip()
        if kube_dir:
            cand = Path(kube_dir) / "observer.yaml"
            if cand.is_file():
                return cand
    for default_obs in (
        Path("/var/lib/aitown/hermes-home/kube/observer.yaml"),
        Path("/home/aitown/.kube/observer.yaml"),
    ):
        if default_obs.is_file():
            return default_obs
    return None


def _observer_gateway_url() -> str:
    url = os.environ.get("AITOWN_OBSERVER_URL", "").strip().rstrip("/")
    return url if url.startswith(("http://", "https://")) else ""


def observer_available(kubeconfig: str | Path | None = None) -> bool:
    if kubeconfig is None and _observer_gateway_url():
        return True
    return bool(_resolve_kubeconfig(kubeconfig)) and bool(shutil.which("kubectl") or shutil.which("k3s"))


def kubectl_get(kind: str, namespace: str | None, name: str | None = None, *, kubeconfig: str | Path | None = None) -> dict:
    if kind not in OBSERVABLE_KINDS:
        raise PlatformError(f"kind not observable: {kind}")
    for value in (namespace, name):
        if value is not None and not K8S_NAME_RE.match(value):
            raise PlatformError("invalid namespace or name")
    if kubeconfig is None and _observer_gateway_url():
        return _gateway_get(kind, namespace, name)
    kc_path = _resolve_kubeconfig(kubeconfig)
    if kc_path is None or not (shutil.which("kubectl") or shutil.which("k3s")):
        raise SourceNotConfigured("observer not configured (AITOWN_OBSERVER_URL, or kubeconfig and kubectl)")
    base = [shutil.which("kubectl")] if shutil.which("kubectl") else [shutil.which("k3s") or "k3s", "kubectl"]
    argv = [
        *base,
        "--kubeconfig",
        str(kc_path),
        "get",
        kind,
        *([name] if name else []),
        *(["-n", namespace] if namespace else ["-A"]),
        "-o",
        "json",
        "--request-timeout=15s",
    ]
    proc = subprocess.run(
        argv,
        capture_output=True,
        text=True,
        timeout=30,
        env={"PATH": os.environ.get("PATH", ""), "HOME": os.environ.get("HOME", "/tmp")},
    )
    if proc.returncode != 0:
        raise PlatformError(proc.stderr.strip()[-300:] or "kubectl failed")
    return json.loads(proc.stdout)


def _gateway_get(kind: str, namespace: str | None, name: str | None) -> dict:
    if kind not in _GATEWAY_KIND_PREFIX or namespace is None:
        raise PlatformError(f"not exposed by the observer gateway: {kind} in {namespace or 'all namespaces'}")
    prefix, resource = _GATEWAY_KIND_PREFIX[kind]
    url = f"{_observer_gateway_url()}{prefix}/namespaces/{namespace}/{resource}"
    try:
        with urllib.request.urlopen(url, timeout=OBSERVER_TIMEOUT_SECONDS) as resp:
            raw = resp.read(_OBSERVER_MAX_BYTES + 1)
    except urllib.error.HTTPError as exc:
        try:
            body = json.loads(exc.read(4096))
            reason = str(body.get("message") or body.get("error") or exc.reason)
        except Exception:
            reason = str(exc.reason)
        error = ObserverUnreachable if exc.code in (401, 502, 503, 504) else PlatformError
        raise error(f"observer HTTP {exc.code}: {reason[:200]}") from exc
    except OSError as exc:
        raise ObserverUnreachable(f"observer gateway unreachable: {exc}") from exc
    if len(raw) > _OBSERVER_MAX_BYTES:
        raise PlatformError("observer response too large")
    try:
        data = json.loads(raw)
    except ValueError as exc:
        raise PlatformError("observer returned invalid JSON") from exc
    if name is None:
        return data
    # Single objects are not exposed by the gateway: pick from the list.
    for item in data.get("items", []):
        if (item.get("metadata") or {}).get("name") == name:
            return item
    raise PlatformError(f"{resource} not found: {name}")


def deploy_status(application: str | None, namespace: str = "argocd", *, kubeconfig: str | Path | None = None) -> list[dict]:
    data = (
        kubectl_get("applications.argoproj.io", namespace, application)
        if kubeconfig is None
        else kubectl_get("applications.argoproj.io", namespace, application, kubeconfig=kubeconfig)
    )
    items = data.get("items", [data]) if "items" in data else [data]
    out = []
    for app in items:
        st = app.get("status", {})
        out.append({
            "name": app["metadata"]["name"],
            "sync": (st.get("sync") or {}).get("status"),
            "revision": (st.get("sync") or {}).get("revision"),
            "health": (st.get("health") or {}).get("status"),
            "operation": (st.get("operationState") or {}).get("phase"),
            "images": (st.get("summary") or {}).get("images", []),
            "conditions": [c.get("type") for c in st.get("conditions", [])],
        })
    return out


def runtime_events(namespace: str, limit: int = 30, *, kubeconfig: str | Path | None = None) -> list[dict]:
    items = (
        kubectl_get("events", namespace) if kubeconfig is None else kubectl_get("events", namespace, kubeconfig=kubeconfig)
    ).get("items", [])
    items.sort(key=lambda e: e.get("lastTimestamp") or e.get("eventTime") or "", reverse=True)
    return [
        {
            "type": e.get("type"),
            "reason": e.get("reason"),
            "object": f"{e.get('involvedObject', {}).get('kind')}/{e.get('involvedObject', {}).get('name')}",
            "message": (e.get("message") or "")[:300],
            "count": e.get("count"),
            "last": e.get("lastTimestamp") or e.get("eventTime"),
        }
        for e in items[: max(1, min(limit, 100))]
    ]


def _parse_k8s_timestamp(value: str | None) -> float | None:
    if not isinstance(value, str) or not value.strip():
        return None
    raw = value.strip()
    if raw.endswith("Z"):
        raw = raw[:-1] + "+00:00"
    try:
        parsed = dt.datetime.fromisoformat(raw)
    except ValueError:
        return None
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=dt.timezone.utc)
    return parsed.timestamp()


def renovate_jobs_status(namespace: str = "renovate", *, kubeconfig=None) -> dict:
    """Summarize Renovate schedules and job outcomes using read-only get calls."""
    call = lambda kind: kubectl_get(kind, namespace, kubeconfig=kubeconfig)
    cronjobs = call("cronjobs").get("items", [])
    jobs = call("jobs").get("items", [])
    success_timestamps = [
        ts
        for c in cronjobs
        if (ts := _parse_k8s_timestamp((c.get("status") or {}).get("lastSuccessfulTime"))) is not None
    ]
    for j in jobs:
        st = j.get("status") or {}
        if int(st.get("succeeded", 0) or 0) > 0:
            meta = j.get("metadata") or {}
            ts = (
                _parse_k8s_timestamp(st.get("completionTime"))
                or _parse_k8s_timestamp(st.get("startTime"))
                or _parse_k8s_timestamp(meta.get("creationTimestamp"))
            )
            if ts is not None:
                success_timestamps.append(ts)
    latest_success_ts = max(success_timestamps) if success_timestamps else None
    failed_jobs = []
    for j in jobs:
        st = j.get("status") or {}
        meta = j.get("metadata") or {}
        succeeded = int(st.get("succeeded", 0) or 0)
        if succeeded > 0:
            continue
        active = int(st.get("active", 0) or 0)
        failed_count = int(st.get("failed", 0) or 0)
        conditions = st.get("conditions") or []
        failed_cond = next(
            (c for c in conditions if isinstance(c, dict) and c.get("type") == "Failed" and c.get("status") == "True"),
            None,
        )
        if failed_cond is None and not (failed_count > 0 and active == 0):
            continue
        job_ts = _parse_k8s_timestamp(st.get("startTime")) or _parse_k8s_timestamp(meta.get("creationTimestamp"))
        if latest_success_ts is not None and job_ts is not None and job_ts <= latest_success_ts:
            continue
        entry = {"name": meta.get("name"), "failed": failed_count}
        if failed_cond is not None and failed_cond.get("reason"):
            entry["reason"] = failed_cond.get("reason")
        failed_jobs.append(entry)
    return {
        "cronjobs": [
            {
                "name": c.get("metadata", {}).get("name"),
                "schedule": c.get("spec", {}).get("schedule"),
                "active": c.get("status", {}).get("active", 0),
                "last_schedule": c.get("status", {}).get("lastScheduleTime"),
                "last_successful": (c.get("status") or {}).get("lastSuccessfulTime"),
            }
            for c in cronjobs
        ],
        "jobs_total": len(jobs),
        "active": sum(int((j.get("status") or {}).get("active", 0) or 0) for j in jobs),
        "succeeded": sum(int((j.get("status") or {}).get("succeeded", 0) or 0) for j in jobs),
        "failed": failed_jobs,
    }
