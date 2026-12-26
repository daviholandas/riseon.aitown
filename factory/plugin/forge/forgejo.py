"""Forgejo (Git + OCI Registry) + Woodpecker CI read-only adapter (default on-prem forge)."""
from __future__ import annotations

import base64
import os
import urllib.parse
from typing import Any

from .base import ForgeError, extract_valid_repos, valid_ref, valid_repo, http_json
from .credentials import resolve_forgejo_token

try:
    from ..guards import redact as _redact
except ImportError:
    from guards import redact as _redact  # type: ignore

_MAX_LOG_PIPELINES = 2
_MAX_LOG_STEPS_PER_PIPELINE = 4
_DEFAULT_LOG_LINES = 25
_VERBOSE_LOG_LINES = 60
_MAX_STEP_LOG_CHARS = 4000
_MAX_TOTAL_LOG_CHARS = 10000
_NON_FAILING_STEP_STATES = {"success", "skipped", "pending", "running"}


def _decode_woodpecker_log(entries: Any, *, max_lines: int, max_chars: int) -> str:
    """Decode Woodpecker log chunks, ignoring null/metadata entries, and return a redacted tail."""
    if not isinstance(entries, list) or max_lines <= 0 or max_chars <= 0:
        return ""
    chunks: list[str] = []
    for item in entries:
        if not isinstance(item, dict):
            continue
        raw = item.get("data")
        if not isinstance(raw, str) or not raw:
            continue
        try:
            decoded = base64.b64decode(raw, validate=False).decode("utf-8", errors="replace")
        except Exception:
            continue
        if decoded:
            chunks.append(decoded)
    if not chunks:
        return ""
    lines = [line for line in "".join(chunks).splitlines() if line.strip()]
    if not lines:
        return ""
    redacted = _redact("\n".join(lines[-max_lines:])).strip()
    if len(redacted) <= max_chars:
        return redacted
    if max_chars <= 4:
        return redacted[-max_chars:]
    return "...\n" + redacted[-(max_chars - 4):]


