"""Regression tests for Forgejo PR acceptance, completion_contract normalization, killed Woodpecker checks, and blocker classification."""
from __future__ import annotations

import sqlite3
import sys
import types
from contextlib import contextmanager
from pathlib import Path

import pytest

FACTORY = Path(__file__).resolve().parents[1]
if str(FACTORY) not in sys.path:
    sys.path.insert(0, str(FACTORY))

from plugin import boards as plugin_boards  # noqa: E402
from plugin import factory_platform as fp  # noqa: E402
from plugin import gates_and_blockers as gb  # noqa: E402
from plugin import guards  # noqa: E402
from plugin.forge import ForgeError, ForgejoClient  # noqa: E402

REPO_SLUG = "example-org/sample-app"
PR_URL = f"https://forge.internal.example/{REPO_SLUG}/pulls/7"
HEAD_SHA = "a1b2c3d4" * 5


# ------------------------------------------------------------------ runtime detection


@pytest.mark.parametrize(
    ("prov", "forgejo_url", "expected"),
    [
        ("forgejo", "", True),
        ("FORGEJO", "", True),
        ("github", "https://forge.internal.example", False),
        ("GITHUB", "", False),
        ("", "https://forge.internal.example", True),
        ("", "", False),
    ],
)
def test_is_forgejo_runtime_matrix(monkeypatch, prov, forgejo_url, expected):
    if prov:
        monkeypatch.setenv("AITOWN_FORGE_PROVIDER", prov)
    else:
        monkeypatch.delenv("AITOWN_FORGE_PROVIDER", raising=False)
    if forgejo_url:
        monkeypatch.setenv("AITOWN_FORGEJO_URL", forgejo_url)
    else:
        monkeypatch.delenv("AITOWN_FORGEJO_URL", raising=False)
    assert fp.is_forgejo_runtime() is expected


# ------------------------------------------------------------------ fake kanban_db fixture


