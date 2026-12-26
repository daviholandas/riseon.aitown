"""Optional GitHub Forge & CI read-only adapter (GitHub App JWT or read-only token)."""
from __future__ import annotations

import base64
import datetime as dt
import json
import os
import re
import shutil
import subprocess
import tempfile
import time
import urllib.parse
import urllib.request
from pathlib import Path

from .base import ForgeError, extract_valid_repos, valid_ref, valid_repo, http_json
from .credentials import resolve_github_role_token

try:
    from ..guards import redact as _redact
except ImportError:
    from guards import redact as _redact  # type: ignore

_MAX_CHECK_RUN_OUTPUT_CHARS = 2000

_APP_TOKEN_CACHE: dict[str, object] = {"token": "", "expires_epoch": 0.0, "cache_key": ""}


def _read_dotenv_keys(env_path: Path, keys: tuple[str, ...]) -> tuple[str, str]:
    if not env_path.is_file():
        return "", ""
    try:
        parsed: dict[str, str] = {}
        for line in env_path.read_text(encoding="utf-8", errors="replace").splitlines():
            s = line.strip()
            if not s or s.startswith("#") or "=" not in s:
                continue
            k, v = s.split("=", 1)
            k = k.strip()
            if k.startswith("export "):
                k = k[7:].strip()
            val = v.strip().strip("\"'")
            if val:
                parsed[k] = val
        for k in keys:
            if parsed.get(k):
                return parsed[k], f"{env_path.parent.name}/.env:{k}"
    except OSError:
        pass
    return "", ""


def _b64url(data: bytes) -> str:
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode("ascii")


def build_github_app_jwt(app_id: str, private_key_pem: str, *, now: int | None = None) -> str:
    ts = int(now if now is not None else time.time())
    header = _b64url(json.dumps({"alg": "RS256", "typ": "JWT"}, separators=(",", ":")).encode("utf-8"))
    payload = _b64url(json.dumps({"iat": ts - 60, "exp": ts + 540, "iss": app_id.strip()}, separators=(",", ":")).encode("utf-8"))
    signing_input = f"{header}.{payload}".encode("ascii")
    openssl = shutil.which("openssl") or ("/usr/bin/openssl" if Path("/usr/bin/openssl").exists() else "")
    if not openssl:
        raise ForgeError("openssl not available for GitHub App JWT signing")
    tmp_key: Path | None = None
    try:
        with tempfile.NamedTemporaryFile(mode="w", suffix=".pem", delete=False, encoding="utf-8") as fh:
            fh.write(private_key_pem)
            tmp_key = Path(fh.name)
        os.chmod(tmp_key, 0o600)
        proc = subprocess.run([openssl, "dgst", "-sha256", "-sign", str(tmp_key)], input=signing_input, capture_output=True, check=False, timeout=15)
        if proc.returncode != 0:
            raise ForgeError("openssl RS256 signing failed")
        return f"{header}.{payload}.{_b64url(proc.stdout)}"
    finally:
        if tmp_key is not None and tmp_key.exists():
            try:
                tmp_key.unlink()
            except OSError:
                pass


