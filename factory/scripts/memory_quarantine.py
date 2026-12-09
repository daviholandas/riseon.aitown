#!/usr/bin/env python3
"""Operator tool for the memory quarantine ledger (run from the workstation/operator shell, never by an agent).

  memory_quarantine.py list [--status quarantined]
  memory_quarantine.py promote <id>
  memory_quarantine.py reject <id>
  memory_quarantine.py sweep        # expire overdue quarantined entries, list promoted entries past their TTL
"""
from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
from plugin import memory_policy as mp  # noqa: E402


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("cmd", choices=["list", "promote", "reject", "sweep"])
    ap.add_argument("id", nargs="?")
    ap.add_argument("--status")
    ap.add_argument("--ledger", help="override ledger path")
    args = ap.parse_args(argv)
    ledger = Path(args.ledger) if args.ledger else mp.ledger_path(mp.load_policy())
    if args.cmd == "list":
        for rec in mp.list_entries(ledger, args.status):
            print(json.dumps({k: rec.get(k) for k in ("id", "status", "source", "card", "profile", "ts", "expires_at", "content")}))
    elif args.cmd == "promote":
        rec = mp.promote(ledger, args.id)
        print(f"promoted {rec['id']}; the architect-lead may now write the exact content with 'quarantine={rec['id']}' in the header")
    elif args.cmd == "reject":
        mp.reject(ledger, args.id)
        print(f"rejected {args.id}")
    else:
        overdue = mp.expire(ledger)
        print("expired overdue quarantined entries")
        for eid in overdue:
            print(f"promoted entry {eid} is past its TTL: remove its fact from the fact store")
    return 0


if __name__ == "__main__":
    sys.exit(main())