def _install_fake_kanban(monkeypatch, tmp_path: Path):
    db_file = tmp_path / "boards" / "sample" / "kanban.db"
    db_file.parent.mkdir(parents=True, exist_ok=True)
    conns: dict[str, sqlite3.Connection] = {}

    def _get_conn(board: str) -> sqlite3.Connection:
        if board not in conns:
            path = tmp_path / "boards" / board / "kanban.db"
            path.parent.mkdir(parents=True, exist_ok=True)
            c = sqlite3.connect(str(path))
            c.row_factory = sqlite3.Row
            c.executescript(
                """
                CREATE TABLE tasks (
                    id TEXT PRIMARY KEY,
                    title TEXT,
                    body TEXT,
                    status TEXT,
                    assignee TEXT,
                    priority INTEGER DEFAULT 1,
                    created_by TEXT,
                    created_at INTEGER DEFAULT 100,
                    current_run_id INTEGER,
                    claim_lock TEXT,
                    claim_expires INTEGER,
                    worker_pid INTEGER,
                    consecutive_failures INTEGER DEFAULT 0,
                    last_failure_error TEXT,
                    block_kind TEXT,
                    block_recurrences INTEGER DEFAULT 0,
                    workspace_path TEXT,
                    completion_contract TEXT,
                    workflow_template_id TEXT,
                    goal_mode INTEGER DEFAULT 0,
                    goal_max_turns INTEGER,
                    current_step_key TEXT,
                    idempotency_key TEXT,
                    workspace_kind TEXT
                );
                CREATE TABLE task_links (parent_id TEXT, child_id TEXT);
                CREATE TABLE task_comments (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    task_id TEXT,
                    author TEXT,
                    body TEXT,
                    created_at INTEGER
                );
                CREATE TABLE task_runs (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    task_id TEXT,
                    summary TEXT,
                    metadata TEXT
                );
                CREATE TABLE task_events (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    task_id TEXT,
                    run_id INTEGER,
                    kind TEXT,
                    payload TEXT,
                    created_at INTEGER
                );
                """
            )
            c.commit()
            conns[board] = c
        return conns[board]

    seq = {"n": 0}
    fake_kb = types.ModuleType("hermes_cli.kanban_db")
    fake_kb.DEFAULT_BOARD = "default"
    fake_kb.get_current_board = lambda: "sample"
    fake_kb.board_exists = lambda b: b in {"sample", "factory"}
    fake_kb.init_db = lambda board=None: _get_conn(board or "sample")
    fake_kb.recompute_ready = lambda _c: 0
    fake_kb.assign_task = lambda c, tid, who: (c.execute("UPDATE tasks SET assignee=? WHERE id=?", (who, tid)), True)[1]
    fake_kb.add_comment = lambda c, tid, author, body: c.execute(
        "INSERT INTO task_comments (task_id, author, body, created_at) VALUES (?, ?, ?, 200)",
        (tid, author, body),
    )

    @contextmanager
    def _write_txn(c):
        yield
        c.commit()

    def _create_task(
        c,
        *,
        board=None,
        title="",
        body=None,
        assignee=None,
        created_by=None,
        priority=1,
        parents=(),
        triage=False,
        idempotency_key=None,
        workspace_kind=None,
        completion_contract=None,
        workflow_template_id=None,
        goal_mode=False,
        goal_max_turns=None,
        current_step_key=None,
    ):
        seq["n"] += 1
        tid = f"t_{seq['n']}"
        status = "triage" if triage else "ready"
        c.execute(
            "INSERT INTO tasks (id, title, body, status, assignee, priority, created_by, "
            "completion_contract, workflow_template_id, goal_mode, goal_max_turns, current_step_key, "
            "idempotency_key, workspace_kind) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
            (
                tid,
                title,
                body,
                status,
                assignee,
                priority,
                created_by,
                completion_contract,
                workflow_template_id,
                int(bool(goal_mode)),
                goal_max_turns,
                current_step_key,
                idempotency_key,
                workspace_kind,
            ),
        )
        c.commit()
        return tid

    def _get_task(c, tid):
        row = c.execute("SELECT * FROM tasks WHERE id = ?", (tid,)).fetchone()
        return types.SimpleNamespace(**dict(row)) if row else None

    def _complete_task(c, tid, **_kw):
        row = c.execute("SELECT completion_contract FROM tasks WHERE id = ?", (tid,)).fetchone()
        # Mimic upstream Hermes v1.0.0: any non-`local-only` completion_contract fails without GitHub published_pr.
        cc = row["completion_contract"] if row else None
        if cc and cc != "local-only":
            return False
        c.execute("UPDATE tasks SET status = 'done' WHERE id = ?", (tid,))
        c.commit()
        return True

    def _unblock_task(c, tid):
        c.execute("UPDATE tasks SET status = 'ready' WHERE id = ?", (tid,))
        c.commit()
        return True

    def _promote_task(c, tid, **_kw):
        c.execute("UPDATE tasks SET status = 'ready' WHERE id = ?", (tid,))
        c.commit()
        return True, "ok"

    def _request_review(c, tid, reviewer="reviewer", **_kw):
        c.execute("UPDATE tasks SET status = 'review', assignee = ? WHERE id = ?", (reviewer, tid))
        c.commit()
        return True, None

    fake_kb.write_txn = _write_txn
    fake_kb.create_task = _create_task
    fake_kb.get_task = _get_task
    fake_kb.complete_task = _complete_task
    fake_kb.unblock_task = _unblock_task
    fake_kb.promote_task = _promote_task
    fake_kb.request_review = _request_review

    fake_conn = types.ModuleType("hermes_cli.kanban_db_connect")

    @contextmanager
    def _connect_closing(board=None):
        yield _get_conn(board or "sample")

    fake_conn.connect_closing = _connect_closing

    fake_pkg = types.ModuleType("hermes_cli")
    fake_pkg.kanban_db = fake_kb
    fake_pkg.kanban_db_connect = fake_conn
    monkeypatch.setitem(sys.modules, "hermes_cli", fake_pkg)
    monkeypatch.setitem(sys.modules, "hermes_cli.kanban_db", fake_kb)
    monkeypatch.setitem(sys.modules, "hermes_cli.kanban_db_connect", fake_conn)
    return _get_conn