def _resolve_app_config() -> tuple[str, str, str]:
    values: dict[str, str] = {}
    env_home = os.environ.get("HERMES_HOME", "").strip()
    search_paths = [Path(env_home) / ".env"] if env_home else []
    key_triples = (
        ("AITOWN_GITHUB_APP_ID", "AITOWN_GITHUB_APP_INSTALLATION_ID", "AITOWN_GITHUB_APP_PRIVATE_KEY_PATH"),
        ("RISEON_GITHUB_APP_ID", "RISEON_GITHUB_APP_INSTALLATION_ID", "RISEON_GITHUB_APP_PRIVATE_KEY_PATH"),
    )
    for p in search_paths:
        for app_k, inst_k, key_k in key_triples:
            for k in (app_k, inst_k, key_k):
                v, _ = _read_dotenv_keys(p, (k,))
                if v:
                    values[k] = v
    for k in (
        "AITOWN_GITHUB_APP_ID", "AITOWN_GITHUB_APP_INSTALLATION_ID", "AITOWN_GITHUB_APP_PRIVATE_KEY_PATH",
        "RISEON_GITHUB_APP_ID", "RISEON_GITHUB_APP_INSTALLATION_ID", "RISEON_GITHUB_APP_PRIVATE_KEY_PATH",
    ):
        ev = os.environ.get(k, "").strip()
        if ev:
            values[k] = ev
    return (
        values.get("AITOWN_GITHUB_APP_ID") or values.get("RISEON_GITHUB_APP_ID", ""),
        values.get("AITOWN_GITHUB_APP_INSTALLATION_ID") or values.get("RISEON_GITHUB_APP_INSTALLATION_ID", ""),
        values.get("AITOWN_GITHUB_APP_PRIVATE_KEY_PATH") or values.get("RISEON_GITHUB_APP_PRIVATE_KEY_PATH", ""),
    )


def _mint_app_token_from_config(*, opener=None) -> tuple[str, str]:
    open_fn = opener or urllib.request.urlopen
    app_id, inst_id, key_path = _resolve_app_config()
    if not (app_id and inst_id and key_path):
        return "", ""
    pem_file = Path(os.path.expanduser(key_path))
    if not pem_file.is_file():
        return "", ""
    cache_key = f"{app_id}:{inst_id}:{pem_file}"
    now_ts = time.time()
    if (
        _APP_TOKEN_CACHE.get("cache_key") == cache_key
        and _APP_TOKEN_CACHE.get("token")
        and float(_APP_TOKEN_CACHE.get("expires_epoch") or 0.0) - 300 > now_ts
    ):
        return str(_APP_TOKEN_CACHE["token"]), f"github_app:{app_id}"
    try:
        pem = pem_file.read_text(encoding="utf-8")
        jwt_tok = build_github_app_jwt(app_id, pem, now=int(now_ts))
        url = f"https://api.github.com/app/installations/{urllib.parse.quote(inst_id, safe='')}/access_tokens"
        req = urllib.request.Request(
            url,
            data=b"{}",
            method="POST",
            headers={
                "Authorization": f"Bearer {jwt_tok}",
                "Accept": "application/vnd.github+json",
                "Content-Type": "application/json",
                "User-Agent": "aitown-governance",
            },
        )
        with open_fn(req, timeout=15) as resp:
            body = json.loads(resp.read() or b"{}")
        tok = str((body or {}).get("token") or "").strip()
        if not tok:
            return "", ""
        exp_raw = str((body or {}).get("expires_at") or "").strip()
        exp_epoch = now_ts + 3000
        if exp_raw:
            try:
                exp_epoch = dt.datetime.fromisoformat(exp_raw.replace("Z", "+00:00")).timestamp()
            except ValueError:
                pass
        _APP_TOKEN_CACHE.update({"token": tok, "expires_epoch": exp_epoch, "cache_key": cache_key})
        return tok, f"github_app:{app_id}"
    except Exception:
        return "", ""


def _read_token_file(path_str: str) -> str:
    raw = (path_str or "").strip()
    if not raw:
        return ""
    try:
        p = Path(os.path.expanduser(raw))
        return p.read_text(encoding="utf-8").strip() if p.is_file() else ""
    except OSError:
        return ""


def _dotenv_search_paths() -> list[Path]:
    paths: list[Path] = []
    seen: set[Path] = set()
    for var in ("AITOWN_HERMES_ROOT", "RISEON_HERMES_ROOT", "HERMES_HOME"):
        raw = os.environ.get(var, "").strip()
        if not raw:
            continue
        base = Path(os.path.expanduser(raw))
        candidates = [base / "profiles" / "architect-lead" / ".env", base / ".env"]
        for cand in candidates:
            if cand not in seen:
                seen.add(cand)
                paths.append(cand)
    return paths


