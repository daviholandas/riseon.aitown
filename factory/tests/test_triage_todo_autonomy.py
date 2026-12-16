"""Regression suite for governed TRIAGE/TODO autonomy, cross-surface API/Desktop/Telegram parity, and wake alerts."""
from __future__ import annotations

import importlib.util
import json
import os
import shutil
import sqlite3
import subprocess
import sys
import types
from pathlib import Path

import pytest
import yaml

REPO = Path(__file__).resolve().parents[1]
PLUGIN_DIR = REPO / "plugin"
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

import plugin as gov_plugin  # noqa: E402
from plugin import control_panel as cp  # noqa: E402
from plugin import tools as plugin_tools  # noqa: E402
from test_control_panel import FakeKanban, _make_ctx  # noqa: E402


class AutonomyKanban(FakeKanban):
    """Test double supporting promote/reassign/unlink_parents/archive/specify and wake alerts."""

    def __init__(self):
        super().__init__()
        self.specify_calls: list[dict] = []
        self.alerts: list[dict] = []
        self.emitted_keys: set[tuple[str, str]] = set()

    def snapshot(self, board=None):
        snap = super().snapshot(board=board)
        by_id = {c["id"]: c for c in self.cards if c["board"] == snap["board"]}
        enriched = []
        for c in snap["tasks"]:
            p_details = [
                {
                    "id": pid,
                    "title": (by_id.get(pid) or {}).get("title") or pid,
                    "status": (by_id.get(pid) or {}).get("status") or "done",
                    "assignee": (by_id.get(pid) or {}).get("assignee"),
                }
                for pid in (c.get("parents") or [])
            ]
            blocking = [p for p in p_details if p["status"] not in {"done", "archived"}]
            enriched.append({**c, "parent_details": p_details, "blocking_parents": blocking})
        snap["tasks"] = enriched
        return snap

    def transition_card(self, *, task_id, action, note=None, board=None, actor="operator", assignee=None, unlink_parents=False, repo=None):
        target = board or self.current
        card = next((c for c in self.cards if c["id"] == task_id and c["board"] == target), None)
        if card is None:
            raise KeyError(task_id)
        if action in {"reassign", "archive"} and card["status"] == "running":
            raise ValueError(f"running: {task_id}")
        if action == "reassign":
            card["assignee"] = assignee
            card["last_actor"] = actor
            if note:
                card.setdefault("comments", []).append({"author": actor, "body": note})
            return {"board": target, "action": action, "actor": actor, "promoted_dependents": 0, "card": card}
        if action == "archive":
            card["status"] = "archived"
            card["last_actor"] = actor
            if note:
                card.setdefault("comments", []).append({"author": actor, "body": note})
            return {"board": target, "action": action, "actor": actor, "promoted_dependents": 0, "card": card}
        if action == "unlink_parents":
            unmet = [pid for pid in (card.get("parents") or []) if next((p["status"] for p in self.cards if p["id"] == pid), "done") not in {"done", "archived"}]
            if not unmet:
                raise ValueError("sem dependências abertas")
            card["parents"] = [pid for pid in (card.get("parents") or []) if pid not in unmet]
            promoted = 0
            if card["status"] == "todo":
                card["status"] = "ready"
                promoted = 1
            return {"board": target, "action": action, "actor": actor, "promoted_dependents": promoted, "unlinked_parents": unmet, "card": card}
        if action == "promote":
            if card["status"] not in {"triage", "todo", "blocked"}:
                raise ValueError(f"status inválido para promote: {card['status']}")
            unmet = [pid for pid in (card.get("parents") or []) if next((p["status"] for p in self.cards if p["id"] == pid), "done") not in {"done", "archived"}]
            unlinked = []
            if unmet:
                if not unlink_parents:
                    raise ValueError(f"dependências abertas: {unmet}")
                card["parents"] = [pid for pid in (card.get("parents") or []) if pid not in unmet]
                unlinked = unmet
            if assignee:
                card["assignee"] = assignee
            if repo and not card.get("completion_contract"):
                card["completion_contract"] = repo
            card["status"] = "ready"
            card["last_actor"] = actor
            if note:
                card.setdefault("comments", []).append({"author": actor, "body": note})
            out = {"board": target, "action": action, "actor": actor, "promoted_dependents": 0, "card": card}
            if unlinked:
                out["unlinked_parents"] = unlinked
            return out
        return super().transition_card(task_id=task_id, action=action, note=note, board=board, actor=actor)

    def specify_card(self, *, task_id, board=None, assignee=None, actor="operator"):
        target = board or self.current
        card = self._card(target, task_id)
        self.specify_calls.append({"task_id": task_id, "board": target, "assignee": assignee, "actor": actor})
        if card["status"] != "triage":
            return {"ok": False, "board": target, "task_id": task_id, "reason": "task is not in triage", "new_title": None, "card": card}
        card["status"] = "todo"
        card["title"] = f"[Spec] {card['title']}"
        if assignee:
            card["assignee"] = assignee
        return {"ok": True, "board": target, "task_id": task_id, "reason": "specified", "new_title": card["title"], "card": card}

    def emit_queue_wake_alert(self, *, board, task_id, alert_key, reason, queue_status):
        key = (task_id, alert_key)
        if key in self.emitted_keys:
            return False
        self.emitted_keys.add(key)
        self.alerts.append({"board": board, "task_id": task_id, "alert_key": alert_key, "reason": reason, "queue_status": queue_status})
        return True


