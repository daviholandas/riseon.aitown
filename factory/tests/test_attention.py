"""Attention-first home: needs_you, line_health, factory_defects, metrics history and `/factory atencao`."""
from __future__ import annotations

import json
import sys
import time
from pathlib import Path
from types import SimpleNamespace

import pytest

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

from plugin import control_panel as cp  # noqa: E402
from plugin import gates_and_blockers as gb  # noqa: E402
from plugin import tools as plugin_tools  # noqa: E402
from test_control_panel import FakeKanban, _make_ctx  # noqa: E402
from test_factory_defects import CRASH, _blocked, _crashes, _defect_cards  # noqa: E402

NOW = 1_800_000_000.0
DAY = 86400.0
HOUR = 3600.0


# ------------------------------------------------------------------ line_health

def _health_dataset(now=NOW):
    task_rows = [
        {"id": "c1", "assignee": "engineer", "status": "done", "created_at": now - 3 * DAY, "completed_at": now - 2 * DAY},
        {"id": "c2", "assignee": "reviewer", "status": "done", "created_at": now - DAY - 10 * HOUR, "completed_at": now - DAY},
        {"id": "c3", "assignee": "engineer", "status": "done", "created_at": now - 50 * DAY, "completed_at": now - 40 * DAY},
        {"id": "c4", "assignee": "architect-lead", "status": "done", "created_at": now - 3 * DAY, "completed_at": now - DAY},
        {"id": "c5", "assignee": "engineer", "status": "review", "created_at": now - 2 * DAY, "completed_at": None},
    ]
    runs = [
        {"task_id": "c1", "profile": "engineer", "outcome": "completed", "started_at": now - 3 * DAY, "ended_at": now - 3 * DAY + 60, "worker_pid": 11},
        {"task_id": "c1", "profile": "engineer", "outcome": "crashed", "error": "worker crashed: unsafe_control_permissions (pid 12) at /var/lib/aitown-agent/workspaces/ws1/.git/config", "started_at": now - 2.5 * DAY, "ended_at": now - 2.5 * DAY + 600, "worker_pid": 12},
        {"task_id": "c1", "profile": "engineer", "outcome": "completed", "started_at": now - 2 * DAY, "ended_at": now - 2 * DAY, "worker_pid": None},  # synthetic
        {"task_id": "c1", "profile": "architect-lead", "outcome": "completed", "started_at": now - 2 * DAY, "ended_at": now - 2 * DAY + 30, "worker_pid": 13},
        {"task_id": "c2", "profile": "reviewer", "outcome": "completed", "started_at": now - DAY, "ended_at": now - DAY + 120, "worker_pid": 14},
        {"task_id": "c3", "profile": "engineer", "outcome": "completed", "started_at": now - 41 * DAY, "ended_at": now - 41 * DAY + 60, "worker_pid": 15},
        {"task_id": "c5", "profile": "engineer", "outcome": "crashed", "error": "boom", "started_at": now - DAY, "ended_at": now - DAY + 300, "worker_pid": 16},
        {"task_id": "c5", "profile": "engineer", "outcome": "reclaimed", "error": "stale_lock=aitown:123", "started_at": now - HOUR, "ended_at": now - HOUR + 1200, "worker_pid": 17},
        {"task_id": "c5", "profile": "engineer", "outcome": "reclaimed", "error": "reclaimed by operator", "started_at": now - HOUR, "ended_at": now - HOUR + 600, "worker_pid": 18},
        {"task_id": "c3", "profile": "engineer", "outcome": "crashed", "error": "worker crashed: unsafe_control_permissions (pid 19)", "started_at": now - 40 * DAY, "ended_at": now - 40 * DAY + 900, "worker_pid": 19},  # outside the window
        {"task_id": "c5", "profile": "engineer", "outcome": "blocked", "summary": "Escopo da integração: preciso de decisão", "block_kind": "needs_input", "started_at": now - 3 * HOUR, "ended_at": now - 3 * HOUR + 60, "worker_pid": 20},  # product stop
        {"task_id": "c2", "profile": "reviewer", "outcome": "blocked", "summary": "gh has no login", "started_at": now - DAY, "ended_at": now - DAY + 30, "worker_pid": 21},  # factory stop (credential)
        {"task_id": "c5", "profile": "architect-lead", "outcome": "blocked", "summary": "Escopo: decisão", "started_at": now - 3 * HOUR, "ended_at": now - 3 * HOUR + 60, "worker_pid": 22},  # not a worker run
    ]
    comments = [
        {"task_id": "c1", "author": "operator", "body": "ajusta isso", "created_at": now - 2 * DAY},
        {"task_id": "c1", "author": "factory-control-panel", "body": "Aprovado [actor=operator]", "created_at": now - 2 * DAY},
        {"task_id": "c2", "author": "operator (telegram)", "body": "ok", "created_at": now - DAY},
        {"task_id": "c5", "author": "Operator", "body": "olha o PR", "created_at": now - HOUR},
        {"task_id": "c1", "author": "factory-routing", "body": "[actor=operator] marcador", "created_at": now - DAY},
        {"task_id": "c1", "author": "recovery-engine", "body": "Auto-recovery", "created_at": now - DAY},
        {"task_id": "c1", "author": "policy-engine-gate", "body": "[actor=operator] policy", "created_at": now - DAY},
        {"task_id": "c1", "author": "engineer", "body": "pronto", "created_at": now - DAY},
        {"task_id": "c4", "author": "operator", "body": "card do lead também conta (todo cartão do board)", "created_at": now - DAY},
        {"task_id": "c1", "author": "operator", "body": "## Decisão Incorporada do Gate G01\n\nAprovado", "created_at": now - DAY},  # propagated gate note
        {"task_id": "c1", "author": "operator", "body": "antes da janela", "created_at": now - 45 * DAY},
    ]
    events = (
        [{"task_id": "c1", "kind": "review_requested", "created_at": now - DAY}] * 4
        + [{"task_id": "c1", "kind": "changes_requested", "created_at": now - DAY}]
        + [{"task_id": "c3", "kind": "changes_requested", "created_at": now - 40 * DAY}] * 10
    )
    tasks = [{"id": "c5", "assignee": "engineer", "title": "Entrega", "status": "review"}]
    return tasks, runs, events, comments, task_rows


