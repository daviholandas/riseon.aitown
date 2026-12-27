"""Tool handlers. Every handler returns a JSON string and never raises."""
from __future__ import annotations

from contextlib import nullcontext
import json
import os
import shlex
from pathlib import Path
from typing import Any

from . import control_panel as cp
from . import factory_platform as fp
from . import monitor_loop
from . import pipeline_templates as pt
from .guards import redact
from .policy import engine

_POLICY_CACHE: tuple[int, engine.Policy] | None = None


def policy() -> engine.Policy:
    global _POLICY_CACHE
    policy_dir = Path(__file__).resolve().parent / "policy"
    mtime = (policy_dir / engine.POLICY_FILE).stat().st_mtime_ns
    if _POLICY_CACHE is not None and _POLICY_CACHE[0] == mtime:
        return _POLICY_CACHE[1]
    loaded = engine.Policy.load(policy_dir)
    _POLICY_CACHE = (mtime, loaded)
    return loaded


def _ok(data) -> str:
    return redact(json.dumps(data, ensure_ascii=False, default=str))


def _err(message: str) -> str:
    return json.dumps({"error": redact(str(message))}, ensure_ascii=False)


def _tool_platform_env(hermes_root: str | Path | None = None):
    if hermes_root is not None:
        return cp._with_platform_env(_panel_ctx(hermes_root))
    ctx = _panel_ctx(None)
    return cp._with_platform_env(ctx) if ctx.hermes_root.is_dir() else nullcontext()


def governance_classify(args: dict, **kwargs) -> str:
    try:
        with _tool_platform_env(kwargs.get("hermes_root")):
            repo = str(args.get("repo", ""))
            pr = args.get("pr")
            requested = args.get("requested_risk")
            if args.get("paths"):
                files = [engine.FileChange(path=str(p)) for p in args["paths"]][:300]
                source = "paths informados (sem contagem de linhas)"
            elif pr and fp.github_available():
                files = [engine.FileChange(path=f["filename"], additions=int(f.get("additions", 0)),
                                           deletions=int(f.get("deletions", 0)), previous_path=f.get("previous_filename"))
                         for f in fp.pr_files(repo, int(pr))]
                source = "GitHub (arquivos do PR)"
            else:
                return _err("informe `paths` ou `pr` (com RISEON_GITHUB_READ_TOKEN configurado)")
            pol = policy()
            klass = pol.classify(repo, files, requested)
            gates = {g: pol.requirement(repo, klass.risk, g) for g in ("spec", "merge", "deploy")}
            security = pol.security_review(repo, int(pr), klass) if pr else (klass.risk in ("sensitive", "infra"), "sem PR")
            gate_decision = pol.evaluate_gates(repo, klass).as_dict()
            return _ok({**klass.as_dict(), "gates": gates, "release": pol.requirement(repo, klass.risk, "release"),
                        "gate_decision": gate_decision,
                        "verification_scope": engine.verification_scope(files),
                        "security_review": {"required": security[0], "why": security[1]},
                        "policy_digest": pol.digest, "source": source,
                        "note": "Classificação consultiva. O ruleset, CI obrigatório e merge manual do operador são a autoridade."})
    except Exception as exc:
        return _err(exc)


def factory_ci_status(args: dict, **kwargs) -> str:
    try:
        with _tool_platform_env(kwargs.get("hermes_root")):
            include_logs = bool((args or {}).get("include_logs"))
            return _ok(fp.ci_status(str(args.get("repo", "")), str(args.get("ref", "")), include_logs=include_logs))
    except Exception as exc:
        return _err(exc)


def factory_pipeline_template(args: dict, **kwargs) -> str:
    try:
        ecosystem = str((args or {}).get("ecosystem") or "").strip()
        if not ecosystem:
            return _ok(pt.list_templates_payload())
        return _ok(pt.get_template_bundle(ecosystem, include_delivery=bool((args or {}).get("include_delivery"))))
    except Exception as exc:
        return _err(exc)


def factory_deploy_status(args: dict, **kwargs) -> str:
    try:
        with _tool_platform_env(kwargs.get("hermes_root")):
            return _ok({"applications": fp.deploy_status(args.get("application"), str(args.get("namespace") or "argocd"))})
    except Exception as exc:
        return _err(exc)


def factory_runtime_events(args: dict, **kwargs) -> str:
    try:
        with _tool_platform_env(kwargs.get("hermes_root")):
            return _ok({"events": fp.runtime_events(str(args.get("namespace", "")), int(args.get("limit", 30)))})
    except Exception as exc:
        return _err(exc)


def _panel_ctx(hermes_root: str | Path | None = None) -> cp.FactoryContext:
    return cp.FactoryContext(hermes_root=hermes_root) if hermes_root is not None else cp.FactoryContext()


def is_lead_profile() -> bool:
    hh = os.environ.get("HERMES_HOME", "").strip()
    return Path(hh).name not in {"engineer", "reviewer"} if hh else True


def factory_status(args: dict, **kwargs) -> str:
    try:
        ctx = _panel_ctx(kwargs.get("hermes_root"))
        board = str(args.get("board") or "").strip() or None
        ov = cp.get_overview(ctx)
        wf = cp.get_workflows(ctx, board=board)
        apps: list[dict] = []
        with cp._with_platform_env(ctx):
            if fp.observer_available():
                try:
                    apps = fp.deploy_status(None, "argocd")
                except Exception:
                    apps = []
        metrics = ov.get("metrics") or {}
        try:
            queue = cp.get_queue(ctx, board=board)
        except Exception:
            queue = {}
        return _ok({
            "overview": ov,
            "board": wf.get("selected_board"),
            "boards": [b.get("slug") for b in (wf.get("boards") or [])],
            "counts": wf.get("counts"),
            "active_workers": wf.get("active_workers"),
            "parked_queue": queue.get("parked_queue") or [],
            "other_boards_summary": queue.get("other_boards_summary") or [],
            "templates": [t.get("id") for t in (wf.get("templates") or [])],
            "tracks": wf.get("tracks"),
            "devsecops": wf.get("devsecops"),
            "dora_sec": metrics.get("dora_sec"),
            "argocd_applications": apps,
            "environments": {env: [a for a in apps if cp.delivery_environment(str(a.get("name") or "")) == env] for env in cp.DELIVERY_ENVIRONMENTS},
        })
    except Exception as exc:
        return _err(exc)


def factory_monitor_triage(args: dict, **kwargs) -> str:
    try:
        ctx = _panel_ctx(kwargs.get("hermes_root"))
        return _ok(monitor_loop.run_monitor_cycle(ctx, board=args.get("board"), dry_run=bool(args.get("dry_run", False))))
    except Exception as exc:
        return _err(exc)


