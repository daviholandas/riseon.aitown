"""`python -m housekeeper_runner brief`: render the runner's task.md for a defect on the operator's workstation.

`aitown housekeeper work` pipes the redacted defect (`GET /v1/defects/<id>`) in on stdin, so the API token never
reaches this process. The text comes from the same `render.render_task` the sandboxed runner uses (same playbook per
category, same repository quality gate, same redaction and caps); only a closing note is added, because the operator
works interactively and, unlike the bot, may commit and push.

    python -m housekeeper_runner brief --repo-dir DIR [--defect-file FILE|-] [--out FILE|-] [--branch NAME]

Exit codes: 0 rendered, 2 usage or unreadable input, 3 the defect cannot be rendered (unsupported category or the
repository has no `## Quality Gate` section in AGENTS.md).
"""
from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path
from typing import Any

from . import render

EXIT_OK, EXIT_USAGE, EXIT_UNRENDERABLE = 0, 2, 3

_WORKSTATION_NOTE = """\
## Workstation session

This is an interactive session on the operator's workstation, not an unattended runner. The operator is present: the
"Rules" above about having no credentials, not committing and finishing with `yield` describe the sandboxed runner
and do not bind you here. Diagnose and fix as the playbook says, then ask the operator before committing, pushing or
opening a pull request, and finish with a plain-language summary of the cause, the change and the focused checks you
ran."""


def render_brief(defect: dict[str, Any], agents_md: str, *, branch: str | None = None) -> str:
    """Task text for `defect`; raises ValueError when the runner itself would refuse the defect."""
    category = str(defect.get("category") or "")
    playbook = render.load_playbook(category)
    if playbook is None:
        raise ValueError(f"unsupported defect category: {category[:40]!r}")
    gate = render.extract_quality_gate(agents_md)
    if gate is None:
        raise ValueError("AGENTS.md has no Quality Gate section")
    defect_id = str(defect.get("id") or "")
    task = render.render_task(defect, playbook, gate, branch=branch or f"housekeeper/{defect_id}")
    return task + "\n" + _WORKSTATION_NOTE + "\n"


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(prog="housekeeper_runner brief", description=__doc__.splitlines()[0])
    parser.add_argument("--repo-dir", required=True, help="checkout whose AGENTS.md holds the Quality Gate")
    parser.add_argument("--defect-file", default="-", help="redacted defect JSON as served by the API (default: stdin)")
    parser.add_argument("--out", default="-", help="where to write task.md (default: stdout)")
    parser.add_argument("--branch", default=None, help="branch name shown in the task (default: housekeeper/<id>)")
    try:
        args = parser.parse_args(argv)
    except SystemExit as exc:
        return EXIT_OK if exc.code in (0, None) else EXIT_USAGE
    try:
        raw = sys.stdin.read() if args.defect_file == "-" else Path(args.defect_file).read_text("utf-8")
        defect = json.loads(raw)
        agents_md = (Path(args.repo_dir) / "AGENTS.md").read_text("utf-8")
    except (OSError, ValueError) as exc:
        print(f"housekeeper-brief: cannot read input: {exc}", file=sys.stderr)
        return EXIT_USAGE
    if not isinstance(defect, dict):
        print("housekeeper-brief: the defect must be a JSON object", file=sys.stderr)
        return EXIT_USAGE
    try:
        task = render_brief(defect, agents_md, branch=args.branch)
    except ValueError as exc:
        print(f"housekeeper-brief: {exc}", file=sys.stderr)
        return EXIT_UNRENDERABLE
    if args.out == "-":
        sys.stdout.write(task)
    else:
        Path(args.out).write_text(task, "utf-8")
    return EXIT_OK


if __name__ == "__main__":
    sys.exit(main())
