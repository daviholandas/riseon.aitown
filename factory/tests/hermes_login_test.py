#!/usr/bin/env python3
"""Prove the owner's logins stay in the Hermes root while a run works in its own home.

Inside the image, with the real Hermes code, in the home and environment aitown-hermes-role builds for a run:

- the Codex login in <root>/auth.json is read through <root>/profiles/<run-id>, and a refresh during the run
  rotates the chain in the root (the run home never gets a copy of it);
- the Claude Code login in <root>/claude is the one the plugin hands the Claude CLI, and a refresh commits to
  that same file;
- deleting the run home, as the launcher does when the run ends, loses neither login: the next run reads the
  renewed ones.

The credentials are fixtures and only the two token endpoints are faked; every read, refresh decision, lock and
commit is Hermes' own code. The sandbox side (no login ever reaches a worker) is proven by factory/tests/
sandbox_smoke.py.

Run: python3 factory/tests/hermes_login_test.py [--image aitown/hermes:dev]
"""

import argparse
import base64
import importlib.machinery
import importlib.util
import json
import os
import shutil
import subprocess
import sys
import time
import uuid
from pathlib import Path

LAUNCHER = "/usr/local/bin/aitown-hermes-role"
PLUGIN = "/opt/hermes-agent/plugins/model-providers/claude-subscription-directsdk-experimental"
RUN_ID = "loginproof"
RESULTS = []


def token(marker, expires_in=3600):
    """A fixture JWT-shaped access token with a real expiry claim."""
    payload = base64.urlsafe_b64encode(json.dumps({"exp": int(time.time()) + expires_in, "sub": marker}).encode())
    return f"fixture-header.{payload.rstrip(b'=').decode()}.fixture-signature"


CODEX_ACCESS, CODEX_ROTATED = token("codex-1"), token("codex-2")
CLAUDE_ACCESS, CLAUDE_ROTATED = "fixture-claude-access-1", "fixture-claude-access-2"


def check(condition, label):
    RESULTS.append(bool(condition))
    print(("ok   " if condition else "FAIL ") + label, flush=True)


def seed_logins(root):
    """The owner's logins, as `hermes auth add openai-codex` and `claude auth login` leave them in the root."""
    (root / "claude").mkdir(parents=True, exist_ok=True)
    (root / "auth.json").write_text(json.dumps({
        "active_provider": "openai-codex",
        "providers": {"openai-codex": {
            "tokens": {"access_token": CODEX_ACCESS, "refresh_token": "codex-refresh-1", "account_id": "fixture-account"},
            "last_refresh": "2026-01-01T00:00:00Z", "auth_mode": "chatgpt"}},
    }, indent=2), encoding="utf-8")
    (root / "claude" / ".credentials.json").write_text(json.dumps({
        "claudeAiOauth": {"accessToken": CLAUDE_ACCESS, "refreshToken": "claude-refresh-1",
                          "expiresAt": int(time.time() * 1000) - 60_000,  # expired: the run has to renew it
                          "scopes": ["user:inference"], "subscriptionType": "max"},
    }, indent=2), encoding="utf-8")


def enter_run(role, root, run_id):
    """The home and environment of a run, exactly as the launcher's main() builds them."""
    home = root / "profiles" / run_id
    env = role.run_environment(os.environ, root, home, "engineer", run_id)
    os.environ.clear()
    os.environ.update(env)
    from hermes_cli.gateway_runtime_start import DAEMON_STRIPPED_ENV
    for key in DAEMON_STRIPPED_ENV:
        os.environ.pop(key, None)
    role.prepare_home(root, "engineer", run_id)
    return home