def factory_dispatch_control(args: dict, **kwargs) -> str:
    try:
        if not is_lead_profile():
            return _err("operação restrita ao architect-lead")
        ctx = _panel_ctx(kwargs.get("hermes_root"))
        action = str(args.get("action") or "status").strip().lower()
        board = str(args.get("board") or "").strip() or None
        name = str(args.get("name") or "").strip() or None
        if action == "status":
            return _ok(cp.get_workflows(ctx, board=board))
        if action in {"dispatch", "dry_run"}:
            return _ok(cp.nudge_dispatcher(ctx, board=board, dry_run=(action == "dry_run")))
        if action == "pause":
            return _ok(cp.set_dispatcher_paused(ctx, paused=True))
        if action == "resume":
            return _ok(cp.set_dispatcher_paused(ctx, paused=False))
        if action == "switch_board":
            if not board:
                return _err("informe `board` para switch_board")
            return _ok(cp.switch_board(ctx, board))
        if action == "create_board":
            if not board:
                return _err("informe `board` (slug) para create_board")
            return _ok(cp.create_board(ctx, slug=board, name=name, switch=True))
        return _err(f"ação inválida: {action!r}")
    except Exception as exc:
        return _err(exc)


def factory_github_integration(args: dict, **kwargs) -> str:
    try:
        if not is_lead_profile():
            return _err("operação restrita ao architect-lead")
        if set(args) - {"refresh"} or ("refresh" in args and not isinstance(args["refresh"], bool)):
            return _err("Supply only the optional boolean refresh; never supply credentials or a URL.")
        return _ok(cp.get_github_integration(_panel_ctx(kwargs.get("hermes_root")), refresh=args.get("refresh", False)))
    except Exception:
        return _err("GitHub integration is unavailable.")


def factory_verify_import(args: dict, **kwargs) -> str:
    try:
        if not is_lead_profile():
            return _err("operação restrita ao architect-lead")
        if set(args) - {"source_url", "repo"}:
            return _err("Supply only source_url and repo; never supply credentials or a token.")
        return _ok(cp.verify_import_equivalence(str(args.get("source_url") or ""), str(args.get("repo") or "")))
    except Exception as exc:
        return _err(exc)


def factory_migrate_repository(args: dict, **kwargs) -> str:
    try:
        if not is_lead_profile():
            return _err("operação restrita ao architect-lead")
        mode = args.get("mode", "history")
        if not isinstance(mode, str) or mode not in ("history", "snapshot"):
            return _err("mode must be 'history' or 'snapshot'.")
        snapshot_ref = args.get("snapshot_ref", "")
        if not isinstance(snapshot_ref, str):
            return _err("snapshot_ref must be a string.")
        return _ok(cp.migrate_repository(
            _panel_ctx(kwargs.get("hermes_root")), source_url=str(args.get("source_url") or ""),
            source_auth=str(args.get("source_auth") or "none"), clean=args.get("clean", False),
            mode=mode, snapshot_ref=snapshot_ref,
        ))
    except Exception as exc:
        return _err(exc)


def factory_launch_workflow(args: dict, **kwargs) -> str:
    try:
        if not is_lead_profile():
            return _err("operação restrita ao architect-lead")
        ctx = _panel_ctx(kwargs.get("hermes_root"))
        tpl_id = str(args.get("template_id") or "").strip()
        summary = str(args.get("summary") or "").strip()
        repo = str(args.get("repo") or "").strip()
        description = str(args.get("description") or "").strip()
        board = str(args.get("board") or "").strip() or None
        auto_dispatch = bool(args.get("auto_dispatch", True))
        if tpl_id == "card":
            if not summary:
                return _err("`summary` obrigatório")
            assignee = str(args.get("assignee") or "engineer").strip()
            body = (f"Repo: {repo}\n\n" if repo else "") + description
            return _ok(cp.create_card(ctx, title=summary, body=body.strip() or None, assignee=assignee, board=board))
        return _ok(cp.launch_workflow(
            ctx,
            template_id=tpl_id,
            summary=summary,
            repo=repo,
            description=description,
            board=board,
            auto_dispatch=auto_dispatch,
        ))
    except Exception as exc:
        return _err(exc)


_STAGE_LABELS = (
    ("plan", "Plan"), ("code", "Code"), ("build", "Build"), ("test", "Test"),
    ("release", "Release"), ("deploy", "Deploy"), ("operate", "Operate"), ("monitor", "Monitor"),
)
_DECISION_KIND_LABELS = {
    "merge_approval": "merge",
    "spec_approval": "spec/plano",
    "monitor_triage": "triagem monitor",
    "loop_escalation": "loop no limite",
    "factory_defect": "defeito factory",
    "blocked": "bloqueio",
}


def _num(value: Any, suffix: str = "") -> str:
    return "n/d" if value is None else f"{value}{suffix}"


def _format_devsecops_line(loops: dict[str, Any]) -> list[str]:
    by_stage = loops.get("by_stage") or {}
    return [
        "• **DevSecOps:** " + " → ".join(f"{label} `{by_stage.get(key, 0)}`" for key, label in _STAGE_LABELS[:6]),
        f"• **Meso-Loop:** CI pendente `{loops.get('ci_pending', 0)}` · CI-fix `{loops.get('ci_fix_cards', 0)}` cartão(ões) (máx. {loops.get('ci_fix_max', 3)}) · "
        f"review `{loops.get('review_loop_cards', 0)}` (máx. {loops.get('review_rounds_max', 3)}) · escalados `{loops.get('escalated', 0)}`",
    ]


def _format_dora_line(dora: dict[str, Any]) -> str:
    return (
        f"• **DORA+Sec ({dora.get('window_days', 30)}d):** Zero-Touch `{_num(dora.get('zero_touch_execution_rate_pct'), '%')}` · "
        f"Convergência `{_num(dora.get('loop_convergence_rate_pct'), '%')}` · Lead time `{_num(dora.get('lead_time_hours_median'), 'h')}` · "
        f"Deploys/sem `{_num(dora.get('deployment_frequency_per_week'))}` · CFR `{_num(dora.get('change_failure_rate_pct'), '%')}` · "
        f"MTTR `{_num(dora.get('mttr_hours_median'), 'h')}`"
    )


