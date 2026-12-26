"""Quarantine / baseline-red ratchet lifecycle for `repo-onboarding` and `baseline-remediation`."""
from __future__ import annotations

import sqlite3
import sys
import types
from contextlib import contextmanager
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

from plugin import boards  # noqa: E402
from plugin import control_panel as cp  # noqa: E402
from plugin import gates_and_blockers as gb  # noqa: E402
from plugin import meso_loop, telegram_ui  # noqa: E402
from test_control_panel import FakeKanban, _make_ctx  # noqa: E402

REPO_SLUG = "example-org/demo-app"
SHA = "a" * 40
PR_URL = f"https://github.com/{REPO_SLUG}/pull/42"
BASELINE_TRACKS = ("repo-onboarding", "baseline-remediation")


@pytest.fixture(autouse=True)
def _reset(monkeypatch):
    monkeypatch.setattr(cp.boards, "verify_onboarding_target", lambda repo: {"repo": repo})
    telegram_ui._clear_test_state()
    yield
    telegram_ui._clear_test_state()


def _card(kb, template_id, *, status="ready", body=f"Repo: {REPO_SLUG}\nFix."):
    card = kb.create_card(
        title="PR card", body=body, assignee="engineer", repo=REPO_SLUG, workflow_template_id=template_id
    )
    card["pr_url"] = PR_URL
    card["status"] = status
    return card


def _mark_ci_pending(kb, card):
    marker = meso_loop.format_meso_comment(
        {"state": "ci_pending", "repo": REPO_SLUG, "pr_number": 42, "head_sha": SHA, "risk_class": "feature"},
        "Aguardando CI.",
    )
    kb.add_comment(board=card["board"], task_id=card["id"], body=marker, author="engineer")


def _red(step, *, workflow="security", **extra):
    return {
        "status": "failed",
        "head_sha": SHA,
        "failing": [f"ci/woodpecker/pr/{workflow}"],
        "failed_steps": [{"workflow": workflow, "step": step, "state": "failure"}],
        **extra,
    }


def test_launch_goal_mode_and_spec_requirement(tmp_path):
    ctx = _make_ctx(tmp_path, kanban=FakeKanban())
    for template_id in boards.DEVSECOPS_TRACKS:
        card = cp.launch_workflow(
            ctx, template_id=template_id, summary=template_id, repo=REPO_SLUG,
            description="Change tests/test_app.py per .spec/onboarding-baseline.md", auto_dispatch=False,
        )["cards"][0]
        assert card["goal_mode"] is (template_id not in BASELINE_TRACKS), template_id

    template = next(t for t in cp.load_panel_config(ctx)["workflow_templates"] if t["id"] == "baseline-remediation")
    assert template["requires_spec"] is True
    assert "merge: human" in template["steps"][0]["instructions"]
    with pytest.raises(ValueError, match=r"\.spec/"):
        cp.create_card(
            ctx, title="No spec", body="Fix src/app.py", assignee="engineer", repo=REPO_SLUG,
            workflow_template_id="baseline-remediation",
        )
    card = cp.create_card(
        ctx, title="Slice", body="Fix per .spec/onboarding-baseline.md", assignee="engineer", repo=REPO_SLUG,
        workflow_template_id="baseline-remediation",
    )["card"]
    assert card["goal_mode"] is False