def test_line_health_math_on_fake_dataset():
    tasks, runs, events, comments, task_rows = _health_dataset()
    lh = gb.compute_line_health(tasks, runs, events, comments, task_rows, now=NOW)

    assert lh["window_days"] == 30
    assert lh["delivered_cards"] == 2  # c1 + c2; c3 outside the window, c4 is not a worker card, c5 is not done
    assert lh["runs_per_delivered_card"] == 2.0  # c1: 2 real runs (synthetic + lead run excluded), c2: 2 -> 4 / 2
    assert lh["human_interventions"] == 5  # operator c1, panel [actor=operator] c1, telegram c2, Operator c5, operator c4 (the lead's card counts too)
    assert lh["human_interventions_per_delivered_card"] == 2.5
    assert lh["gate_decisions"] == 0
    # Run-based stops in the window: factory = c1 crash (capability) + c5 non-stale reclaim (transient) + c2 blocked login (credential);
    # product = c5 crash "boom" + c5 blocked needs_input. Stale-lock reclaim, the 40-day-old crash and the lead's run are not stops.
    assert (lh["factory_stops"], lh["product_stops"], lh["factory_stop_share_pct"]) == (3, 2, 60.0)
    assert lh["median_lead_time_hours"] == 17.0  # median(24h, 10h)
    assert lh["first_time_approval_rate_pct"] == 75.0  # 4 reviews, 1 change request; 10 old ones are outside the window
    assert lh["lost_minutes"] == {"stale_lock": 20.0, "crashed": 15.0}


def test_line_health_is_none_when_nothing_was_delivered():
    lh = gb.compute_line_health([], [], [], [], [], now=NOW)
    assert lh["delivered_cards"] == 0
    assert lh["runs_per_delivered_card"] is None
    assert lh["human_interventions"] == 0 and lh["gate_decisions"] == 0
    assert lh["human_interventions_per_delivered_card"] is None
    assert lh["median_lead_time_hours"] is None
    assert lh["factory_stop_share_pct"] is None
    assert lh["first_time_approval_rate_pct"] is None
    assert lh["lost_minutes"] == {"stale_lock": 0.0, "crashed": 0.0}