def _format_flow_md(wf: dict[str, Any]) -> str:
    """Active cards by DevSecOps stage with goal_mode and Meso-Loop counters (x/3)."""
    tasks = [t for t in (wf.get("tasks") or []) if str(t.get("status") or "") not in {"done", "archived"}]
    lines = [f"🔁 **Fluxo DevSecOps & Loops · `{wf.get('selected_board')}`**", *_format_devsecops_line(wf.get("devsecops") or {})]
    if not tasks:
        lines.append("Nenhum cartão ativo.")
    for t in tasks[:12]:
        st = t.get("devsecops") or {}
        bp = t.get("blocking_parents") or []
        col = str(t.get("status") or "?")
        dep_txt = (
            " · ⏳ pai " + ", ".join(f"#{p.get('id')} ({p.get('status')})" for p in bp[:3])
            if bp
            else ""
        )
        goal = f" · goal `{st.get('goal_max_turns') or '-'}` turnos" if st.get("goal_mode") else ""
        lines.append(
            f"• `#{t.get('id')}` **{' '.join(str(t.get('title') or '').split())[:70]}** [`{col}`] — `{st.get('stage', '?')}`"
            f" · {st.get('track') or 'sem trilha'}{goal} · CI-fix `{st.get('ci_fix_attempts', 0)}/{st.get('ci_fix_max', 3)}`"
            f" · review `{st.get('review_rounds', 0)}/{st.get('review_rounds_max', 3)}`"
            + dep_txt
            + (" · ⏳ CI" if st.get("ci_pending") else "") + (" · ⚠️ escalado" if st.get("escalated") else "")
        )
    lines.append("Trilhas: " + ", ".join(f"`{t}`" for t in (wf.get("tracks") or [])))
    return redact("\n".join(lines))


def _format_delivery_md(delivery: dict[str, Any]) -> str:
    """Argo CD applications split into `staging` / `production` (plus platform apps)."""
    envs = delivery.get("environments") or {}
    lines = ["🚀 **Entrega & Runtime**"]
    err = (delivery.get("argocd") or {}).get("error")
    if err:
        lines.append(f"• Argo CD: `{err}`")
    for env in ("staging", "production", "platform"):
        info = envs.get(env) or {}
        apps = info.get("applications") or []
        lines.append(f"• **{env}:** `{len(apps)}` app(s) · Synced `{info.get('synced', 0)}` · Healthy `{info.get('healthy', 0)}`")
        for a in apps[:6]:
            rev = str(a.get("revision") or "")[:12]
            lines.append(f"  - `{a.get('name')}` {a.get('sync')}/{a.get('health')}" + (f" @ `{rev}`" if rev else ""))
    lines.append("CI no head SHA: `factory_ci_status` (repo, ref) · Política/drift: `/factory status`.")
    return redact("\n".join(lines))


def _format_metrics_md(metrics: dict[str, Any]) -> str:
    dora = metrics.get("dora_sec") or {}
    ci_loops = dora.get("ci_fix_loops") or {}
    rv_loops = dora.get("review_loops") or {}
    sec = dora.get("security") or {}
    vm = metrics.get("victoriametrics") or {}
    lines = [
        "📈 **Métricas DORA+Sec & Saúde**",
        _format_dora_line(dora),
        f"• **Loops:** CI-fix `{ci_loops.get('cards', 0)}` cartão(ões), `{ci_loops.get('attempts', 0)}` tentativa(s), `{ci_loops.get('escalated', 0)}` no limite · "
        f"review `{rv_loops.get('cards', 0)}` cartão(ões), `{rv_loops.get('rounds', 0)}` rodada(s), `{rv_loops.get('escalated', 0)}` no limite",
        f"• **Sec:** mudanças sensitive/infra abertas `{sec.get('sensitive_or_infra_open', 0)}` · aguardando gate humano `{sec.get('awaiting_human_gate', 0)}`",
        f"• **Entregues ({dora.get('window_days', 30)}d):** `{dora.get('delivered_cards', 0)}`",
        "• **VictoriaMetrics:** " + (f"`ONLINE` · Targets `{vm.get('targets_up')}/{vm.get('targets_total')}`" if vm.get("available") else f"`{vm.get('error') or 'indisponível'}`"),
    ]
    return redact("\n".join(lines))


def _format_factory_status_md(ctx: cp.FactoryContext) -> str:
    ov = cp.get_overview(ctx)
    wf = cp.get_workflows(ctx)
    metrics = ov.get("metrics") or {}
    host = metrics.get("host") or {}
    vm = metrics.get("victoriametrics") or {}
    counts = ov.get("counts") or {}
    disp_label = "habilitado" if ov.get("dispatcher_active") else "desabilitado"
    lines = [
        f"🏭 **AI Town Factory · {ov.get('current_board', 'default')}**",
        f"• **Dispatcher (configuração salva):** {disp_label}; lido ao iniciar o gateway · Perfis: {', '.join(ov.get('dispatch_profiles') or []) or 'nenhum'} · Workers: `{ov.get('active_workers', 0)}/{ov.get('max_in_progress', 3)}` · Sandbox: `{ov.get('sandbox_mode')}`",
        f"• **Lead Model:** `{ov.get('lead_model')}` · Drift GitOps: `{ov.get('drifted_count', 0)}` · Policy: `{ov.get('policy_digest')}`",
        "• **Kanban:** " + " · ".join(f"{col}={counts.get(col, 0)}" for col in ("triage", "todo", "ready", "running", "review", "blocked", "done")),
        *_format_devsecops_line(wf.get("devsecops") or {}),
        _format_dora_line(metrics.get("dora_sec") or {}),
    ]
    if host:
        lines.append(
            f"• **Host:** CPU load `{host.get('load_1m')}` ({host.get('load_percent')}%) · "
            f"RAM `{host.get('mem_used_gb')}/{host.get('mem_total_gb')} GB` ({host.get('mem_used_percent')}%) · "
            f"Disco `{host.get('disk_used_gb')}/{host.get('disk_total_gb')} GB` ({host.get('disk_used_percent')}%)"
        )
    if vm.get("available"):
        lines.append(
            f"• **VictoriaMetrics:** `ONLINE` · Targets `{vm.get('targets_up')}/{vm.get('targets_total')}` · "
            f"Séries `{vm.get('vm_rows')}` · Pods K3s Running `{vm.get('k3s_running_pods')}`"
        )
    else:
        lines.append(f"• **VictoriaMetrics:** `{vm.get('error') or 'indisponível'}`")
    workers = wf.get("active_workers") or []
    if workers:
        lines.append("• **Em execução:** " + ", ".join(f"#{w.get('task_id')} ({w.get('profile')})" for w in workers[:5]))
    lines.append("Use `/factory_help` ou `/factory help` para ver comandos rápidos.")
    return redact("\n".join(lines))