def resolve_github_token_with_source(token: str | None = None) -> tuple[str, str]:
    if token and token.strip():
        return token.strip(), "explicit"
    role_tok, role_var = resolve_github_role_token()
    if role_tok:
        return role_tok, f"env:{role_var}"
    for file_var in ("AITOWN_GITHUB_APP_TOKEN_FILE", "RISEON_GITHUB_APP_TOKEN_FILE"):
        p = os.environ.get(file_var, "").strip()
        if p:
            val = _read_token_file(p)
            if val:
                return val, f"file:env:{file_var}"
    dotenv_paths = _dotenv_search_paths()
    for env_path in dotenv_paths:
        fpath, fsrc = _read_dotenv_keys(env_path, ("AITOWN_GITHUB_APP_TOKEN_FILE", "RISEON_GITHUB_APP_TOKEN_FILE"))
        if fpath:
            val = _read_token_file(fpath)
            if val:
                return val, f"file:{fsrc}"
    for env_name in (
        "AITOWN_GITHUB_APP_TOKEN",
        "AITOWN_GITHUB_READ_TOKEN",
        "AITOWN_GITHUB_TOKEN",
        "RISEON_GITHUB_APP_TOKEN",
        "RISEON_GITHUB_READ_TOKEN",
        "RISEON_GITHUB_TOKEN",
        "GITHUB_TOKEN",
    ):
        val = os.environ.get(env_name, "").strip()
        if val:
            return val, f"env:{env_name}"
    for env_path in dotenv_paths:
        val, src = _read_dotenv_keys(
            env_path,
            ("AITOWN_GITHUB_READ_TOKEN", "RISEON_GITHUB_READ_TOKEN", "GITHUB_TOKEN"),
        )
        if val:
            return val, src
    minted_tok, minted_src = _mint_app_token_from_config()
    if minted_tok:
        return minted_tok, minted_src
    return "", ""