def test_line_health_falls_back_to_snapshot_tasks_without_raw_rows():
    tasks = [{"id": "d1", "assignee": "engineer", "status": "done", "created_at": "2026-12-01T00:00:00Z", "completed_at": "2026-12-01T06:00:00Z"}]
    now = gb.parse_epoch("2026-12-02T00:00:00Z")
    lh = gb.compute_line_health(tasks, [], [], [], None, now=now)
    assert lh["delivered_cards"] == 1 and lh["median_lead_time_hours"] == 6.0


@pytest.mark.parametrize(
    ("author", "body", "human"),
    [
        ("operator", "x", True),
        ("Operator", "x", True),
        ("operator (telegram)", "x", True),
        ("factory-control-panel", "Ata [actor=operator]", True),
        ("engineer", "pronto", False),
        ("reviewer", "LGTM", False),
        ("architect-lead", "ok", False),
        ("factory-routing", "[actor=operator] marcador", False),
        ("recovery-engine", "Auto-recovery (x)", False),
        ("policy-engine", "[actor=operator]", False),
        ("policy-engine-gate", "[actor=operator]", False),
        ("dashboard", "ajusta o escopo", True),
        ("desktop", "ajusta o escopo", True),
        ("default", "UNBLOCK: Operator autorizou o escopo", True),
        ("dashboard", "Invalidated: ancestor t_1 was reopened", False),
        ("operator", "## Decisão Incorporada do Gate G03\n\nAprovado", False),
        ("operator", "## Ata de Decisão Aprovada [actor=operator]\n\nok", False),
        (None, None, False),
    ],
)
def test_human_intervention_author_filter(author, body, human):
    assert gb.is_human_comment(author, body) is human


def _sampleapp_activity(now):
    """Fixtures mirroring a real product board: how Hermes records operator actions through panel/Telegram/desktop."""
    task_rows = [
        {"id": "g1", "title": "G01 — Merge", "assignee": "architect-lead", "status": "done", "created_at": now - 20 * DAY, "completed_at": now - 2 * DAY},
        {"id": "g2", "title": "G02 — Escopo", "assignee": "architect-lead", "status": "done", "created_at": now - 20 * DAY, "completed_at": now - DAY},
        {"id": "w1", "title": "Endpoint", "assignee": "engineer", "status": "done", "created_at": now - 12 * DAY, "completed_at": now - 3 * DAY},
        {"id": "w2", "title": "Revisão", "assignee": "reviewer", "status": "done", "created_at": now - 12 * DAY, "completed_at": now - 2 * DAY},
        {"id": "w3", "title": "Ajuste", "assignee": "engineer", "status": "blocked", "created_at": now - 6 * DAY, "completed_at": None},
    ]
    t1, t2 = now - 10 * DAY, now - 5 * DAY

    def comment(task, author, body, at):
        return {"task_id": task, "author": author, "body": body, "created_at": at}

    comments = (
        [comment("w1", "engineer", f"progresso {i}", now - 9 * DAY + i) for i in range(12)]
        + [comment("g1", "architect-lead", f"plano {i}", now - 8 * DAY + i) for i in range(11)]
        + [comment("w1" if i < 2 else "w2", "operator", "## Decisão Incorporada do Gate G01 (Merge)\n\nok", now - 2 * DAY + i) for i in range(4)]
        + [comment("g1", "operator", "## Ata de Decisão Aprovada [actor=operator]\n\nok", now - 2 * DAY), comment("g2", "operator", "## Ata de Decisão Aprovada [actor=operator]\n\nok", now - DAY)]
        + [comment("w1", "dashboard", "Invalidated: ancestor g1 was reopened", now - 4 * DAY), comment("w1", "dashboard", "Mantém assim", now - 4 * DAY)]
        + [comment("w2", "desktop", "ajuste A", now - 3 * DAY), comment("w2", "desktop", "ajuste B", now - 3 * DAY + 60)]
        + [comment("w3", "default", "UNBLOCK: Operator autorizou o escopo", now - 2 * DAY)]
        + [comment("w1", "recovery-engine", "Auto-recovery (needs_capability): defeito #7 concluído", t1), comment("w2", "recovery-engine", "Auto-recovery (needs_capability): defeito #7 concluído", t2)]
        + [comment("w1", "factory-routing", "[factory-defect=7] linkado", t1), comment("w2", "factory-routing", "[factory-defect=7] linkado", t2)]
    )
    events = (
        # 10 unblocked (payload NULL): two sit within ±5s of a recovery-engine comment (automatic), eight are operator actions.
        [{"task_id": "w1", "kind": "unblocked", "payload": None, "created_at": t1 + 3},
         {"task_id": "w1", "kind": "unblocked", "payload": None, "created_at": t1 + 3600},
         {"task_id": "w1", "kind": "unblocked", "payload": None, "created_at": t1 + 7200},
         {"task_id": "w2", "kind": "unblocked", "payload": None, "created_at": t2 - 4},
         {"task_id": "w2", "kind": "unblocked", "payload": None, "created_at": t2 + 3600}]
        + [{"task_id": "w3", "kind": "unblocked", "payload": None, "created_at": now - 3 * DAY + i * 600} for i in range(5)]
        # review_reopened: three from the panel unblock (JSON text, as stored), one from elsewhere.
        + [{"task_id": "w1", "kind": "review_reopened", "payload": '{"source": "control_panel_unblock", "actor": "operator", "note": null}', "created_at": now - 4 * DAY + i} for i in range(3)]
        + [{"task_id": "w2", "kind": "review_reopened", "payload": {"source": "reviewer"}, "created_at": now - 4 * DAY}]
        # status: four manual moves vs two automatic (ancestor_reopened).
        + [{"task_id": "w3", "kind": "status", "payload": '{"requested_status": "ready"}', "created_at": now - 3 * DAY + i} for i in range(4)]
        + [{"task_id": "w1", "kind": "status", "payload": '{"reason": "ancestor_reopened"}', "created_at": now - 4 * DAY + i} for i in range(2)]
        # completed: two gate approvals (plain + interview) are decisions; worker completions are not.
        + [{"task_id": "g1", "kind": "completed", "payload": '{"result_len": 0, "summary": "[operator] Aprovado via AI Town Factory Control Panel"}', "created_at": now - 2 * DAY},
           {"task_id": "g2", "kind": "completed", "payload": {"summary": "## Ata de Decisão Aprovada [actor=operator]"}, "created_at": now - DAY},
           {"task_id": "w1", "kind": "completed", "payload": {"summary": "PR merged"}, "created_at": now - 3 * DAY},
           {"task_id": "w2", "kind": "completed", "payload": {"summary": "Aprovado via AI Town Factory Control Panel"}, "created_at": now - 2 * DAY}]
    )
    return events, comments, task_rows