def _format_attention_md(att: dict[str, Any]) -> str:
    """Compact pt-BR plain-text summary of `cp.get_attention` for Telegram."""

    def one_line(value: Any, limit: int) -> str:
        return " ".join(str(value or "").split())[:limit]

    def num(value: Any, suffix: str = "") -> str:
        return "n/d" if value is None else f"{value}{suffix}"

    needs = att.get("needs_you") or []
    defects = att.get("factory_defects") or []
    lh = att.get("line_health") or {}
    lost = lh.get("lost_minutes") or {}
    lines = [f"Atenção da Factory — board {att.get('board')} ({att.get('checked_at')})", ""]

    if needs:
        lines.append(f"Precisa de você ({len(needs)}):")
        for idx, item in enumerate(needs[:5], 1):
            age = item.get("age_hours")
            kind = _DECISION_KIND_LABELS.get(str(item.get("decision_kind") or ""), item.get("category"))
            loop = item.get("devsecops") or {}
            loop_txt = f" · CI-fix {loop.get('ci_fix_attempts', 0)}/{loop.get('ci_fix_max', 3)} · review {loop.get('review_rounds', 0)}/{loop.get('review_rounds_max', 3)}" if loop.get("escalated") else ""
            lines.append(f"{idx}. #{item.get('task_id')} [{kind}] {one_line(item.get('title'), 80)}" + (f" · {age:.0f}h" if age is not None else "") + loop_txt)
            lines.append(f"   {one_line(item.get('question'), 160)}")
            cmds = item.get("commands") or {}
            lines.append(f"   {cmds.get('approve')} | {cmds.get('unblock')}")
        if len(needs) > 5:
            lines.append(f"… e mais {len(needs) - 5}. Use /factory gates.")
    else:
        lines.append("Precisa de você: nada pendente.")

    lines += [
        "",
        f"Saúde da linha ({lh.get('window_days')} dias): {lh.get('delivered_cards', 0)} entregues · "
        f"{num(lh.get('runs_per_delivered_card'))} execuções/cartão · "
        f"{lh.get('human_interventions', 0)} intervenções humanas ({num(lh.get('human_interventions_per_delivered_card'))}/cartão) · "
        f"paradas: factory {lh.get('factory_stops', 0)} / produto {lh.get('product_stops', 0)} ({num(lh.get('factory_stop_share_pct'), '%')} factory) · "
        f"lead time mediano {num(lh.get('median_lead_time_hours'), 'h')} · "
        f"aprovação de primeira {num(lh.get('first_time_approval_rate_pct'), '%')} · "
        f"minutos perdidos: lock vencido {lost.get('stale_lock', 0)}, queda {lost.get('crashed', 0)}",
        "",
    ]

    if defects:
        lines.append(f"Defeitos da factory ({len(defects)}):")
        for d in defects[:8]:
            owner = f"{d.get('owner')} (precisa de você)" if d.get("needs_operator") else d.get("owner")
            lines.append(f"- #{d.get('task_id')} {one_line(d.get('cause'), 80)} — {len(d.get('affected_cards') or [])} cartão(ões) afetado(s) — dono: {owner}")
        if len(defects) > 8:
            lines.append(f"… e mais {len(defects) - 8}.")
    else:
        lines.append("Defeitos da factory: nenhum aberto.")

    parked = att.get("parked_queue") or []
    if parked:
        lines.append("")
        lines.append(f"Fila estacionada (TRIAGE/TODO) ({len(parked)}):")
        for idx, item in enumerate(parked[:5], 1):
            st = str(item.get("status") or "?").upper()
            who = item.get("assignee") or "sem dono"
            why = f" — {one_line(item.get('parked_reason'), 120)}" if item.get("parked_reason") else ""
            cmds = item.get("commands") or {}
            lines.append(f"{idx}. #{item.get('task_id')} [{st} · {who}] {one_line(item.get('title'), 70)}{why}")
            lines.append(f"   {cmds.get('promote')} | {cmds.get('archive')}")
        if len(parked) > 5:
            lines.append(f"… e mais {len(parked) - 5}. Use /factory fila.")
    return redact("\n".join(lines))


FACTORY_SLASH_SUBCOMMANDS: tuple[tuple[str, str, str, str], ...] = (
    ("factory", "", "🏭 Painel interativo da Factory", "[subcomando]"),
    ("factory-status", "status", "📊 Painel, workers, host e K3s", ""),
    ("factory-monitor", "monitor", "🔎 Sinais e triagem Monitor -> Plan", "[--dry-run]"),
    ("factory-atencao", "atencao", "🔔 Gates, bloqueios e linha", "[board]"),
    ("factory-fluxo", "fluxo", "🔁 Fluxo DevSecOps e Meso-Loops", "[board]"),
    ("factory-fila", "fila", "📋 Fila Kanban e bloqueios", "[board|all]"),
    ("factory-entrega", "entrega", "🚀 Entrega staging/prod (Argo CD)", ""),
    ("factory-metricas", "metricas", "📈 Métricas DORA+Sec e saúde", ""),
    ("factory-dispatch", "dispatch", "⚡ Executa ciclo do dispatcher", "[board] [--dry-run]"),
    ("factory-pause", "pause", "⏸️ Salva pausa (requer reinício)", ""),
    ("factory-resume", "resume", "▶️ Salva retomada (requer reinício)", ""),
    ("factory-board", "board", "🗂️ Lista ou troca o board ativo", "[slug]"),
    ("factory-new-board", "new-board", "➕ Cria e ativa um novo board", "[slug] [nome]"),
    ("factory-card", "card", "🃏 Cria cartão no Kanban", "[worker | título]"),
    ("factory-launch", "launch", "✨ Lança workflow no Kanban", "[template repo | resumo]"),
    ("factory-approve", "approve", "✅ Aprova gate ou cartão", "[task_id] [nota]"),
    ("factory-unblock", "unblock", "🔓 Destrava cartão bloqueado", "[task_id] [nota]"),
    ("factory-promote", "promote", "🚀 Promove cartão para READY", "[task_id] [opções]"),
    ("factory-archive", "archive", "🗄️ Arquiva cartão obsoleto", "[task_id] [nota]"),
    ("factory-model", "model", "🤖 Modelo do Lead e link Git", ""),
    ("factory-probe", "probe", "🩺 Probes (gVisor, K3s, Forge)", ""),
    ("factory-help", "help", "❓ Guia rápido da Factory", ""),
)


def make_factory_subcommand_handler(subcmd: str):
    """Return a zero-arg/arg-aware Hermes slash-command handler bound to *subcmd*."""

    def _handler(
        raw_args: str = "",
        session_key: str = "",
        *,
        hermes_root: str | Path | None = None,
        **kwargs: Any,
    ) -> str:
        combined = f"{subcmd} {(raw_args or '').strip()}".strip()
        return handle_factory_slash_command(
            combined,
            session_key=session_key,
            hermes_root=hermes_root,
            **kwargs,
        )

    _handler.__name__ = f"handle_factory_{subcmd.replace('-', '_')}_slash_command"
    return _handler