# ------------------------------------------------------------------ adapter tests


def test_adapter_create_card_forgejo_vs_github(monkeypatch, tmp_path):
    get_conn = _install_fake_kanban(monkeypatch, tmp_path)
    adapter = plugin_boards._HermesKanbanAdapter(tmp_path)

    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "forgejo")
    created_fj = adapter.create_card(
        title="Forgejo task",
        body="Implement feature",
        assignee="engineer",
        repo=REPO_SLUG,
        board="sample",
        idempotency_key="k1",
    )
    row_fj = get_conn("sample").execute("SELECT body, completion_contract FROM tasks WHERE id=?", (created_fj["id"],)).fetchone()
    assert row_fj["completion_contract"] == "local-only"
    assert f"Repo: {REPO_SLUG}" in row_fj["body"]
    assert created_fj["repo"] == REPO_SLUG

    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "github")
    created_gh = adapter.create_card(
        title="GitHub task",
        body="Implement feature",
        assignee="engineer",
        repo=REPO_SLUG,
        board="sample",
        idempotency_key="k2",
    )
    row_gh = get_conn("sample").execute("SELECT body, completion_contract FROM tasks WHERE id=?", (created_gh["id"],)).fetchone()
    assert row_gh["completion_contract"] == REPO_SLUG
    assert "Repo:" not in row_gh["body"]


@pytest.mark.parametrize("action", ["complete", "approve_gate", "unblock", "request_review", "promote"])
def test_adapter_transition_card_normalizes_legacy_forgejo_contract(monkeypatch, tmp_path, action):
    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "forgejo")
    get_conn = _install_fake_kanban(monkeypatch, tmp_path)
    conn = get_conn("sample")
    init_status = "triage" if action == "promote" else "blocked"
    conn.execute(
        "INSERT INTO tasks (id, title, body, status, assignee, completion_contract) VALUES (?, ?, ?, ?, ?, ?)",
        ("t_leg", "Legacy", "Legacy description", init_status, "engineer", REPO_SLUG),
    )
    conn.commit()

    adapter = plugin_boards._HermesKanbanAdapter(tmp_path)
    res = adapter.transition_card(
        task_id="t_leg",
        action=action,
        board="sample",
        repo=REPO_SLUG if action == "promote" else None,
        note="proceed",
    )
    row = conn.execute("SELECT body, completion_contract, status FROM tasks WHERE id='t_leg'").fetchone()
    assert row["completion_contract"] == "local-only"
    assert f"Repo: {REPO_SLUG}" in row["body"]
    if action in {"complete", "approve_gate"}:
        assert res["card"]["status"] == "done"
        assert row["status"] == "done"


