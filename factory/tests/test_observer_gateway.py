"""Spoke observation through the credential gateway, and honest source states (not configured / no data / degraded)."""
import io
import json
import sys
import urllib.error
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from plugin import factory_platform as fp
from plugin import monitor_loop

GATEWAY = "http://aitown-credential-gateway:8080/kube"


@pytest.fixture(autouse=True)
def _no_observer_env(monkeypatch):
    for key in ("AITOWN_OBSERVER_URL", "AITOWN_OBSERVER_KUBECONFIG", "RISEON_OBSERVER_KUBECONFIG", "AITOWN_KUBE_DIR",
                "RISEON_KUBE_DIR", "AITOWN_VICTORIAMETRICS_URL", "RISEON_VICTORIAMETRICS_URL"):
        monkeypatch.delenv(key, raising=False)


def _serve(monkeypatch, handler):
    calls = []

    class Response(io.BytesIO):
        def __enter__(self): return self
        def __exit__(self, *args): pass

    def urlopen(url, timeout):
        calls.append(url)
        status, body = handler(url)
        if status != 200:
            raise urllib.error.HTTPError(url, status, "err", {}, io.BytesIO(json.dumps(body).encode()))
        return Response(json.dumps(body).encode())

    monkeypatch.setattr(fp.urllib.request, "urlopen", urlopen)
    monkeypatch.setenv("AITOWN_OBSERVER_URL", GATEWAY)
    return calls


def _collect(**overrides):
    ctx = type("Ctx", (), {"victoriametrics_url": "", "hermes_root": Path("/nonexistent")})()
    kwargs = {"vm_query_fn": lambda q: [], "open_prs_fn": lambda repo: []}
    kwargs.update(overrides)
    return monitor_loop.collect_monitor_signals(ctx, **kwargs)["sources"]


def test_gateway_reads_need_no_kubectl_or_kubeconfig(monkeypatch):
    calls = _serve(monkeypatch, lambda url: (200, {"items": [
        {"metadata": {"name": "a"}, "status": {"sync": {"status": "Synced"}, "health": {"status": "Healthy"}}},
        {"metadata": {"name": "b"}},
    ]}))
    monkeypatch.setattr(fp.shutil, "which", lambda name: None)
    assert fp.observer_available()
    assert [a["name"] for a in fp.deploy_status("a")] == ["a"]
    fp.runtime_events("renovate")
    fp.kubectl_get("jobs", "renovate")
    assert calls == [
        GATEWAY + "/apis/argoproj.io/v1alpha1/namespaces/argocd/applications",
        GATEWAY + "/api/v1/namespaces/renovate/events",
        GATEWAY + "/apis/batch/v1/namespaces/renovate/jobs",
    ]
    with pytest.raises(fp.PlatformError):
        fp.kubectl_get("pods", None)


def test_every_path_the_plugin_reads_is_allowed_by_the_gateway_route(monkeypatch):
    calls = _serve(monkeypatch, lambda url: (200, {"items": []}))
    routes = (Path(__file__).resolve().parents[2] / "hub/credential-gateway/routes.yaml").read_text(encoding="utf-8")
    fp.deploy_status(None)
    fp.renovate_jobs_status()
    for ns in ("argocd", "forge", "ci", "monitoring", "renovate", "products"):
        fp.kubectl_get("pods", ns)
        fp.runtime_events(ns)
    for url in calls:
        assert f"      - {url.removeprefix(GATEWAY)}\n" in routes


def test_unprovisioned_sources_are_not_configured(monkeypatch):
    monkeypatch.setattr(fp.shutil, "which", lambda name: None)
    sources = _collect(vm_query_fn=None)
    for key in ("victoriametrics", "argocd", "events", "renovate_jobs"):
        assert (sources[key]["available"], sources[key]["status"]) == (False, "not_configured"), key


def test_empty_cluster_is_no_data_not_an_outage(monkeypatch):
    _serve(monkeypatch, lambda url: (200, {"items": []}))
    sources = _collect()
    for key in ("victoriametrics", "argocd", "renovate_jobs"):
        assert (sources[key]["available"], sources[key]["status"]) == (True, "no_data"), key
    assert sources["events"]["status"] == "ok"
    assert _collect(vm_query_fn=lambda q: [{"value": [0, "1"]}] if q == "count(up)" else [])["victoriametrics"]["status"] == "ok"


def test_one_forbidden_namespace_degrades_events(monkeypatch):
    _serve(monkeypatch, lambda url: (403, {"message": "forbidden"}) if "/renovate/events" in url else (200, {"items": []}))
    events = _collect()["events"]
    assert events["available"] and events["status"] == "degraded" and "renovate" in events["error"]


@pytest.mark.parametrize("status", [401, 502, 503])
def test_dead_observer_is_unavailable_and_fails_fast(monkeypatch, status):
    calls = _serve(monkeypatch, lambda url: (status, {"error": "upstream unavailable"}))
    events = _collect()["events"]
    assert (events["available"], events["status"]) == (False, "unavailable")
    assert len([u for u in calls if u.endswith("/events")]) == 1


def test_delivery_does_not_retry_a_dead_observer(monkeypatch, tmp_path):
    from plugin import control_panel as cp

    calls = _serve(monkeypatch, lambda url: (502, {"error": "upstream unavailable"}))
    ctx = cp.FactoryContext(hermes_root=tmp_path)
    monkeypatch.setattr(cp.metrics, "discover_tracked_repos", lambda _ctx: ([], []))
    monkeypatch.setattr(cp.fp, "forge_available", lambda *a: False)
    argocd = cp.get_delivery(ctx)["argocd"]
    assert argocd["status"] == "unavailable" and "502" in argocd["error"]
    assert len(calls) == 1
