"""Best-effort Monitor -> Plan signal aggregation and anti-spam triage."""
from __future__ import annotations
import hashlib
import json
import os
import urllib.parse
import urllib.request

try:
    from . import factory_platform as fp, guards
    from .policy import engine
except ImportError:
    import factory_platform as fp  # type: ignore
    import guards  # type: ignore
    from policy import engine  # type: ignore

def _cp():
    try:
        from . import control_panel
    except ImportError:
        import control_panel
    return control_panel

PROMQL = {
 "crashloop_pods": 'kube_pod_container_status_waiting_reason{namespace=~"products|product-.*-(staging|prod)",reason=~"CrashLoopBackOff|ImagePullBackOff|ErrImagePull|CreateContainerConfigError"} > 0',
 "oom_killed_containers": 'kube_pod_container_status_last_terminated_reason{namespace=~"products|product-.*-(staging|prod)",reason="OOMKilled"} > 0',
 "unavailable_deployments": 'kube_deployment_status_replicas_unavailable{namespace=~"products|product-.*-(staging|prod)"} > 0',
 "non_running_pods": 'kube_pod_status_phase{namespace=~"products|product-.*-(staging|prod)",phase=~"Failed|Unknown"} > 0',
 "renovate_failed_jobs": 'kube_job_status_failed{namespace="renovate"} > 0',
 "renovate_last_schedule": 'kube_cronjob_status_last_schedule_time{namespace="renovate"}',
}

def _fp(kind, payload):
    raw = json.dumps([kind, payload], sort_keys=True, default=str, separators=(",", ":"))
    return hashlib.sha256(raw.encode()).hexdigest()[:20]

def _sanitize(value):
    if isinstance(value, str): return guards.redact(value)
    if isinstance(value, list): return [_sanitize(v) for v in value]
    if isinstance(value, dict): return {k:_sanitize(v) for k,v in value.items()}
    return value

def _vm_query(expr, ctx=None):
    url = _cp()._resolve_vm_url(ctx)
    if not url: raise fp.SourceNotConfigured("VictoriaMetrics URL not configured (AITOWN_VICTORIAMETRICS_URL)")
    req = urllib.request.Request(url.rstrip("/") + "/api/v1/query?query=" + urllib.parse.quote(expr))
    with urllib.request.urlopen(req, timeout=3) as resp:
        payload = json.loads(resp.read()) or {}
    if payload.get("status") != "success":
        raise fp.PlatformError(f"VictoriaMetrics query failed: {str(payload.get('error') or 'invalid response')[:200]}")
    return (payload.get("data") or {}).get("result") or []

def _failed(error):
    """A source that returned nothing at all: distinguish "never provisioned" from "broken"."""
    status = "not_configured" if isinstance(error, fp.SourceNotConfigured) else "unavailable"
    return {"available": False, "status": status, "error": guards.redact(str(error))}

