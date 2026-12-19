"""Deterministic one-task run: lease -> fetch -> render -> clone -> omp -> publish -> report -> release/handoff.

The outcome of a run is what the defect API records, not this process's exit code:

    0   an outcome was recorded (closure requested, handed off, or lease released with a checkpoint)
    1   unexpected failure (a handoff was attempted)
    2   configuration error (nothing was touched)
    10  no lease: another run holds it, the factory is paused, or a cap is reached (nothing was touched)
    11  the lease was lost (fencing): the run stopped without writing
"""
from __future__ import annotations

import json
import re
import sys
import threading
import time
from collections.abc import Callable
from typing import Any

from . import render
from .api import ApiClient, ApiError, LeaseLost, LeaseUnavailable
from .checks import CheckResult, run_checks, verification_status
from .config import Config
from .forge import ForgeClient, ForgeError, PullRequest
from .gitops import GitError, Workspace, base_env
from .omp import OmpResult, run_omp
from .redact import find_secrets, redact, scrub_value

EXIT_OK, EXIT_ERROR, EXIT_CONFIG, EXIT_NO_LEASE, EXIT_LEASE_LOST = 0, 1, 2, 10, 11
_PR_MARKER = re.compile(r"\[housekeeper-pr=(https://[^\]\s]+)\]")
_OUTCOMES = ("fix_prepared", "no_change_needed", "needs_operator", "cannot_fix")


class Heartbeat(threading.Thread):
    """Renews the lease with `checkpoint` comments; sets `lost` when the fencing version is no longer current."""

    def __init__(self, api: ApiClient, interval_s: int, lost: threading.Event):
        super().__init__(daemon=True, name="housekeeper-heartbeat")
        self._api, self._interval, self.lost = api, interval_s, lost
        self._stop_evt = threading.Event()
        self._n = 0

    def run(self) -> None:
        while not self._stop_evt.wait(self._interval):
            self._n += 1
            try:
                self._api.comment("checkpoint", "heartbeat", key=f"hb-{self._n}")
            except LeaseLost:
                self.lost.set()
                return
            except ApiError:
                continue  # a transient API failure; the next beat retries before the lease expires

    def stop(self) -> None:
        self._stop_evt.set()
        if self.is_alive() and threading.current_thread() is not self:
            self.join(timeout=10)