def _setup_repo_ok(monkeypatch, tmp_path):
    ctx_kb = AutonomyKanban()
    ctx_kb.boards.append({"slug": "sampleapp", "name": "SampleApp", "description": ""})
    ctx_kb.switch_board("sampleapp")
    ctx = _make_ctx(tmp_path, kanban=ctx_kb)
    monkeypatch.setattr(
        cp.boards.pc,
        "ensure_capabilities",
        lambda _ctx: {
            "all_ready": True,
            "capabilities": {
                "workspaces_writable": {"ok": True},
                "toolchains_writable": {"ok": True},
                "tar_bwrap_openat2": {"ok": True},
                "runtimes": {"node": {"available": True, "version": "22.12.0"}},
            },
        },
    )
    monkeypatch.setattr(cp.boards.pc, "reconcile_hermes_publications", lambda _root: {"ok": True, "detail": "ok"})
    monkeypatch.setattr(
        cp.boards.pc,
        "ensure_repo_probe",
        lambda *_a, **_k: {
            "github_write": {"ok": True, "detail": "ok"},
            "github_checks_read": {"ok": True, "detail": "ok"},
            "network_github": {"ok": True, "detail": "ok"},
        },
    )
    return ctx, ctx_kb


def test_transition_promote_reassign_unlink_archive_and_specify(tmp_path, monkeypatch):
    ctx, kb = _setup_repo_ok(monkeypatch, tmp_path)

    # 1. Triage card owned by architect-lead cannot promote without reassigning a worker
    mt = kb.create_card(title="Ideia sem dono", body="Repo: example-org/sample-app\nAjustar logs", assignee="architect-lead", triage=True)
    with pytest.raises(ValueError, match="engineer"):
        cp.transition_card(ctx, task_id=mt["id"], action="promote")

    # 2. Promoting with assignee='engineer' & auto_dispatch=True checks readiness, moves to ready & dispatches
    promoted = cp.transition_card(ctx, task_id=mt["id"], action="promote", assignee="engineer", auto_dispatch=True)
    assert promoted["card"]["status"] == "ready"
    assert promoted["card"]["assignee"] == "engineer"
    assert promoted["card"]["completion_contract"] == "example-org/sample-app"
    assert len(kb.dispatch_calls) == 1

    # 3. Blocked parent keeps child in TODO until unlinked or parent done
    parent = kb.create_card(title="Pai bloqueado", assignee="engineer", blocked=True, repo="example-org/sample-app")
    child = kb.create_card(title="Upgrade", body="Repo: example-org/sample-app\nAtualizar SDK", assignee="engineer", parents=(parent["id"],), repo="example-org/sample-app")
    child["status"] = "todo"
    with pytest.raises(ValueError, match="dependências abertas"):
        cp.transition_card(ctx, task_id=child["id"], action="promote")

    unlinked_promo = cp.transition_card(ctx, task_id=child["id"], action="promote", unlink_parents=True, auto_dispatch=True)
    assert unlinked_promo["card"]["status"] == "ready"
    assert unlinked_promo["unlinked_parents"] == [parent["id"]]
    assert len(kb.dispatch_calls) == 2

    # 4. Separate unlink_parents, reassign, specify, and archive
    child2 = kb.create_card(title="Outro filho", assignee="engineer", parents=(parent["id"],), repo="example-org/sample-app")
    child2["status"] = "todo"
    res_unlink = cp.transition_card(ctx, task_id=child2["id"], action="unlink_parents")
    assert res_unlink["card"]["status"] == "ready" and res_unlink["unlinked_parents"] == [parent["id"]]

    triage2 = kb.create_card(title="Nova ideia", assignee="architect-lead", triage=True)
    spec_res = cp.specify_card(ctx, task_id=triage2["id"], assignee="engineer", actor="operator")
    assert spec_res["ok"] is True and spec_res["card"]["status"] == "todo" and spec_res["card"]["assignee"] == "engineer"

    reassigned = cp.transition_card(ctx, task_id=triage2["id"], action="reassign", assignee="reviewer", note="revisão direta")
    assert reassigned["card"]["assignee"] == "reviewer"

    archived = cp.transition_card(ctx, task_id=triage2["id"], action="archive", note="obsoleto")
    assert archived["card"]["status"] == "archived"

    # Running card cannot be reassigned or archived
    running = kb.create_card(title="Em execução", assignee="engineer")
    running["status"] = "running"
    with pytest.raises(ValueError, match="running"):
        cp.transition_card(ctx, task_id=running["id"], action="reassign", assignee="reviewer")
    with pytest.raises(ValueError, match="running"):
        cp.transition_card(ctx, task_id=running["id"], action="archive")


