"""Asynchronous meso-loop tests: CI polling, sanitized CI-fix, review-round caps, fresh-context checkpoints, and hooks."""
from __future__ import annotations

import subprocess
import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

import plugin as governance_plugin  # noqa: E402
from plugin import control_panel as cp  # noqa: E402
from plugin import gates_and_blockers as gb  # noqa: E402
from plugin import meso_loop  # noqa: E402
from test_control_panel import FakeKanban, _make_ctx  # noqa: E402

REPO_SLUG = "example-org/demo-app"
SHA1 = "1" * 40
SHA2 = "2" * 40
SHA3 = "3" * 40
SHA4 = "4" * 40


def _seed_ci_pending_card(
    kb: FakeKanban,
    *,
    head_sha: str = SHA1,
    risk_class: str = "routine",
    template_id: str = "routine-fix",
    ci_fix_attempts: int = 0,
    review_rounds: int = 0,
    body: str = f"Repo: {REPO_SLUG}\nFix regression test.",
) -> dict:
    card = kb.create_card(
        title="PR card",
        body=body,
        assignee="engineer",
        repo=REPO_SLUG,
        goal_mode=True,
        goal_max_turns=12,
        workflow_template_id=template_id,
    )
    card["pr_url"] = f"https://github.com/{REPO_SLUG}/pull/42"
    marker = meso_loop.format_meso_comment(
        {
            "state": "ci_pending",
            "repo": REPO_SLUG,
            "pr_number": 42,
            "head_sha": head_sha,
            "ci_fix_attempts": ci_fix_attempts,
            "review_rounds": review_rounds,
            "fresh_context_retries": 0,
            "risk_class": risk_class,
        },
        f"Aguardando CI no head SHA {head_sha}.",
    )
    kb.add_comment(board=card["board"], task_id=card["id"], body=marker, author="engineer")
    return card


def _seed_review_card(kb: FakeKanban, *, template_id="routine-fix") -> dict:
    card = kb.create_card(
        title="Review card", body=f"Repo: {REPO_SLUG}\nSpec: .spec/change.md\nHead {SHA1}",
        assignee="reviewer", repo=REPO_SLUG, workflow_template_id=template_id,
    )
    card["status"] = "review"
    card["pr_url"] = f"https://github.com/{REPO_SLUG}/pull/42"
    return card


