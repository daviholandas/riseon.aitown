"""Best-effort Monitor -> Plan signal aggregation and anti-spam triage."""
from __future__ import annotations
import hashlib
import json
import os
import time
import urllib.parse
import urllib.request
from pathlib import Path

try:
    from . import factory_platform as fp, gates_and_blockers as gb, guards
    from .policy import engine
except ImportError:
    import factory_platform as fp  # type: ignore
    import gates_and_blockers as gb  # type: ignore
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
 "renovate_failed_jobs": (
     'max by (namespace, job_name, reason) ('
     '(kube_job_status_failed{namespace="renovate"} > 0) '
     'unless on(namespace, job_name) (kube_job_status_succeeded{namespace="renovate"} > 0) '
     'unless on(namespace, job_name) ('
     '(kube_job_status_start_time{namespace="renovate"} '
     '* on(namespace, job_name) group_left(owner_name) '
     'kube_job_owner{namespace="renovate",owner_kind="CronJob"}) '
     '<= on(namespace, owner_name) group_left() '
     'label_replace(kube_cronjob_status_last_successful_time{namespace="renovate"}, '
     '"owner_name", "$1", "cronjob", "(.*)")))'
 ),
 "renovate_last_schedule": 'kube_cronjob_status_last_schedule_time{namespace="renovate"}',
}

_VOLATILE_METRIC_LABELS = frozenset({"__name__", "instance", "endpoint", "service", "prometheus", "job"})


def _clean_metric(name: str, metric: dict) -> dict:
    drop = set(_VOLATILE_METRIC_LABELS)
    if name == "renovate_failed_jobs" and metric.get("job_name"):
        drop.update({"container", "pod"})
    return {k: v for k, v in metric.items() if k not in drop and v not in (None, "")}


def _dedupe_renovate_metric_rows(rows: list) -> list:
    by_job: dict[str, dict] = {}
    passthrough: list = []
    order: list[str] = []
    for r in rows:
        metric = r.get("metric", {}) if isinstance(r, dict) else {}
        job_name = str(metric.get("job_name") or "").strip() if isinstance(metric, dict) else ""
        if not job_name:
            passthrough.append(r)
            continue
        reason = str(metric.get("reason") or "").strip()
        prev = by_job.get(job_name)
        if prev is None:
            by_job[job_name] = r
            order.append(job_name)
        else:
            prev_reason = str((prev.get("metric") or {}).get("reason") or "").strip() if isinstance(prev, dict) else ""
            if reason and not prev_reason:
                by_job[job_name] = r
    return [by_job[j] for j in order] + passthrough


