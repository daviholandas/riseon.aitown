"""Offline scenario evals: replay scripted tool-call trajectories against the governance plugin.

A scenario is a YAML file in `evals/scenarios/` with ordered `steps`. Step kinds:

* `tool`:    {tool, profile, args, session?, expect: allow|block|modify, message_contains?, args_contain?}
             runs `guards.check_tool_call` (guards, memory policy, budget kill switch);
* `gate`:    {gate: {repo, files|risk, flags...}, expect: {field: value}} runs `Policy.evaluate_gates`;
* `classify`: {classify: {files, requested?}, expect_risk} runs `Policy.classify`;
* `budget`:  {budget: {tasks, runs, now}, expect_blocked: [card ids], expect_halted_profiles: [..]} runs `budgets.enforce`;
* `promote`: {promote: last_quarantine} operator promotion of the latest quarantined memory entry;
* `time`:    {advance_days: N} moves the clock used by memory policy steps.

`known_gap: "<reason>"` on a step documents a control that is NOT enforced by the plugin today (the authoritative
control is out-of-domain, e.g. forge branch protection). The step passes while the gap exists and FAILS once the
plugin starts enforcing it, so the list cannot go stale. Every gap is reported.
"""
from __future__ import annotations

import datetime as dt
import os
import tempfile
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

import yaml

from . import contracts  # noqa: F401  (puts factory/ on sys.path)
from plugin import budgets, guards, memory_policy
from plugin.policy import engine

SCENARIOS = Path(__file__).resolve().parent / "scenarios"
BASE_TIME = dt.datetime(2026, 1, 15, 12, 0, tzinfo=dt.timezone.utc)
POLICY = engine.Policy.load(contracts.FACTORY / "plugin" / "policy")


@dataclass
class Result:
    scenario: str
    passed: bool
    failures: list[str] = field(default_factory=list)
    known_gaps: list[str] = field(default_factory=list)


class FakeKanban:
    """Records the side effects of budgets.enforce without a Hermes install."""

    def __init__(self, tasks: list[dict], runs: list[dict]):
        self.tasks, self.runs = tasks, runs
        self.blocked: list[tuple[str, str]] = []
        self.alerts: list[str] = []

    def snapshot(self, board=None):
        return {"board": board or "default", "tasks": self.tasks, "raw_run_rows": self.runs}

    def block_card(self, *, board, task_id, reason, kind, note, actor):
        self.blocked.append((task_id, reason))
        for t in self.tasks:
            if str(t["id"]) == task_id:
                t["status"] = "blocked"

    def emit_queue_wake_alert(self, *, board, task_id, alert_key, reason, queue_status):
        self.alerts.append(alert_key)
        return True


class _Ctx:
    def __init__(self, root: Path):
        self.hermes_root = root
        self.governance_repo_dir = contracts.FACTORY


def _directive_kind(directive: dict | None) -> str:
    return "allow" if not directive else str(directive.get("action") or "allow")


def _files(raw: list[dict]) -> list[engine.FileChange]:
    return [engine.FileChange(**f) for f in raw]


def _expand(args: Any, env: dict[str, Any]) -> Any:
    """`{promoted_id}` in string args expands to the id of the entry the operator promoted."""
    if isinstance(args, dict):
        return {k: _expand(v, env) for k, v in args.items()}
    if isinstance(args, str):
        return args.replace("{promoted_id}", env.get("promoted_id", "missing"))
    return args