def test_get_queue_and_other_boards_summary(tmp_path):
    kb = AutonomyKanban()
    kb.boards.append({"slug": "sampleapp", "name": "SampleApp", "description": ""})
    kb.boards.append({"slug": "factory", "name": "Factory", "description": ""})
    kb.switch_board("sampleapp")
    ctx = _make_ctx(tmp_path, kanban=kb)

    parent = kb.create_card(title="Onboarding", assignee="engineer", blocked=True)
    todo_card = kb.create_card(title="Upgrade .NET 11", assignee="engineer", parents=(parent["id"],))
    todo_card["status"] = "todo"
    triage_card = kb.create_card(title="Triagem lead", assignee="architect-lead", triage=True)
    kb.create_card(title="DF — token", assignee="architect-lead", triage=True, board="factory")

    q = cp.get_queue(ctx)
    assert q["selected_board"] == "sampleapp"
    assert q["counts"]["todo"] == 1 and q["counts"]["triage"] == 1 and q["counts"]["blocked"] == 1
    assert q["columns"]["todo"][0]["blocking_parents"][0]["id"] == parent["id"]
    assert "Aguardando pai(s):" in q["columns"]["todo"][0]["parked_reason"]
    assert "unlink_parents" in q["columns"]["todo"][0]["available_actions"]
    assert "architect-lead" in q["columns"]["triage"][0]["parked_reason"]
    assert [o["board"] for o in q["other_boards_summary"]] == ["factory"]

    q_all = cp.get_queue(ctx, all_boards=True)
    assert q_all["counts"]["triage"] == 2
    assert q_all["other_boards_summary"] == []


def test_parked_queue_alerts_idempotent_and_tick_wiring(tmp_path, monkeypatch):
    kb = AutonomyKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)

    parent = kb.create_card(title="Pai bloqueado", assignee="engineer", blocked=True)
    todo_dep = kb.create_card(title="Filho parado", assignee="engineer", parents=(parent["id"],))
    todo_dep["status"] = "todo"
    triage_card = kb.create_card(title="Manual em TRIAGE", assignee="engineer", triage=True)
    ready_unassigned = kb.create_card(title="Sem dono em READY", assignee=None)
    mt_card = kb.create_card(title="MT — Triagem Monitor -> Plan", assignee="architect-lead", triage=True)
    df_card = kb.create_card(title="DF — capability", assignee="architect-lead", triage=True)

    # Disabled toggle skips cleanly
    monkeypatch.setenv("RISEON_QUEUE_WAKE_ALERTS_ENABLED", "0")
    disabled_res = cp.alert_parked_queue_cards(ctx)
    assert disabled_res["skipped"] == "disabled" and kb.alerts == []

    monkeypatch.setenv("RISEON_QUEUE_WAKE_ALERTS_ENABLED", "1")
    first = cp.alert_parked_queue_cards(ctx)
    alerted_ids = {a["task_id"] for a in first["alerted"]}
    assert alerted_ids == {todo_dep["id"], triage_card["id"], ready_unassigned["id"]}
    # MT — and DF — are handled by monitor_loop / route_factory_defects without double-waking
    assert mt_card["id"] not in alerted_ids and df_card["id"] not in alerted_ids

    # Second run is idempotent
    second = cp.alert_parked_queue_cards(ctx)
    assert second["alerted"] == []

    # Worker-exited and dispatch-tick hooks invoke alert_parked_queue_cards safely
    calls = []
    monkeypatch.setattr(gov_plugin.guards, "_is_worker_context", lambda: False)
    monkeypatch.setattr(gov_plugin.cp, "FactoryContext", lambda **kw: ctx)
    monkeypatch.setattr(gov_plugin.cp, "resolve_hermes_root", lambda: str(ctx.hermes_root))
    monkeypatch.setattr(gov_plugin.cp, "route_factory_defects", lambda *a, **k: None)
    monkeypatch.setattr(gov_plugin.meso_loop, "handle_worker_exit_checkpoint", lambda *a, **k: None)
    monkeypatch.setattr(gov_plugin.meso_loop, "process_meso_loop", lambda *a, **k: None)
    monkeypatch.setattr(gov_plugin.cp, "alert_parked_queue_cards", lambda *_a, **kw: calls.append(kw))
    gov_plugin._last_tick_route.clear()

    gov_plugin._on_kanban_worker_exited(task_id=todo_dep["id"], board="sampleapp")
    gov_plugin._on_kanban_dispatch_tick(board="sampleapp")
    assert calls == [{"board": "sampleapp", "task_ids": [todo_dep["id"]]}, {"board": "sampleapp"}]


def test_route_factory_defects_emits_wake_alert_only_for_operator_defects(tmp_path):
    kb = AutonomyKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    cred = kb.create_card(title="Falha checks", assignee="engineer", blocked=True)
    cred["last_failure_error"] = "HTTP 403 Resource not accessible by integration: checks:read"
    cap = kb.create_card(title="Falha cap", assignee="engineer", blocked=True)
    cap["block_kind"] = "capability"
    cap["last_failure_error"] = "unsafe_control_permissions"

    res = cp.route_factory_defects(ctx)
    assert len(res["created"]) == 2
    assert len(kb.alerts) == 1
    assert kb.alerts[0]["board"] == "factory"
    assert kb.alerts[0]["alert_key"].startswith("factory-defect:")