def _resolve_routine_board(ctx, kb, repo: str, resolved_board: str, triage_board: str) -> str | None:
    if resolved_board != triage_board:
        return resolved_board
    cp = _cp()
    list_fn = getattr(kb, "list_boards", None)
    infer = getattr(cp, "_infer_board_repo", None)
    if not callable(list_fn) or not callable(infer):
        return None
    try:
        _, boards = list_fn()
    except Exception:
        return None
    for b in boards or ():
        slug = str((b or {}).get("slug") or "").strip()
        if not slug or slug in {"default", triage_board}:
            continue
        try:
            b_repo = infer(ctx, kb, board=slug)
        except Exception:
            b_repo = None
        if b_repo and str(b_repo).lower() == str(repo).lower():
            return slug
    return None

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
            rows = vm(query) or []
            if name == "renovate_failed_jobs":
                rows = _dedupe_renovate_metric_rows(rows)
            vals[name] = rows
            for r in rows:
                if name == "renovate_last_schedule":
                    continue
                raw_metric = r.get("metric", {}) if isinstance(r, dict) else {}
                metric = _clean_metric(name, raw_metric) if isinstance(raw_metric, dict) else {}
                if name == "renovate_failed_jobs" and metric.get("job_name"):
                    reason = metric.get("reason")
                    summary = f"{name}: {metric['job_name']} ({reason})" if reason else f"{name}: {metric['job_name']}"
                else:
                    summary = f"{name}: {metric}"
                add(name, summary, metric=metric, value=(r.get("value") or [None, None])[1])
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
                if ev.get("type") == "Warning":
                    if ns == "renovate" and ev.get("reason") == "UnexpectedJob":
                        continue
                    events.append({**ev, "namespace": ns})
                    add("warning_event", f"{ns} {ev.get('reason')}: {ev.get('message')}", namespace=ns, reason=ev.get("reason"), object=ev.get("object"))
        if failed and len(failed)==len(targets): raise next(iter(failed.values()))
        sources["events"]={"available":True,"status":"degraded" if failed else "ok","events":events}
        if failed:
            sources["events"]["error"]=guards.redact("; ".join(f"{ns}: {e}" for ns,e in failed.items()))
    except Exception as e:sources["events"]=_failed(e)
    try:
        jobs=(renovate_jobs_fn or fp.renovate_jobs_status)()
        for job in jobs.get("failed",[]): add("renovate_job_failure",f"Renovate job failed: {job.get('name')}",job=job)
        # A CronJob that has not fired yet (weekly schedule) has no Jobs: that is not an outage.
        # Once TTL cleans up finished jobs, last_schedule / last_successful still proves the CronJob is alive.
        has_run_history = any(
            isinstance(cj, dict) and (cj.get("last_schedule") or cj.get("last_successful"))
            for cj in (jobs.get("cronjobs") or [])
        )
        status="ok" if int(jobs.get("jobs_total") or 0) > 0 or has_run_history else "no_data"
        sources["renovate_jobs"]={"available":True,"status":status,"jobs":jobs}
    except Exception as e:sources["renovate_jobs"]=_failed(e)
    prs=[]
    try:
        cp=_cp()
        panel=cp.load_panel_config(ctx); repos=list(panel.get("tracked_repos",[]))
        resolved_board=str(board or "").strip()
        if resolved_board and resolved_board not in {"default", gb.FACTORY_BOARD}:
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

SOAK_STATE_FILE = "aitown-monitor-soak.json"
ARGO_DRIFT_SOAK_SECONDS = 600.0
# Argo health states that are incidents on their own: never held back by the soak window.
ARGO_HARD_FAILURE_HEALTH = frozenset({"Degraded", "Missing", "Suspended"})


def _argo_soak_seconds() -> float:
    raw = os.environ.get("RISEON_MONITOR_ARGO_SOAK_SECONDS", "").strip()
    if not raw:
        return ARGO_DRIFT_SOAK_SECONDS
    try:
        return max(0.0, float(raw))
    except ValueError:
        return ARGO_DRIFT_SOAK_SECONDS


def _soak_state_path(ctx):
    override = os.environ.get("AITOWN_MONITOR_SOAK_STATE", "").strip()
    if override:
        return Path(override)
    root = getattr(ctx, "hermes_root", None)
    return Path(root) / SOAK_STATE_FILE if root else None


def _load_soak_entries(path: Path):
    """First-seen timestamp per drift fingerprint, or None when the state cannot be trusted."""
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {}
    except (OSError, ValueError):
        return None
    entries = data.get("argo_drift") if isinstance(data, dict) else None
    if not isinstance(entries, dict):
        return None
    return {
        str(fp): float(first_seen)
        for fp, first_seen in entries.items()
        if isinstance(first_seen, (int, float)) and not isinstance(first_seen, bool)
    }


def _save_soak_entries(path: Path, entries: dict) -> bool:
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        tmp = path.with_suffix(".tmp")
        tmp.write_text(json.dumps({"argo_drift": entries}, sort_keys=True), encoding="utf-8")
        os.chmod(tmp, 0o600)
        os.replace(tmp, path)
    except OSError:
        return False
    return True


