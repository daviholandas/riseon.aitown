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
        assert card["goal_mode"] is False, template_id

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


def _install_sqlite_kanban_stub(monkeypatch, conn):
    @contextmanager
    def _context(*_args, **_kwargs):
        yield conn

    def _row_to_ns(row):
        return types.SimpleNamespace(**dict(row)) if row is not None else None

    kanban_db = types.ModuleType("hermes_cli.kanban_db")
    kanban_db.DEFAULT_BOARD = "default"
    kanban_db.get_current_board = lambda: "default"
    kanban_db.board_exists = lambda slug: True
    kanban_db.init_db = lambda board=None: None
    kanban_db.write_txn = _context
    kanban_db.list_tasks = lambda c, include_archived=False: [
        _row_to_ns(r) for r in c.execute("SELECT * FROM tasks").fetchall()
    ]
    kanban_db.get_task = lambda c, tid: _row_to_ns(
        c.execute("SELECT * FROM tasks WHERE id = ?", (tid,)).fetchone()
    )
    kanban_db.board_stats = lambda c: {"by_status": {}}

    connect = types.ModuleType("hermes_cli.kanban_db_connect")
    connect.connect_closing = _context
    package = types.ModuleType("hermes_cli")
    package.kanban_db = kanban_db
    package.kanban_db_connect = connect
    for name, module in (
        ("hermes_cli", package),
        ("hermes_cli.kanban_db", kanban_db),
        ("hermes_cli.kanban_db_connect", connect),
    ):
        monkeypatch.setitem(sys.modules, name, module)


def test_adapter_recovers_pr_url_from_older_runs_and_comments(tmp_path, monkeypatch):
    conn = sqlite3.connect(":memory:")
    conn.row_factory = sqlite3.Row
    conn.executescript(
        """
        CREATE TABLE tasks (
            id TEXT PRIMARY KEY, title TEXT, body TEXT, status TEXT, assignee TEXT, priority INTEGER,
            parents TEXT, block_kind TEXT, block_recurrences INTEGER, blocked_reason TEXT,
            last_failure_error TEXT, created_at INTEGER, updated_at INTEGER, branch_name TEXT,
            workspace_path TEXT, completion_contract TEXT, goal_mode INTEGER, goal_max_turns INTEGER,
            workflow_template_id TEXT, current_step_key TEXT, completed_at INTEGER
        );
        CREATE TABLE task_links (parent_id TEXT, child_id TEXT);
        CREATE TABLE task_runs (
            id INTEGER PRIMARY KEY, task_id TEXT, profile TEXT, step_key TEXT, status TEXT,
            outcome TEXT, summary TEXT, error TEXT, started_at INTEGER, ended_at INTEGER,
            worker_pid INTEGER, metadata TEXT
        );
        CREATE TABLE task_events (
            id INTEGER PRIMARY KEY, task_id TEXT, run_id INTEGER, kind TEXT, payload TEXT, created_at INTEGER
        );
        CREATE TABLE task_comments (
            id INTEGER PRIMARY KEY, task_id TEXT, author TEXT, body TEXT, created_at INTEGER
        );
        """
    )
    # Card 1: PR URL exists only in an older run (#1); newest run (#2) only mentions "Draft PR #42".
    conn.execute(
        "INSERT INTO tasks (id, title, body, status, assignee, priority, block_kind, block_recurrences, "
        "created_at, workflow_template_id, current_step_key, goal_mode) "
        "VALUES ('t_run', 'Onboard run', 'Repo: example-org/demo-app', 'triage', 'engineer', 2, "
        "'needs_input', 2, 100, 'repo-onboarding', 'onboard', 1)"
    )
    conn.execute(
        "INSERT INTO task_runs (id, task_id, profile, status, outcome, summary, started_at, ended_at) "
        "VALUES (1, 't_run', 'engineer', 'blocked', 'blocked', ?, 100, 110)",
        (f"Draft PR {PR_URL} waiting.",),
    )
    conn.execute(
        "INSERT INTO task_runs (id, task_id, profile, status, outcome, summary, started_at, ended_at) "
        "VALUES (2, 't_run', 'engineer', 'blocked', 'blocked', 'Draft PR #42 blocked by judge.', 200, 210)"
    )

    # Card 2: PR URL exists only in an older comment (>5 comments ago, past char 500).
    conn.execute(
        "INSERT INTO tasks (id, title, body, status, assignee, priority, block_kind, block_recurrences, "
        "created_at, workflow_template_id, current_step_key, goal_mode) "
        "VALUES ('t_cmt', 'Onboard cmt', 'Repo: example-org/demo-app', 'triage', 'engineer', 2, "
        "'needs_input', 2, 100, 'repo-onboarding', 'onboard', 1)"
    )
    conn.execute(
        "INSERT INTO task_comments (id, task_id, author, body, created_at) VALUES (1, 't_cmt', 'engineer', ?, 100)",
        ("x" * 600 + f" {PR_URL} ",),
    )
    for i in range(2, 9):
        conn.execute(
            "INSERT INTO task_comments (id, task_id, author, body, created_at) VALUES (?, 't_cmt', 'engineer', ?, ?)",
            (i, f"Follow-up note {i} mentioning Draft PR #42 only.", 100 + i),
        )

    _install_sqlite_kanban_stub(monkeypatch, conn)
    adapter = boards._HermesKanbanAdapter(tmp_path)

    snap = adapter.snapshot(board="default")
    by_id = {t["id"]: t for t in snap["tasks"]}
    for tid in ("t_run", "t_cmt"):
        row = by_id[tid]
        assert row["pr_url"] == PR_URL
        assert row["decision_request"]["can_request_review"] is True
        enriched = boards.enrich_task_queue_state([row])[0]
        assert "request_review" in enriched["available_actions"]
        detail = adapter.card_detail(task_id=tid, board="default")
        assert detail["card"]["pr_url"] == PR_URL

    # Attention and Telegram queue both expose the 1-tap review action.
    ctx = _make_ctx(tmp_path, kanban=adapter)
    att = cp.get_attention(ctx, board="default")
    needs_by_id = {n["task_id"]: n for n in att["needs_you"]}
    assert needs_by_id["t_run"]["can_request_review"] is True
    assert needs_by_id["t_cmt"]["can_request_review"] is True

    # Merged PR auto-close in meso_loop also finds the recovered pr_url on triage cards.
    merged_seen: list[tuple[str, int]] = []
    kb_fake = FakeKanban()
    ctx_fake = _make_ctx(tmp_path / "fake", kanban=kb_fake)
    t_card = kb_fake.create_card(
        title="Onboard", body="Repo: example-org/demo-app", assignee="engineer",
        repo=REPO_SLUG, workflow_template_id="repo-onboarding",
    )
    t_card["status"] = "triage"
    t_card["pr_url"] = by_id["t_run"]["pr_url"]
    res = meso_loop.process_meso_loop(
        ctx_fake,
        pr_checker=lambda repo, number: merged_seen.append((repo, number)) or {"merged": True},
    )
    assert merged_seen == [(REPO_SLUG, 42)]
    assert len(res["auto_completed_merged"]) == 1 and t_card["status"] == "done"