def _format_queue_md(queue_data: dict[str, Any]) -> str:
    """Format board queue grouped by column (`TRIAGE`, `TODO`, `READY`, `RUNNING`, `REVIEW`, `BLOCKED`)."""
    all_boards = bool(queue_data.get("all_boards"))
    scope_label = "todos os boards" if all_boards else f"`{queue_data.get('selected_board') or 'default'}`"
    counts = queue_data.get("counts") or {}
    cols = queue_data.get("columns") or {}
    total_open = sum(int(counts.get(c, 0)) for c in ("triage", "todo", "ready", "running", "review", "blocked"))
    lines = [
        f"📋 **Fila Kanban · {scope_label}** (`{total_open}` aberto(s))",
        "• " + " · ".join(f"{col}={counts.get(col, 0)}" for col in ("triage", "todo", "ready", "running", "review", "blocked")),
    ]
    if total_open == 0:
        lines.append("Nenhum cartão aberto neste escopo.")
    for col in ("triage", "todo", "blocked", "ready", "review", "running"):
        items = cols.get(col) or []
        if not items:
            continue
        lines.append(f"**{col.upper()} ({len(items)}):**")
        for item in items[:8]:
            tid = item.get("id")
            who = item.get("assignee") or "sem dono"
            title = " ".join(str(item.get("title") or "").split())[:68]
            btag = f"[{item.get('board')}] " if all_boards and item.get("board") else ""
            why = f" — {item.get('parked_reason')}" if item.get("parked_reason") else ""
            lines.append(f"• {btag}`#{tid}` (`{who}`) **{title}**{why}")
            if col == "triage":
                target_w = who if who in {"engineer", "reviewer"} else "engineer"
                lines.append(f"  ↳ `/factory specify {tid}` | `/factory promote {tid} --assignee {target_w}` | `/factory archive {tid}`")
            elif col == "todo":
                bp = item.get("blocking_parents") or []
                if bp:
                    lines.append(f"  ↳ `/factory promote {tid} --unlink` | `/factory archive {tid}`")
                else:
                    lines.append(f"  ↳ `/factory promote {tid}` | `/factory archive {tid}`")
            elif col == "ready" and who not in {"engineer", "reviewer"}:
                lines.append(f"  ↳ `/factory reassign {tid} engineer` | `/factory archive {tid}`")
        if len(items) > 8:
            lines.append(f"… e mais {len(items) - 8} em {col.upper()}.")
    others = queue_data.get("other_boards_summary") or []
    if others:
        summary = ", ".join(
            f"`{o.get('board')}` ({o.get('open_count')} aberto(s): "
            + ", ".join(f"{k}={v}" for k, v in (o.get("counts") or {}).items())
            + ")"
            for o in others
        )
        lines.append(f"• **Outros boards com cartões abertos:** {summary} (`--all` via `/factory fila all`)")
    return redact("\n".join(lines))


def _format_dispatch_md(res: dict[str, Any]) -> str:
    dry = bool(res.get("dry_run"))
    board = str(res.get("board") or "default")
    d = res.get("dispatch") if isinstance(res.get("dispatch"), dict) else {}

    raw_spawned = d.get("spawned")
    spawned_list = raw_spawned if isinstance(raw_spawned, list) else []
    spawned_count = len(spawned_list) if isinstance(raw_spawned, list) else int(raw_spawned or 0)
    promoted = int(d.get("promoted") or 0)
    reclaimed = int(d.get("reclaimed") or 0)
    reaped = len(d.get("reaped_terminal_workers") or [])
    retained = (
        len(d.get("skipped_per_profile_capped") or [])
        + len(d.get("skipped_nonspawnable") or [])
        + len(d.get("skipped_unassigned") or [])
        + len(d.get("respawn_guarded") or [])
        + len(d.get("rate_limited") or [])
    )

    lines = [
        f"⚡ **Dispatcher {'(dry-run) ' if dry else ''}executado · Board `{board}`**",
        f"• **Ciclo:** `spawned={spawned_count}` · `promoted={promoted}` · `reclaimed={reclaimed}` · `reaped={reaped}` · `retidos={retained}`",
    ]
    if d.get("skipped_locked"):
        lines.append("• **Lock:** tick ignorado porque outro processo já segura o lock de dispatch.")
    if d.get("memory_pressure"):
        lines.append(f"• **Memória:** pressão `{d.get('memory_pressure')}`")
    if spawned_list:
        lines.append(f"• **Workers iniciados ({len(spawned_list)}):**")
        for item in spawned_list[:6]:
            if isinstance(item, (list, tuple)) and len(item) >= 2:
                lines.append(f"  - `#{item[0]}` (`{item[1]}`)")
            else:
                lines.append(f"  - `{item}`")
    elif spawned_count == 0:
        lines.append("• Use `/factory_status` para ver a fila e gates pendentes do board.")

    return redact("\n".join(lines))


