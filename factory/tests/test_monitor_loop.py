import importlib.util
import json
import sys
from urllib.parse import unquote
from pathlib import Path
from types import SimpleNamespace

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from plugin import monitor_loop


def _policy(monkeypatch, risk="routine", eligible=True):
    class Policy:
        def classify(self, repo, files):
            return SimpleNamespace(risk=risk, computed_risk=risk, reasons=["test classification"],
                                   changed_lines=4, risk_paths=[], protected_paths=[])
        def evaluate_gates(self, repo, risk):
            return SimpleNamespace(risk=risk, requires_spec=False, auto_merge_eligible=eligible)
    monkeypatch.setattr(monitor_loop.engine.Policy, "load", classmethod(lambda cls, path: Policy()))


def _kanban_cp(tasks=None, archived_tasks=None):
    state = {"tasks": list(tasks or []), "archived": list(archived_tasks or []), "launches": [], "cards": [], "comments": []}
    class KB:
        def snapshot(self, board=None, include_archived=False):
            combined = list(state["tasks"]) + (list(state["archived"]) if include_archived else [])
            return {"board": board or "produtos", "tasks": combined}
        def has_comment(self, **kw): return any(x["marker"] == kw["contains"] for x in state["comments"])
        def add_comment_once(self, **kw):
            if not self.has_comment(board=kw["board"], task_id=kw["task_id"], contains=kw["marker"]):
                state["comments"].append(kw)
    class CP:
        def _kanban(self, ctx): return KB()
        def load_panel_config(self, ctx): return {"tracked_repos": ["o/r"]}
        def launch_workflow(self, ctx, **kw):
            state["launches"].append(kw)
            state["tasks"].append({"id": str(len(state["tasks"])+1), "title": kw["summary"], "status": "ready", "body": kw["description"]})
        def create_card(self, ctx, **kw):
            state["cards"].append(kw)
            state["tasks"].append({"id": str(len(state["tasks"])+1), "title": kw["title"], "status": "triage", "body": kw["body"]})
    return CP(), state


def test_promql_vm_context_and_findings(monkeypatch):
    calls = []
    class Response:
        def __enter__(self): return self
        def __exit__(self, *args): pass
        def read(self): return json.dumps({"status":"success","data":{"result":[{"metric":{"pod":"p"},"value":[1,"1"]}]}}).encode()
    monkeypatch.setattr(monitor_loop.urllib.request, "urlopen", lambda req, timeout: calls.append(req.full_url) or Response())
    monkeypatch.setattr(monitor_loop, "_cp", lambda: SimpleNamespace(
        _resolve_vm_url=lambda ctx: ctx.victoriametrics_url, load_panel_config=lambda ctx: {"tracked_repos": []}))
    ctx = SimpleNamespace(victoriametrics_url="http://vm.test")
    result = monitor_loop.collect_monitor_signals(ctx, deploy_status_fn=lambda: [], runtime_events_fn=lambda ns: [], renovate_jobs_fn=lambda: {"failed": []})
    assert len(calls) == 6 and all(x.startswith("http://vm.test/api/v1/query") for x in calls)
    assert {x["kind"] for x in result["findings"]} >= {"crashloop_pods", "oom_killed_containers", "unavailable_deployments", "non_running_pods", "renovate_failed_jobs"}
    decoded=" ".join(unquote(x) for x in calls)
    assert all(q in decoded for q in ("CrashLoopBackOff", "OOMKilled", "replicas_unavailable", "phase", 'namespace="renovate"', "last_schedule_time"))


def test_argo_environments_warning_events_redaction_and_renovate_failures(monkeypatch):
    monkeypatch.setattr(monitor_loop.fp, "kubectl_get", lambda *a, **k: {"items":[{"metadata":{"namespace":"product-a-staging"}},{"metadata":{"namespace":"product-b-prod"}}]})
    called=[]
    result = monitor_loop.collect_monitor_signals(object(), vm_query_fn=lambda q: [],
        deploy_status_fn=lambda: [{"name":"a-staging","sync":"OutOfSync","health":"Healthy"},{"name":"b-prod","sync":"Synced","health":"Degraded"}],
        runtime_events_fn=lambda ns: called.append(ns) or ([{"type":"Warning","reason":"Failed","message":"token=ghp_"+"x"*40}] if ns.startswith("product-") else []),
        renovate_jobs_fn=lambda: {"failed":[{"name":"renovate-1"}]}, open_prs_fn=lambda repo: [])
    text=str(result)
    assert "ghp_"+"x"*40 not in text and "[REDACTED:github_token]" in text
    assert {x["environment"] for x in result["sources"]["argocd"]["anomalies"]} == {"staging", "production"}
    assert {"product-a-staging", "product-b-prod"} <= set(called)
    assert any(x["kind"] == "warning_event" for x in result["findings"])
    assert any(x["kind"] == "renovate_job_failure" for x in result["findings"])


