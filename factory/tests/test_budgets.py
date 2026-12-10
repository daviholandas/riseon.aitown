"""Budget evaluation and enforcement."""
from __future__ import annotations

import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(REPO))

from evals.scenarios import FakeKanban, _Ctx  # noqa: E402
from plugin import budgets  # noqa: E402

CFG = budgets.load_config(REPO / "config" / "budgets.yaml")
NOW = 1768478400.0  # 2026-01-15T12:00:00Z


def run(tokens_in, risk="routine", cost=None, profile="engineer", started=NOW):
    row = {"task_id": "c1", "profile": profile, "started_at": started, "input_tokens": tokens_in}
    if cost is not None:
        row["cost_usd"] = cost
    return [{"id": "c1", "status": "running", "assignee": profile, "risk_class": risk}], [row]


def test_config_validation_rejects_bad_files():
    with pytest.raises(budgets.BudgetConfigError):
        budgets.validate_config({"version": 1})
    bad = {"version": 1, "prices_per_mtok": {"default": {"input": 1, "output": 1}},
           "card": {r: {"max_tokens": 1} for r in budgets.RISK_CLASSES}, "profile_daily": {"engineer": {"max_tokens": -1}}}
    with pytest.raises(budgets.BudgetConfigError):
        budgets.validate_config(bad)


def test_card_breach_warn_and_ok():
    limit = CFG["card"]["routine"]["max_tokens"]
    tasks, rows = run(int(limit), cost=0.1)
    assert [b.level for b in budgets.evaluate(CFG, tasks, rows, now=NOW).breaches] == ["breach"]
    tasks, rows = run(int(limit * 0.85), cost=0.1)
    assert [b.level for b in budgets.evaluate(CFG, tasks, rows, now=NOW).breaches] == ["warn"]
    tasks, rows = run(1000, cost=0.1)
    assert budgets.evaluate(CFG, tasks, rows, now=NOW).breaches == []


def test_cost_breach_uses_price_table_and_risk_class():
    # 1M in + 0 out at default $3/M is $3 -> breaches routine ($3) but not feature ($8).
    tasks, rows = run(1_000_000, risk="routine")
    assert budgets.evaluate(CFG, tasks, rows, now=NOW).hard[0].metric == "usd"
    tasks, rows = run(1_000_000, risk="feature")
    assert not budgets.evaluate(CFG, tasks, rows, now=NOW).hard


def test_profile_daily_only_counts_today():
    cap = CFG["profile_daily"]["engineer"]["max_tokens"]
    tasks, rows = run(int(cap), risk="infra", cost=0.1, started=NOW - 2 * 86400)
    assert not [b for b in budgets.evaluate(CFG, tasks, rows, now=NOW).hard if b.scope == "profile_daily"]


def test_enforce_blocks_card_notifies_and_is_idempotent(tmp_path):
    tasks, rows = run(int(CFG["card"]["routine"]["max_tokens"]), cost=0.1)
    kb = FakeKanban(tasks, rows)
    out = budgets.enforce(_Ctx(tmp_path), kb, board="b", config=CFG, now=NOW)
    assert kb.blocked and "Budget exceeded" in kb.blocked[0][1] and out["actions"]
    assert kb.alerts
    kb.alerts.clear(), kb.blocked.clear()
    budgets.enforce(_Ctx(tmp_path), kb, board="b", config=CFG, now=NOW)
    assert not kb.blocked and not kb.alerts  # already blocked / already notified today


def test_kill_switch_only_for_halted_profile_and_day(tmp_path, monkeypatch):
    monkeypatch.setenv("AITOWN_BUDGET_STATE", str(tmp_path / "s.json"))
    tasks = [{"id": "x", "status": "ready", "assignee": "engineer", "risk_class": "feature"}]
    rows = [{"task_id": f"k{i}", "profile": "engineer", "started_at": NOW, "input_tokens": 5_000_000, "cost_usd": 1} for i in range(5)]
    budgets.enforce(_Ctx(tmp_path), FakeKanban(tasks, rows), config=CFG, now=NOW)
    state = budgets.load_state(budgets.state_path(tmp_path))
    assert budgets.check_halted("terminal", profile="engineer", task_id=None, state=state, now=NOW)["action"] == "block"
    assert budgets.check_halted("kanban_block", profile="engineer", task_id=None, state=state, now=NOW) is None
    assert budgets.check_halted("terminal", profile="reviewer", task_id=None, state=state, now=NOW) is None
    assert budgets.check_halted("terminal", profile="engineer", task_id=None, state=state, now=NOW + 86400) is None


def test_disabled_budgets_do_nothing(tmp_path):
    cfg = dict(CFG, enabled=False)
    tasks, rows = run(10**9)
    assert budgets.evaluate(cfg, tasks, rows, now=NOW).breaches == []
    assert budgets.enforce(_Ctx(tmp_path), FakeKanban(tasks, rows), config=cfg)["enabled"] is False
