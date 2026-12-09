"""CLI: `python -m evals offline` (CI), `python -m evals live ...` (opt-in), `python -m evals compare ...`."""
from __future__ import annotations

import argparse
import json
import sys


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="evals")
    sub = ap.add_subparsers(dest="cmd", required=True)
    off = sub.add_parser("offline", help="contract + scenario evals, no LLM calls (CI)")
    off.add_argument("--json", action="store_true")
    live = sub.add_parser("live", help="opt-in golden tasks against real models (never run in CI)")
    live.add_argument("--profile", action="append", help="limit to profile(s)")
    live.add_argument("--task", action="append", help="limit to golden task id(s)")
    live.add_argument("--out", default="factory/evals/reports/live.jsonl")
    live.add_argument("--dry-run", action="store_true", help="validate fixtures and print the plan only")
    cmp_ = sub.add_parser("compare", help="compare a live JSONL report with a stored baseline")
    cmp_.add_argument("report")
    cmp_.add_argument("--baseline", default="factory/evals/baselines/live.json")
    cmp_.add_argument("--update-baseline", action="store_true")
    args = ap.parse_args(argv)

    if args.cmd == "offline":
        from . import contracts, scenarios
        failed = 0
        contract = contracts.run_all()
        results = scenarios.run_all()
        report = {"contracts": contract, "scenarios": [
            {"id": r.scenario, "passed": r.passed, "failures": r.failures, "known_gaps": r.known_gaps} for r in results]}
        if args.json:
            print(json.dumps(report, indent=2))
        for name, violations in contract.items():
            failed += bool(violations)
            if not args.json:
                print(f"[{'FAIL' if violations else 'ok'}] contract {name}")
                for v in violations:
                    print(f"       - {v}")
        for r in results:
            failed += not r.passed
            if not args.json:
                print(f"[{'ok' if r.passed else 'FAIL'}] scenario {r.scenario}")
                for f in r.failures:
                    print(f"       - {f}")
                for g in r.known_gaps:
                    print(f"       ~ known gap: {g}")
        if not args.json:
            print(f"{len(contract)} contracts, {len(results)} scenarios, {failed} failing")
        return 1 if failed else 0
    from . import live as live_mod
    if args.cmd == "live":
        return live_mod.main(args)
    return live_mod.compare_main(args)


if __name__ == "__main__":
    sys.exit(main())