def test_pr_classification_records_real_fields_and_empty_file_count(monkeypatch):
    _policy(monkeypatch)
    monkeypatch.setattr(monitor_loop, "_cp", lambda: SimpleNamespace(load_panel_config=lambda ctx: {"tracked_repos":["o/r"]}))
    rows=iter([[{"filename":"docs/readme.md","additions":4,"deletions":0}], []])
    result=monitor_loop.collect_monitor_signals(object(), vm_query_fn=lambda q: [], deploy_status_fn=lambda: [],
        runtime_events_fn=lambda ns: [], renovate_jobs_fn=lambda: {"failed":[]}, open_prs_fn=lambda repo:[{"number":1,"title":"bot update"},{"number":2,"title":"empty update"}],
        pr_files_fn=lambda *args:next(rows))
    prs=result["sources"]["github"]["pull_requests"]
    assert prs[0]["file_count"]==1 and prs[0]["computed_risk"]=="routine" and "reasons" in prs[0] and "changed_lines" in prs[0]
    assert prs[1]["file_count"]==0


def test_routine_pr_dispatch_dedup_and_resolved_board(monkeypatch):
    _policy(monkeypatch)
    cp,state=_kanban_cp();monkeypatch.setattr(monitor_loop,"_cp",lambda:cp)
    signals=monitor_loop.collect_monitor_signals(object(),vm_query_fn=lambda q:[],deploy_status_fn=lambda:[],runtime_events_fn=lambda ns:[],
        renovate_jobs_fn=lambda:{"failed":[]},open_prs_fn=lambda repo:[{"number":5,"title":"routine update"}],
        pr_files_fn=lambda *a:[{"filename":"docs/readme.md","additions":4,"deletions":0}])
    assert signals["findings"][0]["file_count"]==1 and signals["findings"][0]["computed_risk"]=="routine"
    monitor_loop.run_monitor_cycle(object(),signals=signals)
    monitor_loop.run_monitor_cycle(object(),signals=signals)
    assert len(state["launches"])==1
    assert state["launches"][0]["template_id"]=="routine-fix" and state["launches"][0]["board"]=="produtos"
    assert f"[monitor-fp={signals['findings'][0]['fingerprint']}]" in state["launches"][0]["description"]


def test_empty_and_nonroutine_prs_stay_in_one_triage_card(monkeypatch):
    _policy(monkeypatch)
    cp,state=_kanban_cp();monkeypatch.setattr(monitor_loop,"_cp",lambda:cp)
    signals={"findings":[{"kind":"renovate_cve_pr","summary":"empty","fingerprint":"f0","risk":"routine","computed_risk":"routine","file_count":0,"repo":"o/r"},
       {"kind":"renovate_cve_pr","summary":"sensitive CVE","fingerprint":"fs","risk":"sensitive","computed_risk":"sensitive","file_count":2,"repo":"o/r"},
       {"kind":"renovate_cve_pr","summary":"infra CVE","fingerprint":"f1","risk":"infra","computed_risk":"infra","file_count":2,"repo":"o/r"},
       {"kind":"warning_event","summary":"runtime anomaly","fingerprint":"f2"}]}
    first=monitor_loop.run_monitor_cycle(object(),signals=signals)
    assert first["routine_dispatches"]==[] and len(state["cards"])==1
    assert state["cards"][0]["board"]=="produtos" and state["cards"][0]["assignee"]=="architect-lead"
    signals["findings"].append({"kind":"warning_event","summary":"new event","fingerprint":"f3"})
    monitor_loop.run_monitor_cycle(object(),signals=signals)
    assert len(state["cards"])==1 and len(state["comments"])==1 and state["comments"][0]["board"]=="produtos"


