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


def _kanban_cp(tasks=None, archived_tasks=None, *, default_board="produtos", board_tasks=None, board_archived=None, board_repos=None, create_board_supported=False):
    boards = {default_board}
    tasks_by_board = {default_board: list(tasks or [])}
    archived_by_board = {default_board: list(archived_tasks or [])}
    for b, rows in (board_tasks or {}).items():
        boards.add(b)
        tasks_by_board[b] = list(rows)
    for b, rows in (board_archived or {}).items():
        boards.add(b)
        archived_by_board[b] = list(rows)
    state = {
        "tasks_by_board": tasks_by_board,
        "archived_by_board": archived_by_board,
        "boards": boards,
        "created_boards": [],
        "launches": [],
        "cards": [],
        "comments": [],
        "alerts": [],
        "seq": 0,
    }
    def _next_id():
        state["seq"] += 1
        return str(state["seq"])
    class KB:
        def list_boards(self):
            return default_board, [{"slug": b} for b in sorted(state["boards"])]
        def create_board(self, slug, name=None, description=None, switch=False):
            state["boards"].add(slug)
            state["tasks_by_board"].setdefault(slug, [])
            state["archived_by_board"].setdefault(slug, [])
            state["created_boards"].append({"slug": slug, "name": name, "switch": switch})
            return {"slug": slug}
        def snapshot(self, board=None, include_archived=False):
            target = board or default_board
            if create_board_supported and target not in state["boards"]:
                raise FileNotFoundError(target)
            combined = list(state["tasks_by_board"].get(target, [])) + (
                list(state["archived_by_board"].get(target, [])) if include_archived else []
            )
            return {"board": target, "tasks": combined}
        def has_comment(self, **kw):
            return any(
                x["board"] == kw.get("board")
                and x["task_id"] == kw.get("task_id")
                and kw["contains"] in x["body"]
                for x in state["comments"]
            )
        def add_comment_once(self, **kw):
            if not self.has_comment(board=kw["board"], task_id=kw["task_id"], contains=kw["marker"]):
                state["comments"].append(kw)
                return True
            return False
        def emit_queue_wake_alert(self, **kw):
            state["alerts"].append(kw)
            return True
    kb_obj = KB()
    if not create_board_supported:
        del KB.list_boards
        del KB.create_board
    class CP:
        def _kanban(self, ctx): return kb_obj
        def load_panel_config(self, ctx): return {"tracked_repos": ["o/r"]}
        def _infer_board_repo(self, ctx, kb, board=None):
            return (board_repos or {}).get(board)
        def launch_workflow(self, ctx, **kw):
            target = kw["board"]
            state["launches"].append(kw)
            state["tasks_by_board"].setdefault(target, []).append(
                {"id": _next_id(), "title": kw["summary"], "status": "ready", "body": kw["description"]}
            )
        def create_card(self, ctx, **kw):
            target = kw["board"]
            cid = _next_id()
            state["cards"].append(kw)
            card = {"id": cid, "title": kw["title"], "status": "triage", "body": kw["body"], "assignee": kw.get("assignee")}
            state["tasks_by_board"].setdefault(target, []).append(card)
            return {"card": card}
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
    assert first["triage_board"]=="factory"
    assert state["cards"][0]["board"]=="factory" and state["cards"][0]["assignee"]=="architect-lead"
    signals["findings"].append({"kind":"warning_event","summary":"new event","fingerprint":"f3"})
    monitor_loop.run_monitor_cycle(object(),signals=signals)
    assert len(state["cards"])==1 and len(state["comments"])==1 and state["comments"][0]["board"]=="factory"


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
    cp, state = _kanban_cp(board_archived={"factory": archived})
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    signals = {"findings": [{"kind": "warning_event", "summary": "old signal", "fingerprint": "f_arch"}]}

    res = monitor_loop.run_monitor_cycle(object(), board="twomoney", signals=signals)
    assert res["digest"] == digest
    assert res["triage_board"] == "factory"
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
    assert res["triage_board"] == "factory"
    assert len(created_cards) == 1
    assert created_cards[0]["board"] == "factory"
    assert len(alerts) == 1
    assert alerts[0]["task_id"] == "t_mt1"
    assert alerts[0]["board"] == "factory"
    assert alerts[0]["queue_status"] == "triage"
    assert alerts[0]["alert_key"].startswith("monitor-triage:")