def collect_monitor_signals(ctx, *, board=None, vm_query_fn=None, deploy_status_fn=None, runtime_events_fn=None,
                            renovate_jobs_fn=None, open_prs_fn=None, pr_files_fn=None) -> dict:
    sources = {}; findings = []
    def add(kind, text, **extra):
        clean = guards.redact(str(text))
        row = {"kind": kind, "summary": clean, **extra}
        row["fingerprint"] = _fp(kind, {k:v for k,v in row.items() if k != "fingerprint"})
        findings.append(row)
    vm = vm_query_fn or (lambda expr: _vm_query(expr, ctx))
    vals = {}
    try:
        for name, query in PROMQL.items():
            rows = vm(query) or []; vals[name] = rows
            for r in rows:
                if name == "renovate_last_schedule": continue
                metric = r.get("metric", {}) if isinstance(r,dict) else {}
                add(name, f"{name}: {metric}", metric=metric, value=(r.get("value") or [None,None])[1])
        # No anomaly series is the healthy case; only an empty store (no scrape data at all) is "no data".
        status = "ok" if any(vals.values()) or vm("count(up)") else "no_data"
        sources["victoriametrics"] = {"available": True, "status": status, "signals": vals}
    except Exception as e: sources["victoriametrics"] = _failed(e)
    try:
        apps = (deploy_status_fn or (lambda: fp.deploy_status(None,"argocd")))()
        bad = []
        for app in apps or []:
            if app.get("sync") not in (None,"Synced") or app.get("health") not in (None,"Healthy"):
                name = str(app.get("name") or "")
                env = "staging" if "staging" in name else "production"
                row={**app,"environment":env}; bad.append(row); add("argocd_drift", f"Argo {name}: {app.get('sync')}/{app.get('health')}", environment=env, application=name)
        sources["argocd"]={"available":True,"status":"ok" if apps else "no_data","applications":apps,"anomalies":bad}
    except Exception as e:sources["argocd"]=_failed(e)
    try:
        namespaces=["products"]
        try:
            pods=fp.kubectl_get("pods", None).get("items", [])
            namespaces.extend(sorted({str(p.get("metadata",{}).get("namespace") or "") for p in pods
                                      if __import__('re').fullmatch(r"product-[a-z0-9-]+-(?:staging|prod)", str(p.get("metadata",{}).get("namespace") or ""))}))
        except Exception: pass
        namespaces=list(dict.fromkeys(namespaces))
        events=[]; failed={}; targets=namespaces+["renovate"]
        for ns in targets:
            try:
                rows=(runtime_events_fn or fp.runtime_events)(ns)
            except (fp.SourceNotConfigured, fp.ObserverUnreachable):
                raise
            except Exception as e:
                failed[ns]=e; continue
            for ev in rows or []:
                if ev.get("type")=="Warning":
                    events.append({**ev,"namespace":ns}); add("warning_event",f"{ns} {ev.get('reason')}: {ev.get('message')}",namespace=ns,reason=ev.get("reason"),object=ev.get("object"))
        if failed and len(failed)==len(targets): raise next(iter(failed.values()))
        sources["events"]={"available":True,"status":"degraded" if failed else "ok","events":events}
        if failed:
            sources["events"]["error"]=guards.redact("; ".join(f"{ns}: {e}" for ns,e in failed.items()))
    except Exception as e:sources["events"]=_failed(e)
    try:
        jobs=(renovate_jobs_fn or fp.renovate_jobs_status)()
        for job in jobs.get("failed",[]): add("renovate_job_failure",f"Renovate job failed: {job.get('name')}",job=job)
        # A CronJob that has not fired yet (weekly schedule) has no Jobs: that is not an outage.
        status="no_data" if jobs.get("jobs_total")==0 else "ok"
        sources["renovate_jobs"]={"available":True,"status":status,"jobs":jobs}
    except Exception as e:sources["renovate_jobs"]=_failed(e)
    prs=[]
    try:
        cp=_cp()
        panel=cp.load_panel_config(ctx); repos=list(panel.get("tracked_repos",[]))
        resolved_board=str(board or "").strip()
        if resolved_board and resolved_board != "default":
            infer=getattr(cp,"_infer_board_repo",None)
            kb_fn=getattr(cp,"_kanban",None)
            if callable(infer) and callable(kb_fn):
                try:
                    board_repo=infer(ctx,kb_fn(ctx),board=resolved_board)
                except Exception:
                    board_repo=None
                if board_repo:
                    repos=[r for r in repos if str(r).lower()==str(board_repo).lower()] or [board_repo]
        pol=engine.Policy.load(__import__('pathlib').Path(__file__).resolve().parent/'policy')
        for repo in repos:
            for pr in (open_prs_fn or fp.list_open_prs)(repo):
                if not pr_files_fn: files=fp.pr_files(repo,int(pr["number"]))
                else: files=pr_files_fn(repo,int(pr["number"]))
                klass=pol.classify(repo,[engine.FileChange(path=f.get("filename", ""), additions=int(f.get("additions",0)), deletions=int(f.get("deletions",0))) for f in files])
                finding={"repo":repo,"pr":pr,"risk":klass.risk,"computed_risk":klass.computed_risk,
                         "reasons":klass.reasons,"changed_lines":klass.changed_lines,"file_count":len(files),
                         "risk_paths":getattr(klass,"risk_paths",[]),"protected_paths":getattr(klass,"protected_paths",[])}
                prs.append(finding); add("renovate_cve_pr",f"{repo} PR #{pr.get('number')}: {pr.get('title')} [{klass.risk}]", repo=repo, pr=pr,
                    risk=klass.risk, computed_risk=klass.computed_risk, reasons=klass.reasons,
                    changed_lines=klass.changed_lines, file_count=len(files),
                    risk_paths=finding["risk_paths"], protected_paths=finding["protected_paths"])
        sources["github"]={"available":True,"status":"ok" if repos else "no_data","pull_requests":prs}
    except Exception as e:sources["github"]=_failed(e)
    return _sanitize({"sources":sources,"findings":findings})