def test_meso_loop_completes_merged_card_parked_in_triage(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _card(kb, "repo-onboarding", status="triage")
    res = meso_loop.process_meso_loop(ctx, pr_checker=lambda repo, number: {"merged": True})
    assert len(res["auto_completed_merged"]) == 1
    assert card["status"] == "done"


@pytest.mark.parametrize("template_id", BASELINE_TRACKS)
def test_meso_loop_forwards_non_secret_red_ci_to_reviewer(tmp_path, template_id):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _card(kb, template_id)
    _mark_ci_pending(kb, card)
    res = meso_loop.process_meso_loop(ctx, ci_checker=lambda repo, sha: _red("sca"))
    assert res["ci_fix_dispatched"] == []
    assert res["sent_to_review"][0]["baseline_red_forwarded"] is True
    assert res["sent_to_review"][0]["merge_requirement"] == "human"
    assert (card["status"], card["assignee"]) == ("review", "reviewer")
    assert meso_loop.parse_meso_state(card["comments"])["state"] == "review_pending"


@pytest.mark.parametrize(
    "ci",
    [
        _red("secret-scan"),
        _red("gitleaks"),
        {"status": "failed", "head_sha": SHA, "failing": ["gitleaks"]},
        # Red security workflow without step detail: the secret scan cannot be cleared.
        {"status": "failed", "head_sha": SHA, "failing": ["ci/woodpecker/pr/security"]},
        {"status": "failed", "head_sha": SHA, "failing": ["woodpecker/#7"]},
    ],
)
def test_meso_loop_returns_secret_or_unverifiable_scan_to_engineer(tmp_path, ci):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _card(kb, "repo-onboarding")
    _mark_ci_pending(kb, card)
    res = meso_loop.process_meso_loop(ctx, ci_checker=lambda repo, sha: ci)
    assert res["sent_to_review"] == []
    assert res["ci_fix_dispatched"][0]["ci_fix_attempts"] == 1
    assert card["assignee"] == "engineer"


def test_meso_loop_waits_for_pending_checks_before_forwarding(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _card(kb, "repo-onboarding")
    _mark_ci_pending(kb, card)
    ci = _red("test", workflow="ci", pending=["ci/woodpecker/pr/security"])
    res = meso_loop.process_meso_loop(ctx, ci_checker=lambda repo, sha: ci)
    assert res["sent_to_review"] == [] and res["ci_fix_dispatched"] == []
    assert len(res["pending"]) == 1


def _gate(tmp_path, monkeypatch, template_id, ci):
    ctx = _make_ctx(tmp_path)
    monkeypatch.setattr(gb.fp, "github_available", lambda: True)
    monkeypatch.setattr(gb.fp, "ci_status", lambda repo, ref: {"sha": SHA, "all_green": False, **ci})
    notes: list[str] = []
    gb.evaluate_and_apply_policy_gate(
        ctx,
        task_id="t1",
        snapshot_fn=lambda _ctx, board=None: {
            "tasks": [{"id": "t1", "workflow_template_id": template_id, "pr_url": PR_URL}]
        },
        transition_fn=lambda _ctx, **kw: notes.append(kw["note"]) or {},
    )
    return notes[0]


@pytest.mark.parametrize("template_id", BASELINE_TRACKS)
def test_gate_accepts_non_secret_baseline_red(tmp_path, monkeypatch, template_id):
    assert "[baseline-red-accepted]" in _gate(tmp_path, monkeypatch, template_id, _red("sca"))


@pytest.mark.parametrize(
    "template_id,ci",
    [
        ("repo-onboarding", _red("secret-scan")),
        ("baseline-remediation", _red("gitleaks")),
        ("repo-onboarding", {"failing": [], "pending": ["ci/woodpecker/pr/security"]}),
        ("repo-onboarding", {"failing": [], "checks": []}),
        ("feature-slice", _red("sca")),
        ("routine-fix", _red("sca")),
    ],
)
def test_gate_rejects(tmp_path, monkeypatch, template_id, ci):
    with pytest.raises(ValueError, match="CI não está verde"):
        _gate(tmp_path, monkeypatch, template_id, ci)


def test_followup_template_follows_baseline_signal(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    # A real launched card: its rendered instructions mention `baseline-red`, which must not count as evidence.
    source = cp.launch_workflow(
        ctx, template_id="repo-onboarding", summary="Onboard", repo=REPO_SLUG,
        description="Preparar o repositório.\nPróximo objetivo: adicionar healthcheck", auto_dispatch=False,
    )["cards"][0]
    assert "baseline-red" in source["body"]
    assert gb.extract_post_onboarding_followup(source)["template_id"] == "feature-slice"

    for evidence in (
        {"last_run_summary": "baseline-red comprovado no base"},
        {"comments": [{"body": "Ver .spec/onboarding-baseline.md"}]},
        {"body": source["body"] + "\nNU1903 no base"},
    ):
        found = gb.extract_post_onboarding_followup({**source, **evidence})
        assert found["template_id"] == "baseline-remediation", evidence

    source["status"] = "done"
    source["last_run_summary"] = "baseline-red comprovado"
    launched = cp.launch_post_onboarding_followup(ctx, task_id=source["id"], auto_dispatch=False)
    card = launched["launched"]["cards"][0]
    assert card["workflow_template_id"] == "baseline-remediation"
    assert ".spec/onboarding-baseline.md" in card["body"]


@pytest.mark.parametrize("status", ["blocked", "triage"])
def test_queue_and_decision_request_offer_review(status):
    task = {
        "id": "t1", "title": "Onboard", "status": status, "assignee": "engineer",
        "workflow_template_id": "repo-onboarding", "pr_url": PR_URL,
    }
    assert "request_review" in boards.enrich_task_queue_state([task])[0]["available_actions"]
    request = gb.build_decision_request(task)
    assert request["can_request_review"] is True
    assert request["commands"]["request_review"] == "/factory review t1"

    for other in ({**task, "workflow_template_id": "feature-slice"}, {**task, "pr_url": None}):
        assert "request_review" not in boards.enrich_task_queue_state([other])[0]["available_actions"]
        assert "can_request_review" not in (gb.build_decision_request(other) or {})


@pytest.mark.parametrize("status", ["blocked", "triage"])
def test_telegram_review_callback(tmp_path, status):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _card(kb, "repo-onboarding", status=status)
    _lines, buttons = telegram_ui._attention_card_html_and_buttons(
        {"task_id": card["id"]}, board=card["board"], src="att", page=0, total=1,
        extra={"can_request_review": True},
    )
    data = next(b["callback_data"] for row in buttons for b in row if b["text"] == "🔍 Enviar p/ Review")
    outcome = telegram_ui.handle_callback_data(ctx, data)
    assert "enviado para review" in outcome.toast
    assert (card["status"], card["assignee"]) == ("review", "reviewer")


@pytest.mark.parametrize("status", ["blocked", "triage"])
def test_adapter_request_review_from_blocked_and_triage(tmp_path, monkeypatch, status):
    conn = sqlite3.connect(":memory:")
    conn.row_factory = sqlite3.Row
    conn.execute(
        "CREATE TABLE tasks (id TEXT PRIMARY KEY, title TEXT, status TEXT, assignee TEXT, priority INTEGER, "
        "workspace_path TEXT, current_run_id INTEGER, claim_lock TEXT, claim_expires INTEGER, worker_pid INTEGER, "
        "consecutive_failures INTEGER, last_failure_error TEXT, block_kind TEXT, block_recurrences INTEGER)"
    )
    conn.execute(
        "INSERT INTO tasks (id, title, status, assignee, block_kind, block_recurrences) "
        "VALUES ('t1', 'Onboard', ?, 'engineer', 'needs_input', 2)",
        (status,),
    )

    @contextmanager
    def _context(*_args, **_kwargs):
        yield conn

    def _request_review(c, tid, *, reviewer, **_kw):
        cur = c.execute("UPDATE tasks SET status = 'review', assignee = ? WHERE id = ? AND status = 'ready'", (reviewer, tid))
        return cur.rowcount == 1, None

    kanban_db = types.ModuleType("hermes_cli.kanban_db")
    kanban_db.DEFAULT_BOARD = "default"
    kanban_db.get_current_board = lambda: "default"
    kanban_db.init_db = lambda board=None: None
    kanban_db.write_txn = _context
    kanban_db.get_task = lambda c, tid: types.SimpleNamespace(
        **dict(c.execute("SELECT * FROM tasks WHERE id = ?", (tid,)).fetchone())
    )
    kanban_db.unblock_task = lambda c, tid: bool(c.execute("UPDATE tasks SET status = 'ready' WHERE id = ?", (tid,)))
    kanban_db.request_review = _request_review
    connect = types.ModuleType("hermes_cli.kanban_db_connect")
    connect.connect_closing = _context
    package = types.ModuleType("hermes_cli")
    package.kanban_db = kanban_db
    package.kanban_db_connect = connect
    for name, module in (("hermes_cli", package), ("hermes_cli.kanban_db", kanban_db),
                         ("hermes_cli.kanban_db_connect", connect)):
        monkeypatch.setitem(sys.modules, name, module)

    res = boards._HermesKanbanAdapter(tmp_path).transition_card(task_id="t1", action="request_review")
    assert (res["card"]["status"], res["card"]["assignee"]) == ("review", "reviewer")