def test_human_interventions_follow_how_hermes_records_the_human():
    events, comments, task_rows = _sampleapp_activity(NOW)
    lh = gb.compute_line_health([], [], events, comments, task_rows, now=NOW)

    # (a) 10 unblocked - 2 attributable to recovery-engine = 8; (b) 3 panel review_reopened; (c) 4 manual status moves;
    # (d) comments: dashboard 1 (of 2, one "Invalidated:") + desktop 2 + default 1 = 4; operator's 6 are 4 propagated + 2 Ata -> 0.
    assert lh["human_interventions"] == 8 + 3 + 4 + 4 == 19
    assert lh["delivered_cards"] == 2  # w1, w2 (the gate cards are not worker cards)
    assert lh["human_interventions_per_delivered_card"] == 9.5
    assert lh["gate_decisions"] == 2  # g1 plain approval + g2 interview approval; the worker's "Aprovado via" does not count


def test_human_interventions_ignore_events_and_comments_outside_the_window():
    events, comments, task_rows = _sampleapp_activity(NOW)
    old = 45 * DAY
    events = [{**ev, "created_at": ev["created_at"] - old} for ev in events]
    comments = [{**c, "created_at": c["created_at"] - old} for c in comments]
    lh = gb.compute_line_health([], [], events, comments, task_rows, now=NOW)
    assert lh["human_interventions"] == 0 and lh["gate_decisions"] == 0


# ------------------------------------------------------------------ get_attention