def inside():
    loader = importlib.machinery.SourceFileLoader("aitown_hermes_role", LAUNCHER)
    role = importlib.util.module_from_spec(importlib.util.spec_from_loader("aitown_hermes_role", loader))
    loader.exec_module(role)

    root = Path(os.environ.get("HERMES_HOME") or role.DEFAULT_ROOT)
    seed_logins(root)
    home = enter_run(role, root, RUN_ID)

    from hermes_constants import get_default_hermes_root, get_hermes_home
    from hermes_cli import auth, auth_codex

    check(get_hermes_home() == home, "the run's own home is the active Hermes home")
    check(get_default_hermes_root() == root and auth._global_auth_file_path() == root / "auth.json",
          "Hermes resolves <root>/profiles/<run-id> back to the root that holds the owner's logins")

    # ── Codex: read, then a refresh in the middle of the run ──
    tokens = auth_codex._read_codex_tokens()["tokens"]
    check(tokens["access_token"] == CODEX_ACCESS and tokens["refresh_token"] == "codex-refresh-1",
          "the Codex login in the root is read through the run home")
    check(not (home / "auth.json").exists(), "no Codex credentials are copied into the run home")

    spent = []

    def codex_endpoint(access, refresh, timeout_seconds=30):
        spent.append(refresh)
        return {"access_token": CODEX_ROTATED, "refresh_token": "codex-refresh-2"}

    auth.refresh_codex_oauth_pure = codex_endpoint
    refreshed = auth_codex._refresh_codex_auth_tokens(tokens, 30)
    root_tokens = json.loads((root / "auth.json").read_text(encoding="utf-8"))["providers"]["openai-codex"]["tokens"]
    check(spent == ["codex-refresh-1"] and refreshed["refresh_token"] == "codex-refresh-2",
          "a Codex refresh during the run spends the root's refresh token")
    check(root_tokens["access_token"] == CODEX_ROTATED and root_tokens["refresh_token"] == "codex-refresh-2",
          "the rotated Codex chain is committed to the root, not to the run home")
    check(not (home / "auth.json").exists(), "the run home still holds no Codex credentials after the refresh")

    # ── Claude Code: the plugin's directory, then a refresh in the middle of the run ──
    from agent import anthropic_credentials as claude

    credentials = root / "claude" / ".credentials.json"
    check(claude.claude_code_credentials_path() == credentials and os.environ["CLAUDE_CONFIG_DIR"] == str(root / "claude"),
          "the Claude login directory is the root's, whatever home the run uses")
    sys.path.insert(0, PLUGIN)
    import directsdk_setup

    child = directsdk_setup.apply_profile_credential(directsdk_setup.apply_config_dir(dict(os.environ)))
    check(child.get("CLAUDE_CONFIG_DIR") == str(root / "claude") and "CLAUDE_CODE_OAUTH_TOKEN" not in child,
          "the Claude plugin hands the Claude CLI the root's login directory and no token of its own")

    expired = claude._claude_oauth_record(json.loads(credentials.read_text(encoding="utf-8")), "claude_code_credentials_file")
    check(expired and expired["accessToken"] == CLAUDE_ACCESS and not claude.is_claude_code_token_valid(expired),
          "the run reads the root's Claude login and finds it expired")

    def claude_endpoint(refresh_token, *, use_json=False):
        spent.append(refresh_token)
        return {"access_token": CLAUDE_ROTATED, "refresh_token": "claude-refresh-2",
                "expires_at_ms": int(time.time() * 1000) + 3_600_000, "scopes": ["user:inference"]}

    claude.refresh_anthropic_oauth_pure = claude_endpoint
    renewed = claude._refresh_oauth_token(expired)
    stored = json.loads(credentials.read_text(encoding="utf-8"))["claudeAiOauth"]
    check(spent[-1] == "claude-refresh-1" and renewed == CLAUDE_ROTATED, "a Claude refresh during the run renews the login")
    check(stored["accessToken"] == CLAUDE_ROTATED and stored["refreshToken"] == "claude-refresh-2"
          and stored["subscriptionType"] == "max", "the rotated Claude chain is committed to the root's login file")
    check(not list(home.rglob(".credentials.json")) and not (home / "claude").exists(),
          "no Claude credentials are copied into the run home")

    # ── The launcher deletes the home; the next run must still find both renewed logins ──
    shutil.rmtree(home)
    second = enter_run(role, root, RUN_ID + "2")
    check(auth_codex._read_codex_tokens()["tokens"]["refresh_token"] == "codex-refresh-2",
          "after the run home is gone, the next run reads the renewed Codex login from the root")
    check(claude.claude_code_credentials_path() == credentials
          and json.loads(credentials.read_text(encoding="utf-8"))["claudeAiOauth"]["refreshToken"] == "claude-refresh-2",
          "after the run home is gone, the renewed Claude login is still the root's")
    shutil.rmtree(second)
    return 0 if all(RESULTS) else 1


def host(image):
    volume = "aitown-login-proof-" + uuid.uuid4().hex[:8]
    subprocess.run(["docker", "volume", "create", volume], check=True, stdout=subprocess.DEVNULL)
    try:
        # A run home a killed launch left behind; the container's entry point must sweep it at start.
        subprocess.run(["docker", "run", "--rm", "--network", "none", "--entrypoint", "sh",
                        "-v", f"{volume}:/var/lib/aitown/hermes-home", image, "-c",
                        "mkdir -p /var/lib/aitown/hermes-home/profiles/leftover/sessions"], check=True)
        result = subprocess.run(
            ["docker", "run", "--rm", "--network", "none",
             "-v", f"{Path(__file__).resolve()}:/proof.py:ro",
             "-v", f"{volume}:/var/lib/aitown/hermes-home",
             "-e", "HERMES_HOME=/var/lib/aitown/hermes-home",
             image, "/opt/venv/bin/python3", "/proof.py", "--inside"],
            capture_output=True, text=True, timeout=600)
        sys.stdout.write(result.stdout)
        sys.stderr.write(result.stderr)
        swept = "removed abandoned run home leftover" in result.stderr
        print(("ok   " if swept else "FAIL ") + "the container's entry point removes an abandoned run home at start",
              flush=True)
        return result.returncode if result.returncode == 0 and swept else 1
    finally:
        subprocess.run(["docker", "volume", "rm", volume], capture_output=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--inside", action="store_true", help="run the proof inside the image")
    parser.add_argument("--image", default="aitown/hermes:dev")
    options = parser.parse_args()
    sys.exit(inside() if options.inside else host(options.image))