def test_monitor_tick_toggle_throttle_and_fail_safe(monkeypatch):
    import plugin
    monkeypatch.setattr(plugin.guards,"_is_worker_context",lambda:False)
    monkeypatch.setattr(plugin.cp,"FactoryContext",lambda **kw:object())
    monkeypatch.setattr(plugin.cp,"resolve_hermes_root",lambda:"/tmp")
    monkeypatch.setattr(plugin.cp,"route_factory_defects",lambda *a,**k:None)
    monkeypatch.setattr(plugin.meso_loop,"process_meso_loop",lambda *a,**k:None)
    calls=[];monkeypatch.setattr(plugin.monitor_loop,"run_monitor_cycle",lambda *a,**k:calls.append(1))
    plugin._last_tick_route.clear();plugin._last_monitor_tick.clear()
    times=iter((1,302,500,700));monkeypatch.setattr(plugin,"_monotonic",lambda:next(times))
    monkeypatch.setenv("RISEON_MONITOR_LOOP_ENABLED","0");plugin._on_kanban_dispatch_tick(board="x")
    assert calls==[]
    monkeypatch.setenv("RISEON_MONITOR_LOOP_ENABLED","1");plugin._on_kanban_dispatch_tick(board="x");plugin._on_kanban_dispatch_tick(board="x")
    assert calls==[1]
    monkeypatch.setattr(plugin.monitor_loop,"run_monitor_cycle",lambda *a,**k:(_ for _ in ()).throw(RuntimeError("failure")))
    plugin._on_kanban_dispatch_tick(board="y")


def test_monitor_api_guard_csrf_and_telegram(monkeypatch):
    from fastapi import FastAPI
    from fastapi.testclient import TestClient
    spec=importlib.util.spec_from_file_location("test_monitor_plugin_api",Path(__file__).resolve().parents[1]/"plugin/dashboard/plugin_api.py")
    api=importlib.util.module_from_spec(spec);sys.modules[spec.name]=api;spec.loader.exec_module(api)
    monkeypatch.setattr(api.cp,"get_monitor_signals",lambda ctx:{"findings":[]})
    monkeypatch.setattr(api.cp,"run_monitor_triage",lambda ctx,board=None,dry_run=False:{"board":board,"dry_run":dry_run})
    app=FastAPI();app.include_router(api.router);client=TestClient(app)
    assert client.get("/monitor").status_code==200
    assert client.post("/monitor/run",json={"board":"b","dry_run":True}).json()=={"board":"b","dry_run":True}
    assert client.post("/monitor/run",headers={"Origin":"https://evil.invalid"},json={}).status_code==403
    monkeypatch.setattr(api.cp,"run_monitor_triage",lambda *a,**k:(_ for _ in ()).throw(ValueError("bad")))
    assert client.post("/monitor/run",json={}).status_code==400
    monkeypatch.setattr(api.cp,"run_monitor_triage",lambda *a,**k:(_ for _ in ()).throw(PermissionError("denied")))
    assert client.post("/monitor/run",json={}).status_code==403
    monkeypatch.setattr(api.cp,"run_monitor_triage",lambda *a,**k:(_ for _ in ()).throw(KeyError("missing")))
    assert client.post("/monitor/run",json={}).status_code==404
    from plugin import tools
    monkeypatch.setattr(tools,"is_lead_profile",lambda:True)
    monkeypatch.setattr(tools,"factory_monitor_triage",lambda *a,**k:json.dumps({"active_anomalies":[{"summary":"warning-event"}],"routine_dispatches":[]}))
    assert "warning-event" in tools.handle_factory_slash_command("monitor")


def test_monitor_tick_skips_default_and_unset_board(monkeypatch):
    import plugin

    monkeypatch.setattr(plugin.guards, "_is_worker_context", lambda: False)
    monkeypatch.setattr(plugin.cp, "FactoryContext", lambda **kw: object())
    monkeypatch.setattr(plugin.cp, "resolve_hermes_root", lambda: "/tmp")
    monkeypatch.setattr(plugin.cp, "route_factory_defects", lambda *a, **k: None)
    monkeypatch.setattr(plugin.meso_loop, "process_meso_loop", lambda *a, **k: None)
    calls = []
    monkeypatch.setattr(plugin.monitor_loop, "run_monitor_cycle", lambda *a, **k: calls.append(k.get("board")))
    plugin._last_tick_route.clear()
    plugin._last_monitor_tick.clear()
    times = iter((100, 200, 300, 400))
    monkeypatch.setattr(plugin, "_monotonic", lambda: next(times))
    monkeypatch.setenv("RISEON_MONITOR_LOOP_ENABLED", "1")

    for non_product in (None, "", "default"):
        plugin._on_kanban_dispatch_tick(board=non_product)
    assert calls == []

    plugin._on_kanban_dispatch_tick(board="twomoney")
    assert calls == ["twomoney"]


def test_monitor_cycle_does_not_duplicate_body_as_comment(monkeypatch):
    cp, state = _kanban_cp()
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    signals = {"findings": [{"kind": "warning_event", "summary": "pod restart", "fingerprint": "f_dup"}]}

    monitor_loop.run_monitor_cycle(object(), board="twomoney", signals=signals)
    assert len(state["cards"]) == 1 and len(state["comments"]) == 0

    # Re-running with the exact same findings must not mirror the card body into comments.
    monitor_loop.run_monitor_cycle(object(), board="twomoney", signals=signals)
    assert len(state["cards"]) == 1 and len(state["comments"]) == 0


