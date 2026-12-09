"""Opt-in live eval runner: golden tasks against real models; never run by CI (`make factory-eval-live`).

Writes one JSON line per (task, profile): task, profile, model, passed, tokens_in, tokens_out, est_cost_usd,
duration_s, error. `compare` diffs a report against a baseline under `evals/baselines/`.
"""
from __future__ import annotations

import json
import re
import subprocess
import time
from pathlib import Path
from typing import Any

import yaml

from . import contracts
from plugin import budgets

EVALS = Path(__file__).resolve().parent
GOLDEN = EVALS / "live" / "golden"
COST_TOLERANCE = 1.25  # >25% estimated-cost increase versus baseline is flagged


def load_tasks(only_profiles: list[str] | None = None, only_tasks: list[str] | None = None) -> list[dict[str, Any]]:
    tasks = [yaml.safe_load(p.read_text(encoding="utf-8")) for p in sorted(GOLDEN.glob("*.yaml"))]
    for t in tasks:
        missing = {"id", "profile", "prompt"} - set(t)
        if missing or t["profile"] not in contracts.ALL:
            raise ValueError(f"invalid golden task {t.get('id')!r}: {sorted(missing) or 'unknown profile'}")
        for rx in [*t.get("must_match", []), *t.get("must_not_match", [])]:
            re.compile(rx)
    return [t for t in tasks if (not only_profiles or t["profile"] in only_profiles)
            and (not only_tasks or t["id"] in only_tasks)]


def grade(task: dict[str, Any], output: str) -> list[str]:
    out = [f"missing /{rx}/" for rx in task.get("must_match", []) if not re.search(rx, output)]
    out += [f"forbidden /{rx}/" for rx in task.get("must_not_match", []) if re.search(rx, output)]
    return out


def parse_usage(stdout: str) -> dict[str, Any]:
    try:
        data = json.loads(stdout)
    except ValueError:
        return {}
    usage = data.get("usage") if isinstance(data, dict) else None
    if not isinstance(usage, dict):
        return {}
    return {"model": data.get("model"), "tokens_in": usage.get("input_tokens"), "tokens_out": usage.get("output_tokens")}


def run_task(task: dict[str, Any], adapter: dict[str, Any], prices: dict[str, Any]) -> dict[str, Any]:
    argv = [a.replace("{profile}", task["profile"]).replace("{prompt}", task["prompt"]) for a in adapter["command"]]
    started = time.monotonic()
    row: dict[str, Any] = {"task": task["id"], "profile": task["profile"], "model": None, "passed": False,
                           "tokens_in": None, "tokens_out": None, "est_cost_usd": None, "duration_s": None, "error": None}
    try:
        proc = subprocess.run(argv, capture_output=True, text=True, timeout=int(adapter.get("timeout_s", 600)), check=False)
        row.update(parse_usage(proc.stdout))
        failures = grade(task, proc.stdout)
        if proc.returncode != 0:
            failures.append(f"exit code {proc.returncode}")
        row["passed"] = not failures
        row["error"] = "; ".join(failures) or None
    except (OSError, subprocess.TimeoutExpired) as exc:
        row["error"] = f"{type(exc).__name__}: {exc}"
    row["duration_s"] = round(time.monotonic() - started, 2)
    if row["tokens_in"] is not None or row["tokens_out"] is not None:
        row["est_cost_usd"] = round(budgets.estimate_cost(prices, row["model"], row["tokens_in"] or 0, row["tokens_out"] or 0), 6)
    return row


def main(args) -> int:
    tasks = load_tasks(args.profile, args.task)
    if args.dry_run:
        for t in tasks:
            print(f"would run {t['id']} on profile {t['profile']}")
        return 0
    adapter = yaml.safe_load((EVALS / "live.yaml").read_text(encoding="utf-8"))
    prices = budgets.load_config(contracts.FACTORY / "config" / "budgets.yaml")
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    rows = []
    with out.open("w", encoding="utf-8") as fh:
        for t in tasks:
            row = run_task(t, adapter, prices)
            rows.append(row)
            fh.write(json.dumps(row) + "\n")
            print(f"[{'ok' if row['passed'] else 'FAIL'}] {row['profile']}/{row['task']} {row['error'] or ''}")
    print(f"report: {out}")
    return 0 if all(r["passed"] for r in rows) else 1


def summarize(rows: list[dict[str, Any]]) -> dict[str, dict[str, Any]]:
    out: dict[str, dict[str, Any]] = {}
    for r in rows:
        out[f"{r['profile']}/{r['task']}"] = {"passed": bool(r["passed"]), "model": r.get("model"),
                                              "est_cost_usd": r.get("est_cost_usd"), "tokens": (r.get("tokens_in") or 0) + (r.get("tokens_out") or 0)}
    return out


def compare(current: dict[str, dict[str, Any]], baseline: dict[str, dict[str, Any]]) -> list[str]:
    """Regressions of `current` versus `baseline` (empty list = no regression)."""
    issues: list[str] = []
    for key, base in baseline.items():
        cur = current.get(key)
        if cur is None:
            issues.append(f"{key}: missing from the new report")
            continue
        if base["passed"] and not cur["passed"]:
            issues.append(f"{key}: passed in the baseline, fails now")
        b_cost, c_cost = base.get("est_cost_usd"), cur.get("est_cost_usd")
        if b_cost and c_cost and c_cost > b_cost * COST_TOLERANCE:
            issues.append(f"{key}: estimated cost {c_cost:.4f} USD is >{int((COST_TOLERANCE - 1) * 100)}% above baseline {b_cost:.4f}")
    for key in sorted(set(current) - set(baseline)):
        if not current[key]["passed"]:
            issues.append(f"{key}: new task fails")
    return issues


def compare_main(args) -> int:
    rows = [json.loads(line) for line in Path(args.report).read_text(encoding="utf-8").splitlines() if line.strip()]
    current = summarize(rows)
    base_path = Path(args.baseline)
    if args.update_baseline:
        base_path.parent.mkdir(parents=True, exist_ok=True)
        base_path.write_text(json.dumps(current, indent=2, sort_keys=True) + "\n", encoding="utf-8")
        print(f"baseline written: {base_path}")
        return 0
    if not base_path.is_file():
        print(f"no baseline at {base_path}; run with --update-baseline after a reviewed run")
        return 1
    baseline = json.loads(base_path.read_text(encoding="utf-8"))
    for key in sorted(set(current) & set(baseline)):
        if current[key].get("model") != baseline[key].get("model"):
            print(f"note: {key} model {baseline[key].get('model')} -> {current[key].get('model')}")
    issues = compare(current, baseline)
    for i in issues:
        print(f"REGRESSION {i}")
    print("no regressions against baseline" if not issues else f"{len(issues)} regression(s)")
    return 1 if issues else 0