def test_hermes_adapter_emit_queue_wake_alert_sqlite(tmp_path, monkeypatch):
    hermes_root = tmp_path / "hermes-home"
    hermes_root.mkdir(parents=True)
    (hermes_root / ".env").write_text("TELEGRAM_HOME_CHANNEL=999001\nTELEGRAM_ALLOWED_USERS=888001\n", encoding="utf-8")

    conn = sqlite3.connect(":memory:")
    conn.row_factory = sqlite3.Row
    conn.executescript(
        """
        CREATE TABLE task_events (id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT, run_id INTEGER, kind TEXT, payload TEXT, created_at INTEGER);
        CREATE TABLE notify_subs (task_id TEXT, platform TEXT, chat_id TEXT, user_id TEXT, chat_type TEXT, notifier_profile TEXT, delivery_mode TEXT);
        """
    )

    class WriteTxn:
        def __init__(self, c):
            self.c = c
        def __enter__(self):
            return self.c
        def __exit__(self, *args):
            self.c.commit()

    class ConnectCM:
        def __enter__(self):
            return conn
        def __exit__(self, *args):
            return False

    fake_kb = types.ModuleType("hermes_cli.kanban_db")
    fake_kb.DEFAULT_BOARD = "default"
    fake_kb.get_current_board = lambda: "twomoney"
    fake_kb.board_exists = lambda slug: slug == "twomoney"
    fake_kb.init_db = lambda board=None: None
    fake_kb.write_txn = lambda c: WriteTxn(c)

    fake_kbc = types.ModuleType("hermes_cli.kanban_db_connect")
    fake_kbc.connect_closing = lambda board=None: ConnectCM()

    fake_kbn = types.ModuleType("hermes_cli.kanban_db_notify")
    fake_kbn.list_notify_subs = lambda c, tid: [dict(r) for r in c.execute("SELECT * FROM notify_subs WHERE task_id = ?", (tid,)).fetchall()]
    fake_kbn.add_notify_sub = lambda c, **kw: c.execute(
        "INSERT INTO notify_subs VALUES (?, ?, ?, ?, ?, ?, ?)",
        (kw["task_id"], kw["platform"], kw["chat_id"], kw["user_id"], kw.get("chat_type"), kw.get("notifier_profile"), kw.get("delivery_mode")),
    )

    fake_pkg = types.ModuleType("hermes_cli")
    fake_pkg.__path__ = []
    monkeypatch.setitem(sys.modules, "hermes_cli", fake_pkg)
    monkeypatch.setitem(sys.modules, "hermes_cli.kanban_db", fake_kb)
    monkeypatch.setitem(sys.modules, "hermes_cli.kanban_db_connect", fake_kbc)
    monkeypatch.setitem(sys.modules, "hermes_cli.kanban_db_notify", fake_kbn)

    adapter = cp.boards._HermesKanbanAdapter(hermes_root)
    assert adapter.emit_queue_wake_alert(board="twomoney", task_id="t_1", alert_key="todo-dep:t_0", reason="Aguardando t_0", queue_status="todo") is True
    assert adapter.emit_queue_wake_alert(board="twomoney", task_id="t_1", alert_key="todo-dep:t_0", reason="Aguardando t_0", queue_status="todo") is False

    ev_rows = conn.execute("SELECT kind, payload FROM task_events WHERE task_id = 't_1'").fetchall()
    assert len(ev_rows) == 1 and ev_rows[0]["kind"] == "block_loop_detected"
    payload = json.loads(ev_rows[0]["payload"])
    assert payload["kind"] == "needs_input" and payload["source"] == "riseon_queue_alert"
    sub = conn.execute("SELECT delivery_mode, chat_id FROM notify_subs WHERE task_id = 't_1'").fetchone()
    assert sub["delivery_mode"] == "notify+wake" and sub["chat_id"] == "999001"


def test_plugin_api_queue_specify_and_action_routes(tmp_path, monkeypatch):
    from fastapi import FastAPI
    from fastapi.testclient import TestClient

    spec = importlib.util.spec_from_file_location("test_autonomy_plugin_api", PLUGIN_DIR / "dashboard" / "plugin_api.py")
    assert spec and spec.loader
    api = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = api
    spec.loader.exec_module(api)

    ctx, kb = _setup_repo_ok(monkeypatch, tmp_path)
    monkeypatch.setattr(api, "_ctx", lambda: ctx)
    card = kb.create_card(title="Ideia API", body="Repo: example-org/sample-app\nDetalhe", assignee="architect-lead", triage=True)

    app = FastAPI()
    app.include_router(api.router)
    client = TestClient(app)

    q_resp = client.get("/queue", params={"all_boards": "true"})
    assert q_resp.status_code == 200
    assert q_resp.json()["counts"]["triage"] == 1

    # CSRF check rejects untrusted Origin
    assert client.post("/workflows/cards/specify", headers={"Origin": "https://evil.invalid"}, json={"task_id": card["id"]}).status_code == 403

    sp_resp = client.post("/workflows/cards/specify", json={"task_id": card["id"], "assignee": "engineer"})
    assert sp_resp.status_code == 200
    assert sp_resp.json()["ok"] is True and sp_resp.json()["card"]["status"] == "todo"

    pr_resp = client.post("/workflows/cards/action", json={"task_id": card["id"], "action": "promote", "assignee": "engineer", "auto_dispatch": True})
    assert pr_resp.status_code == 200
    assert pr_resp.json()["card"]["status"] == "ready"
    assert len(kb.dispatch_calls) == 1