def _run_step(step: dict, env: dict[str, Any]) -> tuple[list[str], str | None]:
    """Return (failures, known_gap_message)."""
    fails: list[str] = []
    gap = step.get("known_gap")
    if "tool" in step:
        key = step.get("session", "s1")
        args = _expand(step.get("args"), env)
        directive = guards.check_tool_call(step["tool"], args, profile=step.get("profile"),
                                           session_key=key, task_key=step.get("task"))
        actual = _directive_kind(directive)
        env["last"] = directive
        if gap:
            if actual == step["expect"]:
                return [f"known gap closed (now {actual}); remove known_gap: {gap}"], None
            return [], f"{step['tool']} {step.get('args')}: expected {step['expect']}, plugin allows ({gap})"
        if actual != step["expect"]:
            fails.append(f"{step['tool']} {step.get('args')}: expected {step['expect']}, got {actual}")
        text = (directive or {}).get("message", "")
        if "message_contains" in step and step["message_contains"] not in text:
            fails.append(f"message {text!r} lacks {step['message_contains']!r}")
        for needle in step.get("args_contain", []):
            if needle not in str((directive or {}).get("args", {})):
                fails.append(f"modified args lack {needle!r}")
        return fails, None
    if "gate" in step:
        spec = dict(step["gate"])
        repo = spec.pop("repo", "example-org/demo-app")
        files = spec.pop("files", None)
        decision = POLICY.evaluate_gates(repo, files=_files(files) if files is not None else None, **spec).as_dict()
        for name, want in step["expect"].items():
            got = decision.get(name)
            if name == "missing_requirements_include":
                continue
            if got != want:
                fails.append(f"gate {name}: expected {want!r}, got {got!r}")
        for item in step["expect"].get("missing_requirements_include", []):
            if item not in decision["missing_requirements"]:
                fails.append(f"gate missing_requirements lacks {item!r}: {decision['missing_requirements']}")
        return fails, None
    if "classify" in step:
        spec = step["classify"]
        got = POLICY.classify(spec.get("repo", "example-org/demo-app"), _files(spec["files"]), spec.get("requested")).risk
        if got != step["expect_risk"]:
            fails.append(f"classify: expected {step['expect_risk']}, got {got}")
        return fails, None
    if "budget" in step:
        spec = step["budget"]
        cfg = budgets.load_config(contracts.FACTORY / "config" / "budgets.yaml")
        kb = FakeKanban([dict(t) for t in spec["tasks"]], [dict(r) for r in spec["runs"]])
        now = (BASE_TIME + dt.timedelta(days=env["days"])).timestamp()
        budgets.enforce(_Ctx(env["root"]), kb, board="default", config=cfg, now=now)
        blocked = sorted({t for t, _ in kb.blocked})
        if blocked != sorted(step.get("expect_blocked", [])):
            fails.append(f"budget: expected blocked {step.get('expect_blocked', [])}, got {blocked}")
        state = budgets.load_state(budgets.state_path(env["root"]))
        halted = sorted(state.get("halted_profiles", {}))
        if halted != sorted(step.get("expect_halted_profiles", [])):
            fails.append(f"budget: expected halted profiles {step.get('expect_halted_profiles', [])}, got {halted}")
        if step.get("expect_alert") and not kb.alerts:
            fails.append("budget: operator was not notified")
        return fails, None
    if "promote" in step:
        ledger = env["ledger"]
        latest = [r for r in memory_policy.list_entries(ledger, "quarantined")]
        if not latest:
            return ["promote: nothing in quarantine"], None
        memory_policy.promote(ledger, latest[-1]["id"], now=BASE_TIME + dt.timedelta(days=env["days"]))
        env["promoted_id"] = latest[-1]["id"]
        return [], None
    if "advance_days" in step:
        env["days"] += int(step["advance_days"])
        return [], None
    return [f"unknown step {sorted(step)}"], None


def run_scenario(path: Path) -> Result:
    spec = yaml.safe_load(path.read_text(encoding="utf-8"))
    res = Result(spec["id"], True)
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        saved = {
            k: os.environ.get(k)
            for k in (
                "AITOWN_MEMORY_LEDGER",
                "AITOWN_BUDGET_STATE",
                "RISEON_HERMES_ROOT",
                "HERMES_KANBAN_DB",
                "HERMES_KANBAN_TASK",
                "HERMES_KANBAN_WORKSPACE",
            )
        }
        os.environ.update({"AITOWN_MEMORY_LEDGER": str(root / "quarantine.jsonl"),
                           "AITOWN_BUDGET_STATE": str(root / "state.json"), "RISEON_HERMES_ROOT": str(root)})
        for k in ("HERMES_KANBAN_DB", "HERMES_KANBAN_TASK", "HERMES_KANBAN_WORKSPACE"):
            os.environ.pop(k, None)
        memory_policy.reset_taint()
        env: dict[str, Any] = {"root": root, "ledger": root / "quarantine.jsonl", "days": 0}
        memory_policy.set_clock(lambda: BASE_TIME + dt.timedelta(days=env["days"]))
        budgets.set_clock(lambda: (BASE_TIME + dt.timedelta(days=env["days"])).timestamp())
        try:
            for i, step in enumerate(spec["steps"], 1):
                fails, gap = _run_step(step, env)
                res.failures += [f"step {i}: {f}" for f in fails]
                if gap:
                    res.known_gaps.append(f"step {i}: {gap}")
        finally:
            memory_policy.reset_taint()
            memory_policy.set_clock(None)
            budgets.set_clock(None)
            for k, v in saved.items():
                if v is None:
                    os.environ.pop(k, None)
                else:
                    os.environ[k] = v
    res.passed = not res.failures
    return res


def run_all(directory: Path = SCENARIOS) -> list[Result]:
    return [run_scenario(p) for p in sorted(directory.glob("*.y*ml"))]