class ForgejoClient:
    """Read-only Forgejo + Woodpecker CI client over Tailnet HTTPS."""

    provider_name = "forgejo"

    def __init__(
        self,
        *,
        base_url: str | None = None,
        token: str | None = None,
        woodpecker_url: str | None = None,
        woodpecker_token: str | None = None,
        requester=None,
    ):
        self._base_url = (base_url if base_url is not None else os.environ.get("AITOWN_FORGEJO_URL", "")).strip().rstrip("/")
        # Explicit tokens win; otherwise the per-role token of the acting profile is resolved lazily on each
        # call (a multiplexed gateway serves several profiles from one client), see forge/credentials.py.
        self._token = (token or "").strip()
        self._wp_url = (
            woodpecker_url if woodpecker_url is not None else os.environ.get("AITOWN_WOODPECKER_URL", "")
        ).strip().rstrip("/")
        self._wp_token = (
            woodpecker_token if woodpecker_token is not None else os.environ.get("AITOWN_WOODPECKER_TOKEN", "")
        ).strip()
        self._request = requester or http_json

    def _effective_url(self) -> str:
        return self._base_url or os.environ.get("AITOWN_FORGEJO_URL", "").strip().rstrip("/")

    def _effective_token(self, token: str | None = None) -> str:
        if token and token.strip():
            return token.strip()
        return self._token or resolve_forgejo_token()[0]

    def _effective_wp_url(self) -> str:
        return self._wp_url or os.environ.get("AITOWN_WOODPECKER_URL", "").strip().rstrip("/")

    def _effective_wp_token(self) -> str:
        return self._wp_token or os.environ.get("AITOWN_WOODPECKER_TOKEN", "").strip()

    def is_available(self) -> bool:
        return bool(self._effective_url() and self._effective_token())

    def auth_mode(self) -> str:
        return "forgejo_token" if self.is_available() else "unconfigured"

    def _get(self, path: str, *, token: str | None = None):
        base = self._effective_url()
        tok = self._effective_token(token)
        if not base or not tok:
            raise ForgeError("AITOWN_FORGEJO_URL and a per-role Forgejo token (AITOWN_FORGEJO_<LEAD|ENGINEER|REVIEWER>_TOKEN) are required")
        status, body = self._request("GET", f"{base}/api/v1{path}", {"Authorization": f"token {tok}"})
        if status != 200:
            msg = (body or {}).get("message", "") if isinstance(body, dict) else ""
            raise ForgeError(f"Forgejo {status}: {msg}")
        return body

    def _wp_get_status(self, path: str) -> tuple[int | None, Any]:
        wp_url = self._effective_wp_url()
        wp_tok = self._effective_wp_token()
        if not (wp_url and wp_tok):
            return None, None
        try:
            status, body = self._request("GET", f"{wp_url}/api{path}", {"Authorization": f"Bearer {wp_tok}"})
        except Exception:
            return None, None
        return status, body

    def _wp_get(self, path: str):
        status, body = self._wp_get_status(path)
        return body if status == 200 else None

    def woodpecker_repo_active(self, repo: str) -> bool | None:
        """True/False when Woodpecker answers definitively; None when unknown (transient/auth/unconfigured)."""
        if not valid_repo(repo):
            return None
        if not (self._effective_wp_url() and self._effective_wp_token()):
            return None
        status, body = self._wp_get_status(f"/repos/lookup/{repo}")
        if status == 404:
            return False
        if status == 200 and isinstance(body, dict):
            if "active" in body:
                return bool(body["active"])
            return bool(body.get("id"))
        return None

    def pr_info(self, repo: str, pr: int, *, token: str | None = None) -> dict:
        if not valid_repo(repo):
            raise ForgeError("invalid repo")
        pull = self._get(f"/repos/{repo}/pulls/{int(pr)}", token=token)
        return {
            "provider": self.provider_name,
            "repo": repo,
            "number": int(pr),
            "state": pull.get("state"),
            "merged": bool(pull.get("merged")),
            "merged_at": pull.get("merged_at"),
            "merged_commit_sha": pull.get("merged_commit_sha"),
            "draft": bool(pull.get("draft")),
            "head_sha": str((pull.get("head") or {}).get("sha") or ""),
            "base_ref": (pull.get("base") or {}).get("ref"),
            "title": pull.get("title"),
            "html_url": pull.get("html_url"),
        }

    def pr_files(self, repo: str, pr: int, *, token: str | None = None) -> list[dict]:
        if not valid_repo(repo):
            raise ForgeError("invalid repo")
        files, page = [], 1
        while True:
            batch = self._get(f"/repos/{repo}/pulls/{int(pr)}/files?limit=50&page={page}", token=token) or []
            for item in batch:
                if isinstance(item, dict):
                    files.append({
                        "filename": item.get("filename", ""),
                        "additions": int(item.get("additions", 0) or 0),
                        "deletions": int(item.get("deletions", 0) or 0),
                        "previous_filename": item.get("previous_filename"),
                    })
            if len(batch) < 50 or len(files) >= 300:
                return files
            page += 1

    def _required_branch_contexts(self, repo: str, branch: str, *, token: str | None = None) -> list[str]:
        if not branch or not valid_ref(branch):
            return []
        try:
            q_branch = urllib.parse.quote(branch, safe="")
            prot = self._get(f"/repos/{repo}/branch_protections/{q_branch}", token=token)
        except ForgeError:
            return []
        if not isinstance(prot, dict) or not prot.get("enable_status_check"):
            return []
        return [str(c) for c in (prot.get("status_check_contexts") or []) if isinstance(c, str) and c]

    def _woodpecker_pipeline_details(
        self,
        repo_id: int,
        pipe_number: Any,
        *,
        max_lines: int,
        budget: list[int],
    ) -> tuple[list[dict], list[dict]]:
        try:
            num = int(pipe_number)
        except (TypeError, ValueError):
            return [], []
        detail = self._wp_get(f"/repos/{int(repo_id)}/pipelines/{num}")
        if not isinstance(detail, dict):
            return [], []
        workflows_summary: list[dict] = []
        failed_steps: list[dict] = []
        logs_fetched = 0
        for wf in detail.get("workflows") or []:
            if not isinstance(wf, dict):
                continue
            wf_name = str(wf.get("name") or f"workflow-{wf.get('pid', '?')}")
            steps_summary: list[dict] = []
            for step in wf.get("children") or []:
                if not isinstance(step, dict):
                    continue
                step_name = str(step.get("name") or f"step-{step.get('pid', '?')}")
                state = str(step.get("state") or "").lower()
                exit_code = step.get("exit_code")
                step_err = _redact(str(step.get("error")))[:300] if step.get("error") else ""
                summary_item: dict[str, Any] = {"name": step_name, "state": state}
                if exit_code is not None:
                    summary_item["exit_code"] = exit_code
                if step_err:
                    summary_item["error"] = step_err
                steps_summary.append(summary_item)

                is_failing = (bool(state) and state not in _NON_FAILING_STEP_STATES) or (
                    isinstance(exit_code, int) and exit_code != 0
                )
                if not is_failing:
                    continue
                fs: dict[str, Any] = {
                    "pipeline": num,
                    "workflow": wf_name,
                    "step": step_name,
                    "state": state or "failure",
                    "exit_code": exit_code,
                }
                if step_err:
                    fs["error"] = step_err
                step_id = step.get("id")
                if logs_fetched < _MAX_LOG_STEPS_PER_PIPELINE and budget[0] > 0 and step_id is not None:
                    try:
                        sid = int(step_id)
                    except (TypeError, ValueError):
                        sid = None
                    if sid is not None:
                        logs_fetched += 1
                        raw_logs = self._wp_get(f"/repos/{int(repo_id)}/logs/{num}/{sid}")
                        step_budget = min(_MAX_STEP_LOG_CHARS, budget[0])
                        log_tail = _decode_woodpecker_log(raw_logs, max_lines=max_lines, max_chars=step_budget)
                        if log_tail:
                            fs["log_tail"] = log_tail
                            budget[0] = max(0, budget[0] - len(log_tail))
                failed_steps.append(fs)
            workflows_summary.append({
                "name": wf_name,
                "state": str(wf.get("state") or "").lower(),
                "steps": steps_summary,
            })
        return workflows_summary, failed_steps

    def _woodpecker_checks(self, repo: str, sha: str, *, include_logs: bool = False) -> tuple[list[dict], list[dict]]:
        repo_meta = self._wp_get(f"/repos/lookup/{repo}")
        if not isinstance(repo_meta, dict) or not repo_meta.get("id"):
            return [], []
        repo_id = int(repo_meta["id"])
        pipelines = self._wp_get(f"/repos/{repo_id}/pipelines?perPage=20")
        if not isinstance(pipelines, list):
            return [], []
        checks: list[dict] = []
        all_failed_steps: list[dict] = []
        inspected = 0
        budget = [_MAX_TOTAL_LOG_CHARS]
        max_lines = _VERBOSE_LOG_LINES if include_logs else _DEFAULT_LOG_LINES
        for pipe in pipelines:
            if not isinstance(pipe, dict):
                continue
            if sha and pipe.get("commit") != sha:
                continue
            raw_status = str(pipe.get("status") or "").lower()
            if raw_status in {"pending", "running"}:
                status, conclusion = "in_progress", None
            elif raw_status == "success":
                status, conclusion = "completed", "success"
            elif raw_status in {"skipped", "killed"}:
                status, conclusion = "completed", "skipped"
            else:
                status, conclusion = "completed", raw_status or "failure"
            check: dict[str, Any] = {
                "name": f"woodpecker/#{pipe.get('number', '?')}",
                "status": status,
                "conclusion": conclusion,
                "url": f"{self._effective_wp_url()}/repos/{repo_id}/pipeline/{pipe.get('number')}",
                "event": pipe.get("event"),
            }
            if pipe.get("started"):
                check["started"] = pipe["started"]
            if pipe.get("finished"):
                check["finished"] = pipe["finished"]
            should_inspect = include_logs or raw_status == "killed" or conclusion not in {"success", "skipped", "neutral", None}
            if should_inspect and inspected < _MAX_LOG_PIPELINES:
                inspected += 1
                workflows_summary, pipe_failed = self._woodpecker_pipeline_details(
                    repo_id,
                    pipe.get("number"),
                    max_lines=max_lines,
                    budget=budget,
                )
                if workflows_summary:
                    check["workflows"] = workflows_summary
                all_failed_steps.extend(pipe_failed)
            checks.append(check)
        return checks, all_failed_steps

    def ci_status(self, repo: str, ref: str, *, token: str | None = None, include_logs: bool = False) -> dict:
        if not valid_repo(repo) or not valid_ref(ref):
            raise ForgeError("invalid repo or ref")
        base_branch: str | None = None
        if ref.isdigit():
            pull = self._get(f"/repos/{repo}/pulls/{int(ref)}", token=token)
            head = pull.get("head") or {}
            base = pull.get("base") or {}
            sha = str(head.get("sha") or "")
            base_branch = base.get("ref")
            pr = {
                "number": int(ref),
                "state": pull.get("state"),
                "title": pull.get("title"),
                "mergeable_state": "clean" if pull.get("mergeable") else "blocked",
                "merged": bool(pull.get("merged")),
                "merged_commit_sha": pull.get("merged_commit_sha"),
                "draft": bool(pull.get("draft")),
            }
        else:
            sha, pr = ref, None

        q_sha = urllib.parse.quote(sha, safe="")
        statuses = self._get(f"/repos/{repo}/commits/{q_sha}/statuses", token=token) or []
        checks = []
        seen: set[str] = set()
        for st in statuses:
            if not isinstance(st, dict):
                continue
            ctx = str(st.get("context") or "status")
            if ctx in seen:
                continue
            seen.add(ctx)
            raw_state = str(st.get("status") or "").lower()
            if raw_state == "pending":
                c_status, c_conc = "in_progress", None
            elif raw_state == "success":
                c_status, c_conc = "completed", "success"
            else:
                c_status, c_conc = "completed", raw_state or "failure"
            checks.append({
                "name": ctx,
                "status": c_status,
                "conclusion": c_conc,
                "url": st.get("target_url"),
                "description": st.get("description"),
            })

        wp_checks, failed_steps = self._woodpecker_checks(repo, sha, include_logs=include_logs)
        for wc in wp_checks:
            if wc["name"] not in seen:
                checks.append(wc)
                seen.add(wc["name"])

        failing = [c["name"] for c in checks if c["status"] == "completed" and c["conclusion"] not in ("success", "skipped", "neutral")]
        pending = [c["name"] for c in checks if c["status"] != "completed" or c["conclusion"] == "pending"]
        required_contexts = self._required_branch_contexts(repo, base_branch, token=token) if base_branch else []
        missing_required: list[str] = []
        if required_contexts:
            success_names = {c["name"] for c in checks if c["status"] == "completed" and c["conclusion"] == "success"}
            missing_required = [ctx for ctx in required_contexts if ctx not in success_names]

        all_green = bool(checks) and not failing and not pending and not missing_required
        result = {
            "provider": self.provider_name,
            "repo": repo,
            "sha": sha,
            "pr": pr,
            "source": "forgejo_woodpecker" if wp_checks else "forgejo_statuses",
            "token_source": "forgejo_token",
            "checks": checks,
            "failing": failing,
            "pending": pending,
            "all_green": all_green,
        }
        if failed_steps:
            result["failed_steps"] = failed_steps
        if required_contexts:
            result["required_contexts"] = required_contexts
            result["missing_required"] = missing_required
        if not checks:
            wp_active = self.woodpecker_repo_active(repo)
            if wp_active is not None:
                result["woodpecker_active"] = wp_active
        return result

    def list_open_prs(self, repo: str, *, author_filter=("renovate[bot]", "renovate-bot", "renovate", "dependabot[bot]"), limit: int = 30, token: str | None = None) -> list[dict]:
        if not valid_repo(repo):
            raise ForgeError("invalid repo")
        take = max(1, min(int(limit), 100))
        rows = self._get(f"/repos/{repo}/pulls?state=open&limit={take}", token=token) or []
        authors = set(author_filter or ())
        return [
            {
                "number": x.get("number"),
                "title": x.get("title"),
                "body": (x.get("body") or "")[:1000],
                "user": ((x.get("user") or {}).get("login")),
                "branch": ((x.get("head") or {}).get("ref")),
                "html_url": x.get("html_url"),
            }
            for x in rows
            if ((x.get("user") or {}).get("login") in authors or str((x.get("head") or {}).get("ref") or "").startswith("renovate/"))
        ]

    def list_repos(self, *, limit: int = 50, token: str | None = None) -> list[str]:
        """List accessible Forgejo repositories ordered by most recently updated."""
        take = max(1, min(int(limit), 100))
        body = self._get(f"/repos/search?limit={take}&sort=updated&order=desc", token=token)
        rows = body.get("data") if isinstance(body, dict) else body
        return extract_valid_repos(rows)