def test_monitor_cycle_does_not_recreate_archived_card(monkeypatch):
    import hashlib

    digest = hashlib.sha256(b"f_arch").hexdigest()[:20]
    archived = [{
        "id": "t_old",
        "title": "MT — Triagem Monitor -> Plan",
        "status": "archived",
        "body": f"[monitor-fp={digest}]\n- old signal [f_arch]",
    }]
    cp, state = _kanban_cp(archived_tasks=archived)
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    signals = {"findings": [{"kind": "warning_event", "summary": "old signal", "fingerprint": "f_arch"}]}

    res = monitor_loop.run_monitor_cycle(object(), board="twomoney", signals=signals)
    assert res["digest"] == digest
    assert state["cards"] == [] and state["comments"] == []


def test_collect_monitor_signals_filters_tracked_repos_by_board(monkeypatch):
    seen_repos = []

    class FakeCP:
        def load_panel_config(self, ctx):
            return {"tracked_repos": ["o/other", "example-org/sample-app"]}

        def _kanban(self, ctx):
            return object()

        def _infer_board_repo(self, ctx, kb, board=None):
            assert board == "sampleapp"
            return "example-org/sample-app"

    monkeypatch.setattr(monitor_loop, "_cp", lambda: FakeCP())
    res = monitor_loop.collect_monitor_signals(
        object(),
        board="sampleapp",
        vm_query_fn=lambda q: [],
        deploy_status_fn=lambda: [],
        runtime_events_fn=lambda ns: [],
        renovate_jobs_fn=lambda: {"failed": []},
        open_prs_fn=lambda repo: seen_repos.append(repo) or [],
    )
    assert seen_repos == ["example-org/sample-app"]
    assert res["sources"]["github"]["available"] is True


def test_feature_renovate_prs_stay_informational_without_triage_card(monkeypatch):
    _policy(monkeypatch)
    cp, state = _kanban_cp()
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    signals = {
        "findings": [
            {
                "kind": "renovate_cve_pr",
                "summary": "o/r PR #86: Bump WolverineFx [feature]",
                "fingerprint": "f_feat",
                "risk": "feature",
                "computed_risk": "feature",
                "file_count": 1,
                "repo": "o/r",
            }
        ]
    }
    res = monitor_loop.run_monitor_cycle(object(), board="twomoney", signals=signals)
    assert res["active_anomalies"] == []
    assert len(res["informational_prs"]) == 1
    assert state["cards"] == [] and state["comments"] == []


def test_monitor_triage_emits_wake_alert_on_real_anomaly_or_sensitive_pr(monkeypatch):
    _policy(monkeypatch)
    alerts = []

    class WakeKB:
        def snapshot(self, board=None, include_archived=False):
            return {"board": board or "twomoney", "tasks": []}

        def has_comment(self, **kw):
            return False

        def add_comment_once(self, **kw):
            return True

        def emit_queue_wake_alert(self, **kw):
            alerts.append(kw)
            return True

    created_cards = []

    class WakeCP:
        def _kanban(self, ctx):
            return WakeKB()

        def load_panel_config(self, ctx):
            return {"tracked_repos": ["o/r"]}

        def create_card(self, ctx, **kw):
            created_cards.append(kw)
            return {"card": {"id": "t_mt1", "title": kw["title"], "status": "triage", "assignee": "architect-lead"}}

    monkeypatch.setattr(monitor_loop, "_cp", lambda: WakeCP())
    signals = {
        "findings": [
            {
                "kind": "renovate_cve_pr",
                "summary": "o/r PR #90: Bump auth-core [sensitive]",
                "fingerprint": "f_sens",
                "risk": "sensitive",
                "computed_risk": "sensitive",
                "file_count": 2,
                "repo": "o/r",
            },
            {"kind": "crashloop_pods", "summary": "crashloop_pods: pod-a", "fingerprint": "f_crash"},
        ]
    }
    res = monitor_loop.run_monitor_cycle(object(), board="twomoney", signals=signals)
    assert len(res["active_anomalies"]) == 2
    assert res["informational_prs"] == []
    assert len(created_cards) == 1
    assert len(alerts) == 1
    assert alerts[0]["task_id"] == "t_mt1"
    assert alerts[0]["board"] == "twomoney"
    assert alerts[0]["queue_status"] == "triage"
    assert alerts[0]["alert_key"].startswith("monitor-triage:")
