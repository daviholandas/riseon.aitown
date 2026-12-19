"""Focused checks the runner executes itself, so "verified" never rests on the agent's word."""
from __future__ import annotations

import os
import shlex
import signal
import subprocess
import time
from collections.abc import Mapping
from dataclasses import asdict, dataclass
from pathlib import Path

from .redact import truncate

PASSED, FAILED, TIMEOUT, REFUSED = "passed", "failed", "timeout", "refused"


@dataclass
class CheckResult:
    command: str
    status: str
    exit_code: int | None = None
    duration_s: float = 0.0
    output_tail: str = ""

    def as_dict(self) -> dict:
        return asdict(self)


def is_allowed(tokens: list[str], allow: tuple[str, ...]) -> bool:
    if not tokens:
        return False
    for prefix in allow:
        head = shlex.split(prefix)
        if head and tokens[: len(head)] == head:
            return True
    return False


def run_checks(proposed: list[dict], *, cwd: Path, env: Mapping[str, str], allow: tuple[str, ...], timeout_s: int,
               limit: int) -> list[CheckResult]:
    """Run the allowlisted commands the agent proposed (no shell). Everything else is recorded as refused."""
    results: list[CheckResult] = []
    for item in proposed[:limit]:
        command = str(item.get("command", "")).strip()
        try:
            tokens = shlex.split(command)
        except ValueError:
            tokens = []
        if not is_allowed(tokens, allow):
            results.append(CheckResult(command, REFUSED))
            continue
        started = time.monotonic()
        try:
            proc = subprocess.Popen(tokens, cwd=cwd, env=dict(env), stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                    stderr=subprocess.STDOUT, start_new_session=True)
        except OSError as exc:  # the tool is not in this image: the check did not run, which is not a failure
            results.append(CheckResult(command, REFUSED, None, 0.0, f"could not start: {type(exc).__name__}"))
            continue
        try:
            out, _ = proc.communicate(timeout=timeout_s)
            status = PASSED if proc.returncode == 0 else FAILED
        except subprocess.TimeoutExpired:
            os.killpg(proc.pid, signal.SIGKILL)
            out, _ = proc.communicate()
            status = TIMEOUT
        tail = truncate(out.decode("utf-8", "replace")[-1500:], 1500)
        results.append(CheckResult(command, status, proc.returncode, round(time.monotonic() - started, 1), tail))
    for item in proposed[limit:]:
        results.append(CheckResult(str(item.get("command", "")).strip(), REFUSED))
    return results


def verification_status(results: list[CheckResult]) -> str:
    """`passed` only when at least one runner-run check exists and every proposed check ran and passed."""
    if any(r.status in (FAILED, TIMEOUT) for r in results):
        return "failed"
    if results and all(r.status == PASSED for r in results):
        return "passed"
    return "unverified"