def test_monitor_cycle_creates_factory_board_and_dedups_across_product_boards(monkeypatch):
    cp, state = _kanban_cp(default_board="sampleapp", board_tasks={"otherapp": []}, create_board_supported=True)
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    shared = {"kind": "renovate_job_failure", "summary": "Renovate job failed: renovate-1", "fingerprint": "f_ren1"}

    first = monitor_loop.run_monitor_cycle(object(), board="sampleapp", signals={"findings": [shared]})
    assert first["triage_board"] == "factory"
    assert [b["slug"] for b in state["created_boards"]] == ["factory"]
    assert state["created_boards"][0]["switch"] is False
    assert state["tasks_by_board"]["sampleapp"] == []
    assert len(state["tasks_by_board"]["factory"]) == 1
    assert len(state["alerts"]) == 1 and state["alerts"][0]["board"] == "factory"

    # Second project board sees the same shared anomaly -> zero duplicate cards or comments.
    second = monitor_loop.run_monitor_cycle(object(), board="otherapp", signals={"findings": [shared]})
    assert second["planned_actions"] == []
    assert len(state["cards"]) == 1 and state["comments"] == [] and len(state["alerts"]) == 1

    # Superset on another board appends only the new finding once.
    extra = {"kind": "warning_event", "summary": "products BackOff", "fingerprint": "f_warn2"}
    third = monitor_loop.run_monitor_cycle(object(), board="otherapp", signals={"findings": [shared, extra]})
    assert third["planned_actions"][0]["action"] == "update_triage"
    assert third["planned_actions"][0]["board"] == "factory"
    assert third["planned_actions"][0]["count"] == 1
    assert len(state["comments"]) == 1
    assert "[f_warn2]" in state["comments"][0]["body"]
    assert "[f_ren1]" not in state["comments"][0]["body"]

    # Re-running with only the subset from sampleapp produces zero duplicates.
    fourth = monitor_loop.run_monitor_cycle(object(), board="sampleapp", signals={"findings": [shared]})
    assert fourth["planned_actions"] == []
    assert len(state["comments"]) == 1


def test_monitor_cycle_on_factory_board_never_dispatches_routine_fix_to_factory(monkeypatch):
    _policy(monkeypatch)
    cp, state = _kanban_cp(default_board="factory", create_board_supported=True)
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    signals = {
        "findings": [{
            "kind": "renovate_cve_pr",
            "summary": "o/r PR #12: routine docs bump",
            "fingerprint": "f_r12",
            "risk": "routine",
            "computed_risk": "routine",
            "file_count": 1,
            "repo": "o/r",
        }]
    }
    res = monitor_loop.run_monitor_cycle(object(), board="factory", signals=signals)
    assert res["routine_dispatches"] == []
    assert len(res["informational_prs"]) == 1
    assert state["launches"] == []
    assert state["tasks_by_board"]["factory"] == []