def _factory_with_defects(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    crashes = _crashes(kb, 4)  # needs_capability:unsafe_control_permissions -> owner platform
    checks = [_blocked(kb, f"Checks {i}", "HTTP 403 Resource not accessible by integration: checks:read", block_kind=None) for i in range(3)]
    login = _blocked(kb, "Login", "gh has no login", block_kind=None)
    gate = kb.create_card(title="G05 — Escolha", assignee="architect-lead", blocked=True)
    review = kb.create_card(title="Entrega", assignee="engineer")
    review["status"] = "review"
    cp.route_factory_defects(ctx)
    return kb, ctx, {"crashes": crashes, "checks": checks, "login": login, "gate": gate, "review": review}


def test_attention_payload_shape_and_needs_you(tmp_path):
    kb, ctx, cards = _factory_with_defects(tmp_path)
    att = cp.get_attention(ctx)

    assert set(att) == {"checked_at", "board", "kanban_unavailable", "needs_you", "parked_queue", "line_health", "factory_defects"}
    assert att["kanban_unavailable"] is False
    assert att["board"] == "default"
    assert att["checked_at"].endswith("Z")
    assert set(att["line_health"]) == {
        "window_days", "delivered_cards", "runs_per_delivered_card", "human_interventions",
        "human_interventions_per_delivered_card", "gate_decisions", "factory_stops", "product_stops", "factory_stop_share_pct",
        "median_lead_time_hours", "first_time_approval_rate_pct", "lost_minutes",
    }
    defects = {d["cause"]: d for d in att["factory_defects"]}
    assert set(defects) == {"unsafe_control_permissions", "checks_read", "github_auth"}

    # needs_you: product gate + review-ready card + only the DF cards owned by operator (credentials).
    ids = {(n["board"], n["task_id"]) for n in att["needs_you"]}
    assert ("default", cards["gate"]["id"]) in ids and ("default", cards["review"]["id"]) in ids
    assert ("factory", defects["checks_read"]["task_id"]) in ids
    assert ("factory", defects["github_auth"]["task_id"]) in ids
    assert ("factory", defects["unsafe_control_permissions"]["task_id"]) not in ids
    assert len(att["needs_you"]) == 4
    for entry in att["needs_you"]:
        assert set(entry) == {
            "task_id", "board", "title", "status", "category", "question", "requested_instruction_targets",
            "recommendation", "commands", "age_hours", "factory_defect", "decision_kind", "devsecops",
            "followup_objective",
        }
        assert entry["recommendation"]["action"] and entry["commands"]["approve"].startswith("/factory approve ")
        assert entry["age_hours"] is None or entry["age_hours"] >= 0
        assert entry["factory_defect"] is (entry["board"] == "factory")
    by_card = {(n["board"], n["task_id"]): n for n in att["needs_you"]}
    assert by_card[("default", cards["review"]["id"])]["status"] == "review"
    assert by_card[("default", cards["gate"]["id"])]["status"] == "blocked"
    assert by_card[("factory", defects["checks_read"]["task_id"])]["status"] == "triage"

    # Defect cards first (most affected cards first), then product decisions.
    boards = [n["board"] for n in att["needs_you"]]
    assert boards == ["factory", "factory", "default", "default"]
    assert att["needs_you"][0]["task_id"] == defects["checks_read"]["task_id"]

    crash_defect = defects["unsafe_control_permissions"]
    assert crash_defect["owner"] == "platform" and crash_defect["needs_operator"] is False
    assert crash_defect["category"] == "needs_capability"
    assert crash_defect["fingerprint"] == "needs_capability:unsafe_control_permissions"
    assert crash_defect["status"] == "triage"
    assert set(crash_defect["affected_cards"]) == {c["id"] for c in cards["crashes"]}


def test_factory_defects_sorted_needs_operator_first_then_affected_count(tmp_path):
    _kb, ctx, _cards = _factory_with_defects(tmp_path)
    defects = cp.get_attention(ctx)["factory_defects"]

    assert [d["cause"] for d in defects] == ["checks_read", "github_auth", "unsafe_control_permissions"]
    assert [d["needs_operator"] for d in defects] == [True, True, False]
    assert [len(d["affected_cards"]) for d in defects] == [3, 1, 4]
    assert all(d["owner"] == "operator" for d in defects[:2])


def test_defect_not_owned_by_operator_only_in_factory_defects(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    _crashes(kb, 2)
    cp.route_factory_defects(ctx)
    (defect,) = _defect_cards(kb)

    att = cp.get_attention(ctx)
    assert att["needs_you"] == []
    assert [d["task_id"] for d in att["factory_defects"]] == [defect["id"]]
    assert cp.get_decision_requests(ctx)["count"] == 1  # still a generic decision request, but not an attention item


def test_closed_defect_leaves_attention(tmp_path):
    kb, ctx, _cards = _factory_with_defects(tmp_path)
    checks = next(d for d in cp.get_attention(ctx)["factory_defects"] if d["cause"] == "checks_read")
    cp.transition_card(ctx, task_id=checks["task_id"], action="approve_gate", board="factory")

    att = cp.get_attention(ctx)
    assert checks["task_id"] not in {d["task_id"] for d in att["factory_defects"]}
    assert ("factory", checks["task_id"]) not in {(n["board"], n["task_id"]) for n in att["needs_you"]}


def test_affected_cards_use_windowed_defect_links_and_full_task_rows_for_done_filter(tmp_path):
    class LinkedKanban(FakeKanban):
        hidden_id = ""

        def snapshot(self, board=None):
            snap = super().snapshot(board=board)
            if snap["board"] == "factory":
                return snap
            # The real snapshot hides plugin marker comments and caps its card list.
            tasks = [{k: v for k, v in c.items() if k != "comments"} for c in snap["tasks"] if c["id"] != self.hidden_id]
            return {**snap, "tasks": tasks}

        def line_health_rows(self, board=None):
            cards = [c for c in self.cards if c["board"] == board]
            links = [
                {"task_id": c["id"], "defect_id": m.group(1)}
                for c in cards for comment in c.get("comments") or [] if (m := gb.DEFECT_MARKER_RE.search(comment["body"]))
            ]
            return {"defect_links": links, "raw_task_rows": [{"id": c["id"], "status": c["status"], "assignee": c.get("assignee")} for c in cards]}

    kb = LinkedKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    cards = _crashes(kb, 3)
    cp.route_factory_defects(ctx)
    (defect,) = _defect_cards(kb)
    defect["body"] = defect["body"].split("## Cartões afetados")[0]  # force link-only discovery
    cards[0]["status"] = "done"
    kb.hidden_id = cards[0]["id"]  # done card cut from the snapshot slice: only the full task rows know it is done

    (entry,) = cp.get_attention(ctx)["factory_defects"]
    assert entry["task_id"] == defect["id"]
    assert entry["affected_cards"] == [cards[1]["id"], cards[2]["id"]]


def test_affected_cards_from_defect_body_keep_only_the_board_in_view(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    cards = _crashes(kb, 2)
    cp.route_factory_defects(ctx)
    (defect,) = _defect_cards(kb)
    other = kb.create_card(title="Outro produto", assignee="engineer", board="other")
    defect["body"] += f"\n- `other` #{other['id']} — Outro produto\n"
    for card in kb.cards:  # drop marker comments so only the body lists the cards
        card.pop("comments", None)

    (entry,) = cp.get_attention(ctx)["factory_defects"]
    assert entry["affected_cards"] == [c["id"] for c in cards]
    (other_view,) = cp.get_attention(ctx, board="other")["factory_defects"]
    assert other_view["affected_cards"] == [other["id"]]


def test_age_hours_uses_last_event_before_creation(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    gate = kb.create_card(title="G01 — Escolha", assignee="architect-lead", blocked=True)  # created_at is long ago
    assert cp.get_attention(ctx)["needs_you"][0]["age_hours"] > 24 * 7
    gate["last_event_at"] = int(time.time()) - 5 * 3600
    assert cp.get_attention(ctx)["needs_you"][0]["age_hours"] == pytest.approx(5.0, abs=0.2)


def test_kanban_unavailable_is_passed_through(tmp_path):
    class Down(FakeKanban):
        def snapshot(self, board=None):
            return {**super().snapshot(board=board), "kanban_unavailable": True}

    assert cp.get_attention(_make_ctx(tmp_path, kanban=Down()))["kanban_unavailable"] is True


def test_missing_factory_board_does_not_raise(tmp_path):
    class NoFactoryBoard(FakeKanban):
        def snapshot(self, board=None):
            if board == "factory":
                raise FileNotFoundError("board 'factory' não encontrado")
            return super().snapshot(board=board)

    kb = NoFactoryBoard()
    ctx = _make_ctx(tmp_path, kanban=kb)
    gate = kb.create_card(title="G01 — Escolha", assignee="architect-lead", blocked=True)

    att = cp.get_attention(ctx)
    assert att["factory_defects"] == []
    assert [n["task_id"] for n in att["needs_you"]] == [gate["id"]]
    assert att["line_health"]["delivered_cards"] == 0

    # A plain fake with no `factory` cards behaves the same.
    empty = cp.get_attention(_make_ctx(tmp_path / "other", kanban=FakeKanban()))
    assert empty["factory_defects"] == [] and empty["needs_you"] == []


def test_attention_rejects_invalid_board_slug(tmp_path):
    ctx = _make_ctx(tmp_path, kanban=FakeKanban())
    with pytest.raises(ValueError):
        cp.get_attention(ctx, board="../etc")


def test_attention_line_health_reads_line_health_rows(tmp_path):
    tasks, runs, events, comments, task_rows = _health_dataset(time.time())

    class RawKanban(FakeKanban):
        def line_health_rows(self, board=None):
            return {"raw_run_rows": runs, "raw_event_rows": events, "raw_comment_rows": comments, "raw_task_rows": task_rows}

    ctx = _make_ctx(tmp_path, kanban=RawKanban())
    lh = cp.get_attention(ctx)["line_health"]
    assert lh["delivered_cards"] == 2 and lh["runs_per_delivered_card"] == 2.0
    assert lh["human_interventions"] == 5 and lh["median_lead_time_hours"] == 17.0
    assert (lh["factory_stops"], lh["product_stops"], lh["factory_stop_share_pct"]) == (3, 2, 60.0)
    assert lh["first_time_approval_rate_pct"] == 75.0
    assert lh["lost_minutes"] == {"stale_lock": 20.0, "crashed": 15.0}


# ------------------------------------------------------------------ metrics / API / slash command

def test_metrics_history_has_no_fake_cpu_ram(tmp_path):
    ctx = _make_ctx(tmp_path, kanban=FakeKanban())
    metrics = cp.get_metrics(ctx)
    for window in metrics["history"].values():
        assert "cpu" not in window and "ram" not in window
        assert set(window) >= {"labels", "dispatch_runs"}
        assert len(window["labels"]) == len(window["dispatch_runs"]) == 7
    assert "load_percent" in metrics["host"] and "mem_used_percent" in metrics["host"]


def test_attention_route_is_registered_like_overview():
    api_src = (REPO / "plugin" / "dashboard" / "plugin_api.py").read_text(encoding="utf-8")
    assert '@router.get("/attention")' in api_src
    assert "cp.get_attention(_ctx(), board=board)" in api_src
    route = api_src.split('@router.get("/attention")', 1)[1].split("@router", 1)[0]
    assert "@_guarded" in route


def test_factory_atencao_slash_command_sections(tmp_path, monkeypatch):
    kb, ctx, cards = _factory_with_defects(tmp_path)
    fixed_now = time.time()
    monkeypatch.setattr(cp.decisions, "time", SimpleNamespace(time=lambda: fixed_now))
    monkeypatch.setattr(plugin_tools, "_panel_ctx", lambda hermes_root=None: ctx)
    monkeypatch.delenv("HERMES_HOME", raising=False)

    out = plugin_tools.handle_factory_slash_command("atencao")
    assert out == plugin_tools.handle_factory_slash_command("attention")
    assert out == plugin_tools.make_factory_subcommand_handler("atencao")("")
    assert "Precisa de você (4)" in out
    assert f"/factory approve {cards['gate']['id']}" in out
    assert "Saúde da linha (30 dias)" in out and "0 entregues" in out and "n/d" in out
    assert "Defeitos da factory (3)" in out
    assert "checks_read — 3 cartão(ões) afetado(s) — dono: operator (precisa de você)" in out
    assert "unsafe_control_permissions — 4 cartão(ões) afetado(s) — dono: platform" in out
    assert "**" not in out and "`" not in out  # plain text for Telegram

    assert any(name == "factory-atencao" and sub == "atencao" for name, sub, _, _ in plugin_tools.FACTORY_SLASH_SUBCOMMANDS)
    assert "/factory atencao" in plugin_tools.handle_factory_slash_command("help")


def test_factory_atencao_caps_needs_you_at_five_and_handles_empty(tmp_path, monkeypatch):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    monkeypatch.setattr(plugin_tools, "_panel_ctx", lambda hermes_root=None: ctx)
    monkeypatch.delenv("HERMES_HOME", raising=False)

    empty = plugin_tools.handle_factory_slash_command("atencao")
    assert "Precisa de você: nada pendente." in empty
    assert "Defeitos da factory: nenhum aberto." in empty

    for i in range(7):
        kb.create_card(title=f"G{i:02d} — Escolha", assignee="architect-lead", blocked=True)
    out = plugin_tools.handle_factory_slash_command("atencao")
    assert "Precisa de você (7)" in out
    assert sum(line[:3] in {f"{n}. " for n in range(1, 8)} for line in out.splitlines()) == 5
    assert "… e mais 2." in out
    assert json.dumps(out)  # serialisable text


def test_attention_surfaces_parked_triage_todo_and_unassignable_ready(tmp_path, monkeypatch):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    parent = kb.create_card(title="Pai bloqueado", assignee="engineer", blocked=True)
    parent["block_kind"] = "needs_input"
    todo_dep = kb.create_card(title="Filho em TODO", assignee="engineer", parents=(parent["id"],))
    todo_dep["status"] = "todo"
    triage_worker = kb.create_card(title="Ideia em TRIAGE", assignee="engineer", triage=True)
    ready_lead = kb.create_card(title="Manual em READY", assignee="architect-lead")
    lead_triage = kb.create_card(title="MT — Triagem Monitor -> Plan", assignee="architect-lead", triage=True, body="- Argo drift [abc]")

    att = cp.get_attention(ctx)
    needs_ids = {n["task_id"] for n in att["needs_you"]}
    assert {parent["id"], lead_triage["id"]} <= needs_ids
    by_need = {n["task_id"]: n for n in att["needs_you"]}
    assert by_need[lead_triage["id"]]["decision_kind"] == "monitor_triage"

    # parked_queue captures todo with open parent and worker triage without duplicating needs_you
    parked = {p["task_id"]: p for p in att["parked_queue"]}
    assert todo_dep["id"] in parked and triage_worker["id"] in parked
    assert lead_triage["id"] not in parked and ready_lead["id"] not in parked
    assert parked[todo_dep["id"]]["blocking_parents"][0]["id"] == parent["id"]
    assert "/factory promote" in parked[todo_dep["id"]]["commands"]["promote"]
    assert "--unlink" in parked[todo_dep["id"]]["commands"]["promote"]

    # Non-blocked unassigned card in ready still enters parked_queue
    ready_none = kb.create_card(title="Sem dono em READY", assignee=None)
    att2 = cp.get_attention(ctx)
    assert any(p["task_id"] == ready_none["id"] for p in att2["parked_queue"])

    monkeypatch.setattr(plugin_tools, "_panel_ctx", lambda hermes_root=None: ctx)
    monkeypatch.delenv("HERMES_HOME", raising=False)
    out = plugin_tools.handle_factory_slash_command("atencao")
    assert "Fila estacionada (TRIAGE/TODO)" in out
    assert todo_dep["id"] in out and triage_worker["id"] in out
    assert "**" not in out and "`" not in out


def test_attention_surfaces_mt_card_from_factory_board_and_resolves_actions(tmp_path):
    kb = FakeKanban()
    kb.create_board("sampleapp", name="SampleApp", switch=True)
    kb.create_board(gb.FACTORY_BOARD, name="Factory", switch=False)
    ctx = _make_ctx(tmp_path, kanban=kb)
    mt = kb.create_card(
        board=gb.FACTORY_BOARD,
        title="MT — Triagem Monitor -> Plan",
        assignee="architect-lead",
        triage=True,
        body="- renovate_failed_jobs: renovate-1 (BackoffLimitExceeded) [abc]",
    )

    att = cp.get_attention(ctx, board="sampleapp")
    assert att["factory_defects"] == []
    by_need = {n["task_id"]: n for n in att["needs_you"]}
    assert mt["id"] in by_need
    assert by_need[mt["id"]]["board"] == gb.FACTORY_BOARD
    assert by_need[mt["id"]]["decision_kind"] == "monitor_triage"
    assert by_need[mt["id"]]["factory_defect"] is False

    detail = cp.get_card_detail(ctx, task_id=mt["id"], board="sampleapp")
    assert detail["board"] == gb.FACTORY_BOARD
    assert detail["card"]["id"] == mt["id"]

    approved = cp.approve_policy_gate(ctx, task_id=mt["id"], board="sampleapp", verify_ci=False, note="ok")
    assert approved["card"]["status"] == "done"