def run_monitor_cycle(ctx, *, board=None, dry_run=False, signals=None) -> dict:
    signals=signals if signals is not None else collect_monitor_signals(ctx, board=board)
    cp=_cp()
    kb=cp._kanban(ctx)
    snap=kb.snapshot(board)
    resolved_board=str(snap.get("board") or board or "default")
    tasks=snap.get("tasks",[])
    try:
        snap_all=kb.snapshot(board, include_archived=True)
    except TypeError:
        snap_all=snap
    all_tasks=snap_all.get("tasks") if isinstance(snap_all,dict) and snap_all.get("tasks") is not None else tasks
    existing="\n".join(str(t.get("body", "")) for t in all_tasks)
    triage_card=next((t for t in tasks if t.get("title")=="MT — Triagem Monitor -> Plan" and t.get("status") not in {"done","archived"}),None)
    routine = []
    active = []
    informational = []
    for f in signals.get("findings", []):
        if f.get("kind") == "renovate_cve_pr":
            marker = f"[monitor-fp={f['fingerprint']}]"
            is_routine_candidate = (
                f.get("risk") == "routine"
                and int(f.get("file_count") or 0) > 0
                and f.get("computed_risk", f.get("risk")) == "routine"
                and not f.get("risk_paths")
                and not f.get("protected_paths")
            )
            dispatched_or_deduped = False
            if is_routine_candidate:
                pol = engine.Policy.load(__import__("pathlib").Path(__file__).resolve().parent / "policy")
                try:
                    decision = pol.evaluate_gates(f["repo"], risk=f["risk"])
                    allowed = (
                        f.get("computed_risk", f.get("risk")) == "routine"
                        and int(f.get("file_count") or 0) > 0
                        and decision.risk == "routine"
                        and not decision.requires_spec
                        and decision.auto_merge_eligible
                        and not f.get("risk_paths")
                        and not f.get("protected_paths")
                    )
                except Exception:
                    allowed = False
                if allowed:
                    if marker not in existing:
                        routine.append({"finding": f, "marker": marker})
                    dispatched_or_deduped = True
            if not dispatched_or_deduped:
                if f.get("risk") in {"sensitive", "infra"} or f.get("computed_risk") in {"sensitive", "infra"}:
                    active.append(f)
                else:
                    informational.append(f)
        else:
            active.append(f)
    digest = hashlib.sha256("\n".join(sorted(f["fingerprint"] for f in active)).encode()).hexdigest()[:20] if active else None
    actions = []
    if routine:
        for item in routine:
            actions.append({"action": "dispatch_routine_fix", "fingerprint": item["finding"]["fingerprint"], "track": "routine-fix"})
    if active and digest:
        actions.append({"action": "update_triage" if triage_card else "consolidated_triage", "fingerprint": digest, "count": len(active), "title": "MT — Triagem Monitor -> Plan"})
    if not dry_run:
        for item in routine:
            f = item["finding"]
            cp.launch_workflow(ctx, template_id="routine-fix", summary=f["summary"], repo=f["repo"], description=f"{f['summary']}\n{item['marker']}", board=resolved_board, auto_dispatch=True)
        if active:
            marker = f"[monitor-fp={digest}]"
            body = marker + "\n" + "\n".join(f"- {x['summary']} [{x['fingerprint']}]" for x in active)
            card_id = None
            alert_needed = False
            if triage_card:
                card_id = str(triage_card["id"])
                if marker not in str(triage_card.get("body") or "") and not kb.has_comment(board=resolved_board, task_id=card_id, contains=marker):
                    added = kb.add_comment_once(board=resolved_board, task_id=card_id, marker=marker, body=body)
                    alert_needed = added is not False
            elif marker not in existing:
                created = cp.create_card(ctx, title="MT — Triagem Monitor -> Plan", body=body, assignee="architect-lead", triage=True, board=resolved_board)
                card_obj = (created or {}).get("card") if isinstance(created, dict) else None
                if isinstance(card_obj, dict) and card_obj.get("id"):
                    card_id = str(card_obj["id"])
                elif isinstance(created, dict) and created.get("id"):
                    card_id = str(created["id"])
                alert_needed = bool(card_id)
            if alert_needed and card_id and hasattr(kb, "emit_queue_wake_alert"):
                first_summary = str((active[0] or {}).get("summary") or "")[:90]
                try:
                    kb.emit_queue_wake_alert(
                        board=resolved_board,
                        task_id=card_id,
                        alert_key=f"monitor-triage:{digest}",
                        queue_status="triage",
                        reason=f"Triagem Monitor -> Plan com {len(active)} anomalia(s): {first_summary}",
                    )
                except Exception:
                    pass
    return {"signals": signals, "active_anomalies": active, "informational_prs": informational, "routine_dispatches": [x["finding"] for x in routine], "digest": digest, "planned_actions": actions, "dry_run": dry_run}