def test_collect_monitor_signals_factory_board_renovate_ok_and_metric_dedup(monkeypatch):
    seen_repos = []
    class FakeCP:
        def load_panel_config(self, ctx):
            return {"tracked_repos": ["org/a", "org/b"]}
        def _kanban(self, ctx):
            raise AssertionError("factory board must monitor all tracked repos without inferring a single board repo")
    def vm_query(expr):
        if "kube_job_status_failed" in expr:
            return [
                {"metric": {"namespace": "renovate", "job_name": "renovate-29963700", "instance": "10.0.0.1:8080", "pod": "ksm-1", "service": "ksm", "endpoint": "http", "container": "ksm", "job": "ksm", "prometheus": "monitoring/vm"}, "value": [1, "6"]},
                {"metric": {"namespace": "renovate", "job_name": "renovate-29963700", "reason": "BackoffLimitExceeded", "instance": "10.0.0.1:8080", "pod": "ksm-1", "service": "ksm", "endpoint": "http", "container": "ksm", "job": "ksm", "prometheus": "monitoring/vm"}, "value": [1, "1"]},
            ]
        return []
    monkeypatch.setattr(monitor_loop, "_cp", lambda: FakeCP())
    res = monitor_loop.collect_monitor_signals(
        object(),
        board="factory",
        vm_query_fn=vm_query,
        deploy_status_fn=lambda: [],
        runtime_events_fn=lambda ns: [],
        renovate_jobs_fn=lambda: {
            "cronjobs": [{"name": "renovate", "schedule": "0 3 * * 1", "active": 0, "last_schedule": "2026-12-21T03:00:00Z", "last_successful": "2026-12-21T03:52:59Z"}],
            "jobs_total": 0,
            "active": 0,
            "succeeded": 0,
            "failed": [],
        },
        open_prs_fn=lambda repo: seen_repos.append(repo) or [],
    )
    assert seen_repos == ["org/a", "org/b"]
    assert res["sources"]["renovate_jobs"]["status"] == "ok"
    ren_findings = [f for f in res["findings"] if f["kind"] == "renovate_failed_jobs"]
    assert len(ren_findings) == 1
    assert ren_findings[0]["summary"] == "renovate_failed_jobs: renovate-29963700 (BackoffLimitExceeded)"
    assert ren_findings[0]["metric"] == {"namespace": "renovate", "job_name": "renovate-29963700", "reason": "BackoffLimitExceeded"}


def test_renovate_jobs_status_ignores_retried_and_superseded_failures(monkeypatch):
    from plugin import factory_platform as fp

    cronjobs = {"items": [{"metadata": {"name": "renovate"}, "spec": {"schedule": "0 3 * * 1"}, "status": {"lastScheduleTime": "2026-12-22T03:00:00Z", "lastSuccessfulTime": "2026-12-22T03:10:00Z"}}]}
    jobs = {"items": [
        # Old failure superseded by CronJob lastSuccessfulTime.
        {"metadata": {"name": "renovate-old", "creationTimestamp": "2026-12-21T03:00:00Z"}, "status": {"startTime": "2026-12-21T03:00:00Z", "failed": 6, "succeeded": 0, "active": 0, "conditions": [{"type": "Failed", "status": "True", "reason": "BackoffLimitExceeded"}]}},
        # Retried once, eventually succeeded.
        {"metadata": {"name": "renovate-retried", "creationTimestamp": "2026-12-22T03:00:00Z"}, "status": {"startTime": "2026-12-22T03:00:00Z", "completionTime": "2026-12-22T03:10:00Z", "failed": 1, "succeeded": 1, "active": 0}},
        # Newer unrecovered failure after lastSuccessfulTime.
        {"metadata": {"name": "renovate-new-fail", "creationTimestamp": "2026-12-23T03:00:00Z"}, "status": {"startTime": "2026-12-23T03:00:00Z", "failed": 2, "succeeded": 0, "active": 0, "conditions": [{"type": "Failed", "status": "True", "reason": "BackoffLimitExceeded"}]}},
    ]}
    monkeypatch.setattr(fp, "kubectl_get", lambda kind, ns, kubeconfig=None: cronjobs if kind == "cronjobs" else jobs)
    status = fp.renovate_jobs_status()
    assert status["cronjobs"][0]["last_successful"] == "2026-12-22T03:10:00Z"
    assert status["failed"] == [{"name": "renovate-new-fail", "failed": 2, "reason": "BackoffLimitExceeded"}]