def test_adapter_normalize_forgejo_contracts_scope(monkeypatch, tmp_path):
    get_conn = _install_fake_kanban(monkeypatch, tmp_path)
    sample = get_conn("sample")
    sample.executemany(
        "INSERT INTO tasks (id, title, body, status, assignee, completion_contract) VALUES (?, ?, ?, ?, ?, ?)",
        [
            ("t_open", "Open", "Body text", "blocked", "reviewer", REPO_SLUG),
            ("t_done", "Done", "Body text", "done", "engineer", REPO_SLUG),
            ("t_arch", "Archived", "Body text", "archived", "engineer", REPO_SLUG),
        ],
    )
    sample.commit()
    factory = get_conn("factory")
    factory.execute(
        "INSERT INTO tasks (id, title, body, status, assignee, completion_contract) VALUES (?, ?, ?, ?, ?, ?)",
        ("t_fac", "DF — defect", "Defect body", "triage", "architect-lead", REPO_SLUG),
    )
    factory.commit()

    adapter = plugin_boards._HermesKanbanAdapter(tmp_path)

    # No-op on GitHub runtime
    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "github")
    assert adapter.normalize_forgejo_contracts(board="sample") == 0
    assert sample.execute("SELECT completion_contract FROM tasks WHERE id='t_open'").fetchone()["completion_contract"] == REPO_SLUG

    # Heals only open non-factory Forgejo cards without altering status/assignee/comments
    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "forgejo")
    assert adapter.normalize_forgejo_contracts(board="sample") == 1
    assert adapter.normalize_forgejo_contracts(board="factory") == 0

    open_row = sample.execute("SELECT status, assignee, body, completion_contract FROM tasks WHERE id='t_open'").fetchone()
    assert open_row["status"] == "blocked"
    assert open_row["assignee"] == "reviewer"
    assert open_row["completion_contract"] == "local-only"
    assert f"Repo: {REPO_SLUG}" in open_row["body"]
    assert sample.execute("SELECT count(*) FROM task_comments WHERE task_id='t_open'").fetchone()[0] == 0
    assert sample.execute("SELECT completion_contract FROM tasks WHERE id='t_done'").fetchone()["completion_contract"] == REPO_SLUG
    assert sample.execute("SELECT completion_contract FROM tasks WHERE id='t_arch'").fetchone()["completion_contract"] == REPO_SLUG
    assert factory.execute("SELECT completion_contract FROM tasks WHERE id='t_fac'").fetchone()["completion_contract"] == REPO_SLUG


# ------------------------------------------------------------------ guards tests


def test_guard_kanban_create_forgejo_rewrite(monkeypatch, tmp_path):
    monkeypatch.setenv("HERMES_HOME", str(tmp_path))
    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "forgejo")
    # Invalid repo is still blocked
    blocked = guards.check_tool_call(
        "kanban_create",
        {"title": "Bad", "assignee": "engineer", "body": "no repo here", "completion_contract": "local-only"},
        profile="architect-lead",
    )
    assert blocked and blocked["action"] == "block"

    # Valid completion_contract is rewritten to local-only with Repo: preserved in body
    mod = guards.check_tool_call(
        "kanban_create",
        {"title": "Good", "assignee": "engineer", "body": "Implement feature", "completion_contract": REPO_SLUG},
        profile="architect-lead",
    )
    assert mod and mod["action"] == "modify"
    assert mod["args"]["completion_contract"] == "local-only"
    assert f"Repo: {REPO_SLUG}" in mod["args"]["body"]

    # Non-Forgejo runtime leaves completion_contract untouched
    monkeypatch.delenv("AITOWN_FORGE_PROVIDER", raising=False)
    monkeypatch.delenv("AITOWN_FORGEJO_URL", raising=False)
    untouched = guards.check_tool_call(
        "kanban_create",
        {"title": "Good", "assignee": "engineer", "body": "Implement feature", "completion_contract": REPO_SLUG},
        profile="architect-lead",
    )
    assert untouched is None


def _make_guard_db(
    tmp_path: Path,
    *,
    board: str = "sample",
    task_id: str = "t_card",
    body: str = f"Repo: {REPO_SLUG}\nImplement feature",
    template_id: str | None = "feature-slice",
    completion_contract: str = "local-only",
    comments: tuple[str, ...] = (),
    runs: tuple[tuple[str, str], ...] = (),
) -> Path:
    db_path = tmp_path / "boards" / board / "kanban.db"
    db_path.parent.mkdir(parents=True, exist_ok=True)
    conn = sqlite3.connect(str(db_path))
    conn.executescript(
        """
        CREATE TABLE tasks (
            id TEXT PRIMARY KEY,
            body TEXT,
            workflow_template_id TEXT,
            completion_contract TEXT,
            status TEXT,
            assignee TEXT
        );
        CREATE TABLE task_comments (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            task_id TEXT,
            body TEXT,
            created_at INTEGER
        );
        CREATE TABLE task_runs (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            task_id TEXT,
            summary TEXT,
            metadata TEXT
        );
        """
    )
    conn.execute(
        "INSERT INTO tasks VALUES (?, ?, ?, ?, 'review', 'reviewer')",
        (task_id, body, template_id, completion_contract),
    )
    for idx, c in enumerate(comments, 1):
        conn.execute("INSERT INTO task_comments (task_id, body, created_at) VALUES (?, ?, ?)", (task_id, c, idx))
    for summary, meta in runs:
        conn.execute("INSERT INTO task_runs (task_id, summary, metadata) VALUES (?, ?, ?)", (task_id, summary, meta))
    conn.commit()
    conn.close()
    return db_path