class Runner:
    def __init__(self, cfg: Config, api: ApiClient, forge: ForgeClient, *,
                 omp: Callable[[Config, threading.Event], OmpResult] = run_omp,
                 clock: Callable[[], float] = time.time,
                 log: Callable[..., None] | None = None):
        self.cfg, self.api, self.forge, self._omp, self._clock = cfg, api, forge, omp, clock
        self._log = log or self._stderr_log
        self.ws = Workspace(cfg)
        self.lost = threading.Event()
        self._hb: Heartbeat | None = None

    # --- plumbing ------------------------------------------------------------------------------------------
    def _stderr_log(self, event: str, **fields: Any) -> None:
        line = redact(json.dumps({"event": event, "run": self.cfg.run_id, **fields}, default=str),
                      self.cfg.secret_values)
        print(line, file=sys.stderr, flush=True)

    def _scrub(self, value):
        return scrub_value(value, self.cfg.secret_values)

    def _quiesce(self) -> None:
        if self._hb is not None:
            self._hb.stop()

    def _handoff(self, reason: str) -> int:
        self._quiesce()
        self._log("handoff", reason=reason)
        try:
            self.api.handoff(reason)
        except LeaseLost:
            raise
        except ApiError as exc:
            self._log("handoff_failed", status=exc.status)
            return EXIT_ERROR
        return EXIT_OK

    def _handoff_with_notes(self, reason: str, notes: str) -> int:
        """A progress comment carries the diagnosis; the handoff reason stays short."""
        if notes.strip():
            try:
                self.api.comment("progress", notes)
            except LeaseLost:
                raise
            except ApiError as exc:
                self._log("comment_failed", status=exc.status)
        return self._handoff(reason)

    def _release(self) -> int:
        self._quiesce()
        try:
            self.api.release()
        except LeaseLost:
            raise
        except ApiError as exc:
            self._log("release_failed", status=exc.status)
            return EXIT_ERROR
        return EXIT_OK

    # --- entry ---------------------------------------------------------------------------------------------
    def execute(self) -> int:
        try:
            lease = self.api.acquire_lease(self.cfg.lease_ttl_s)
        except LeaseUnavailable as exc:
            self._log("no_lease", status=exc.status)
            return EXIT_NO_LEASE
        self._log("leased", version=lease.version, expires_at=lease.expires_at)
        self._hb = Heartbeat(self.api, self.cfg.heartbeat_s, self.lost)
        self._hb.start()
        try:
            return self._work()
        except LeaseLost:
            self._log("lease_lost")
            return EXIT_LEASE_LOST
        except BaseException as exc:  # noqa: BLE001 - always try to hand the card back, then re-raise fatal signals
            self._log("runner_error", error=type(exc).__name__)
            try:
                code = self._handoff(f"runner_error:{type(exc).__name__}")
            except LeaseLost:
                return EXIT_LEASE_LOST
            if not isinstance(exc, Exception):
                raise
            return EXIT_ERROR if code == EXIT_OK else code
        finally:
            self._quiesce()

    # --- the run -------------------------------------------------------------------------------------------
    def _work(self) -> int:
        cfg = self.cfg
        defect = self.api.get_defect()
        category = str(defect.get("category") or "")
        playbook = render.load_playbook(category)
        if playbook is None:
            return self._handoff(f"unsupported_category:{category[:40]}")
        self.api.comment("progress", f"Housekeeper run {cfg.run_id} started for category {category}.", key="start")

        try:
            self.ws.clone()
        except (GitError, OSError) as exc:
            self._log("clone_failed", error=str(exc))
            return self._handoff("clone_failed")
        gate = render.extract_quality_gate(self.ws.read_agents_md())
        if gate is None:
            return self._handoff("quality_gate_missing: AGENTS.md has no Quality Gate section")

        merged: PullRequest | None = None
        try:
            known = self._known_pr(defect)
            if known is not None and known.state == "open":
                return self._wait_for_pr(known)
            if known is not None and known.state == "merged":
                if not known.merge_sha:
                    return self._handoff(f"merge_sha_unavailable: {known.url}")
                merged = known
        except ForgeError as exc:
            self._log("forge_failed", status=exc.status)
            return self._handoff(f"forge_unavailable:{exc.status}")

        cfg.task_path.write_text(render.render_task(
            defect, playbook, gate, branch=cfg.branch, secrets=cfg.secret_values,
            merged_pr=(merged.url, merged.merge_sha or "") if merged else None))
        cfg.schema_path.write_text(render.load_schema_text())
        self._log("omp_start", context_bytes=cfg.task_path.stat().st_size, max_time_s=cfg.max_time_s,
                  max_cost_usd=cfg.max_cost_usd)

        res = self._omp(cfg, self.lost)
        self._log("omp_done", exit_code=res.exit_code, timed_out=res.timed_out, elapsed_s=round(res.elapsed_s, 1))
        if res.lease_lost or self.lost.is_set():
            raise LeaseLost(409, "lease lost during the omp run")
        failure = self._omp_failure(res)
        if failure:
            tail = " ".join(res.stderr_tail.split())[-200:]
            return self._handoff(f"{failure}" + (f": {tail}" if tail else ""))
        data = res.data or {}
        if data.get("outcome") not in _OUTCOMES or not isinstance(data.get("summary"), str):
            return self._handoff("omp_invalid_result")
        return self._dispatch(defect, category, data, merged)

    @staticmethod
    def _omp_failure(res: OmpResult) -> str | None:
        if res.timed_out:
            return "omp_timeout"
        if res.exit_code == 3:
            return "omp_max_cost"
        if res.exit_code == 4:
            return "omp_schema_violation"
        if res.exit_code != 0:
            return f"omp_exit_{res.exit_code}"
        return None if res.data is not None else "omp_no_result"

    def _known_pr(self, defect: dict[str, Any]) -> PullRequest | None:
        """The PR a previous run opened for this defect (its marker in a card comment), when it is still ours."""
        for comment in reversed(defect.get("comments") or []):
            match = _PR_MARKER.search(str(comment.get("text", ""))) if isinstance(comment, dict) else None
            number = self.forge.pr_number(match.group(1)) if match else None
            if number is not None:
                pr = self.forge.get_pr(number)
                return pr if pr.state in ("open", "merged") else None
        return None

    def _wait_for_pr(self, pr: PullRequest) -> int:
        self.api.comment(
            "checkpoint", f"PR still open: {pr.url}\n[housekeeper-pr={pr.url}]\nWaiting for review and CI.",
            next_check_after=int(self._clock()) + self.cfg.pr_recheck_s, key="pr-open")
        return self._release()

    # --- outcomes ------------------------------------------------------------------------------------------
    def _dispatch(self, defect: dict[str, Any], category: str, data: dict[str, Any], merged: PullRequest | None) -> int:
        outcome = data["outcome"]
        notes = self._notes(data)
        if category == "needs_credential" or outcome in ("needs_operator", "cannot_fix"):
            reason = "operator_action_required" if outcome == "needs_operator" or category == "needs_credential" \
                else "cannot_fix"
            return self._handoff_with_notes(f"{reason}: {data['summary'][:300]}", notes)
        results = self._run_checks(data)
        status = verification_status(results)
        if outcome == "no_change_needed":
            return self._close(category, data, results, status, merged)
        return self._publish(defect, category, data, results, status)

    @staticmethod
    def _notes(data: dict[str, Any]) -> str:
        lines = [f"Summary: {data.get('summary', '')}"]
        if data.get("diagnosis"):
            lines.append(f"Diagnosis: {data['diagnosis']}")
        for i, step in enumerate(data.get("operator_checklist") or [], 1):
            lines.append(f"{i}. {step}")
        return "\n".join(lines)

    def _run_checks(self, data: dict[str, Any]) -> list[CheckResult]:
        proposed = [c for c in (data.get("focused_checks") or []) if isinstance(c, dict)]
        results = run_checks(proposed, cwd=self.cfg.repo_dir, env=base_env(self.cfg), allow=self.cfg.check_allow,
                             timeout_s=self.cfg.check_timeout_s, limit=self.cfg.max_checks)
        for r in results:
            self._log("check", command=r.command, status=r.status, exit_code=r.exit_code)
        return results

    def _close(self, category: str, data: dict[str, Any], results: list[CheckResult], status: str,
               merged: PullRequest | None) -> int:
        if status != "passed":
            return self._handoff_with_notes(
                f"unverified: the cause is reported gone but no runner-run focused check passed ({status})",
                self._notes(data) + "\n" + self._checks_text(results))
        evidence: dict[str, Any] = {
            "category": category,
            "summary": data["summary"],
            "reverification": {
                "status": "passed", "scope": "focused", "run_by": "runner",
                "checks": [r.as_dict() for r in results],
                "agent_report": data.get("reverification"),
            },
            "heavyweight_checks": "deferred_to_ci",
        }
        if merged is not None:
            evidence.update({"pr_url": merged.url, "merge_sha": merged.merge_sha})
        self._quiesce()
        try:
            self.api.close(self._scrub(evidence))
        except LeaseLost:
            raise
        except ApiError as exc:
            self._log("close_rejected", status=exc.status)
            return self._handoff(f"closure_rejected:{exc.status}: {exc.message[:200]}")
        self._log("close_requested")
        return EXIT_OK  # the lease ends with the closure; releasing it here would race the applied transition

    def _checks_text(self, results: list[CheckResult]) -> str:
        if not results:
            return "Focused checks: none were run."
        return "Focused checks (run by the runner):\n" + "\n".join(f"- `{r.command}`: {r.status}" for r in results)

    def _protected(self, path: str) -> bool:
        return any(path == p.rstrip("/") or (p.endswith("/") and path.startswith(p)) for p in self.cfg.protected_paths)

    def _publish(self, defect: dict[str, Any], category: str, data: dict[str, Any], results: list[CheckResult],
                 status: str) -> int:
        cfg = self.cfg
        self.ws.sync_from_agent()
        self.ws.stage()
        if not self.ws.has_changes():
            return self._handoff_with_notes("no_diff: the agent reported a fix but changed nothing", self._notes(data))
        paths = self.ws.changed_paths()
        leaks = find_secrets(self.ws.added_text(), cfg.secret_values)
        if leaks:  # never echo the match; nothing has been committed or pushed
            return self._handoff("secret_in_diff:" + ",".join(leaks))
        if self.ws.diff_size() > cfg.max_diff_bytes:
            return self._handoff("diff_too_large")

        title = " ".join(redact(data.get("pr_title") or f"Housekeeper: {defect.get('title', '')}",
                                cfg.secret_values).split())[:100] or f"Housekeeper fix for {cfg.defect_id}"
        message = f"{title}\n\nDefect: {cfg.defect_id}\nRun: {cfg.run_id}"
        protected = sorted(p for p in paths if self._protected(p))
        draft = bool(protected) or status == "failed"
        why = "touches operator-owned paths: " + ", ".join(protected[:5]) if protected else \
            "a focused check failed" if status == "failed" else ""
        body = redact(
            f"{data.get('pr_body') or data['summary']}\n\n---\n"
            f"Defect `{cfg.defect_id}` ({category}), run `{cfg.run_id}`, branch `{cfg.branch}`.\n\n"
            f"Verification (focused, re-run by the runner): **{status}**\n{self._checks_text(results)}\n\n"
            "Heavyweight checks are deferred to CI. Prepared by the AITown Housekeeper; review and merge are manual."
            + (f"\n\nDraft because it {why}." if draft else ""), cfg.secret_values)
        try:
            head_sha = self.ws.commit(message)
            self.ws.push()
            pr = self.forge.open_pr(title=title, body=body, branch=cfg.branch, base=cfg.base_branch, draft=draft)
        except GitError as exc:
            self._log("push_failed", error=str(exc))
            return self._handoff("push_failed")
        except ForgeError as exc:
            self._log("pr_failed", status=exc.status)
            return self._handoff(f"pr_failed:{exc.status}: branch {cfg.branch} was pushed")
        self._log("pr_opened", url=pr.url, draft=draft, verification=status, files=len(paths))
        if draft:
            return self._handoff(f"draft_pr: {pr.url} {why}; verification {status}")
        self.api.comment(
            "checkpoint",
            f"PR opened: {pr.url}\n[housekeeper-pr={pr.url}]\nHead {head_sha}. Verification: {status} (focused, run by "
            "the runner); heavyweight checks are deferred to CI. Waiting for review.",
            next_check_after=int(self._clock()) + cfg.pr_recheck_s, key="pr-opened")
        return self._release()