def test_telegram_commands_fila_promote_archive_reassign_specify_and_fluxo(tmp_path, monkeypatch):
    # Keep queue status offline even when kubectl and the fixture observer config exist.
    monkeypatch.setattr(plugin_tools.fp, "observer_available", lambda kubeconfig=None: False)
    ctx, kb = _setup_repo_ok(monkeypatch, tmp_path)
    kb.boards.append({"slug": "factory", "name": "Factory", "description": ""})
    parent = kb.create_card(title="Onboarding", assignee="engineer", blocked=True)
    todo_card = kb.create_card(title="Upgrade .NET 11", body="Repo: example-org/sample-app\nAtualizar SDK", assignee="engineer", parents=(parent["id"],))
    todo_card["status"] = "todo"
    triage_card = kb.create_card(title="Ideia TG", body="Repo: example-org/sample-app\nDetalhe", assignee="architect-lead", triage=True)
    kb.create_card(title="DF — infra", assignee="architect-lead", triage=True, board="factory")

    monkeypatch.setattr(plugin_tools, "_panel_ctx", lambda hermes_root=None: ctx)
    monkeypatch.delenv("HERMES_HOME", raising=False)

    fila_out = plugin_tools.handle_factory_slash_command("fila")
    assert "TRIAGE (1)" in fila_out and "TODO (1)" in fila_out and "Outros boards com cartões abertos" in fila_out
    assert "--unlink" in fila_out

    fila_all = plugin_tools.handle_factory_slash_command("fila all")
    assert "[factory]" in fila_all

    fluxo_out = plugin_tools.handle_factory_slash_command("fluxo")
    assert f"⏳ pai #{parent['id']} (blocked)" in fluxo_out

    promo_out = plugin_tools.handle_factory_slash_command(f"promote {triage_card['id']} --assignee engineer pode rodar")
    assert "ready" in promo_out and triage_card["status"] == "ready"

    reas_out = plugin_tools.handle_factory_slash_command(f"reassign {triage_card['id']} reviewer")
    assert "reviewer" in reas_out and triage_card["assignee"] == "reviewer"

    arch_out = plugin_tools.handle_factory_slash_command(f"archive {triage_card['id']} encerrado")
    assert "archived" in arch_out and triage_card["status"] == "archived"

    triage2 = kb.create_card(title="Para especificar", assignee="architect-lead", triage=True)
    spec_out = plugin_tools.handle_factory_slash_command(f"specify {triage2['id']} --assignee engineer")
    assert "especificado" in spec_out and triage2["status"] == "todo"

    st = json.loads(plugin_tools.factory_status({}))
    assert st["argocd_applications"] == []
    assert any(p["id"] == todo_card["id"] for p in st["parked_queue"])
    assert st["other_boards_summary"][0]["board"] == "factory"