def _ci_green() -> dict:
    return {
        "all_green": True,
        "failing": [],
        "pending": [],
        "checks": [
            {
                "name": "woodpecker/#1",
                "status": "completed",
                "conclusion": "success",
                "workflows": [
                    {"name": "security", "state": "success", "steps": [{"name": "secret-scan", "state": "success"}]},
                ],
            }
        ],
        "failed_steps": [],
    }


def _ci_baseline_red_secret_green() -> dict:
    return {
        "all_green": False,
        "failing": ["ci/woodpecker/pr/ci", "ci/woodpecker/pr/security"],
        "pending": [],
        "checks": [
            {
                "name": "woodpecker/#4",
                "status": "completed",
                "conclusion": "skipped",
                "workflows": [
                    {"name": "ci", "state": "killed", "steps": [{"name": "build-and-test", "state": "killed"}]},
                    {
                        "name": "security",
                        "state": "failure",
                        "steps": [
                            {"name": "secret-scan", "state": "success"},
                            {"name": "fs-scan", "state": "failure"},
                        ],
                    },
                ],
            }
        ],
        "failed_steps": [
            {"workflow": "ci", "step": "build-and-test", "state": "killed"},
            {"workflow": "security", "step": "fs-scan", "state": "failure"},
        ],
    }