def test_forgejo_list_open_prs_matches_renovate_bot_author():
    from plugin.forge.forgejo import ForgejoClient

    client = ForgejoClient(base_url="https://forge.example.test", token="tok")
    client._get = lambda path, token=None: [
        {"number": 10, "title": "Update deps", "body": "", "user": {"login": "renovate-bot"}, "head": {"ref": "deps/custom"}, "html_url": "https://forge.example.test/o/r/pulls/10"},
        {"number": 11, "title": "Feature", "body": "", "user": {"login": "alice"}, "head": {"ref": "feat/x"}, "html_url": "https://forge.example.test/o/r/pulls/11"},
    ]
    prs = client.list_open_prs("o/r")
    assert [p["number"] for p in prs] == [10]


def _argo_signals(findings, applications):
    return {
        "sources": {"argocd": {"available": True, "status": "ok", "applications": applications, "anomalies": findings}},
        "findings": findings,
    }


def _argo_drift(application="forgejo", fingerprint="f_argo", summary="Argo forgejo: OutOfSync/Progressing"):
    return {"kind": "argocd_drift", "summary": summary, "fingerprint": fingerprint,
            "application": application, "environment": "production"}


def test_argo_drift_must_persist_before_it_escalates(monkeypatch, tmp_path):
    cp, state = _kanban_cp()
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    monkeypatch.setenv("RISEON_MONITOR_ARGO_SOAK_SECONDS", "600")
    clock = [1000.0]
    monkeypatch.setattr(monitor_loop, "time", SimpleNamespace(time=lambda: clock[0]))
    ctx = SimpleNamespace(hermes_root=tmp_path)
    signals = _argo_signals([_argo_drift()], [{"name": "forgejo", "sync": "OutOfSync", "health": "Progressing"}])

    first = monitor_loop.run_monitor_cycle(ctx, board="twomoney", signals=signals)
    assert first["active_anomalies"] == []
    assert [f["fingerprint"] for f in first["pending_anomalies"]] == ["f_argo"]
    assert state["cards"] == [] and state["alerts"] == []

    clock[0] = 1500.0
    second = monitor_loop.run_monitor_cycle(ctx, board="twomoney", signals=signals)
    assert second["active_anomalies"] == [] and len(second["pending_anomalies"]) == 1
    assert state["cards"] == [] and state["alerts"] == []

    clock[0] = 1600.0
    third = monitor_loop.run_monitor_cycle(ctx, board="twomoney", signals=signals)
    assert len(third["active_anomalies"]) == 1 and third["pending_anomalies"] == []
    assert len(state["cards"]) == 1 and len(state["alerts"]) == 1


def test_argo_drift_soak_restarts_after_a_healthy_sample(monkeypatch, tmp_path):
    cp, state = _kanban_cp()
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    monkeypatch.setenv("RISEON_MONITOR_ARGO_SOAK_SECONDS", "600")
    clock = [1000.0]
    monkeypatch.setattr(monitor_loop, "time", SimpleNamespace(time=lambda: clock[0]))
    ctx = SimpleNamespace(hermes_root=tmp_path)
    drift = _argo_drift()
    signals = _argo_signals([drift], [{"name": "forgejo", "sync": "OutOfSync", "health": "Progressing"}])
    healthy = _argo_signals([], [{"name": "forgejo", "sync": "Synced", "health": "Healthy"}])

    monitor_loop.run_monitor_cycle(ctx, board="twomoney", signals=signals)
    clock[0] = 1400.0
    monitor_loop.run_monitor_cycle(ctx, board="twomoney", signals=healthy)
    clock[0] = 1600.0
    res = monitor_loop.run_monitor_cycle(ctx, board="twomoney", signals=signals)

    assert res["active_anomalies"] == [] and len(res["pending_anomalies"]) == 1
    assert state["cards"] == [] and state["alerts"] == []


def test_argo_drift_degraded_health_escalates_without_soak(monkeypatch, tmp_path):
    cp, state = _kanban_cp()
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    monkeypatch.setenv("RISEON_MONITOR_ARGO_SOAK_SECONDS", "600")
    monkeypatch.setattr(monitor_loop, "time", SimpleNamespace(time=lambda: 1000.0))
    ctx = SimpleNamespace(hermes_root=tmp_path)
    drift = _argo_drift(application="platform-gateway-policy", fingerprint="f_deg",
                        summary="Argo platform-gateway-policy: Synced/Degraded")
    signals = _argo_signals([drift], [{"name": "platform-gateway-policy", "sync": "Synced", "health": "Degraded"}])

    res = monitor_loop.run_monitor_cycle(ctx, board="twomoney", signals=signals)
    assert len(res["active_anomalies"]) == 1 and res["pending_anomalies"] == []
    assert len(state["cards"]) == 1 and len(state["alerts"]) == 1