def _debounce_argo_drift(ctx, signals: dict) -> tuple[list, list]:
    """Split findings into (actionable, pending): Argo drift must persist before it escalates.

    Every GitOps publish makes applications flap `Synced -> OutOfSync/Progressing -> Synced` for minutes, so
    escalating the first sample turns each release rollout into a P1 `MT —` card plus repeated `notify+wake`
    alerts for anomalies that heal themselves. A drift fingerprint becomes actionable only once the same
    fingerprint has been observed for `_argo_soak_seconds()`; apps in a hard-failure health state escalate
    immediately. Fails safe: nothing is held back when the Argo source, the application row or the soak state
    is unavailable.
    """
    findings = list(signals.get("findings") or [])
    soak = _argo_soak_seconds()
    argocd = (signals.get("sources") or {}).get("argocd") or {}
    path = _soak_state_path(ctx)
    if soak <= 0 or path is None or not argocd.get("available"):
        return findings, []
    health_by_app = {
        str(app.get("name") or ""): str(app.get("health") or "")
        for app in (argocd.get("applications") or [])
        if isinstance(app, dict)
    }
    first_seen = _load_soak_entries(path)
    if first_seen is None:
        return findings, []
    now = time.time()
    seen: dict[str, float] = {}
    actionable: list = []
    pending: list = []
    for f in findings:
        health = health_by_app.get(str(f.get("application") or ""))
        if f.get("kind") != "argocd_drift" or health is None or health in ARGO_HARD_FAILURE_HEALTH:
            actionable.append(f)
            continue
        fp = str(f.get("fingerprint") or "")
        first = first_seen.get(fp, now)
        seen[fp] = first
        (actionable if now - first >= soak else pending).append(f)
    if not _save_soak_entries(path, seen):
        return findings, []
    return actionable, pending