def test_guard_kanban_complete_forgejo_gate(monkeypatch, tmp_path):
    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "forgejo")
    monkeypatch.setenv("HERMES_HOME", str(tmp_path))

    # 1. Missing PR URL -> blocked
    db = _make_guard_db(tmp_path / "case1")
    monkeypatch.setenv("HERMES_KANBAN_DB", str(db))
    monkeypatch.setenv("HERMES_KANBAN_TASK", "t_card")
    res = guards.check_tool_call("kanban_complete", {"summary": "done"}, profile="reviewer")
    assert res and res["action"] == "block" and "nenhum PR publicado" in res["message"]

    # 2. Closed unmerged PR -> blocked
    monkeypatch.setattr(fp, "pr_info", lambda r, n: {"state": "closed", "merged": False, "head_sha": HEAD_SHA})
    res = guards.check_tool_call("kanban_complete", {"summary": f"PR {PR_URL}"}, profile="reviewer")
    assert res and res["action"] == "block" and "fechado sem merge" in res["message"]

    # 3. Merged PR -> allowed
    monkeypatch.setattr(fp, "pr_info", lambda r, n: {"state": "closed", "merged": True, "head_sha": HEAD_SHA})
    assert guards.check_tool_call("kanban_complete", {"summary": f"PR {PR_URL}"}, profile="reviewer") is None

    # 4. Forgejo API error -> pr acceptance infra block
    def _boom(*_a, **_kw):
        raise ForgeError("503 upstream down")

    monkeypatch.setattr(fp, "pr_info", _boom)
    res = guards.check_tool_call("kanban_complete", {"summary": f"PR {PR_URL}"}, profile="reviewer")
    assert res and res["action"] == "block" and "pr acceptance infra" in res["message"]

    # 5. Open PR + standard track failing/pending/all_green
    monkeypatch.setattr(fp, "pr_info", lambda r, n: {"state": "open", "merged": False, "head_sha": HEAD_SHA})
    monkeypatch.setattr(fp, "ci_status", lambda r, ref, include_logs=False: {"all_green": False, "failing": [], "pending": ["ci/unit"], "checks": [{"name": "ci/unit", "conclusion": None}], "failed_steps": []})
    res = guards.check_tool_call("kanban_complete", {"summary": f"PR {PR_URL}"}, profile="reviewer")
    assert res and res["action"] == "block" and "pendentes" in res["message"]

    monkeypatch.setattr(fp, "ci_status", lambda r, ref, include_logs=False: {"all_green": False, "failing": ["ci/unit"], "pending": [], "checks": [{"name": "ci/unit", "conclusion": "failure"}], "failed_steps": [{"workflow": "ci", "step": "unit", "state": "failure"}]})
    res = guards.check_tool_call("kanban_complete", {"summary": f"PR {PR_URL}"}, profile="reviewer")
    assert res and res["action"] == "block" and "falhando" in res["message"]

    monkeypatch.setattr(fp, "ci_status", lambda r, ref, include_logs=False: _ci_green())
    assert guards.check_tool_call("kanban_complete", {"summary": f"PR {PR_URL}"}, profile="reviewer") is None

    # 6. Secret-scan failure is ALWAYS blocked, even on repo-onboarding / baseline-remediation
    for tpl in ("repo-onboarding", "baseline-remediation"):
        db_b = _make_guard_db(tmp_path / f"sec_{tpl}", template_id=tpl, comments=(f"Draft {PR_URL}",))
        monkeypatch.setenv("HERMES_KANBAN_DB", str(db_b))
        monkeypatch.setattr(
            fp,
            "ci_status",
            lambda r, ref, include_logs=False: {
                "all_green": False,
                "failing": ["ci/woodpecker/pr/security"],
                "pending": [],
                "checks": [{"name": "woodpecker/#1", "conclusion": "failure", "workflows": [{"name": "security", "state": "failure", "steps": [{"name": "secret-scan", "state": "failure"}]}]}],
                "failed_steps": [{"workflow": "security", "step": "secret-scan", "state": "failure"}],
            },
        )
        res = guards.check_tool_call("kanban_complete", {"summary": "approve"}, profile="reviewer")
        assert res and res["action"] == "block" and "secret-scan/gitleaks" in res["message"]

        # Baseline-red with secret-scan confirmed green -> allowed
        monkeypatch.setattr(fp, "ci_status", lambda r, ref, include_logs=False: _ci_baseline_red_secret_green())
        assert guards.check_tool_call("kanban_complete", {"summary": "approve-recommendation"}, profile="reviewer") is None

        # Pending checks without confirmed green secret-scan -> blocked
        monkeypatch.setattr(
            fp,
            "ci_status",
            lambda r, ref, include_logs=False: {"all_green": False, "failing": [], "pending": ["security"], "checks": [{"name": "security", "conclusion": None}], "failed_steps": []},
        )
        res = guards.check_tool_call("kanban_complete", {"summary": "approve"}, profile="reviewer")
        assert res and res["action"] == "block" and "secret-scan ainda não concluído" in res["message"]

        # Zero checks + woodpecker_active=False -> blocked with ci_repo_not_activated
        monkeypatch.setattr(
            fp,
            "ci_status",
            lambda r, ref, include_logs=False: {"all_green": False, "failing": [], "pending": [], "checks": [], "woodpecker_active": False, "failed_steps": []},
        )
        res = guards.check_tool_call("kanban_complete", {"summary": "approve"}, profile="reviewer")
        assert res and res["action"] == "block" and "ci_repo_not_activated" in res["message"]

    # 7. Skips architect-lead, factory board, and non-repo cards
    assert guards.check_tool_call("kanban_complete", {"summary": "done"}, profile="architect-lead") is None

    db_fac = _make_guard_db(tmp_path / "fac", board="factory")
    monkeypatch.setenv("HERMES_KANBAN_DB", str(db_fac))
    assert guards.check_tool_call("kanban_complete", {"summary": "done"}, profile="reviewer") is None

    db_norepo = _make_guard_db(tmp_path / "norepo", body="Pure local chore", completion_contract="local-only")
    monkeypatch.setenv("HERMES_KANBAN_DB", str(db_norepo))
    assert guards.check_tool_call("kanban_complete", {"summary": "done"}, profile="reviewer") is None