def test_enter_ci_pending_parks_then_scheduled_green_returns_to_reviewer(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_review_card(kb)
    pending = meso_loop.enter_ci_pending_if_needed(
        ctx, task_id=card["id"], ci_checker=lambda repo, sha, pr_number=None: {"status": "pending", "head_sha": sha},
        pr_checker=lambda repo, number: {"head_sha": SHA1},
    )
    assert pending["parked"]
    assert card["status"] == "scheduled"
    assert meso_loop.parse_meso_state(card["comments"])["state"] == "ci_pending"

    green = meso_loop.process_meso_loop(
        ctx, ci_checker=lambda repo, sha, pr_number=None: {"status": "success", "head_sha": sha},
        pr_checker=lambda repo, number: {"head_sha": SHA1},
    )
    assert green["sent_to_review"]
    assert card["status"] == "review"
    assert card["assignee"] == "reviewer"
    assert meso_loop.parse_meso_state(card["comments"])["state"] == "review_pending"


def test_enter_ci_pending_failure_dispatches_sanitized_ci_fix(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_review_card(kb)
    secret = "ghp_" + "SecretTokenValueForMesoLoopTest12"
    result = meso_loop.enter_ci_pending_if_needed(
        ctx, task_id=card["id"],
        ci_checker=lambda repo, sha, pr_number=None: {"status": "failed", "head_sha": sha, "logs": secret},
        pr_checker=lambda repo, number: {"head_sha": SHA1},
    )
    assert result["ci_fix_dispatched"]
    assert card["status"] == "ready" and card["assignee"] == "engineer"
    assert secret not in card["comments"][-1]["body"]
    assert "[REDACTED:github_token]" in card["comments"][-1]["body"]


def test_enter_ci_pending_baseline_red_waits_for_checks_or_routes_to_review(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_review_card(kb, template_id="baseline-remediation")
    wait = meso_loop.enter_ci_pending_if_needed(
        ctx, task_id=card["id"],
        ci_checker=lambda repo, sha, pr_number=None: {"status": "failed", "head_sha": sha, "pending": ["secret-scan"]},
        pr_checker=lambda repo, number: {"head_sha": SHA1},
    )
    assert wait["parked"] and card["status"] == "scheduled"

    card["status"] = "review"
    card["comments"] = []
    green_secret_scan = meso_loop.enter_ci_pending_if_needed(
        ctx, task_id=card["id"],
        ci_checker=lambda repo, sha, pr_number=None: {
            "status": "failed", "head_sha": sha, "failing": ["unit-tests"],
            "failed_steps": [{"workflow": "ci", "step": "unit-tests", "state": "failure"}],
            "checks": [{"name": "secret-scan", "conclusion": "success"}],
        },
        pr_checker=lambda repo, number: {"head_sha": SHA1},
    )
    assert green_secret_scan["ready_for_review"]
    assert card["status"] == "review"
    assert meso_loop.parse_meso_state(card["comments"])["state"] == "review_pending"


def test_enter_ci_pending_unactivated_repo_blocks_with_explicit_reason(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_review_card(kb)
    result = meso_loop.enter_ci_pending_if_needed(
        ctx, task_id=card["id"],
        ci_checker=lambda repo, sha, pr_number=None: {
            "status": "pending", "head_sha": sha, "woodpecker_active": False, "checks": [],
        },
        pr_checker=lambda repo, number: {"head_sha": SHA1},
    )
    assert result["escalated"][0]["reason"] == "ci_repo_not_activated"
    assert card["status"] == "blocked"
    assert "ci_repo_not_activated" in card["comments"][-1]["body"]


def test_scheduled_ci_pending_card_with_merged_pr_auto_completes(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_review_card(kb)
    meso_loop._park_ci_pending(
        ctx, kb, card["board"], card,
        note=meso_loop.format_meso_comment({"state": "ci_pending", "repo": REPO_SLUG, "pr_number": 42, "head_sha": SHA1}),
    )
    result = meso_loop.process_meso_loop(
        ctx,
        ci_checker=lambda repo, sha, pr_number=None: pytest.fail("merged PR should not poll CI"),
        pr_checker=lambda repo, number: {"merged": True, "merged_commit_sha": SHA2},
    )
    assert result["auto_completed_merged"]
    assert card["status"] == "done"


def test_meso_loop_ci_pending_makes_no_mutations(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_ci_pending_card(kb)
    initial_comments = len(card["comments"])

    res = meso_loop.process_meso_loop(
        ctx,
        ci_checker=lambda repo, sha, pr_number=None: {"status": "pending", "head_sha": sha},
    )
    assert res["enabled"] is True
    assert res["checked"] == 1
    assert len(res["pending"]) == 1
    assert res["ci_fix_dispatched"] == []
    assert res["sent_to_review"] == []
    assert res["escalated"] == []
    assert card["status"] == "ready"
    assert len(card["comments"]) == initial_comments


def test_meso_loop_ci_failure_sanitizes_returns_to_engineer_then_forwards_same_card_on_green(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_ci_pending_card(kb, head_sha=SHA1, risk_class="routine", template_id="routine-fix")
    secret_tok = "ghp_" + "SecretTokenValueForMesoLoopTest12"
    huge_log = f"AUTH={secret_tok}\n" + ("stack trace frame line\n" * 150)

    # 1. CI fails on SHA1 -> secret redacted, summary bounded, card returns to engineer.
    res1 = meso_loop.process_meso_loop(
        ctx,
        ci_checker=lambda repo, sha, pr_number=None: {
            "status": "failed",
            "head_sha": sha,
            "failing": ["unit-tests"],
            "logs": huge_log,
        },
    )
    assert len(res1["ci_fix_dispatched"]) == 1
    assert res1["ci_fix_dispatched"][0]["ci_fix_attempts"] == 1
    assert card["status"] == "ready"
    assert card["assignee"] == "engineer"
    latest_body = card["comments"][-1]["body"]
    assert secret_tok not in latest_body
    assert "[REDACTED:github_token]" in latest_body
    # Summary message after marker stays bounded <= 1500 chars.
    msg_after_marker = latest_body.split("-->\n", 1)[1]
    assert len(msg_after_marker) <= 1650  # header + bounded <= 1500 summary
    state1 = meso_loop.parse_meso_state(card["comments"])
    assert state1["ci_fix_attempts"] == 1
    assert state1["last_failed_sha"] == SHA1

    # 2. Repeated tick on the SAME failed SHA1 does not burn another cycle.
    comments_before_repeat = len(card["comments"])
    res_repeat = meso_loop.process_meso_loop(
        ctx,
        ci_checker=lambda repo, sha, pr_number=None: pytest.fail("should not re-query same failed SHA"),
    )
    assert res_repeat["checked"] == 0
    assert len(card["comments"]) == comments_before_repeat

    # 3. Engineer pushes new commit SHA2 with green CI -> SAME card moves to review (`reviewer`).
    kb.add_comment(
        board=card["board"],
        task_id=card["id"],
        author="engineer",
        body=meso_loop.format_meso_comment(
            {
                **state1,
                "state": "ci_pending",
                "head_sha": SHA2,
                "last_failed_sha": None,
            },
            f"Novo commit {SHA2} enviado.",
        ),
    )
    seen_calls: list[tuple[str, str, int | None]] = []

    def check_green(repo, sha, pr_number=None):
        seen_calls.append((repo, sha, pr_number))
        return {"status": "success", "head_sha": sha}

    res2 = meso_loop.process_meso_loop(ctx, ci_checker=check_green)
    assert seen_calls == [(REPO_SLUG, SHA2, 42)]
    assert len(res2["sent_to_review"]) == 1
    assert res2["sent_to_review"][0]["task_id"] == card["id"]
    assert res2["sent_to_review"][0]["merge_requirement"] == "checks"
    assert len(kb.cards) == 1  # same card, never a 2nd card
    assert card["status"] == "review"
    assert card["assignee"] == "reviewer"
    state2 = meso_loop.parse_meso_state(card["comments"])
    assert state2["state"] == "review_pending"
    assert state2["head_sha"] == SHA2
    assert "auto-merge protegido (`checks`)" in card["comments"][-1]["body"]


def test_meso_loop_escalates_after_three_ci_fix_cycles(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_ci_pending_card(kb, head_sha=SHA1, risk_class="feature", template_id="feature-slice")
    secret_tok = "AKIA" + "ABCDEFGHIJKLMNOP"

    for idx, sha in enumerate((SHA1, SHA2, SHA3), start=1):
        if idx > 1:
            cur = meso_loop.parse_meso_state(card["comments"])
            kb.add_comment(
                board=card["board"],
                task_id=card["id"],
                author="engineer",
                body=meso_loop.format_meso_comment({**cur, "state": "ci_pending", "head_sha": sha, "last_failed_sha": None}),
            )
        res = meso_loop.process_meso_loop(
            ctx,
            ci_checker=lambda repo, s, pr_number=None, i=idx: {
                "status": "failed",
                "head_sha": s,
                "failing": [f"job-{i}"],
                "logs": f"failure {i} key={secret_tok}",
            },
        )
        assert len(res["ci_fix_dispatched"]) == 1
        assert res["ci_fix_dispatched"][0]["ci_fix_attempts"] == idx
        assert card["status"] == "ready"

    # 4th failure after 3 cycles -> escalated block for operator.
    cur = meso_loop.parse_meso_state(card["comments"])
    kb.add_comment(
        board=card["board"],
        task_id=card["id"],
        author="engineer",
        body=meso_loop.format_meso_comment({**cur, "state": "ci_pending", "head_sha": SHA4, "last_failed_sha": None}),
    )
    esc = meso_loop.process_meso_loop(
        ctx,
        ci_checker=lambda repo, s, pr_number=None: {"status": "failed", "head_sha": s, "failing": ["job-4"], "logs": "still failing"},
    )
    assert len(esc["escalated"]) == 1
    assert esc["escalated"][0]["reason"] == "max_ci_fix_attempts"
    assert card["status"] == "blocked"
    assert card["block_kind"] == "needs_input"
    assert secret_tok not in card["comments"][-1]["body"]
    assert meso_loop.parse_meso_state(card["comments"])["state"] == "escalated"


def test_meso_loop_escalates_after_three_request_changes_rounds(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = kb.create_card(
        title="Review loop card",
        body=f"Repo: {REPO_SLUG}\nImplement per .spec/loop.md",
        assignee="engineer",
        repo=REPO_SLUG,
        workflow_template_id="feature-slice",
    )

    # 2 rounds of request_review -> request_changes do NOT escalate.
    for round_n in (1, 2):
        cp.transition_card(ctx, task_id=card["id"], action="request_review", note=f"review {round_n}", board=card["board"])
        cp.transition_card(ctx, task_id=card["id"], action="request_changes", note=f"changes {round_n}", board=card["board"])

    under = meso_loop.process_meso_loop(ctx)
    assert under["escalated"] == []
    assert card["status"] == "ready"

    # 3rd round of request_changes hits MAX_REVIEW_ROUNDS (3) -> escalates to operator.
    cp.transition_card(ctx, task_id=card["id"], action="request_review", note="review 3", board=card["board"])
    cp.transition_card(ctx, task_id=card["id"], action="request_changes", note="changes 3", board=card["board"])

    over = meso_loop.process_meso_loop(ctx)
    assert len(over["escalated"]) == 1
    assert over["escalated"][0]["task_id"] == card["id"]
    assert over["escalated"][0]["reason"] == "max_review_rounds"
    assert over["escalated"][0]["review_rounds"] == 3
    assert card["status"] == "blocked"
    assert card["block_kind"] == "needs_input"
    assert meso_loop.parse_meso_state(card["comments"])["state"] == "escalated"


def _init_git_repo(repo_dir: Path, *, branch: str = "main", with_feature_commit: bool = False) -> str:
    repo_dir.mkdir(parents=True, exist_ok=True)

    def git(*args: str) -> str:
        proc = subprocess.run(["git", "-C", str(repo_dir), *args], capture_output=True, text=True, check=True)
        return proc.stdout.strip()

    git("init", "-b", "main")
    git("config", "user.name", "Test User")
    git("config", "user.email", "test@example.com")
    (repo_dir / "README.md").write_text("base\n", encoding="utf-8")
    git("add", "README.md")
    git("commit", "-m", "init")
    if branch != "main":
        git("checkout", "-b", branch)
        if with_feature_commit:
            (repo_dir / "change.txt").write_text("wip\n", encoding="utf-8")
            git("add", "change.txt")
            git("commit", "-m", "checkpoint: wip")
    return git("rev-parse", "HEAD")


def test_fresh_context_checkpoint_resumes_once_with_git_commit_and_blocks_without_or_on_second(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb, runner=subprocess.run)

    # Case 1: Goal-mode card stops by turn budget WITH real git checkpoint commit -> 1x fresh-context retry.
    c_ok = kb.create_card(
        title="Checkpoint task",
        body=f"Repo: {REPO_SLUG}\nImplement per .spec/ckpt.md",
        assignee="engineer",
        repo=REPO_SLUG,
        goal_mode=True,
        goal_max_turns=12,
    )
    c_ok["status"] = "blocked"
    c_ok["last_failure_error"] = "Goal-mode worker exhausted its turn budget (12/12) without completing the task."
    c_ok["branch_name"] = "feat/ckpt-1"
    ckpt_sha = _init_git_repo(ctx.workspaces_dir / c_ok["id"], branch="feat/ckpt-1", with_feature_commit=True)

    res1 = meso_loop.handle_worker_exit_checkpoint(ctx, task_id=c_ok["id"], outcome="blocked_budget")
    assert res1["requeued"] is True
    assert res1["fresh_context_retries"] == 1
    assert res1["checkpoint"]["sha"] == ckpt_sha
    assert c_ok["status"] == "ready"
    assert c_ok["assignee"] == "engineer"
    assert ".spec/" in c_ok["comments"][-1]["body"]
    assert "git diff" in c_ok["comments"][-1]["body"]

    # Case 2: Second turn exhaustion when fresh_context_retries == 1 -> does NOT requeue; blocks cleanly.
    c_ok["status"] = "running"
    c_ok["last_failure_error"] = "Goal-mode worker exhausted its turn budget (12/12) again."
    res2 = meso_loop.handle_worker_exit_checkpoint(ctx, task_id=c_ok["id"], outcome="blocked_budget")
    assert res2["requeued"] is False
    assert res2["escalated"] is True
    assert res2["reason"] == "max_fresh_context_retries"
    assert c_ok["status"] == "blocked"
    assert c_ok["block_kind"] == "needs_input"

    # Case 3: No checkpoint commit on branch -> does NOT requeue; blocks cleanly.
    c_no_ckpt = kb.create_card(
        title="No checkpoint task",
        body=f"Repo: {REPO_SLUG}\nImplement feature",
        assignee="engineer",
        repo=REPO_SLUG,
        goal_mode=True,
        goal_max_turns=12,
    )
    c_no_ckpt["status"] = "running"
    _init_git_repo(ctx.workspaces_dir / c_no_ckpt["id"], branch="feat/no-ckpt", with_feature_commit=False)
    res3 = meso_loop.handle_worker_exit_checkpoint(
        ctx,
        task_id=c_no_ckpt["id"],
        reason="Goal-mode worker exhausted its turn budget (12/12)",
    )
    assert res3["requeued"] is False
    assert res3["escalated"] is True
    assert res3["reason"] == "no_checkpoint_commit"
    assert c_no_ckpt["status"] == "blocked"
    assert c_no_ckpt["block_kind"] == "needs_input"

    # Case 4: Custom checkpoint_checker callable works cleanly too.
    c_custom = kb.create_card(
        title="Custom checkpoint",
        body=f"Repo: {REPO_SLUG}\nImplement per .spec/custom.md",
        assignee="engineer",
        repo=REPO_SLUG,
        goal_mode=True,
        goal_max_turns=12,
    )
    c_custom["status"] = "blocked"
    c_custom["last_failure_error"] = "turn budget exhausted"
    res4 = meso_loop.handle_worker_exit_checkpoint(
        ctx,
        task_id=c_custom["id"],
        checkpoint_checker=lambda _ctx, _task: {"ok": True, "branch": "feat/custom", "sha": SHA2},
    )
    assert res4["requeued"] is True
    assert res4["fresh_context_retries"] == 1
    assert c_custom["status"] == "ready"


@pytest.mark.parametrize("flag", ["0", "false", "no", "off"])
def test_meso_loop_feature_flag_disables_all_paths(tmp_path, monkeypatch, flag):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_ci_pending_card(kb, head_sha=SHA1)
    card["last_failure_error"] = "Goal-mode worker exhausted its turn budget (12/12)"
    monkeypatch.setenv("RISEON_MESO_LOOP_ENABLED", flag)

    assert meso_loop.is_enabled() is False
    res_loop = meso_loop.process_meso_loop(
        ctx,
        ci_checker=lambda *_a, **_k: pytest.fail("ci_checker must not run when disabled"),
    )
    res_ckpt = meso_loop.handle_worker_exit_checkpoint(
        ctx,
        task_id=card["id"],
        checkpoint_checker=lambda *_a, **_k: pytest.fail("checkpoint_checker must not run when disabled"),
    )
    assert res_loop["enabled"] is False and res_loop["checked"] == 0
    assert res_ckpt["enabled"] is False and res_ckpt["requeued"] is False


def test_plugin_hooks_invoke_meso_loop_safely_in_order(tmp_path, monkeypatch):
    monkeypatch.delenv("HERMES_HOME", raising=False)
    monkeypatch.delenv("HERMES_PROFILE", raising=False)
    call_order: list[tuple[str, str | None]] = []

    monkeypatch.setattr(cp, "resolve_hermes_root", lambda explicit=None: tmp_path)
    monkeypatch.setattr(
        meso_loop,
        "handle_worker_exit_checkpoint",
        lambda _ctx, *, task_id, board=None, **_kw: call_order.append(("checkpoint", f"{board}:{task_id}")),
    )
    monkeypatch.setattr(
        cp,
        "route_factory_defects",
        lambda _ctx, *, board=None, task_ids=None, **_kw: call_order.append(("route", f"{board}:{task_ids}")),
    )
    monkeypatch.setattr(
        meso_loop,
        "process_meso_loop",
        lambda _ctx, *, board=None, **_kw: call_order.append(("meso", board)),
    )
    monkeypatch.setattr(governance_plugin, "_last_tick_route", {})

    governance_plugin._on_kanban_worker_exited(task_id="t_1", board="demo")
    assert call_order[:2] == [("checkpoint", "demo:t_1"), ("route", "demo:['t_1']")]

    governance_plugin._on_kanban_dispatch_tick(board="demo", outcome="ok")
    assert ("route", "demo:None") in call_order
    assert ("meso", "demo") in call_order


def test_meso_loop_auto_completes_blocked_card_on_merged_pr_and_promotes_child(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    parent = kb.create_card(title="Onboarding", assignee="engineer", repo=REPO_SLUG, blocked=True)
    parent["pr_url"] = f"https://github.com/{REPO_SLUG}/pull/7"
    child = kb.create_card(title="Next slice", assignee="engineer", parents=[parent["id"]])
    child["status"] = "todo"
    seen: list[tuple[str, int]] = []

    def merged(repo, number):
        seen.append((repo, number))
        return {"state": "closed", "merged": True, "merged_commit_sha": SHA2}

    res = meso_loop.process_meso_loop(ctx, pr_checker=merged)
    assert seen == [(REPO_SLUG, 7)]
    assert res["errors"] == []
    assert res["auto_completed_merged"] == [
        {"task_id": parent["id"], "repo": REPO_SLUG, "pr_number": 7, "merged_commit_sha": SHA2, "promoted_dependents": 1}
    ]
    assert parent["status"] == "done"
    assert child["status"] == "ready"
    assert meso_loop.parse_meso_state(parent["comments"])["state"] == "ready_for_merge"


@pytest.mark.parametrize("state", ["closed", "open"])
def test_meso_loop_keeps_card_when_pr_is_not_merged(tmp_path, state):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = kb.create_card(title="Onboarding", assignee="engineer", repo=REPO_SLUG, blocked=True)
    card["pr_url"] = f"https://github.com/{REPO_SLUG}/pull/7"

    res = meso_loop.process_meso_loop(ctx, pr_checker=lambda repo, number: {"state": state, "merged": False})
    assert res["auto_completed_merged"] == []
    assert res["errors"] == []
    assert card["status"] == "blocked"
    assert not card.get("comments")


def test_meso_loop_pr_checker_error_is_collected(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_ci_pending_card(kb)

    def boom(repo, number):
        raise RuntimeError("forge down")

    res = meso_loop.process_meso_loop(
        ctx, pr_checker=boom, ci_checker=lambda repo, sha: {"status": "pending", "head_sha": sha}
    )
    assert res["errors"] == [{"task_id": card["id"], "error": "forge down"}]
    assert len(res["pending"]) == 1


def test_meso_loop_escalates_when_woodpecker_repo_is_not_activated(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_ci_pending_card(kb)

    res = meso_loop.process_meso_loop(
        ctx,
        pr_checker=lambda repo, number: {"merged": False},
        ci_checker=lambda repo, sha: {"status": "pending", "head_sha": sha, "checks": [], "woodpecker_active": False},
    )
    assert res["escalated"] == [
        {"task_id": card["id"], "repo": REPO_SLUG, "head_sha": SHA1, "reason": "ci_repo_not_activated"}
    ]
    assert res["pending"] == []
    assert card["status"] == "blocked"
    assert card["block_kind"] == "needs_input"
    assert meso_loop.parse_meso_state(card["comments"])["state"] == "ci_pending"
    assert gb.classify_blocker(card)["fingerprint"] == "needs_capability:ci_repo_not_activated"

    # While blocked, CI is not polled again.
    blocked = meso_loop.process_meso_loop(
        ctx,
        pr_checker=lambda repo, number: {"merged": False},
        ci_checker=lambda repo, sha: pytest.fail("must not poll CI while blocked"),
    )
    assert blocked["checked"] == 0
    assert blocked["escalated"] == []

    # Repo activated and card unblocked: polling resumes and green CI advances the card.
    cp.transition_card(ctx, task_id=card["id"], action="unblock", board=card["board"])
    assert card["status"] == "ready"
    resumed = meso_loop.process_meso_loop(
        ctx,
        pr_checker=lambda repo, number: {"merged": False},
        ci_checker=lambda repo, sha: {"status": "success", "head_sha": sha, "woodpecker_active": True},
    )
    assert resumed["checked"] == 1
    assert [item["task_id"] for item in resumed["sent_to_review"]] == [card["id"]]
    assert card["status"] == "review"
    assert card["assignee"] == "reviewer"
    assert meso_loop.parse_meso_state(card["comments"])["state"] == "review_pending"


@pytest.mark.parametrize("extra", [{}, {"woodpecker_active": True}])
def test_meso_loop_empty_checks_stay_pending_when_woodpecker_not_known_inactive(tmp_path, extra):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _seed_ci_pending_card(kb)

    res = meso_loop.process_meso_loop(
        ctx,
        pr_checker=lambda repo, number: None,
        ci_checker=lambda repo, sha: {"status": "pending", "head_sha": sha, "checks": [], **extra},
    )
    assert len(res["pending"]) == 1
    assert res["escalated"] == []
    assert card["status"] == "ready"


def test_sanitize_ci_failure_summary_formats_and_redacts_failed_steps():
    gh_secret = "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"
    sk_secret = "sk-" + "proj-A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8"
    summary = meso_loop.sanitize_ci_failure_summary({
        "failing": ["woodpecker/#2"],
        "failed_steps": [
            {
                "workflow": "ci",
                "step": "git",
                "state": "failure",
                "exit_code": 1,
                "error": f"clone denied {gh_secret}",
                "log_tail": f"OPENAI={sk_secret}\nPermission denied",
            }
        ],
    })
    assert "Jobs com falha: woodpecker/#2" in summary
    assert "- ci/git (exit=1): clone denied [REDACTED:github_token]" in summary
    assert "Permission denied" in summary
    assert gh_secret not in summary
    assert sk_secret not in summary
    assert "[REDACTED:openai_key]" in summary


def test_process_meso_loop_review_card_green_ci_maps_to_sent_to_review_without_keyerror(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = kb.create_card(
        title="Feature card",
        body=f"Repo: {REPO_SLUG}\nImplement .spec/feat.md",
        assignee="reviewer",
        repo=REPO_SLUG,
        workflow_template_id="feature-slice",
    )
    card["status"] = "review"
    card["pr_url"] = f"https://github.com/{REPO_SLUG}/pull/77"

    res = meso_loop.process_meso_loop(
        ctx,
        pr_checker=lambda repo, number: {"merged": False, "head_sha": SHA2},
        ci_checker=lambda repo, sha, pr_number=None: {"status": "success", "head_sha": sha},
    )
    assert res["errors"] == []
    assert [item["task_id"] for item in res["sent_to_review"]] == [card["id"]]
    assert card["status"] == "review"
    assert meso_loop.parse_meso_state(card["comments"])["state"] == "review_pending"


def test_enter_ci_pending_discovers_pr_url_from_comment(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = kb.create_card(
        title="Feature card",
        body=f"Repo: {REPO_SLUG}\nImplement .spec/feat.md",
        assignee="reviewer",
        repo=REPO_SLUG,
        workflow_template_id="feature-slice",
    )
    card["status"] = "review"
    kb.add_comment(
        board=card["board"],
        task_id=card["id"],
        author="engineer",
        body=f"Draft PR aberto: https://github.com/{REPO_SLUG}/pull/88 (head {SHA3})",
    )

    res = meso_loop.enter_ci_pending_if_needed(
        ctx,
        task_id=card["id"],
        board=card["board"],
        pr_checker=lambda repo, number: {"merged": False, "head_sha": SHA3} if (repo, number) == (REPO_SLUG, 88) else None,
        ci_checker=lambda repo, sha, pr_number=None: {"status": "pending", "head_sha": sha, "checks": [{"name": "ci", "status": "in_progress"}]},
    )
    assert res["errors"] == []
    assert res["parked"] == [{"task_id": card["id"], "repo": REPO_SLUG, "head_sha": SHA3}]
    assert card["status"] == "scheduled"
    assert card["assignee"] == "engineer"


def test_hermes_adapter_park_ci_pending_no_nested_txn_and_skips_comment_when_no_row_updated(tmp_path, monkeypatch):
    import sqlite3
    import types
    from contextlib import contextmanager
    from plugin import boards

    db_path = tmp_path / "kanban.db"
    conn = sqlite3.connect(db_path)
    conn.row_factory = sqlite3.Row
    conn.execute(
        "CREATE TABLE tasks (id TEXT PRIMARY KEY, status TEXT, scheduled_until INTEGER, "
        "assignee TEXT, claim_lock TEXT, claim_expires INTEGER, worker_pid INTEGER)"
    )
    conn.execute(
        "INSERT INTO tasks (id, status, scheduled_until, assignee, claim_lock, claim_expires, worker_pid) "
        "VALUES ('t_1', 'review', 999, 'reviewer', 'lock', 123, 456)"
    )
    conn.execute(
        "INSERT INTO tasks (id, status, scheduled_until, assignee, claim_lock, claim_expires, worker_pid) "
        "VALUES ('t_2', 'blocked', NULL, 'reviewer', NULL, NULL, NULL)"
    )
    conn.commit()
    conn.close()

    in_txn = {"active": False}
    comments: list[tuple[str, str, str]] = []

    @contextmanager
    def write_txn(c):
        assert not in_txn["active"], "nested write_txn detected"
        in_txn["active"] = True
        try:
            yield c
            c.commit()
        finally:
            in_txn["active"] = False

    def add_comment(c, task_id, author, body):
        with write_txn(c):
            comments.append((task_id, author, body))

    @contextmanager
    def connect_closing(board=None):
        c = sqlite3.connect(db_path)
        c.row_factory = sqlite3.Row
        try:
            yield c
        finally:
            c.close()

    fake_kb_mod = types.SimpleNamespace(
        init_db=lambda board=None: None,
        write_txn=write_txn,
        add_comment=add_comment,
    )
    fake_conn_mod = types.SimpleNamespace(connect_closing=connect_closing)
    fake_pkg = types.ModuleType("hermes_cli")
    fake_pkg.kanban_db = fake_kb_mod
    fake_pkg.kanban_db_connect = fake_conn_mod
    monkeypatch.setitem(sys.modules, "hermes_cli", fake_pkg)
    monkeypatch.setitem(sys.modules, "hermes_cli.kanban_db", fake_kb_mod)
    monkeypatch.setitem(sys.modules, "hermes_cli.kanban_db_connect", fake_conn_mod)

    adapter = boards._HermesKanbanAdapter(tmp_path)
    monkeypatch.setattr(adapter, "_require_board", lambda kb, board: None)

    assert adapter.park_ci_pending(board="demo", task_id="t_1", note="waiting ci") is True
    assert adapter.park_ci_pending(board="demo", task_id="t_2", note="should not write") is False
    assert comments == [("t_1", "meso-loop", "waiting ci")]

    verify = sqlite3.connect(db_path)
    row = verify.execute("SELECT status, scheduled_until, assignee, claim_lock, claim_expires, worker_pid FROM tasks WHERE id = 't_1'").fetchone()
    verify.close()
    assert row == ("scheduled", None, "engineer", None, None, None)


def test_post_tool_call_registers_and_parks_pending_ci_and_normalizes_tracks(tmp_path, monkeypatch):
    import plugin as governance_plugin

    hooks: dict[str, object] = {}

    class FakePluginCtx:
        def register_tool(self, *args, **kwargs):
            pass

        def register_hook(self, name, fn):
            hooks[name] = fn

    governance_plugin.register(FakePluginCtx())
    assert hooks["post_tool_call"] is governance_plugin._post_tool_call

    kb = FakeKanban()
    norm_calls: list[str | None] = []
    kb.normalize_task_tracks = lambda board=None: norm_calls.append(board) or 0
    ctx = _make_ctx(tmp_path, kanban=kb)
    monkeypatch.setattr(governance_plugin.cp, "FactoryContext", lambda **kw: ctx)

    card = _seed_review_card(kb)
    card["pr_url"] = f"https://github.com/{REPO_SLUG}/pull/91"
    monkeypatch.setenv("HERMES_KANBAN_BOARD", card["board"])
    monkeypatch.setattr(
        governance_plugin.meso_loop,
        "_default_pr_checker",
        lambda _c, repo, number: {"merged": False, "head_sha": SHA1},
    )
    monkeypatch.setattr(
        governance_plugin.meso_loop,
        "_default_ci_checker",
        lambda _c, repo, sha, pr_number=None: {"status": "pending", "head_sha": sha, "checks": [{"name": "ci", "status": "in_progress"}]},
    )
    monkeypatch.setattr(governance_plugin.meso_loop, "_forge_available", lambda _c: True)

    # Error results and factory board calls are skipped.
    governance_plugin._post_tool_call(tool_name="kanban_request_review", args={"task_id": card["id"]}, status="error")
    assert card["status"] == "review"
    governance_plugin._post_tool_call(tool_name="kanban_request_review", args={"task_id": card["id"], "board": "factory"})
    assert card["status"] == "review"

    # Successful kanban_request_review immediately parks pending CI into `scheduled`.
    governance_plugin._post_tool_call(tool_name="kanban_request_review", args={"task_id": card["id"], "board": card["board"]})
    assert card["status"] == "scheduled"
    assert card["assignee"] == "engineer"

    # kanban_create calls normalize_task_tracks only for non-worker profiles and non-factory boards.
    monkeypatch.delenv("HERMES_PROFILE", raising=False)
    monkeypatch.delenv("HERMES_HOME", raising=False)
    governance_plugin._post_tool_call(tool_name="kanban_create", args={"board": "factory"})
    assert norm_calls == []
    governance_plugin._post_tool_call(tool_name="kanban_create", args={"board": "demo"})
    assert norm_calls == ["demo"]
    monkeypatch.setenv("HERMES_PROFILE", "engineer")
    governance_plugin._post_tool_call(tool_name="kanban_create", args={"board": "demo"})
    assert norm_calls == ["demo"]