class GitHubClient:
    """Optional GitHub read-only client."""

    provider_name = "github"

    def __init__(self, *, requester=None):
        self._request = requester or http_json

    def is_available(self) -> bool:
        tok, _ = resolve_github_token_with_source()
        return bool(tok)

    def auth_mode(self) -> str:
        tok, src = resolve_github_token_with_source()
        if src.startswith("file:") or src.startswith("github_app:") or tok.startswith("ghs_"):
            return "github_app"
        if tok.startswith("github_pat_"):
            return "fine_grained_pat"
        return "token" if tok else "unconfigured"

    def _get(self, path: str, *, token: str | None = None):
        tok, _ = resolve_github_token_with_source(token)
        if not tok:
            raise ForgeError("AITOWN_GITHUB_READ_TOKEN not set")
        status, body = self._request(
            "GET",
            "https://api.github.com" + path,
            {"Authorization": f"Bearer {tok}", "Accept": "application/vnd.github+json"},
        )
        if status != 200:
            raise ForgeError(f"GitHub {status}: {(body or {}).get('message', '')}")
        return body

    def pr_info(self, repo: str, pr: int, *, token: str | None = None) -> dict:
        if not valid_repo(repo):
            raise ForgeError("invalid repo")
        pull = self._get(f"/repos/{repo}/pulls/{int(pr)}", token=token)
        return {
            "provider": self.provider_name,
            "repo": repo,
            "number": int(pr),
            "state": pull.get("state"),
            "merged": bool(pull.get("merged") or pull.get("merged_at")),
            "merged_at": pull.get("merged_at"),
            "merged_commit_sha": pull.get("merge_commit_sha"),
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
            batch = self._get(f"/repos/{repo}/pulls/{int(pr)}/files?per_page=100&page={page}", token=token)
            files.extend(batch)
            if len(batch) < 100 or len(files) >= 300:
                return files
            page += 1

    def _required_branch_contexts(self, repo: str, branch: str, *, token: str | None = None) -> list[str]:
        if not branch or not valid_ref(branch):
            return []
        try:
            q_branch = urllib.parse.quote(branch, safe="")
            rules = self._get(f"/repos/{repo}/rules/branches/{q_branch}", token=token)
        except (ForgeError, AssertionError, ValueError):
            return []
        if not isinstance(rules, list):
            return []
        contexts: list[str] = []
        for rule in rules:
            if not isinstance(rule, dict) or rule.get("type") != "required_status_checks":
                continue
            params = rule.get("parameters") or {}
            for item in params.get("required_status_checks") or []:
                ctx_name = item.get("context") if isinstance(item, dict) else None
                if isinstance(ctx_name, str) and ctx_name and ctx_name not in contexts:
                    contexts.append(ctx_name)
        return contexts

    def ci_status(self, repo: str, ref: str, *, token: str | None = None, include_logs: bool = False) -> dict:
        if not valid_repo(repo) or not valid_ref(ref):
            raise ForgeError("invalid repo or ref")
        _, token_source = resolve_github_token_with_source(token)
        base_branch: str | None = None
        if ref.isdigit():
            pull = self._get(f"/repos/{repo}/pulls/{ref}", token=token)
            sha = pull["head"]["sha"]
            pr = {
                "number": int(ref),
                "state": pull["state"],
                "title": pull["title"],
                "mergeable_state": pull.get("mergeable_state"),
                "merged": bool(pull.get("merged") or pull.get("merged_at")),
                "merged_commit_sha": pull.get("merge_commit_sha"),
                "draft": bool(pull.get("draft")),
            }
            base_branch = (pull.get("base") or {}).get("ref")
        else:
            sha, pr = ref, None
        q = urllib.parse.quote(sha, safe="")
        source = "check_runs"
        degraded_check_runs = False
        check_runs_error: str | None = None
        jobs_list: list[dict] = []
        failed_steps: list[dict] = []
        try:
            runs = self._get(f"/repos/{repo}/commits/{q}/check-runs?per_page=100", token=token).get("check_runs", [])
            statuses = self._get(f"/repos/{repo}/commits/{q}/status", token=token).get("statuses", [])
            checks = [{"name": r["name"], "status": r["status"], "conclusion": r.get("conclusion"), "url": r.get("html_url")} for r in runs]
            for r in runs:
                conc = r.get("conclusion")
                is_failing = r.get("status") == "completed" and conc not in ("success", "skipped", "neutral", None)
                if not is_failing:
                    continue
                out = r.get("output") if isinstance(r.get("output"), dict) else {}
                out_parts = [
                    str(out.get(k)).strip()
                    for k in ("title", "summary", "text")
                    if isinstance(out.get(k), str) and out.get(k).strip()
                ]
                if not out_parts and not include_logs:
                    continue
                step_entry: dict = {
                    "workflow": r["name"],
                    "step": r["name"],
                    "state": str(conc or "failure"),
                    "exit_code": None,
                }
                if out_parts:
                    redacted_out = _redact("\n".join(out_parts)).strip()
                    if len(redacted_out) > _MAX_CHECK_RUN_OUTPUT_CHARS:
                        redacted_out = "...\n" + redacted_out[-(_MAX_CHECK_RUN_OUTPUT_CHARS - 4):]
                    step_entry["log_tail"] = redacted_out
                failed_steps.append(step_entry)
            checks += [{"name": s["context"], "status": "completed", "conclusion": s["state"], "description": s.get("description")} for s in statuses]
        except ForgeError as exc:
            if "GitHub 403" not in str(exc):
                raise
            source = "actions_runs"
            degraded_check_runs = True
            check_runs_error = str(exc)
            filter_param = "head_sha" if re.fullmatch(r"[0-9a-fA-F]{40}", sha) else "branch"
            wf_runs = self._get(f"/repos/{repo}/actions/runs?per_page=30&{filter_param}={q}", token=token).get("workflow_runs", [])
            seen_names: set[str] = set()
            checks = []
            if wf_runs and not re.fullmatch(r"[0-9a-fA-F]{40}", sha):
                sha = wf_runs[0].get("head_sha") or sha
            for r in wf_runs:
                name = r.get("name") or r.get("path") or f"run-{r.get('id')}"
                if name in seen_names:
                    continue
                seen_names.add(name)
                checks.append({
                    "name": name,
                    "status": r.get("status") or "completed",
                    "conclusion": r.get("conclusion"),
                    "url": r.get("html_url"),
                    "run_number": r.get("run_number"),
                    "event": r.get("event"),
                })
                run_id = r.get("id")
                if run_id:
                    try:
                        raw_jobs = self._get(f"/repos/{repo}/actions/runs/{int(run_id)}/jobs?per_page=100", token=token).get("jobs", [])
                    except (ForgeError, AssertionError, ValueError):
                        raw_jobs = []
                    for j in raw_jobs:
                        if not isinstance(j, dict) or not j.get("name"):
                            continue
                        jobs_list.append({
                            "workflow": name,
                            "name": j["name"],
                            "status": j.get("status") or "completed",
                            "conclusion": j.get("conclusion"),
                            "url": j.get("html_url"),
                        })
            try:
                statuses = self._get(f"/repos/{repo}/commits/{urllib.parse.quote(sha, safe='')}/status", token=token).get("statuses", [])
            except (ForgeError, AssertionError):
                statuses = []
            checks += [{"name": s["context"], "status": "completed", "conclusion": s["state"], "description": s.get("description")} for s in statuses]

        all_items = [*checks, *jobs_list]
        failing = [c["name"] for c in all_items if c["status"] == "completed" and c["conclusion"] not in ("success", "skipped", "neutral")]
        pending = [c["name"] for c in all_items if c["status"] != "completed" or c["conclusion"] == "pending"]
        required_contexts = self._required_branch_contexts(repo, base_branch, token=token) if base_branch else []
        missing_required: list[str] = []
        if required_contexts:
            success_names = {c["name"] for c in all_items if c.get("status") == "completed" and c.get("conclusion") == "success"}
            missing_required = [ctx for ctx in required_contexts if ctx not in success_names]
        all_skipped_jobs = bool(jobs_list) and all(j.get("status") == "completed" and j.get("conclusion") == "skipped" for j in jobs_list)
        all_green = bool(checks) and not failing and not pending and not missing_required and not all_skipped_jobs
        result = {
            "provider": self.provider_name,
            "repo": repo,
            "sha": sha,
            "pr": pr,
            "source": source,
            "degraded_check_runs": degraded_check_runs,
            "token_source": token_source or None,
            "checks": checks,
            "failing": failing,
            "pending": pending,
            "all_green": all_green,
        }
        if check_runs_error:
            result["check_runs_error"] = check_runs_error
        if required_contexts:
            result["required_contexts"] = required_contexts
            result["missing_required"] = missing_required
        if jobs_list:
            result["jobs"] = jobs_list
        if failed_steps:
            result["failed_steps"] = failed_steps
        return result

    def list_open_prs(self, repo: str, *, author_filter=("renovate[bot]", "app/renovate", "dependabot[bot]"), limit: int = 30, token: str | None = None) -> list[dict]:
        if not valid_repo(repo):
            raise ForgeError("invalid repo")
        take = max(1, min(int(limit), 100))
        rows = self._get(f"/repos/{repo}/pulls?state=open&per_page={take}&sort=updated&direction=desc", token=token)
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
        """List accessible GitHub repositories ordered by most recently updated."""
        take = max(1, min(int(limit), 100))
        rows = self._get(f"/user/repos?per_page={take}&sort=updated&direction=desc", token=token) or []
        return extract_valid_repos(rows)