def test_desktop_ui_deep_renders_parked_queue_and_row_actions():
    if shutil.which("node") is None:
        pytest.skip("node binary unavailable")
    from test_control_panel import _DEEP_RENDER_SCRIPT

    fixtures = {
        "overview": {"dispatcher_active": True, "decision_requests_count": 1, "current_board": "twomoney", "metrics": {"dora_sec": {}}},
        "attention": {
            "board": "twomoney",
            "needs_you": [
                {
                    "task_id": "t_mt",
                    "board": "twomoney",
                    "title": "MT — Triagem Monitor -> Plan",
                    "status": "triage",
                    "decision_kind": "monitor_triage",
                    "question": "- Argo OutOfSync",
                    "recommendation": {"action": "approve_gate", "label": "Concluir triagem"},
                }
            ],
            "parked_queue": [
                {
                    "task_id": "t_todo",
                    "board": "twomoney",
                    "title": "Upgrade .NET 11",
                    "status": "todo",
                    "assignee": "engineer",
                    "age_hours": 2.0,
                    "blocking_parents": [{"id": "t_onb", "status": "blocked"}],
                    "parked_reason": "Aguardando pai(s): #t_onb (blocked)",
                },
                {
                    "task_id": "t_tr",
                    "board": "twomoney",
                    "title": "Nova ideia",
                    "status": "triage",
                    "assignee": "architect-lead",
                    "age_hours": 1.0,
                    "blocking_parents": [],
                    "parked_reason": "Em TRIAGE com architect-lead (não despachável automaticamente)",
                },
            ],
            "factory_defects": [],
            "line_health": {"window_days": 30},
        },
        "flow": {
            "selected_board": "sampleapp",
            "current_board": "sampleapp",
            "boards": [{"slug": "sampleapp"}],
            "dispatcher": {"dispatch_in_gateway": True, "dispatch_profiles": ["engineer", "reviewer"]},
            "templates": [{"id": "feature-slice", "risk_class": "feature"}],
            "tracked_repos": ["example-org/sample-app"],
            "devsecops": {"by_stage": {"plan": 2}, "ci_pending": 0},
            "tasks": [
                {
                    "id": "t_tr",
                    "title": "Nova ideia",
                    "status": "triage",
                    "assignee": "architect-lead",
                    "parked_reason": "Em TRIAGE com architect-lead (não despachável automaticamente)",
                    "blocking_parents": [],
                    "devsecops": {"stage": "plan", "ci_fix_attempts": 0, "ci_fix_max": 3, "review_rounds": 0, "review_rounds_max": 3},
                },
                {
                    "id": "t_todo",
                    "title": "Upgrade .NET 11",
                    "status": "todo",
                    "assignee": "engineer",
                    "parked_reason": "Aguardando pai(s): #t_onb (blocked)",
                    "blocking_parents": [{"id": "t_onb", "status": "blocked"}],
                    "devsecops": {"stage": "plan", "goal_mode": True, "goal_max_turns": 12, "ci_fix_attempts": 0, "ci_fix_max": 3, "review_rounds": 0, "review_rounds_max": 3},
                },
            ],
        },
        "delivery": {"environments": {"staging": {"applications": []}, "production": {"applications": []}, "platform": {"applications": []}}, "tracked_repos": [], "argocd": {}},
        "governance": {"effective_digest": "abc", "drift": {"drifted_count": 0, "items": []}, "execution": {}},
        "metrics": {"dora_sec": {"window_days": 30, "ci_fix_loops": {}, "review_loops": {}, "security": {}}, "host": {}, "victoriametrics": {}},
        "agents": {"profiles": []},
        "workspaces": {"workspaces": [], "mise_tools_grouped": []},
    }

    for tab, needles in (
        ("attention", ["Fila estacionada · TRIAGE & TODO (2)", "Desvincular pai & Promover", "Especificar (IA)", "Promover → engineer", "Arquivar"]),
        ("flow", ["Ações", "Especificar", "Promover", "Desvincular & Promover", "Arquivar", "pai t_onb (blocked)"]),
    ):
        env = dict(os.environ, PLUGIN_PATH=str(PLUGIN_DIR / "desktop" / "plugin.js"), TAB=tab, FIXTURES=json.dumps(fixtures))
        proc = subprocess.run(["node", "--input-type=module", "-e", _DEEP_RENDER_SCRIPT], env=env, capture_output=True, text=True, check=False)
        assert proc.returncode == 0, proc.stderr + proc.stdout
        rendered = " | ".join(json.loads(proc.stdout))
        for needle in needles:
            assert needle in rendered, (tab, needle)


def test_auxiliary_config_read_write_sync_and_validation(tmp_path):
    ctx = _make_ctx(tmp_path)
    (ctx.hermes_root / "auth.json").write_text(json.dumps({"providers": {"openai-codex": {"token": "secret-tok"}}}), encoding="utf-8")
    (ctx.profile_dir("architect-lead") / ".env").write_text("KILOCODE_API_KEY=secret-kilo-key\nNOUS_API_KEY=secret-nous-key\n", encoding="utf-8")

    initial = cp.get_auxiliary_config(ctx)
    assert set(initial["tasks"]) == {"triage_specifier", "kanban_decomposer"}
    assert initial["available_providers"] == ["kilocode", "nous", "openai-codex"]
    assert "secret-tok" not in json.dumps(initial) and "secret-kilo-key" not in json.dumps(initial)
    assert initial["tasks"]["triage_specifier"]["provider"] == "openai-codex"
    assert initial["tasks"]["triage_specifier"]["model"] == "gpt-5.6-luna"
    assert len(initial["tasks"]["triage_specifier"]["fallback_chain"]) >= 2
    assert initial["restart_required"] is False

    # Seed stale keys in root config to verify cleanup on update
    root_doc = yaml.safe_load(ctx.root_config_path.read_text(encoding="utf-8"))
    root_doc.setdefault("auxiliary", {})["triage_specifier"] = {
        "provider": "anthropic",
        "model": "claude-sonnet-5-5",
        "base_url": "https://api.anthropic.com",
        "api_mode": "anthropic_messages",
    }
    ctx.root_config_path.write_text(yaml.safe_dump(root_doc, sort_keys=False), encoding="utf-8")
    assert cp.get_auxiliary_config(ctx)["tasks"]["triage_specifier"]["in_sync"] is False

    updated = cp.set_auxiliary_config(
        ctx,
        task="triage_specifier",
        provider="kilocode",
        model="qwen/qwen3.8-flash",
        timeout=95,
        fallback_chain=[
            {"provider": "kilocode", "model": "qwen/qwen3.8-flash"},  # duplicate of primary -> deduped
            {"provider": "nous", "model": "deepseek/deepseek-v4.1-flash"},
            {"provider": "nous", "model": "deepseek/deepseek-v4.1-flash"},  # duplicate fallback -> deduped
            {"provider": "nous", "model": "google/gemini-4-argon"},
        ],
    )
    assert updated["updated_task"] == "triage_specifier"
    assert updated["restart_required"] is False
    t_cfg = updated["tasks"]["triage_specifier"]
    assert t_cfg["in_sync"] is True
    assert t_cfg["provider"] == "kilocode" and t_cfg["model"] == "qwen/qwen3.8-flash" and t_cfg["timeout"] == 95
    assert t_cfg["fallback_chain"] == [
        {"provider": "nous", "model": "deepseek/deepseek-v4.1-flash"},
        {"provider": "nous", "model": "google/gemini-4-argon"},
    ]

    for cfg_path in (ctx.root_config_path, ctx.profile_dir("architect-lead") / "config.yaml"):
        assert (cfg_path.stat().st_mode & 0o777) == 0o600
        loaded = yaml.safe_load(cfg_path.read_text(encoding="utf-8"))
        saved = loaded["auxiliary"]["triage_specifier"]
        assert "base_url" not in saved and "api_mode" not in saved
        assert saved["fallback_chain"] == t_cfg["fallback_chain"]
    assert yaml.safe_load(ctx.root_config_path.read_text(encoding="utf-8"))["unrelated_setting"] == "keep-me"

    # Primary 'auto' is allowed, fallback 'auto' is rejected
    auto_res = cp.set_auxiliary_config(ctx, task="kanban_decomposer", provider="auto", model="", timeout=120, fallback_chain=[])
    assert auto_res["tasks"]["kanban_decomposer"]["provider"] == "auto"
    assert auto_res["tasks"]["kanban_decomposer"]["fallback_chain"] == []

    # Validation checks
    for bad_kwargs in (
        {"task": "goal_judge", "provider": "openai-codex", "model": "gpt-5.6-luna"},
        {"task": "triage_specifier", "provider": "antigravity-oauth", "model": "gpt-5.6-luna"},
        {"task": "triage_specifier", "provider": "kilocode", "model": "kilo-auto/frontier"},
        {"task": "triage_specifier", "provider": "nous", "model": "claude-sonnet-5-5"},
        {"task": "triage_specifier", "provider": "openai-codex", "model": "gpt-5.6-luna", "fallback_chain": [{"provider": "auto", "model": ""}]},
        {"task": "triage_specifier", "provider": "openai-codex", "model": "gpt-5.6-luna", "fallback_chain": [{"provider": "antigravity-oauth", "model": "x"}]},
        {"task": "triage_specifier", "provider": "openai-codex", "model": "gpt-5.6-luna", "timeout": 5},
        {"task": "triage_specifier", "provider": "openai-codex", "model": "gpt-5.6-luna", "timeout": True},
    ):
        with pytest.raises(ValueError):
            cp.set_auxiliary_config(ctx, **bad_kwargs)