def test_telegram_queue_view_renders_send_to_review_button(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _card(kb, "repo-onboarding", status="triage")
    _html, buttons = telegram_ui.render_queue_view(ctx, board=card["board"])
    review_btn = next(b for row in buttons for b in row if b["text"] == "🔍 Enviar p/ Review")
    assert review_btn["callback_data"].startswith("aitown:do:rev:")
    outcome = telegram_ui.handle_callback_data(ctx, review_btn["callback_data"])
    assert "enviado para review" in outcome.toast
    assert (card["status"], card["assignee"]) == ("review", "reviewer")


@pytest.mark.parametrize(
    "task,want",
    [
        ({"workflow_template_id": "feature-slice", "title": "Onboarding: app", "body": "Track: repo-onboarding"}, "feature-slice"),
        ({"workflow_template_id": None, "created_by": "architect-lead", "body": "Repo: org/app\nTrack: repo-onboarding"}, "repo-onboarding"),
        ({"workflow_template_id": "", "created_by": "operator", "body": "Trilha: `baseline-remediation`."}, "baseline-remediation"),
        ({"created_by": "architect-lead", "body": "Notes [track=repo-onboarding]"}, "repo-onboarding"),
        ({"created_by": "architect-lead", "title": "Onboarding: Example — baseline-red", "body": "Plain"}, "repo-onboarding"),
        ({"created_by": "architect-lead", "title": "Baseline Remediation: fix CVEs", "body": "Plain"}, "baseline-remediation"),
        ({"created_by": "engineer", "title": "Onboarding: self", "body": "Track: repo-onboarding"}, None),
        ({"created_by": "reviewer", "title": "Baseline Remediation: self", "body": "[track=baseline-remediation]"}, None),
        ({"created_by": "architect-lead", "title": "Regular task", "body": "No track", "comments": [{"body": "Track: repo-onboarding"}]}, None),
    ],
)
def test_resolve_workflow_template_id(task, want):
    assert gb.resolve_workflow_template_id(task) == want


def test_adapter_normalize_task_tracks_heals_only_eligible_open_cards(tmp_path, monkeypatch):
    conn = sqlite3.connect(":memory:")
    conn.row_factory = sqlite3.Row
    conn.executescript(
        """
        CREATE TABLE tasks (
            id TEXT PRIMARY KEY, title TEXT, body TEXT, status TEXT, assignee TEXT,
            created_by TEXT, workflow_template_id TEXT
        );
        INSERT INTO tasks VALUES ('t_lead', 'Onboarding: App', 'Repo: o/r', 'ready', 'engineer', 'architect-lead', NULL);
        INSERT INTO tasks VALUES ('t_tag', 'Fix CVEs', 'Trilha: baseline-remediation', 'todo', 'engineer', 'operator', '');
        INSERT INTO tasks VALUES ('t_worker', 'Onboarding: Spoof', 'Track: repo-onboarding', 'ready', 'engineer', 'engineer', NULL);
        INSERT INTO tasks VALUES ('t_set', 'Onboarding: Explicit', 'Track: repo-onboarding', 'ready', 'engineer', 'architect-lead', 'feature-slice');
        INSERT INTO tasks VALUES ('t_done', 'Onboarding: Old', 'Track: repo-onboarding', 'done', 'engineer', 'architect-lead', NULL);
        """
    )
    _install_sqlite_kanban_stub(monkeypatch, conn)
    adapter = boards._HermesKanbanAdapter(tmp_path)

    assert adapter.normalize_task_tracks(board="factory") == 0
    assert adapter.normalize_task_tracks(board="default") == 2

    rows = {r["id"]: r["workflow_template_id"] for r in conn.execute("SELECT id, workflow_template_id FROM tasks").fetchall()}
    assert rows == {
        "t_lead": "repo-onboarding",
        "t_tag": "baseline-remediation",
        "t_worker": None,
        "t_set": "feature-slice",
        "t_done": None,
    }
