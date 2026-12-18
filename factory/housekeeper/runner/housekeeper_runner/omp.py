"""One-shot, non-interactive omp invocation (S0-verified against omp v19.8.2).

LLM path: the container holds no provider key. `models.yml` (in a throwaway agent dir under /tmp) overrides the
provider's `baseUrl` with the credential gateway and pins a placeholder key, so every request goes to the gateway,
which injects the real, budgeted credential. The built-in catalog still supplies model metadata and prices, which is
what lets `--max-cost` work.

Exit codes of omp in print mode: 0 result printed, 1 turn failure or `--max-time`, 2 usage, 3 `--max-cost`, 4 no
valid structured result.
"""
from __future__ import annotations

import json
import os
import signal
import subprocess
import threading
import time
from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path

from .config import Config
from .gitops import base_env

PLACEHOLDER_KEY = "housekeeper-gateway-placeholder"
# The only built-in tools the agent gets (`yield` is added by --output-schema). No eval, task, web, github or memory.
TOOLS = "read,grep,glob,edit,write,bash"


def write_models_yml(cfg: Config) -> Path:
    path = cfg.omp_agent_dir / "models.yml"
    path.parent.mkdir(parents=True, exist_ok=True)
    doc = {"providers": {cfg.llm_provider: {"baseUrl": cfg.llm_base_url, "apiKey": PLACEHOLDER_KEY}}}
    path.write_text(json.dumps(doc, indent=1) + "\n")  # JSON is valid YAML
    path.chmod(0o600)
    return path


def build_command(cfg: Config) -> list[str]:
    return [
        cfg.omp_bin, "-p", "--no-session", "--mode", "json",
        "--max-time", str(cfg.max_time_s),
        "--max-cost", f"{cfg.max_cost_usd:g}",
        "--output-schema", str(cfg.schema_path),
        "--no-tools", "--tools", TOOLS,
        "--no-skills", "--no-extensions", "--no-lsp", "--no-rules", "--no-context-files", "--no-title", "--no-pty",
        "--no-judge", "--no-spotlight", "--offline",
        "--approval-mode", "yolo",  # print mode has nobody to approve; the container and the tool list are the boundary
        "--model", f"{cfg.llm_provider}/{cfg.model}",
        "--cwd", str(cfg.repo_dir),
        f"@{cfg.task_path}",
        "Work the task in the attached file and finish by calling yield with the structured result.",
    ]


def build_env(cfg: Config, environ: Mapping[str, str] | None = None) -> dict[str, str]:
    """Credential-free: no agent token, no forge token, no LLM key (the placeholder lives in models.yml)."""
    env = base_env(cfg, environ)
    env["PI_CODING_AGENT_DIR"] = str(cfg.omp_agent_dir)
    return env


@dataclass
class OmpResult:
    exit_code: int | None
    timed_out: bool = False
    lease_lost: bool = False
    data: dict | None = None
    stderr_tail: str = ""
    elapsed_s: float = 0.0


def extract_result(events_path: Path) -> dict | None:
    """`data` of the last successful `yield` (valid only when omp exited 0)."""
    data = None
    if not events_path.is_file():
        return None
    with events_path.open("r", encoding="utf-8", errors="replace") as fh:
        for line in fh:
            if '"yield"' not in line or "tool_execution_end" not in line:
                continue
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                continue
            details = (event.get("result") or {}).get("details") or {}
            if (event.get("type") == "tool_execution_end" and event.get("toolName") == "yield"
                    and not event.get("isError") and details.get("status") == "success"
                    and isinstance(details.get("data"), dict)):
                data = details["data"]
    return data


def _kill(proc: subprocess.Popen) -> None:
    for sig, wait_s in ((signal.SIGTERM, 5), (signal.SIGKILL, 5)):
        try:
            os.killpg(proc.pid, sig)
        except ProcessLookupError:
            return
        try:
            proc.wait(timeout=wait_s)
            return
        except subprocess.TimeoutExpired:
            continue


def run_omp(cfg: Config, stop: threading.Event, environ: Mapping[str, str] | None = None) -> OmpResult:
    """Run omp to completion. `stop` (lease lost) or the hard deadline terminates it; the outcome is never inferred
    from partial output."""
    write_models_yml(cfg)
    env = build_env(cfg, environ)
    err_path = cfg.events_path.with_suffix(".stderr")
    started = time.monotonic()
    deadline = started + cfg.max_time_s + cfg.kill_grace_s
    timed_out = lease_lost = False
    with cfg.events_path.open("wb") as out, err_path.open("wb") as err:
        proc = subprocess.Popen(build_command(cfg), cwd=cfg.repo_dir, env=env, stdout=out, stderr=err,
                                stdin=subprocess.DEVNULL, start_new_session=True)
        while True:
            try:
                proc.wait(timeout=0.25)
                break
            except subprocess.TimeoutExpired:
                pass
            if stop.is_set():
                lease_lost = True
            elif time.monotonic() >= deadline:
                timed_out = True
            else:
                continue
            _kill(proc)
            break
    elapsed = time.monotonic() - started
    code = proc.returncode
    if code == 1 and elapsed >= cfg.max_time_s * 0.98:  # omp's own --max-time stop
        timed_out = True
    tail = err_path.read_bytes()[-600:].decode("utf-8", "replace") if err_path.is_file() else ""
    data = extract_result(cfg.events_path) if code == 0 and not (timed_out or lease_lost) else None
    return OmpResult(exit_code=code, timed_out=timed_out, lease_lost=lease_lost, data=data, stderr_tail=tail,
                     elapsed_s=elapsed)