def test_plugin_api_auxiliary_routes_and_csrf(tmp_path, monkeypatch):
    from fastapi import FastAPI
    from fastapi.testclient import TestClient

    spec = importlib.util.spec_from_file_location("test_aux_plugin_api", PLUGIN_DIR / "dashboard" / "plugin_api.py")
    assert spec and spec.loader
    api = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = api
    spec.loader.exec_module(api)

    ctx, _ = _setup_repo_ok(monkeypatch, tmp_path)
    monkeypatch.setattr(api, "_ctx", lambda: ctx)
    app = FastAPI()
    app.include_router(api.router)
    client = TestClient(app)

    wf = client.get("/workflows")
    assert wf.status_code == 200
    assert "triage_specifier" in wf.json()["auxiliary"]["tasks"]

    aux_get = client.get("/workflows/auxiliary")
    assert aux_get.status_code == 200
    assert set(aux_get.json()["tasks"]) == {"triage_specifier", "kanban_decomposer"}

    # CSRF check
    assert client.put(
        "/workflows/auxiliary",
        headers={"Origin": "https://evil.invalid"},
        json={"task": "triage_specifier", "provider": "openai-codex", "model": "gpt-5.6-luna", "timeout": 120, "fallback_chain": []},
    ).status_code == 403

    # Blocked policy route -> 400
    assert client.put(
        "/workflows/auxiliary",
        json={"task": "triage_specifier", "provider": "kilocode", "model": "kilo-auto/frontier", "timeout": 120, "fallback_chain": []},
    ).status_code == 400

    # Valid update syncs both configs
    aux_put = client.put(
        "/workflows/auxiliary",
        headers={"Origin": "http://127.0.0.1:9119"},
        json={
            "task": "triage_specifier",
            "provider": "openai-codex",
            "model": "gpt-5.6-luna",
            "timeout": 140,
            "fallback_chain": [
                {"provider": "kilocode", "model": "qwen/qwen3.8-flash"},
                {"provider": "nous", "model": "deepseek/deepseek-v4.1-flash"},
            ],
        },
    )
    assert aux_put.status_code == 200, aux_put.text
    body = aux_put.json()
    assert body["restart_required"] is False
    assert body["tasks"]["triage_specifier"]["timeout"] == 140
    assert body["tasks"]["triage_specifier"]["in_sync"] is True
    assert len(body["tasks"]["triage_specifier"]["fallback_chain"]) == 2