# ------------------------------------------------------------------ Woodpecker killed pipeline fix


def test_woodpecker_killed_pipeline_inspected_without_include_logs():
    def fake_requester(method: str, url: str, headers: dict[str, str]):
        if url.endswith(f"/api/repos/lookup/{REPO_SLUG}"):
            return 200, {"id": 1}
        if url.endswith("/api/repos/1/pipelines?perPage=20"):
            return 200, [{"number": 4, "commit": HEAD_SHA, "status": "killed", "event": "pull_request"}]
        if url.endswith("/api/repos/1/pipelines/4"):
            return 200, {
                "workflows": [
                    {
                        "name": "ci",
                        "state": "killed",
                        "children": [{"id": 11, "name": "build-and-test", "state": "killed", "exit_code": 0, "error": "Canceled"}],
                    },
                    {
                        "name": "security",
                        "state": "failure",
                        "children": [
                            {"id": 21, "name": "secret-scan", "state": "success", "exit_code": 0},
                            {"id": 22, "name": "fs-scan", "state": "failure", "exit_code": 1},
                        ],
                    },
                ]
            }
        if "/logs/" in url:
            return 200, [{"out": "c2NhbiBmYWls"}]
        raise AssertionError(f"unexpected URL: {method} {url}")

    client = ForgejoClient(
        base_url="https://forge.internal.example",
        token="tok",
        woodpecker_url="https://ci.internal.example",
        woodpecker_token="wp_tok",
        requester=fake_requester,
    )
    checks, failed_steps = client._woodpecker_checks(REPO_SLUG, HEAD_SHA, include_logs=False)
    assert len(checks) == 1
    assert checks[0]["conclusion"] == "skipped"
    assert checks[0]["workflows"][1]["steps"][0]["name"] == "secret-scan"
    assert any(s["workflow"] == "security" and s["step"] == "fs-scan" for s in failed_steps)
    ci_res = {
        "failing": ["ci/woodpecker/pr/ci", "ci/woodpecker/pr/security"],
        "checks": checks,
        "failed_steps": failed_steps,
    }
    assert gb._has_secret_scan_failure(ci_res) is False


# ------------------------------------------------------------------ blocker taxonomy & readiness


def test_blocker_taxonomy_llm_provider_auth_and_pr_acceptance_contract():
    auth_tax = gb.classify_blocker({
        "status": "blocked",
        "assignee": "reviewer",
        "last_failure_error": "ProviderNotConfiguredError: Provider 'google-ai-ultra' is set in config.yaml but no usable credentials were found.",
    })
    assert auth_tax["category"] == "needs_credential"
    assert auth_tax["cause"] == "llm_provider_auth"
    assert auth_tax["scope"] == "factory"
    assert "hub-credential-gateway" in auth_tax["next_action"]
    assert "openai-codex" in auth_tax["next_action"]

    pr_tax = gb.classify_blocker({
        "status": "blocked",
        "assignee": "reviewer",
        "last_failure_error": "PR acceptance missing: Supply metadata.published_pr matching the persisted completion contract.",
    })
    assert pr_tax["category"] == "needs_capability"
    assert pr_tax["cause"] == "pr_acceptance_contract"
    assert pr_tax["scope"] == "factory"