def test_argo_drift_escalates_when_soak_state_is_unavailable(monkeypatch):
    cp, state = _kanban_cp()
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    monkeypatch.setenv("RISEON_MONITOR_ARGO_SOAK_SECONDS", "600")
    signals = _argo_signals([_argo_drift()], [{"name": "forgejo", "sync": "OutOfSync", "health": "Progressing"}])

    res = monitor_loop.run_monitor_cycle(object(), board="twomoney", signals=signals)
    assert len(res["active_anomalies"]) == 1 and res["pending_anomalies"] == []
    assert len(state["cards"]) == 1 and len(state["alerts"]) == 1


def test_argo_drift_escalates_when_the_application_row_is_missing(monkeypatch, tmp_path):
    cp, state = _kanban_cp()
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    monkeypatch.setenv("RISEON_MONITOR_ARGO_SOAK_SECONDS", "600")
    ctx = SimpleNamespace(hermes_root=tmp_path)
    signals = _argo_signals([_argo_drift()], [{"name": "aitown-spoke-root", "sync": "Synced", "health": "Healthy"}])

    res = monitor_loop.run_monitor_cycle(ctx, board="twomoney", signals=signals)
    assert len(res["active_anomalies"]) == 1 and res["pending_anomalies"] == []
    assert len(state["cards"]) == 1 and len(state["alerts"]) == 1


def test_argo_drift_escalates_when_the_argo_source_is_unavailable(monkeypatch, tmp_path):
    cp, state = _kanban_cp()
    monkeypatch.setattr(monitor_loop, "_cp", lambda: cp)
    monkeypatch.setenv("RISEON_MONITOR_ARGO_SOAK_SECONDS", "600")
    ctx = SimpleNamespace(hermes_root=tmp_path)
    signals = {"sources": {"argocd": {"available": False, "status": "unavailable"}}, "findings": [_argo_drift()]}

    res = monitor_loop.run_monitor_cycle(ctx, board="twomoney", signals=signals)
    assert len(res["active_anomalies"]) == 1 and res["pending_anomalies"] == []
    assert len(state["cards"]) == 1 and len(state["alerts"]) == 1


def test_collect_monitor_signals_ignores_renovate_unexpected_job_warning(monkeypatch):
    monkeypatch.setattr(monitor_loop.fp, "kubectl_get", lambda *a, **k: {"items": []})
    monkeypatch.setattr(monitor_loop, "_cp", lambda: SimpleNamespace(load_panel_config=lambda ctx: {"tracked_repos": []}))

    def fake_events(ns):
        if ns == "renovate":
            return [
                {"type": "Warning", "reason": "UnexpectedJob", "message": "Saw a job that the controller did not create or forgot: renovate-verify", "object": "CronJob/renovate"},
                {"type": "Warning", "reason": "FailedCreate", "message": "quota exceeded", "object": "Job/renovate-1"},
            ]
        if ns == "products":
            return [
                {"type": "Warning", "reason": "UnexpectedJob", "message": "unexpected in products", "object": "CronJob/app"},
            ]
        return []

    res = monitor_loop.collect_monitor_signals(
        object(),
        vm_query_fn=lambda q: [],
        deploy_status_fn=lambda: [],
        runtime_events_fn=fake_events,
        renovate_jobs_fn=lambda: {"failed": [], "cronjobs": []},
        open_prs_fn=lambda repo: [],
    )
    summaries = [f["summary"] for f in res["findings"] if f["kind"] == "warning_event"]
    assert summaries == [
        "products UnexpectedJob: unexpected in products",
        "renovate FailedCreate: quota exceeded",
    ]