def handle_factory_slash_command(raw_args: str = "", session_key: str = "", *, hermes_root: str | Path | None = None, **_: Any) -> str:
    """Zero-token `/factory` slash command handler for Telegram & Desktop."""
    if not is_lead_profile():
        return "⛔ Comando `/factory` disponível apenas no Architect Lead."
    ctx = _panel_ctx(hermes_root)
    text = (raw_args or "").strip()
    if not text or text.lower() in {"status", "s"}:
        try:
            return _format_factory_status_md(ctx)
        except Exception as exc:
            return f"❌ Erro ao consultar Factory: {redact(str(exc))}"

    try:
        tokens = shlex.split(text)
    except ValueError:
        tokens = text.split()
    cmd = tokens[0].lower()
    rest = tokens[1:]

    if cmd in {"help", "h", "?"}:
        return (
            "🏭 **Comandos `/factory` (custo zero de tokens):**\n"
            "• `/factory` ou `/factory_status` (`/factory status`) — Resumo Kanban, Workers, Host e VictoriaMetrics\n"
            "• `/factory_atencao` (`/factory atencao [board]`, alias `attention`) — O que precisa de você, saúde da linha e defeitos da factory\n"
            "• `/factory_fluxo` (`/factory fluxo [board]`, alias `flow`) — Cartões por estágio DevSecOps, goal_mode e Meso-Loop CI-fix/review x/3\n"
            "• `/factory_fila` (`/factory fila [board|all]`, alias `queue`) — Fila por coluna (TRIAGE, TODO, READY, BLOCKED) e bloqueios\n"
            "• `/factory_entrega` (`/factory entrega`, alias `delivery`) — Argo CD separado em `staging` e `production`\n"
            "• `/factory_metricas` (`/factory metricas`, alias `metrics`) — DORA+Sec: Zero-Touch, Convergência de Loops, Lead Time, Deploys, CFR, MTTR\n"
            "• `/factory_dispatch` (`/factory dispatch [board] [--dry-run]`) — Executa um ciclo do dispatcher agora\n"
            "• `/factory_pause` | `/factory_resume` (`/factory pause|resume`) — Salva pausa ou retomada; requer reinício seguro do gateway\n"
            "• `/factory_board` (`/factory board [slug]`) — Lista boards ou troca o board ativo\n"
            "• `/factory_new_board` (`/factory new-board <slug> [nome]`) — Cria e ativa um novo board\n"
            "• `/factory_card` (`/factory card <engineer|reviewer> | <título> [| <descrição>]`) — Cria cartão\n"
            "• `/factory_launch` (`/factory launch <template> <owner/repo|-> | <resumo> [| <descrição>]`) — Lança workflow\n"
            "• `/factory migrate https://github.com/owner/repo [--github-private] [--clean]` — Migra para o Forgejo sem iniciar onboarding (`--clean` apaga e recria o destino)\n"
            "• `/factory migrate <URL> --github-private --snapshot <branch>` — Snapshot sem histórico: um único commit inicial em `main`; nunca apaga nem substitui o destino\n"
            "• `/factory_approve` (`/factory approve <task_id> [nota]`) — Aprova e conclui gate/cartão como operador\n"
            "• `/factory_unblock` (`/factory unblock <task_id> [--allow-instruction <arquivo>] [nota]`) — Destrava cartão bloqueado\n"
            "• `/factory_promote` (`/factory promote <task_id> [--assignee engineer|reviewer] [--unlink] [nota]`) — Promove cartão para READY\n"
            "• `/factory_archive` (`/factory archive <task_id> [nota]`) — Arquiva cartão obsoleto/descartado\n"
            "• `/factory reassign <task_id> <assignee> [nota]` | `/factory specify <task_id> [--assignee w]` — Reatribui ou especifica cartão\n"
            "• `/factory gates` / `/factory approve-batch <id1,id2> [nota]` — Lista gates e aprova em lote\n"
            "• `/factory recover [board]` / `/factory capabilities` — Recupera bloqueios e checa capacidades\n"
            "• `/factory_model` (`/factory model`) — Mostra o modelo do Lead e link para edição no Git\n"
            "• `/factory_probe` (`/factory probe`) — Testa sandbox gVisor, memória Holographic, Forge/CI, K3s e VictoriaMetrics\n"
            "• `/factory_help` (`/factory help`) — Exibe este guia rápido"
        )

    try:
        if cmd == "dispatch":
            dry = any(a in {"--dry-run", "dry", "dry-run"} for a in rest)
            board_args = [a for a in rest if a not in {"--dry-run", "dry", "dry-run"}]
            board_arg = board_args[0] if board_args else None
            res = cp.nudge_dispatcher(ctx, board=board_arg, dry_run=dry)
            return _format_dispatch_md(res)

        if cmd == "monitor":
            result = json.loads(factory_monitor_triage({"dry_run": "--dry-run" in rest}, hermes_root=hermes_root))
            anomalies = result.get("active_anomalies") or []
            info_prs = result.get("informational_prs") or []
            lines = ["🔎 **Monitor → Plan**"]
            if anomalies:
                lines.extend(f"• {x.get('summary')}" for x in anomalies)
            else:
                lines.append("• Nenhuma anomalia ativa para triagem (`MT —`).")
            if info_prs:
                lines.append("")
                lines.append(f"**PRs em acompanhamento (sem cartão MT) ({len(info_prs)}):**")
                lines.extend(f"• {x.get('summary')}" for x in info_prs[:8])
                if len(info_prs) > 8:
                    lines.append(f"… e mais {len(info_prs) - 8} PR(s).")
            lines.append(
                f"\nRoutine dispatches: {len(result.get('routine_dispatches', []))} · planned: {len(result.get('planned_actions', []))}"
            )
            return redact("\n".join(lines))

        if cmd in {"pause", "resume"}:
            paused = cmd == "pause"
            cp.set_dispatcher_paused(ctx, paused=paused)
            state = "pausa" if paused else "retomada"
            return f"⏯️ Configuração de {state} do dispatcher salva. O gateway lê a configuração ao iniciar; reinicie com segurança para aplicá-la."

        if cmd == "board":
            if not rest:
                info = cp.list_boards(ctx)
                cur = info.get("current")
                items = [f"`{b['slug']}`{' (ativo)' if b['slug'] == cur else ''}" for b in (info.get("boards") or [])]
                return "📋 **Boards:** " + (", ".join(items) or "nenhum")
            res = cp.switch_board(ctx, rest[0])
            return f"📋 Board ativo alterado para `{res['current']}`."

        if cmd in {"new-board", "new_board", "newboard"}:
            if not rest:
                return "Uso: `/factory new-board <slug> [nome]`"
            slug = rest[0]
            bname = " ".join(rest[1:]).strip() or None
            res = cp.create_board(ctx, slug=slug, name=bname, switch=True)
            return f"✅ Board `{res['board']['slug']}` criado e ativado."

        if cmd == "card":
            raw_after = text.split(None, 1)[1] if len(text.split(None, 1)) > 1 else ""
            parts = [p.strip() for p in raw_after.split("|")]
            if len(parts) < 2 or not parts[1]:
                return "Uso: `/factory card <engineer|reviewer> | <título> [| <descrição>]`"
            assignee = parts[0] if parts[0] in {"engineer", "reviewer"} else "engineer"
            title = parts[1]
            body = parts[2] if len(parts) > 2 else None
            res = cp.create_card(ctx, title=title, body=body, assignee=assignee)
            c = res["card"]
            return redact(f"🃏 Cartão `#{c['id']}` criado para `{c.get('assignee')}` no board `{c.get('board')}`: **{c['title']}**")

        if cmd == "migrate":
            usage = "Uso: `/factory migrate <URL HTTPS> [--github-private] [--clean] [--snapshot <ref>]`"
            if not rest:
                return usage
            flags: set[str] = set()
            snapshot_ref = ""
            pending = rest[1:]
            while pending:
                token = pending.pop(0)
                if token == "--snapshot":
                    if "--snapshot" in flags or not pending:
                        return usage
                    snapshot_ref = pending.pop(0)
                    flags.add(token)
                elif token in {"--github-private", "--clean"} and token not in flags:
                    flags.add(token)
                else:
                    return usage
            if "--snapshot" in flags:
                if "--github-private" not in flags:
                    return "Uso: `--snapshot <ref>` exige `--github-private` (origem privada via gateway)."
                if "--clean" in flags:
                    return "Uso: `--clean` não é permitido com `--snapshot`; o modo snapshot nunca apaga nem substitui o destino."
            result = cp.migrate_repository(
                ctx, source_url=rest[0], source_auth="github" if "--github-private" in flags else "none",
                clean="--clean" in flags, mode="snapshot" if "--snapshot" in flags else "history",
                snapshot_ref=snapshot_ref,
            )
            note = " (snapshot: um único commit inicial em `main`, sem histórico)" if result.get("mode") == "snapshot" else ""
            ci = ""
            woodpecker = result.get("woodpecker")
            if isinstance(woodpecker, dict):
                if woodpecker.get("activated") is True:
                    ci = (" Woodpecker CI já estava ativo." if woodpecker.get("already_active") is True
                          else " Woodpecker CI ativado automaticamente.")
                elif woodpecker.get("status") != "unconfigured":
                    ci = f" Woodpecker CI pendente (status: {woodpecker.get('status')})."
            return redact(f"✅ Repositório `{result['repo']}` disponível no Forgejo{note}. Inicie o onboarding separadamente com `/factory launch repo-onboarding {result['repo']} | Preparar projeto`.{ci}")

        if cmd == "launch":
            raw_after = text.split(None, 1)[1] if len(text.split(None, 1)) > 1 else ""
            parts = [p.strip() for p in raw_after.split("|")]
            head = parts[0].split() if parts else []
            summary = parts[1] if len(parts) > 1 else ""
            if not head or not summary:
                tpls = ", ".join(t["id"] for t in (cp.get_workflows(ctx).get("templates") or []))
                return f"Uso: `/factory launch <template> <owner/repo|-> | <resumo> [| <descrição>]`\nMigração separada: `/factory migrate <URL HTTPS>`\nTemplates: `{tpls}`"
            tpl_id = head[0]
            repo = "" if (len(head) < 2 or head[1] == "-") else head[1]
            desc = parts[2] if len(parts) > 2 else ""
            res = cp.launch_workflow(ctx, template_id=tpl_id, summary=summary, repo=repo, description=desc, auto_dispatch=True)
            cards = res.get("cards") or []
            ids = " → ".join(f"#{c['id']} ({c['assignee']})" for c in cards)
            destination = f" em `{res['repository']['repo']}`" if res.get("repository") else ""
            return redact(f"🚀 Workflow `{tpl_id}` lançado{destination}: {ids}")

        if cmd in {"allow-instruction", "allow_instruction"}:
            if len(rest) < 2:
                return "Uso: `/factory allow-instruction <task_id> <AGENTS.md|CLAUDE.md|...|repo-instructions> [nota]`"
            task_id = rest[0]
            target = rest[1]
            note = " ".join(rest[2:]).strip() or None
            res = cp.transition_card(
                ctx,
                task_id=task_id,
                action="unblock",
                note=note,
                allow_instruction_write=[target],
                auto_dispatch=True,
                actor="operator (telegram)",
            )
            c = res.get("card") or {}
            authorized = ", ".join(res.get("authorized_instruction_targets") or [target])
            return redact(
                f"🔐 Cartão `#{c.get('id', task_id)}` autorizado (`{authorized}`) → `{c.get('status')}` "
                f"(`unblock` por `{res.get('actor', 'operator (telegram)')}`)"
            )

        if cmd in {"approve", "unblock", "review", "changes"}:
            if not rest:
                hint = " [--allow-instruction <arquivo>]" if cmd == "unblock" else ""
                return f"Uso: `/factory {cmd} <task_id>{hint} [nota]`"
            task_id = rest[0]
            allow_targets: list[str] = []
            if cmd == "unblock":
                note_parts: list[str] = []
                idx = 1
                while idx < len(rest):
                    tok = rest[idx]
                    if tok == "--allow-instruction" and idx + 1 < len(rest):
                        allow_targets.append(rest[idx + 1])
                        idx += 2
                    elif tok.startswith("--allow-instruction="):
                        allow_targets.append(tok.split("=", 1)[1])
                        idx += 1
                    else:
                        note_parts.append(tok)
                        idx += 1
                note = " ".join(note_parts).strip() or None
            else:
                note = " ".join(rest[1:]).strip() or None
            action_map = {
                "approve": "approve_gate",
                "unblock": "unblock",
                "review": "request_review",
                "changes": "request_changes",
            }
            if cmd == "changes" and not note:
                return "Uso: `/factory changes <task_id> <motivo>`"
            transition_kwargs: dict = {
                "task_id": task_id,
                "action": action_map[cmd],
                "note": note,
                "actor": "operator (telegram)",
            }
            if allow_targets:
                transition_kwargs["allow_instruction_write"] = allow_targets
                transition_kwargs["auto_dispatch"] = True
            res = cp.transition_card(ctx, **transition_kwargs)
            c = res.get("card") or {}
            promoted = int(res.get("promoted_dependents") or 0)
            extra = f" · `{promoted}` dependente(s) promovido(s)" if promoted else ""
            authorized_list = res.get("authorized_instruction_targets") or []
            if authorized_list:
                extra += f" · autorizado: `{', '.join(authorized_list)}`"
            return redact(
                f"✅ Cartão `#{c.get('id', task_id)}` → `{c.get('status')}` (`{action_map[cmd]}` por `{res.get('actor', 'operator (telegram)')}`){extra}"
            )

        if cmd in {"fluxo", "flow", "loops"}:
            return _format_flow_md(cp.get_workflows(ctx, board=rest[0] if rest else None))

        if cmd in {"fila", "queue", "cards"}:
            all_boards = any(a.lower() in {"all", "--all", "todos"} for a in rest)
            board_args = [a for a in rest if a.lower() not in {"all", "--all", "todos"}]
            board_arg = board_args[0] if board_args else None
            return _format_queue_md(cp.get_queue(ctx, board=board_arg, all_boards=all_boards))

        if cmd in {"promote", "promover"}:
            if not rest:
                return "Uso: `/factory promote <task_id> [--assignee engineer|reviewer] [--unlink] [--no-dispatch] [nota]`"
            task_id = rest[0]
            assignee: str | None = None
            unlink = False
            no_dispatch = False
            note_parts: list[str] = []
            idx = 1
            while idx < len(rest):
                tok = rest[idx]
                if tok == "--assignee" and idx + 1 < len(rest):
                    assignee = rest[idx + 1]
                    idx += 2
                elif tok.startswith("--assignee="):
                    assignee = tok.split("=", 1)[1]
                    idx += 1
                elif tok == "--unlink":
                    unlink = True
                    idx += 1
                elif tok == "--no-dispatch":
                    no_dispatch = True
                    idx += 1
                else:
                    note_parts.append(tok)
                    idx += 1
            note = " ".join(note_parts).strip() or None
            res = cp.transition_card(
                ctx,
                task_id=task_id,
                action="promote",
                note=note,
                actor="operator (telegram)",
                assignee=assignee,
                unlink_parents=unlink,
                auto_dispatch=not no_dispatch,
            )
            c = res.get("card") or {}
            unlinked = res.get("unlinked_parents") or []
            spawned = (res.get("dispatch") or {}).get("spawned") if isinstance(res.get("dispatch"), dict) else None
            spawn_n = len(spawned) if isinstance(spawned, list) else int(spawned or 0)
            extras: list[str] = []
            if unlinked:
                extras.append(f"desvinculado(s): {', '.join(unlinked)}")
            if spawn_n:
                extras.append(f"`{spawn_n}` worker(s) iniciado(s)")
            extra_txt = (" · " + " · ".join(extras)) if extras else ""
            return redact(
                f"🚀 Cartão `#{c.get('id', task_id)}` → `{c.get('status')}` (`{c.get('assignee') or '—'}`){extra_txt}"
            )

        if cmd in {"archive", "arquivar"}:
            if not rest:
                return "Uso: `/factory archive <task_id> [nota]`"
            task_id = rest[0]
            note = " ".join(rest[1:]).strip() or "Arquivado via Telegram"
            res = cp.transition_card(
                ctx,
                task_id=task_id,
                action="archive",
                note=note,
                actor="operator (telegram)",
            )
            c = res.get("card") or {}
            return redact(f"🗄️ Cartão `#{c.get('id', task_id)}` → `{c.get('status')}` (arquivado)")

        if cmd in {"reassign", "reatribuir"}:
            if len(rest) < 2:
                return "Uso: `/factory reassign <task_id> <assignee> [nota]`"
            task_id = rest[0]
            assignee = rest[1]
            note = " ".join(rest[2:]).strip() or None
            res = cp.transition_card(
                ctx,
                task_id=task_id,
                action="reassign",
                note=note,
                actor="operator (telegram)",
                assignee=assignee,
            )
            c = res.get("card") or {}
            return redact(f"👤 Cartão `#{c.get('id', task_id)}` reatribuído para `{c.get('assignee', assignee)}` (`{c.get('status')}`)")

        if cmd in {"specify", "especificar"}:
            if not rest:
                return "Uso: `/factory specify <task_id> [--assignee engineer|reviewer]`"
            task_id = rest[0]
            assignee: str | None = None
            idx = 1
            while idx < len(rest):
                tok = rest[idx]
                if tok == "--assignee" and idx + 1 < len(rest):
                    assignee = rest[idx + 1]
                    idx += 2
                elif tok.startswith("--assignee="):
                    assignee = tok.split("=", 1)[1]
                    idx += 1
                else:
                    idx += 1
            res = cp.specify_card(ctx, task_id=task_id, assignee=assignee, actor="operator (telegram)")
            if not res.get("ok"):
                return redact(f"⚠️ Não foi possível especificar `#{task_id}`: {res.get('reason') or 'erro desconhecido'}")
            c = res.get("card") or {}
            return redact(f"📝 Cartão `#{task_id}` especificado → `{c.get('status')}` (`{c.get('title')}`)")

        if cmd in {"entrega", "delivery"}:
            return _format_delivery_md(cp.get_delivery(ctx))

        if cmd in {"metricas", "métricas", "metrics"}:
            return _format_metrics_md(cp.get_metrics(ctx))

        if cmd in {"atencao", "atenção", "attention"}:
            return _format_attention_md(cp.get_attention(ctx, board=rest[0] if rest else None))

        if cmd == "gates":
            board_arg = rest[0] if rest else None
            dr = cp.get_decision_requests(ctx, board=board_arg)
            items = dr.get("decision_requests") or []
            if not items:
                return f"⚖️ Nenhum Decision Request pendente no board `{dr.get('board')}`."
            lines = [f"⚖️ **Decision Requests (`{dr.get('board')}`, {len(items)}):**"]
            for item in items[:10]:
                lines.append(
                    f"• `#{item['task_id']}` [{item.get('category')}] — **{item['title']}**\n"
                    f"  ↳ `{item['commands']['approve']}` | `{item['commands']['unblock']}`"
                )
            return redact("\n".join(lines))

        if cmd == "approve-batch":
            if not rest:
                return "Uso: `/factory approve-batch <id1,id2,...> [nota]`"
            raw_ids = [s.strip() for s in rest[0].split(",") if s.strip()]
            note = " ".join(rest[1:]).strip() or None
            res = cp.batch_transition_cards(
                ctx, task_ids=raw_ids, action="approve_gate", note=note, actor="operator (telegram)"
            )
            return redact(
                f"✅ Lote `approve_gate`: `{res['succeeded']}/{res['requested']}` aprovados · "
                f"`{res['promoted_dependents']}` dependente(s) promovido(s)"
            )

        if cmd == "recover":
            dry = any(a in {"--dry-run", "dry"} for a in rest)
            board_args = [a for a in rest if a not in {"--dry-run", "dry"}]
            board_arg = board_args[0] if board_args else None
            res = cp.recover_blocked_cards(ctx, board=board_arg, dry_run=dry)
            routed = res.get("routed") or {}
            return redact(
                f"🔧 **Recuperação {'(dry-run) ' if dry else ''}concluída:** "
                f"recuperados=`{len(res['recovered'])}` · escalados=`{len(res['escalated'])}` · retidos=`{len(res['retained'])}` · "
                f"defeitos factory: criados=`{len(routed.get('created') or [])}` · vinculados=`{len(routed.get('linked') or [])}` · existentes=`{len(routed.get('existing') or [])}`"
            )

        if cmd == "capabilities":
            caps = cp.get_executor_capabilities(ctx)
            c = caps.get("capabilities") or {}
            rt = c.get("runtimes") or {}
            ok_rt = [k for k, v in rt.items() if v.get("available")]
            return redact(
                f"🛠️ **Capacidades do Executor (`all_ready={caps.get('all_ready')}`):**\n"
                f"• Workspaces RW: `{c.get('workspaces_writable', {}).get('ok')}` · Toolchains RW: `{c.get('toolchains_writable', {}).get('ok')}` · "
                f"Tar+Bwrap: `{c.get('tar_bwrap_openat2', {}).get('ok')}` · K8s Containers: `{c.get('k8s_ephemeral_containers', {}).get('ok')}` · GitHub Auth: `{caps.get('github_auth_mode')}`\n"
                f"• Runtimes: {', '.join(f'`{k}`' for k in ok_rt) or 'nenhum'}"
            )

        if cmd == "sandbox":
            if rest:
                return f"Uso: `/factory sandbox` — edição somente via PR: {cp.CONFIG_PR_LINKS['sandbox']}"
            ex = cp._sandbox_mode_from_repo(ctx)
            return f"🧱 **Sandbox Mode:** `{ex.get('sandbox_mode', 'docker-gvisor')}`. Edite via PR: {cp.CONFIG_PR_LINKS['sandbox']}"

        if cmd == "model":
            if rest:
                return f"Uso: `/factory model` — edição somente via PR: {cp.CONFIG_PR_LINKS['lead_model']}"
            ag = cp.get_agents(ctx)
            lead = next((p for p in ag["profiles"] if p["name"] == "architect-lead"), {})
            m = lead.get("model") or {}
            return f"🤖 **Modelo do `architect-lead`:** `{m.get('provider')}/{m.get('default')}`. Edite via PR: {cp.CONFIG_PR_LINKS['lead_model']}"

        if cmd == "probe":
            pr = cp.run_probes(ctx)
            rows = [f"🩺 **Health Probes** (`{pr.get('checked_at')}`):"]
            for k, v in (pr.get("probes") or {}).items():
                icon = "✅" if v.get("ok") else "❌"
                detail = f"{v.get('remaining')}/{v.get('limit')}" if k == "github" and v.get("ok") else (v.get("version") or v.get("detail") or f"{v.get('applications', '')} apps")
                rows.append(f"{icon} `{k}` — {detail}")
            return redact("\n".join(rows))

        return f"Subcomando desconhecido: `{cmd}`. Use `/factory help`."
    except Exception as exc:
        return f"❌ Falha em `/factory {cmd}`: {redact(str(exc))}"