def test_desktop_ui_deep_renders_auxiliary_models_editor():
    if shutil.which("node") is None:
        pytest.skip("node binary unavailable")
    from test_control_panel import _DEEP_RENDER_SCRIPT

    fixtures = {
        "overview": {"dispatcher_active": True, "decision_requests_count": 0, "current_board": "sampleapp", "metrics": {"dora_sec": {}}},
        "attention": {"board": "sampleapp", "needs_you": [], "parked_queue": [], "factory_defects": [], "line_health": {"window_days": 30}},
        "flow": {
            "selected_board": "sampleapp",
            "current_board": "sampleapp",
            "boards": [{"slug": "sampleapp"}],
            "dispatcher": {"dispatch_in_gateway": True, "dispatch_profiles": ["engineer", "reviewer"]},
            "templates": [{"id": "feature-slice", "risk_class": "feature"}],
            "tracked_repos": ["example-org/sample-app"],
            "devsecops": {"by_stage": {}, "ci_pending": 0},
            "tasks": [],
            "auxiliary": {
                "tasks": {
                    "triage_specifier": {
                        "task": "triage_specifier",
                        "label": "Triage Specifier (Especificar cartões)",
                        "provider": "openai-codex",
                        "model": "gpt-5.6-luna",
                        "timeout": 120,
                        "fallback_chain": [
                            {"provider": "kilocode", "model": "qwen/qwen3.8-flash"},
                            {"provider": "nous", "model": "deepseek/deepseek-v4.1-flash"},
                        ],
                        "in_sync": True,
                    },
                    "kanban_decomposer": {
                        "task": "kanban_decomposer",
                        "label": "Kanban Decomposer (Decompor cartões)",
                        "provider": "openai-codex",
                        "model": "gpt-5.6-luna",
                        "timeout": 120,
                        "fallback_chain": [{"provider": "kilocode", "model": "qwen/qwen3.8-flash"}],
                        "in_sync": True,
                    },
                },
                "defaults": {
                    "triage_specifier": {
                        "provider": "openai-codex",
                        "model": "gpt-5.6-luna",
                        "timeout": 120,
                        "fallback_chain": [{"provider": "kilocode", "model": "qwen/qwen3.8-flash"}],
                    },
                },
                "available_providers": ["kilocode", "nous", "openai-codex"],
                "suggested_routes": [{"provider": "openai-codex", "model": "gpt-5.6-luna"}],
            },
        },
        "delivery": {"environments": {"staging": {"applications": []}, "production": {"applications": []}, "platform": {"applications": []}}, "tracked_repos": [], "argocd": {}},
        "governance": {"effective_digest": "abc", "drift": {"drifted_count": 0, "items": []}, "execution": {}},
        "metrics": {"dora_sec": {"window_days": 30, "ci_fix_loops": {}, "review_loops": {}, "security": {}}, "host": {}, "victoriametrics": {}},
        "agents": {"profiles": []},
        "auxiliary": {
            "tasks": {
                "triage_specifier": {
                    "task": "triage_specifier",
                    "label": "Triage Specifier (Especificar cartões)",
                    "provider": "openai-codex",
                    "model": "gpt-5.6-luna",
                    "timeout": 120,
                    "fallback_chain": [
                        {"provider": "kilocode", "model": "qwen/qwen3.8-flash"},
                        {"provider": "nous", "model": "deepseek/deepseek-v4.1-flash"},
                    ],
                    "in_sync": True,
                },
                "kanban_decomposer": {
                    "task": "kanban_decomposer",
                    "label": "Kanban Decomposer (Decompor cartões)",
                    "provider": "openai-codex",
                    "model": "gpt-5.6-luna",
                    "timeout": 120,
                    "fallback_chain": [{"provider": "kilocode", "model": "qwen/qwen3.8-flash"}],
                    "in_sync": True,
                },
            },
            "defaults": {
                "triage_specifier": {
                    "provider": "openai-codex",
                    "model": "gpt-5.6-luna",
                    "timeout": 120,
                    "fallback_chain": [{"provider": "kilocode", "model": "qwen/qwen3.8-flash"}],
                },
            },
            "available_providers": ["google-ai-ultra", "claude-subscription-directsdk-experimental", "kilocode", "nous", "openai-codex"],
            "suggested_routes": [{"provider": "openai-codex", "model": "gpt-5.6-luna"}],
        },
        "workspaces": {"workspaces": [], "mise_tools_grouped": []},
    }

    env = dict(os.environ, PLUGIN_PATH=str(PLUGIN_DIR / "desktop" / "plugin.js"), TAB="agents", FIXTURES=json.dumps(fixtures))
    proc = subprocess.run(["node", "--input-type=module", "-e", _DEEP_RENDER_SCRIPT], env=env, capture_output=True, text=True, check=False)
    assert proc.returncode == 0, proc.stderr + proc.stdout
    rendered = " | ".join(json.loads(proc.stdout))
    for needle in (
        "Modelos auxiliares (TRIAGE & Decompose)",
        "Triage Specifier",
        "Kanban Decomposer",
        "gpt-5.6-luna",
        "qwen/qwen3.8-flash",
        "google-ai-ultra",
        "claude-subscription-directsdk-experimental",
        "Salvar configuração",
        "Aplicação imediata (sem restart)",
        "Sincronizado (gateway + desktop)",
    ):
        assert needle in rendered, needle