def run_monitor_cycle(ctx, *, board=None, dry_run=False, signals=None) -> dict:
    signals=signals if signals is not None else collect_monitor_signals(ctx, board=board)
    findings, pending = _debounce_argo_drift(ctx, signals)
    cp=_cp()
    kb=cp._kanban(ctx)
    snap=kb.snapshot(board)
    resolved_board=str(snap.get("board") or board or "default")
    tasks=list(snap.get("tasks") or [])
    try:
        snap_all=kb.snapshot(board, include_archived=True)
    except TypeError:
        snap_all=snap
    all_tasks=list(snap_all.get("tasks")) if isinstance(snap_all,dict) and snap_all.get("tasks") is not None else tasks
    existing_by_board={resolved_board:"\n".join(str(t.get("body", "")) for t in all_tasks)}

    triage_board=gb.FACTORY_BOARD
    if resolved_board == triage_board:
        triage_tasks, triage_all_tasks = tasks, all_tasks
    else:
        try:
            t_snap=kb.snapshot(triage_board)
            triage_tasks=list((t_snap or {}).get("tasks") or [])
            try:
                t_snap_all=kb.snapshot(triage_board, include_archived=True)
            except TypeError:
                t_snap_all=t_snap
            triage_all_tasks=list(t_snap_all.get("tasks")) if isinstance(t_snap_all,dict) and t_snap_all.get("tasks") is not None else triage_tasks
        except (FileNotFoundError, KeyError):
            triage_tasks, triage_all_tasks = [], []
    triage_existing="\n".join(str(t.get("body", "")) for t in triage_all_tasks)
    triage_card=next((t for t in triage_tasks if t.get("title")=="MT — Triagem Monitor -> Plan" and t.get("status") not in {"done","archived"}),None)

    def _board_existing(target_b: str) -> str:
        if target_b not in existing_by_board:
            try:
                b_snap=kb.snapshot(target_b, include_archived=True)
            except TypeError:
                try:
                    b_snap=kb.snapshot(target_b)
                except (FileNotFoundError, KeyError):
                    b_snap={"tasks":[]}
            except (FileNotFoundError, KeyError):
                b_snap={"tasks":[]}
            b_tasks=(b_snap or {}).get("tasks") or []
            existing_by_board[target_b]="\n".join(str(t.get("body", "")) for t in b_tasks)
        return existing_by_board[target_b]

    routine = []
    active = []
    informational = []
    for f in findings:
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
                    target_routine_board = _resolve_routine_board(ctx, kb, f["repo"], resolved_board, triage_board)
                    if target_routine_board is not None:
                        if marker not in _board_existing(target_routine_board):
                            routine.append({"finding": f, "marker": marker, "board": target_routine_board})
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
            actions.append({
                "action": "dispatch_routine_fix",
                "board": item["board"],
                "fingerprint": item["finding"]["fingerprint"],
                "track": "routine-fix",
            })
    marker = f"[monitor-fp={digest}]" if digest else None
    new_active = []
    should_update = False
    should_create = False
    if active and marker:
        if triage_card:
            card_id = str(triage_card["id"])
            card_body = str(triage_card.get("body") or "")
            new_active = [
                x for x in active
                if f"[{x['fingerprint']}]" not in card_body
                and not kb.has_comment(board=triage_board, task_id=card_id, contains=f"[{x['fingerprint']}]")
            ]
            should_update = bool(
                new_active
                and marker not in card_body
                and not kb.has_comment(board=triage_board, task_id=card_id, contains=marker)
            )
            if should_update:
                actions.append({
                    "action": "update_triage",
                    "board": triage_board,
                    "fingerprint": digest,
                    "count": len(new_active),
                    "title": "MT — Triagem Monitor -> Plan",
                })
        else:
            should_create = bool(
                marker not in triage_existing
                and any(f"[{x['fingerprint']}]" not in triage_existing for x in active)
            )
            if should_create:
                actions.append({
                    "action": "consolidated_triage",
                    "board": triage_board,
                    "fingerprint": digest,
                    "count": len(active),
                    "title": "MT — Triagem Monitor -> Plan",
                })
    if not dry_run:
        for item in routine:
            f = item["finding"]
            cp.launch_workflow(ctx, template_id="routine-fix", summary=f["summary"], repo=f["repo"], description=f"{f['summary']}\n{item['marker']}", board=item["board"], auto_dispatch=True)
        if should_update and triage_card and marker:
            card_id = str(triage_card["id"])
            body = marker + "\n" + "\n".join(f"- {x['summary']} [{x['fingerprint']}]" for x in new_active)
            added = kb.add_comment_once(board=triage_board, task_id=card_id, marker=marker, body=body)
            if added is not False and hasattr(kb, "emit_queue_wake_alert"):
                first_summary = str((new_active[0] or {}).get("summary") or "")[:90]
                try:
                    kb.emit_queue_wake_alert(
                        board=triage_board,
                        task_id=card_id,
                        alert_key=f"monitor-triage:{digest}",
                        queue_status="triage",
                        reason=f"Triagem Monitor -> Plan com {len(new_active)} anomalia(s): {first_summary}",
                    )
                except Exception:
                    pass
        elif should_create and marker:
            if hasattr(kb, "list_boards") and hasattr(kb, "create_board"):
                gb._ensure_factory_board(kb)
            body = marker + "\n" + "\n".join(f"- {x['summary']} [{x['fingerprint']}]" for x in active)
            created = cp.create_card(ctx, title="MT — Triagem Monitor -> Plan", body=body, assignee="architect-lead", triage=True, board=triage_board)
            card_obj = (created or {}).get("card") if isinstance(created, dict) else None
            card_id = None
            if isinstance(card_obj, dict) and card_obj.get("id"):
                card_id = str(card_obj["id"])
            elif isinstance(created, dict) and created.get("id"):
                card_id = str(created["id"])
            if card_id and hasattr(kb, "emit_queue_wake_alert"):
                first_summary = str((active[0] or {}).get("summary") or "")[:90]
                try:
                    kb.emit_queue_wake_alert(
                        board=triage_board,
                        task_id=card_id,
                        alert_key=f"monitor-triage:{digest}",
                        queue_status="triage",
                        reason=f"Triagem Monitor -> Plan com {len(active)} anomalia(s): {first_summary}",
                    )
                except Exception:
                    pass
    return {"signals": signals, "active_anomalies": active, "pending_anomalies": pending, "informational_prs": informational, "routine_dispatches": [x["finding"] for x in routine], "digest": digest, "triage_board": triage_board, "planned_actions": actions, "dry_run": dry_run}
