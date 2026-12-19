"""Git plumbing over HTTPS through the egress proxy.

The agent works in `repo/`, a copy of a pristine clone it can fully rewrite (including `.git`). Nothing the runner
commits or pushes is taken from that `.git`: the working tree is copied back into the untouched `pristine/` clone,
which is the only repository the runner credentials ever touch.
"""
from __future__ import annotations

import base64
import os
import shutil
import subprocess
from collections.abc import Mapping
from pathlib import Path

from .config import Config

_PASSTHROUGH = ("PATH", "LANG", "LC_ALL", "TZ", "SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE",
                "NODE_EXTRA_CA_CERTS", "GIT_SSL_CAINFO")
_PROXY = ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY")
_IDENTITY = {
    "GIT_AUTHOR_NAME": "AITown Housekeeper",
    "GIT_AUTHOR_EMAIL": "housekeeper@aitown.invalid",
    "GIT_COMMITTER_NAME": "AITown Housekeeper",
    "GIT_COMMITTER_EMAIL": "housekeeper@aitown.invalid",
}


class GitError(RuntimeError):
    pass


def proxy_env(environ: Mapping[str, str], cfg: Config | None = None) -> dict[str, str]:
    """Proxy variables in both cases; the defect API and the LLM gateway are always reached directly."""
    out: dict[str, str] = {}
    for name in _PROXY:
        value = environ.get(name) or environ.get(name.lower())
        if value:
            out[name], out[name.lower()] = value, value
    if cfg is not None and (out.get("HTTPS_PROXY") or out.get("HTTP_PROXY") or out.get("ALL_PROXY")):
        from urllib.parse import urlsplit

        direct = [h for h in (urlsplit(u).hostname for u in (cfg.api_url, *cfg.base_urls.values())) if h]
        merged = ",".join([*filter(None, [out.get("NO_PROXY", "")]), *direct])
        out["NO_PROXY"] = out["no_proxy"] = merged
    return out


def base_env(cfg: Config, environ: Mapping[str, str] | None = None) -> dict[str, str]:
    """A credential-free environment: what the agent and the focused checks may see."""
    environ = os.environ if environ is None else environ
    env = {k: environ[k] for k in _PASSTHROUGH if k in environ}
    env.setdefault("PATH", "/usr/local/bin:/usr/bin:/bin")
    env.update(proxy_env(environ, cfg))
    env.update({"HOME": str(cfg.home_dir), "TMPDIR": str(cfg.home_dir / "tmp"), "GIT_TERMINAL_PROMPT": "0",
                "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1", **_IDENTITY})
    return env


def push_env(cfg: Config, environ: Mapping[str, str] | None = None) -> dict[str, str]:
    """`base_env` plus the forge credential as a scoped HTTP header (never on a command line or in .git/config)."""
    env = base_env(cfg, environ)
    basic = base64.b64encode(f"x-access-token:{cfg.forge_token}".encode()).decode()
    env.update({"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": f"http.{cfg.forge_git_url}/.extraheader",
                "GIT_CONFIG_VALUE_0": f"Authorization: Basic {basic}"})
    return env


def _run(args: list[str], cwd: Path | None, env: dict[str, str], timeout: int = 300) -> str:
    try:
        proc = subprocess.run(["git", "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false", *args],
                              cwd=cwd, env=env, capture_output=True, text=True, timeout=timeout, check=False)
    except subprocess.TimeoutExpired as exc:
        raise GitError(f"git {args[0]} timed out") from exc
    if proc.returncode != 0:
        # stderr can echo the remote URL or header names; callers redact before anything leaves the container.
        raise GitError(f"git {args[0]} failed ({proc.returncode}): {proc.stderr.strip()[-400:]}")
    return proc.stdout