def test_readiness_missing_ignores_local_only_contract(tmp_path):
    seen: list[str | None] = []

    def fake_eval(**kwargs):
        seen.append(kwargs.get("repo"))
        return {"readiness": {"missing": []}}

    ctx = types.SimpleNamespace(hermes_root=tmp_path)
    gb._readiness_missing(
        ctx,
        {"title": "T", "body": f"Repo: {REPO_SLUG}", "assignee": "engineer", "completion_contract": "local-only", "repo": REPO_SLUG},
        caps={},
        evaluate_fn=fake_eval,
    )
    assert seen == [REPO_SLUG]


def test_guard_infers_baseline_track_when_template_id_null_and_blocks_worker_created(monkeypatch, tmp_path):
    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "forgejo")
    monkeypatch.setattr(fp, "pr_info", lambda r, n: {"state": "open", "merged": False, "head_sha": HEAD_SHA})
    monkeypatch.setattr(fp, "ci_status", lambda r, ref, include_logs=False: _ci_baseline_red_secret_green())

    def _make_rich_db(subdir: str, *, title: str, body: str, created_by: str) -> Path:
        db_path = tmp_path / subdir / "boards" / "demo" / "kanban.db"
        db_path.parent.mkdir(parents=True, exist_ok=True)
        conn = sqlite3.connect(str(db_path))
        conn.executescript(
            """
            CREATE TABLE tasks (
                id TEXT PRIMARY KEY, title TEXT, body TEXT, created_by TEXT,
                workflow_template_id TEXT, completion_contract TEXT, status TEXT, assignee TEXT
            );
            CREATE TABLE task_comments (id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT, body TEXT, created_at INTEGER);
            CREATE TABLE task_runs (id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT, summary TEXT, metadata TEXT);
            """
        )
        conn.execute(
            "INSERT INTO tasks VALUES ('t_card', ?, ?, ?, NULL, 'local-only', 'review', 'reviewer')",
            (title, body, created_by),
        )
        conn.execute("INSERT INTO task_comments (task_id, body, created_at) VALUES ('t_card', ?, 1)", (f"Draft {PR_URL}",))
        conn.commit()
        conn.close()
        return db_path

    # Lead-created Track: repo-onboarding -> baseline-red accepted (secret-scan green)
    monkeypatch.setenv("HERMES_HOME", str(tmp_path))
    monkeypatch.setenv("HERMES_KANBAN_TASK", "t_card")
    monkeypatch.setenv("HERMES_KANBAN_DB", str(_make_rich_db(
        "lead_track", title="Setup", body=f"Repo: {REPO_SLUG}\nTrack: repo-onboarding", created_by="architect-lead"
    )))
    assert guards.check_tool_call("kanban_complete", {"summary": "approve-recommendation"}, profile="reviewer") is None

    # Lead-created Baseline Remediation title -> baseline-red accepted
    monkeypatch.setenv("HERMES_KANBAN_DB", str(_make_rich_db(
        "lead_title", title="Baseline Remediation: update packages", body=f"Repo: {REPO_SLUG}", created_by="operator"
    )))
    assert guards.check_tool_call("kanban_complete", {"summary": "approve-recommendation"}, profile="reviewer") is None

    # Worker-created card declaring Track: repo-onboarding -> NOT exempted
    monkeypatch.setenv("HERMES_KANBAN_DB", str(_make_rich_db(
        "worker_spoof", title="Onboarding: spoof", body=f"Repo: {REPO_SLUG}\nTrack: repo-onboarding", created_by="engineer"
    )))
    res = guards.check_tool_call("kanban_complete", {"summary": "approve"}, profile="reviewer")
    assert res and res["action"] == "block" and "falhando" in res["message"]

    # Non-baseline Lead card -> NOT exempted
    monkeypatch.setenv("HERMES_KANBAN_DB", str(_make_rich_db(
        "non_baseline", title="Feature: add button", body=f"Repo: {REPO_SLUG}\nTrack: feature-slice", created_by="architect-lead"
    )))
    res = guards.check_tool_call("kanban_complete", {"summary": "approve"}, profile="reviewer")
    assert res and res["action"] == "block" and "falhando" in res["message"]