class Workspace:
    def __init__(self, cfg: Config):
        self.cfg = cfg
        self._read_env = base_env(cfg)
        self._write_env = push_env(cfg)
        self.base_sha = ""

    # --- setup ---------------------------------------------------------------------------------------------
    def clone(self) -> str:
        cfg = self.cfg
        for d in (cfg.pristine_dir, cfg.repo_dir):
            shutil.rmtree(d, ignore_errors=True)
        cfg.work_dir.mkdir(parents=True, exist_ok=True)
        (cfg.home_dir / "tmp").mkdir(parents=True, exist_ok=True)
        url = f"{cfg.forge_git_url}/{cfg.forge_repo}.git"
        _run(["clone", "--quiet", "--depth", "1", "--single-branch", "--branch", cfg.base_branch, url,
              str(cfg.pristine_dir)], None, self._write_env)
        # The clone persists no credential (the header came from the environment); drop the URL's remote anyway so
        # the agent's copy cannot push even by accident.
        _run(["checkout", "--quiet", "-b", cfg.branch], cfg.pristine_dir, self._read_env)
        self.base_sha = _run(["rev-parse", "HEAD"], cfg.pristine_dir, self._read_env).strip()
        shutil.copytree(cfg.pristine_dir, cfg.repo_dir, symlinks=True)
        _run(["remote", "remove", "origin"], cfg.repo_dir, self._read_env)
        return self.base_sha

    def read_agents_md(self) -> str:
        path = self.cfg.pristine_dir / "AGENTS.md"
        return path.read_text("utf-8", "replace") if path.is_file() else ""

    # --- publish -------------------------------------------------------------------------------------------
    def sync_from_agent(self) -> None:
        """Replace the pristine tree (not its `.git`) with the agent's tree (never its `.git`)."""
        dst, src = self.cfg.pristine_dir, self.cfg.repo_dir
        for entry in dst.iterdir():
            if entry.name == ".git":
                continue
            if entry.is_symlink() or entry.is_file():
                entry.unlink()
            else:
                shutil.rmtree(entry)
        for entry in src.iterdir():
            if entry.name == ".git":
                continue
            target = dst / entry.name
            if entry.is_symlink():
                os.symlink(os.readlink(entry), target)
            elif entry.is_dir():
                shutil.copytree(entry, target, symlinks=True, ignore=shutil.ignore_patterns(".git"))
            else:
                shutil.copy2(entry, target, follow_symlinks=False)

    def stage(self) -> None:
        _run(["add", "-A"], self.cfg.pristine_dir, self._read_env)

    def has_changes(self) -> bool:
        proc = subprocess.run(["git", "diff", "--cached", "--quiet"], cwd=self.cfg.pristine_dir, env=self._read_env,
                              check=False)
        return proc.returncode == 1

    def changed_paths(self) -> list[str]:
        out = _run(["diff", "--cached", "--name-only", "-z"], self.cfg.pristine_dir, self._read_env)
        return [p for p in out.split("\0") if p]

    def added_text(self) -> str:
        """Only the lines the change adds: what could leak a secret into the forge."""
        out = _run(["diff", "--cached", "--unified=0", "--no-color", "--no-ext-diff"], self.cfg.pristine_dir,
                   self._read_env)
        return "\n".join(line[1:] for line in out.splitlines() if line.startswith("+") and not line.startswith("+++"))

    def diff_size(self) -> int:
        out = _run(["diff", "--cached", "--no-color", "--no-ext-diff"], self.cfg.pristine_dir, self._read_env)
        return len(out.encode())

    def commit(self, message: str) -> str:
        _run(["commit", "--quiet", "--no-verify", "-m", message], self.cfg.pristine_dir, self._read_env)
        return _run(["rev-parse", "HEAD"], self.cfg.pristine_dir, self._read_env).strip()

    def push(self) -> None:
        # Only the runner's own namespace is ever force-pushed: the branch is rebuilt from the base on every attempt.
        _run(["push", "--quiet", "--force", "origin", f"HEAD:refs/heads/{self.cfg.branch}"], self.cfg.pristine_dir,
             self._write_env)
