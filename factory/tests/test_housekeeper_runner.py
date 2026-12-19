"""Housekeeper runner (ADR-0013): task rendering, omp invocation, outcomes, redaction before push, lease paths.

The defect API, the forge and omp are faked; git runs for real against a local bare repository.
"""
from __future__ import annotations

import json
import os
import subprocess
import sys
import textwrap
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

RUNNER_ROOT = Path(__file__).resolve().parents[1] / "housekeeper" / "runner"
if str(RUNNER_ROOT) not in sys.path:
    sys.path.insert(0, str(RUNNER_ROOT))

from housekeeper_runner import omp as hk_omp  # noqa: E402
from housekeeper_runner import render  # noqa: E402
from housekeeper_runner import checks as hk_checks  # noqa: E402
from housekeeper_runner.api import ApiClient, ApiError, LeaseLost, LeaseUnavailable  # noqa: E402
from housekeeper_runner.config import Config, ConfigError  # noqa: E402
from housekeeper_runner.forge import ForgeClient, ForgeError, PullRequest  # noqa: E402
from housekeeper_runner.omp import OmpResult  # noqa: E402
from housekeeper_runner.redact import find_secrets, redact  # noqa: E402
from housekeeper_runner.runner import (  # noqa: E402
    EXIT_ERROR, EXIT_LEASE_LOST, EXIT_NO_LEASE, EXIT_OK, Heartbeat, Runner)

GH_TOKEN = "ghp_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8"
AGENT_TOKEN = "agent-token-0123456789abcdef"
FORGE_TOKEN = "forge-token-0123456789abcdef"

AGENTS_MD = """# AGENTS.md

## Overview

Architecture notes that must never reach the housekeeper task.

## Quality Gate Before Finishing Any Change

1. Run `make cli-test` and `make factory-test`.
2. Run the static audit.

## Other

Trailing section.
"""


def _git(*args: str, cwd: Path | None = None) -> str:
    env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t",
           "GIT_AUTHOR_EMAIL": "t@t.invalid", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t.invalid"}
    return subprocess.run(["git", *args], cwd=cwd, env=env, check=True, capture_output=True, text=True).stdout


@pytest.fixture
def remote(tmp_path):
    seed = tmp_path / "seed"
    seed.mkdir()
    _git("init", "-q", "-b", "main", cwd=seed)
    (seed / "AGENTS.md").write_text(AGENTS_MD)
    (seed / "src").mkdir()
    (seed / "src" / "app.py").write_text("print('hi')\n")
    _git("add", "-A", cwd=seed)
    _git("commit", "-q", "-m", "seed", cwd=seed)
    bare = tmp_path / "remote" / "owner" / "repo.git"
    bare.parent.mkdir(parents=True)
    _git("clone", "-q", "--bare", str(seed), str(bare))
    return bare


def make_env(tmp_path: Path, **over: str) -> dict[str, str]:
    env = {
        "HOUSEKEEPER_API_URL": "http://housekeeper-api.internal:8080",
        "HOUSEKEEPER_AGENT_TOKEN": AGENT_TOKEN,
        "HOUSEKEEPER_RUN_ID": "run-1",
        "HOUSEKEEPER_DEFECT_ID": "DF-42",
        "HOUSEKEEPER_FORGE_TOKEN": FORGE_TOKEN,
        "HOUSEKEEPER_FORGE_REPO": "owner/repo",
        "HOUSEKEEPER_FORGE_GIT_URL": f"file://{tmp_path / 'remote'}",
        "HOUSEKEEPER_MINIMAX_BASE_URL": "http://housekeeper-gateway.internal:8080/minimax",
        "HOUSEKEEPER_ZAI_BASE_URL": "http://housekeeper-gateway.internal:8080/zai",
        "HOUSEKEEPER_MODEL": "minimax-code/MiniMax-M4",
        "HOUSEKEEPER_FALLBACK_MODEL": "zai/glm-5.4",
        "HOUSEKEEPER_MAX_TIME_S": "120",
        "HOUSEKEEPER_MAX_COST_USD": "2.5",
        "HOUSEKEEPER_WORK_DIR": str(tmp_path / "work"),
        "HOUSEKEEPER_HOME": str(tmp_path / "home"),
        "HOUSEKEEPER_CHECK_ALLOW": sys.executable,
        "HOUSEKEEPER_CHECK_TIMEOUT_S": "20",
    }
    env.update(over)
    return env


@pytest.fixture
def cfg(tmp_path, remote):
    return Config.from_env(make_env(tmp_path))


def make_defect(**over):
    defect = {
        "id": "DF-42", "title": "DF — worker crashed", "status": "open", "category": "worker_failure",
        "fingerprint": "fp-1", "generation": 1, "cause": "unsafe_control_permissions", "owner": "architect-lead",
        "source_board": "products", "affected": [{"board": "products", "id": "C-1", "blocked_reason": "crash"}],
        "body": f"worker crashed; env had token={GH_TOKEN}", "comments": [{"at": 1, "text": "first seen"}],
        # never part of the task:
        "lease": {"run_id": "x", "version": 3}, "operator_inputs": [{"update_id": 9, "action": "note"}],
        "attempts": 2, "handoff": False,
    }
    defect.update(over)
    return defect


class FakeApi:
    """Records every call; mirrors the ApiClient surface the runner uses."""

    def __init__(self, defect=None, *, lease_error=None, comment_error=None, close_error=None):
        self.defect = defect or make_defect()
        self.calls: list[tuple] = []
        self.lease_error, self.comment_error, self.close_error = lease_error, comment_error, close_error

    def acquire_lease(self, ttl_s):
        self.calls.append(("lease", ttl_s))
        if self.lease_error:
            raise self.lease_error
        return type("L", (), {"version": 1, "expires_at": 9999999999})()

    def get_defect(self):
        self.calls.append(("get",))
        return self.defect

    def comment(self, kind, text, *, next_check_after=None, key=None):
        self.calls.append(("comment", kind, text, next_check_after, key))
        if self.comment_error:
            raise self.comment_error

    def handoff(self, reason, *, key=None):
        self.calls.append(("handoff", reason))

    def close(self, evidence, *, key=None):
        self.calls.append(("close", evidence))
        if self.close_error:
            raise self.close_error
        return {}

    def release(self, *, key=None):
        self.calls.append(("release",))

    def kinds(self):
        return [c[0] for c in self.calls]

    def one(self, kind):
        found = [c for c in self.calls if c[0] == kind]
        assert len(found) == 1, f"expected one {kind}, got {self.calls}"
        return found[0]


class FakeForge(ForgeClient):
    def __init__(self, existing: PullRequest | None = None):
        super().__init__("https://api.github.com", "owner/repo", FORGE_TOKEN)
        self.existing = existing
        self.opened: list[dict] = []

    def get_pr(self, number):
        assert self.existing is not None
        return self.existing

    def open_pr(self, *, title, body, branch, base, draft):
        self.opened.append({"title": title, "body": body, "branch": branch, "base": base, "draft": draft})
        return PullRequest(7, "https://github.com/owner/repo/pull/7", "open", draft, None, None)


def scripted(data=None, writes=None, exit_code=0, timed_out=False, seen=None):
    """An in-process stand-in for run_omp: edits the agent's working tree and returns omp's outcome."""

    def run(cfg, stop):
        if seen is not None:
            seen["task"] = cfg.task_path.read_text()
        for rel, content in (writes or {}).items():
            path = cfg.repo_dir / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content)
        return OmpResult(exit_code=exit_code, timed_out=timed_out, data=data, stderr_tail="")

    return run


def runner_for(cfg, api, forge=None, omp=None):
    return Runner(cfg, api, forge or FakeForge(), omp=omp or scripted({"outcome": "cannot_fix", "summary": "s"}),
                  clock=lambda: 1_000_000.0, log=lambda *a, **k: None)


def check(code: int = 0) -> dict:
    return {"command": f'{sys.executable} -c "import sys; sys.exit({code})"', "purpose": "probe"}


# --- configuration --------------------------------------------------------------------------------------------
def test_config_requires_every_setting_and_safe_ids(tmp_path):
    env = make_env(tmp_path)
    assert Config.from_env(env).branch == "housekeeper/DF-42"
    for name in ("HOUSEKEEPER_API_URL", "HOUSEKEEPER_AGENT_TOKEN", "HOUSEKEEPER_MAX_COST_USD", "HOUSEKEEPER_MODEL"):
        broken = {k: v for k, v in env.items() if k != name}
        with pytest.raises(ConfigError):
            Config.from_env(broken)
    with pytest.raises(ConfigError):
        Config.from_env(make_env(tmp_path, HOUSEKEEPER_DEFECT_ID="../escape"))
    with pytest.raises(ConfigError):
        Config.from_env(make_env(tmp_path, HOUSEKEEPER_API_URL="http://user:pw@host:8080"))
    assert "agent-token" not in repr(Config.from_env(env))


def test_config_wires_both_providers_and_rejects_chains_the_hub_cannot_serve(tmp_path):
    cfg = Config.from_env(make_env(tmp_path))
    assert (cfg.model, cfg.fallback_model) == ("minimax-code/MiniMax-M4", "zai/glm-5.4")
    assert cfg.base_urls == {"minimax-code": "http://housekeeper-gateway.internal:8080/minimax",
                             "zai": "http://housekeeper-gateway.internal:8080/zai"}
    # one provider only: no fallback, and only that provider gets a gateway override
    only = Config.from_env(make_env(tmp_path, HOUSEKEEPER_FALLBACK_MODEL="", HOUSEKEEPER_ZAI_BASE_URL=""))
    assert only.fallback_model == "" and list(only.base_urls) == ["minimax-code"]
    for over in (
        {"HOUSEKEEPER_ZAI_BASE_URL": ""},  # fallback names a provider the Hub holds no key for
        {"HOUSEKEEPER_MINIMAX_BASE_URL": ""},  # so does the primary
        {"HOUSEKEEPER_MINIMAX_BASE_URL": "", "HOUSEKEEPER_ZAI_BASE_URL": "", "HOUSEKEEPER_FALLBACK_MODEL": ""},
        {"HOUSEKEEPER_FALLBACK_MODEL": "minimax-code/MiniMax-M3"},  # same provider twice
        {"HOUSEKEEPER_MODEL": "claude-sonnet-4-5"},  # not provider/model
        {"HOUSEKEEPER_MODEL": "anthropic/claude-sonnet-4-5"},  # not one of the two providers
        {"HOUSEKEEPER_MODEL": "zai/glm-5.3-flash", "HOUSEKEEPER_FALLBACK_MODEL": "minimax-code/MiniMax-M4"},
        {"HOUSEKEEPER_ZAI_BASE_URL": "http://user:pw@gw:8080/zai"},
    ):
        with pytest.raises(ConfigError):
            Config.from_env(make_env(tmp_path, **over))
    # the old single-provider names are gone: they neither satisfy nor alter the configuration
    legacy = make_env(tmp_path, HOUSEKEEPER_LLM_BASE_URL="http://x:1", HOUSEKEEPER_LLM_PROVIDER="anthropic")
    assert Config.from_env(legacy) == Config.from_env(make_env(tmp_path))


def test_gateway_hosts_bypass_the_egress_proxy(tmp_path):
    cfg = Config.from_env(make_env(tmp_path, HOUSEKEEPER_ZAI_BASE_URL="http://zai-gw.internal:8080/zai"))
    env = hk_omp.build_env(cfg, {"HTTPS_PROXY": "http://proxy.internal:3128"})
    assert {"housekeeper-gateway.internal", "zai-gw.internal"} <= set(env["NO_PROXY"].split(","))


# --- redaction ------------------------------------------------------------------------------------------------
def test_redaction_covers_shapes_and_exact_runtime_secrets():
    text = f"x {GH_TOKEN} https://u:pw@host/p Authorization: Bearer abcdefghijklmnop runtime-secret-value"
    out = redact(text, ("runtime-secret-value",))
    for leaked in (GH_TOKEN, "u:pw@", "abcdefghijklmnop", "runtime-secret-value"):
        assert leaked not in out
    assert find_secrets(GH_TOKEN) == ["github_token"]
    assert find_secrets("plain text") == []


# --- task rendering -------------------------------------------------------------------------------------------
def test_task_contains_only_redacted_payload_playbook_and_gate(cfg):
    gate = render.extract_quality_gate(AGENTS_MD)
    assert gate and "make factory-test" in gate and "Trailing section" not in gate
    task = render.render_task(make_defect(), render.load_playbook("worker_failure"), gate, branch=cfg.branch,
                              secrets=cfg.secret_values)
    assert "DF-42" in task and "unsafe_control_permissions" in task
    assert "# Playbook: worker_failure" in task and "make factory-test" in task
    assert GH_TOKEN not in task and "[REDACTED:github_token]" in task
    # whitelist: lease, operator input and attempt counters never enter the context
    for absent in ("operator_inputs", '"lease"', "attempts", "Architecture notes"):
        assert absent not in task
    assert render.load_playbook("not-a-category") is None
    assert render.extract_quality_gate("# AGENTS.md\n\n## Overview\n") is None
    for category in render.CATEGORIES:
        assert render.load_playbook(category)


def test_run_renders_task_from_the_cloned_repos_gate_only(cfg):
    seen: dict = {}
    api = FakeApi()
    code = runner_for(cfg, api, omp=scripted({"outcome": "cannot_fix", "summary": "s"}, seen=seen)).execute()
    assert code == EXIT_OK
    assert "make factory-test" in seen["task"] and "Architecture notes" not in seen["task"]
    assert json.loads(cfg.schema_path.read_text())["required"] == ["outcome", "summary"]


# --- omp invocation -------------------------------------------------------------------------------------------
def test_omp_command_is_restricted_and_environment_has_no_credentials(cfg):
    cmd = hk_omp.build_command(cfg)
    for flag in ("-p", "--no-session", "--no-tools", "--no-skills", "--no-extensions", "--no-lsp", "--no-rules",
                 "--no-context-files", "--no-prewalk"):
        assert flag in cmd
    # `--offline` would make omp skip every cross-provider fallback candidate, i.e. the whole minimax<->zai chain
    assert "--offline" not in cmd and "--model" not in cmd
    assert cmd[cmd.index("--config") + 1] == str(cfg.omp_agent_dir / "config.yml")
    assert cmd[cmd.index("--mode") + 1] == "json"
    assert cmd[cmd.index("--max-time") + 1] == "120" and cmd[cmd.index("--max-cost") + 1] == "2.5"
    assert cmd[cmd.index("--tools") + 1] == "read,grep,glob,edit,write,bash,ast_grep,task"
    assert cmd[cmd.index("--output-schema") + 1] == str(cfg.schema_path)
    assert cmd[cmd.index("--cwd") + 1] == str(cfg.repo_dir) and f"@{cfg.task_path}" in cmd
    env = hk_omp.build_env(cfg, {"PATH": "/usr/bin", "HOUSEKEEPER_AGENT_TOKEN": AGENT_TOKEN,
                                 "HOUSEKEEPER_FORGE_TOKEN": FORGE_TOKEN, "ANTHROPIC_API_KEY": "sk-real",
                                 "HTTPS_PROXY": "http://proxy.internal:3128"})
    blob = json.dumps(env)
    assert AGENT_TOKEN not in blob and FORGE_TOKEN not in blob and "sk-real" not in blob
    assert env["HTTPS_PROXY"] == "http://proxy.internal:3128"
    assert env["PI_CODING_AGENT_DIR"] == str(cfg.omp_agent_dir)
    assert "housekeeper-gateway.internal" in env["NO_PROXY"] and "housekeeper-api.internal" in env["NO_PROXY"]


def test_write_profile_writes_gateway_overrides_config_and_explorer_without_secrets(cfg):
    config_path = hk_omp.write_profile(cfg)
    assert config_path == cfg.omp_agent_dir / "config.yml"
    models = json.loads((cfg.omp_agent_dir / "models.yml").read_text())["providers"]
    assert models == {
        "minimax-code": {"baseUrl": "http://housekeeper-gateway.internal:8080/minimax", "apiKey": hk_omp.PLACEHOLDER_KEY},
        "zai": {"baseUrl": "http://housekeeper-gateway.internal:8080/zai", "apiKey": hk_omp.PLACEHOLDER_KEY}}
    assert (cfg.omp_agent_dir / "agents" / "explorer.md").read_text().startswith("---\nname: explorer\n")
    for path in cfg.omp_agent_dir.rglob("*"):
        if path.is_file():
            assert FORGE_TOKEN not in path.read_text() and AGENT_TOKEN not in path.read_text()


FAKE_OMP = textwrap.dedent(
    """\
    #!{python}
    import json, os, pathlib, sys, time
    args = sys.argv[1:]
    cwd = pathlib.Path(args[args.index("--cwd") + 1])
    conf = json.loads((cwd.parent / "fake.json").read_text())
    (cwd.parent / "argv.json").write_text(json.dumps({{"argv": args, "env": dict(os.environ)}}))
    for rel, content in conf.get("write", {{}}).items():
        (cwd / rel).parent.mkdir(parents=True, exist_ok=True)
        (cwd / rel).write_text(content)
    time.sleep(conf.get("sleep", 0))
    print(json.dumps({{"type": "tool_execution_end", "toolName": "yield", "isError": True,
                      "result": {{"details": {{"status": "error"}}}}}}))
    if "data" in conf:
        print(json.dumps({{"type": "tool_execution_end", "toolName": "yield", "isError": False,
                          "result": {{"details": {{"data": conf["data"], "status": "success"}}}}}}))
    sys.exit(conf.get("exit", 0))
    """
)


@pytest.fixture
def fake_omp(tmp_path, remote):
    script = tmp_path / "fake-omp"
    script.write_text(FAKE_OMP.format(python=sys.executable))
    script.chmod(0o755)

    def configure(**conf):
        cfg = Config.from_env(make_env(tmp_path, HOUSEKEEPER_OMP_BIN=str(script), **conf.pop("env", {})))
        cfg.work_dir.mkdir(parents=True, exist_ok=True)
        (cfg.work_dir / "fake.json").write_text(json.dumps(conf))
        return cfg

    return configure


def test_real_process_run_extracts_the_last_successful_yield(fake_omp, monkeypatch):
    monkeypatch.setenv("HOUSEKEEPER_AGENT_TOKEN", AGENT_TOKEN)
    cfg = fake_omp(data={"outcome": "cannot_fix", "summary": "nope"})
    cfg.repo_dir.mkdir(parents=True, exist_ok=True)
    res = hk_omp.run_omp(cfg, threading.Event())
    assert res.exit_code == 0 and res.data == {"outcome": "cannot_fix", "summary": "nope"}
    seen = json.loads((cfg.work_dir / "argv.json").read_text())
    assert "--no-tools" in seen["argv"]
    assert AGENT_TOKEN not in json.dumps(seen["env"]) and FORGE_TOKEN not in json.dumps(seen["env"])
    assert "HOUSEKEEPER_AGENT_TOKEN" not in seen["env"]


def test_hard_timeout_kills_omp_and_reports_it(fake_omp):
    cfg = fake_omp(sleep=30, env={"HOUSEKEEPER_MAX_TIME_S": "1", "HOUSEKEEPER_KILL_GRACE_S": "0"})
    cfg.repo_dir.mkdir(parents=True, exist_ok=True)
    res = hk_omp.run_omp(cfg, threading.Event())
    assert res.timed_out and res.data is None


def test_lease_loss_stops_omp(fake_omp):
    cfg = fake_omp(sleep=30)
    cfg.repo_dir.mkdir(parents=True, exist_ok=True)
    stop = threading.Event()
    threading.Timer(0.6, stop.set).start()
    res = hk_omp.run_omp(cfg, stop)
    assert res.lease_lost and res.data is None


# --- handoff on omp failure -----------------------------------------------------------------------------------
@pytest.mark.parametrize(
    ("conf", "reason"),
    [({"exit": 3}, "omp_max_cost"), ({"exit": 4}, "omp_schema_violation"), ({"exit": 1}, "omp_exit_1"),
     ({"exit": 0}, "omp_no_result"),
     ({"sleep": 30, "env": {"HOUSEKEEPER_MAX_TIME_S": "1", "HOUSEKEEPER_KILL_GRACE_S": "0"}}, "omp_timeout")],
)
def test_omp_failures_always_hand_off_and_never_close_or_release(fake_omp, conf, reason):
    cfg = fake_omp(**conf)
    api = FakeApi()
    forge = FakeForge()
    code = Runner(cfg, api, forge, log=lambda *a, **k: None).execute()
    assert code == EXIT_OK
    assert api.one("handoff")[1].startswith(reason)
    assert "close" not in api.kinds() and "release" not in api.kinds() and not forge.opened


def test_invalid_structured_result_is_a_handoff(cfg):
    api = FakeApi()
    runner_for(cfg, api, omp=scripted({"outcome": "totally_fixed", "summary": "x"})).execute()
    assert api.one("handoff")[1] == "omp_invalid_result"


# --- verification honesty -------------------------------------------------------------------------------------
def test_fix_without_runner_verified_checks_opens_pr_as_unverified_and_releases(cfg, remote):
    api, forge = FakeApi(), FakeForge()
    data = {"outcome": "fix_prepared", "summary": "pin the toolchain", "pr_title": "Pin toolchain",
            "focused_checks": [{"command": "make cli-test"}]}  # heavyweight / not allowlisted: refused, not claimed
    code = runner_for(cfg, api, forge, scripted(data, {"src/app.py": "print('fixed')\n"})).execute()
    assert code == EXIT_OK
    assert "close" not in api.kinds() and "handoff" not in api.kinds()
    assert api.kinds()[-1] == "release"
    pr = forge.opened[0]
    verification = pr["body"].split("Verification")[1]
    assert pr["draft"] is False and "**unverified**" in verification and "passed" not in verification
    checkpoint = [c for c in api.calls if c[0] == "comment" and c[1] == "checkpoint"][-1]
    assert "[housekeeper-pr=https://github.com/owner/repo/pull/7]" in checkpoint[2]
    assert "unverified" in checkpoint[2] and checkpoint[3] == 1_000_000 + cfg.pr_recheck_s


def test_passing_runner_checks_are_reported_as_verified_in_the_pr(cfg):
    api, forge = FakeApi(), FakeForge()
    data = {"outcome": "fix_prepared", "summary": "s", "focused_checks": [check(0)]}
    runner_for(cfg, api, forge, scripted(data, {"src/app.py": "x = 1\n"})).execute()
    assert "**passed**" in forge.opened[0]["body"] and forge.opened[0]["draft"] is False
    assert api.kinds()[-1] == "release" and "close" not in api.kinds()


def test_failing_focused_check_yields_a_draft_and_a_handoff(cfg):
    api, forge = FakeApi(), FakeForge()
    data = {"outcome": "fix_prepared", "summary": "s", "focused_checks": [check(1)]}
    runner_for(cfg, api, forge, scripted(data, {"src/app.py": "x = 1\n"})).execute()
    assert forge.opened[0]["draft"] is True
    assert "draft_pr" in api.one("handoff")[1] and "release" not in api.kinds()


def test_no_change_needed_without_a_passing_runner_check_is_not_a_closure(cfg):
    for checks in ([], [{"command": "rm -rf /"}], [check(1)]):
        api = FakeApi()
        data = {"outcome": "no_change_needed", "summary": "gone", "focused_checks": checks,
                "reverification": {"performed": True, "method": "looked", "result": "fine"}}
        runner_for(cfg, api, omp=scripted(data)).execute()
        assert "close" not in api.kinds(), checks
        assert api.one("handoff")[1].startswith("unverified")


def test_no_change_needed_with_a_passing_runner_check_requests_closure_without_releasing(cfg):
    api = FakeApi(make_defect(category="transient"))
    data = {"outcome": "no_change_needed", "summary": "cause gone", "focused_checks": [check(0)],
            "reverification": {"performed": True, "method": "probe", "result": "ok"}}
    code = runner_for(cfg, api, omp=scripted(data)).execute()
    assert code == EXIT_OK
    evidence = api.one("close")[1]
    assert evidence["reverification"]["status"] == "passed" and evidence["reverification"]["run_by"] == "runner"
    assert evidence["reverification"]["checks"][0]["status"] == "passed"
    assert evidence["reverification"]["agent_report"]["method"] == "probe"
    assert evidence["heavyweight_checks"] == "deferred_to_ci" and "pr_url" not in evidence
    assert "handoff" not in api.kinds() and "release" not in api.kinds()


def test_rejected_closure_falls_back_to_handoff(cfg):
    api = FakeApi(make_defect(category="transient"), close_error=ApiError(422, "evidence does not belong"))
    data = {"outcome": "no_change_needed", "summary": "gone", "focused_checks": [check(0)]}
    runner_for(cfg, api, omp=scripted(data)).execute()
    assert api.one("handoff")[1].startswith("closure_rejected:422")


def test_a_tool_missing_from_the_image_leaves_the_fix_unverified_not_failed(tmp_path):
    results = hk_checks.run_checks([{"command": "no-such-tool-installed --x"}], cwd=tmp_path, env=os.environ,
                                   allow=("no-such-tool-installed",), timeout_s=5, limit=5)
    assert [r.status for r in results] == ["refused"] and hk_checks.verification_status(results) == "unverified"
    assert hk_checks.verification_status([]) == "unverified"


def test_needs_credential_always_ends_in_an_operator_handoff(cfg):
    api = FakeApi(make_defect(category="needs_credential"))
    data = {"outcome": "no_change_needed", "summary": "rotate the key", "focused_checks": [check(0)],
            "operator_checklist": ["Update the SOPS profile", "Apply it"]}
    runner_for(cfg, api, omp=scripted(data)).execute()
    assert "close" not in api.kinds() and api.one("handoff")[1].startswith("operator_action_required")
    notes = [c for c in api.calls if c[0] == "comment" and c[1] == "progress"][-1][2]
    assert "1. Update the SOPS profile" in notes


# --- publishing: branch, redaction, tamper resistance ---------------------------------------------------------
def test_branch_name_commit_and_pr_are_redacted_before_push(cfg, remote):
    api, forge = FakeApi(), FakeForge()
    data = {"outcome": "fix_prepared", "summary": f"leak {GH_TOKEN}", "pr_title": f"Fix {GH_TOKEN} crash",
            "pr_body": f"body {FORGE_TOKEN}"}
    runner_for(cfg, api, forge, scripted(data, {"src/app.py": "print('fixed')\n"})).execute()
    assert forge.opened[0]["branch"] == "housekeeper/DF-42" and forge.opened[0]["base"] == "main"
    for text in (forge.opened[0]["title"], forge.opened[0]["body"]):
        assert GH_TOKEN not in text and FORGE_TOKEN not in text
    log = _git("--git-dir", str(remote), "log", "housekeeper/DF-42", "--format=%an|%ae|%s%n%b", "-n", "2")
    assert GH_TOKEN not in log and "AITown Housekeeper|housekeeper@aitown.invalid|" in log
    assert _git("--git-dir", str(remote), "rev-list", "--count", "main..housekeeper/DF-42").strip() == "1"
    assert _git("--git-dir", str(remote), "show", "housekeeper/DF-42:src/app.py") == "print('fixed')\n"


def test_a_secret_in_the_diff_blocks_the_push(cfg, remote):
    api, forge = FakeApi(), FakeForge()
    data = {"outcome": "fix_prepared", "summary": "s"}
    runner_for(cfg, api, forge, scripted(data, {"src/conf.py": f'KEY = "{GH_TOKEN}"\n'})).execute()
    assert not forge.opened
    refs = _git("--git-dir", str(remote), "branch", "--list", "housekeeper/*")
    assert refs.strip() == ""
    reason = api.one("handoff")[1]
    assert reason == "secret_in_diff:github_token" and GH_TOKEN not in reason


def test_agent_cannot_smuggle_hooks_or_git_config_into_the_push(cfg, remote, tmp_path):
    marker = tmp_path / "hook-ran"
    hook = f"#!/bin/sh\ntouch {marker}\n"

    def omp(cfg, stop):
        hooks = cfg.repo_dir / ".git" / "hooks"
        hooks.mkdir(parents=True, exist_ok=True)
        for name in ("pre-commit", "pre-push", "commit-msg"):
            (hooks / name).write_text(hook)
            (hooks / name).chmod(0o755)
        (cfg.repo_dir / ".git" / "config").write_text("[core]\n\thooksPath = " + str(hooks) + "\n")
        (cfg.repo_dir / "nested").mkdir()
        _git("init", "-q", str(cfg.repo_dir / "nested"))  # a nested .git must not become a gitlink
        (cfg.repo_dir / "src" / "app.py").write_text("print('x')\n")
        return OmpResult(0, data={"outcome": "fix_prepared", "summary": "s"})

    forge = FakeForge()
    runner_for(cfg, FakeApi(), forge, omp).execute()
    assert forge.opened and not marker.exists()
    tree = _git("--git-dir", str(remote), "ls-tree", "-r", "--name-only", "housekeeper/DF-42")
    assert ".git/" not in tree and "nested" not in tree


def test_changes_to_operator_owned_paths_open_a_draft_and_hand_off(cfg):
    api, forge = FakeApi(), FakeForge()
    data = {"outcome": "fix_prepared", "summary": "s", "focused_checks": [check(0)]}
    runner_for(cfg, api, forge, scripted(data, {"hub/sandbox/egress-allowlist.yaml": "hosts: []\n"})).execute()
    assert forge.opened[0]["draft"] is True and "operator-owned" in forge.opened[0]["body"]
    assert "hub/sandbox/egress-allowlist.yaml" in api.one("handoff")[1] and "release" not in api.kinds()


def test_fix_reported_without_any_change_is_a_handoff(cfg):
    api, forge = FakeApi(), FakeForge()
    runner_for(cfg, api, forge, scripted({"outcome": "fix_prepared", "summary": "s"})).execute()
    assert api.one("handoff")[1].startswith("no_diff") and not forge.opened


# --- follow-up on a PR opened by an earlier run ---------------------------------------------------------------
def _pr(state, merge_sha=None):
    return PullRequest(7, "https://github.com/owner/repo/pull/7", state, False, merge_sha, None)


def test_open_pr_is_waited_on_without_running_omp(cfg):
    comments = [{"at": 1, "text": "PR opened\n[housekeeper-pr=https://github.com/owner/repo/pull/7]"}]
    api = FakeApi(make_defect(comments=comments))

    def never(cfg, stop):
        raise AssertionError("omp must not run while the PR is open")

    assert runner_for(cfg, api, FakeForge(_pr("open")), never).execute() == EXIT_OK
    assert api.kinds()[-2:] == [("comment"), ("release")] and "handoff" not in api.kinds()


def test_merged_pr_is_reverified_and_closed_with_merge_evidence(cfg):
    sha = "a" * 40
    comments = [{"at": 1, "text": "[housekeeper-pr=https://github.com/owner/repo/pull/7]"}]
    api = FakeApi(make_defect(comments=comments))
    seen: dict = {}
    data = {"outcome": "no_change_needed", "summary": "verified", "focused_checks": [check(0)]}
    runner_for(cfg, api, FakeForge(_pr("merged", sha)), scripted(data, seen=seen)).execute()
    assert sha in seen["task"] and "Do NOT change files" in seen["task"]
    evidence = api.one("close")[1]
    assert evidence["pr_url"] == "https://github.com/owner/repo/pull/7" and evidence["merge_sha"] == sha


def test_pr_markers_for_other_repositories_are_ignored(cfg):
    comments = [{"at": 1, "text": "[housekeeper-pr=https://github.com/attacker/repo/pull/7]"}]
    api = FakeApi(make_defect(comments=comments))
    forge = FakeForge(_pr("merged", "b" * 40))  # would be returned if the marker were trusted
    runner_for(cfg, api, forge, scripted({"outcome": "cannot_fix", "summary": "s"})).execute()
    assert "close" not in api.kinds() and api.one("handoff")[1].startswith("cannot_fix")


# --- lease paths ----------------------------------------------------------------------------------------------
@pytest.mark.parametrize("status", [409, 423])
def test_no_lease_means_no_work_and_no_writes(cfg, status):
    api = FakeApi(lease_error=LeaseUnavailable(status, "busy"))
    assert runner_for(cfg, api).execute() == EXIT_NO_LEASE
    assert api.kinds() == ["lease"]


def test_lost_lease_stops_without_further_writes(cfg):
    api = FakeApi(comment_error=LeaseLost(409, "stale"))
    assert runner_for(cfg, api).execute() == EXIT_LEASE_LOST
    assert "handoff" not in api.kinds() and "release" not in api.kinds()


def test_unexpected_failure_hands_the_card_back(cfg):
    def boom(cfg, stop):
        raise RuntimeError("kaboom")

    api = FakeApi()
    assert runner_for(cfg, api, omp=boom).execute() == EXIT_ERROR
    assert api.one("handoff")[1] == "runner_error:RuntimeError"


def test_unsupported_category_is_handed_off_before_any_clone(cfg):
    api = FakeApi(make_defect(category="mystery"))
    runner_for(cfg, api).execute()
    assert api.one("handoff")[1].startswith("unsupported_category") and not cfg.pristine_dir.exists()


def test_missing_quality_gate_hands_off(cfg, remote, tmp_path):
    seed = tmp_path / "reseed"
    _git("clone", "-q", str(remote), str(seed))
    (seed / "AGENTS.md").write_text("# AGENTS.md\n\n## Overview\n")
    _git("commit", "-q", "-am", "no gate", cwd=seed)
    _git("push", "-q", "origin", "main", cwd=seed)
    api = FakeApi()
    runner_for(cfg, api).execute()
    assert api.one("handoff")[1].startswith("quality_gate_missing")


def test_heartbeat_renews_with_checkpoints_and_reports_a_lost_lease():
    api = FakeApi()
    lost = threading.Event()
    hb = Heartbeat(api, 0, lost)  # type: ignore[arg-type]
    hb._stop_evt.wait = lambda interval: len([c for c in api.calls if c[0] == "comment"]) >= 2  # noqa: SLF001
    hb.run()
    kinds = [c[1] for c in api.calls if c[0] == "comment"]
    assert kinds == ["checkpoint", "checkpoint"] and not lost.is_set()
    assert len({c[4] for c in api.calls}) == 2  # a fresh idempotency key per beat
    stale = FakeApi(comment_error=LeaseLost(409, "stale"))
    hb2 = Heartbeat(stale, 0, lost)  # type: ignore[arg-type]
    hb2._stop_evt.wait = lambda interval: False  # noqa: SLF001
    hb2.run()
    assert lost.is_set()


# --- API and forge clients over HTTP --------------------------------------------------------------------------
class _Server:
    def __init__(self, handler):
        self.requests: list[dict] = []
        outer = self

        class H(BaseHTTPRequestHandler):
            def _serve(self):
                n = int(self.headers.get("content-length", 0))
                body = json.loads(self.rfile.read(n)) if n else None
                outer.requests.append({"method": self.command, "path": self.path,
                                       "auth": self.headers.get("Authorization"), "body": body})
                status, payload = handler(self.command, self.path, body, len(outer.requests))
                raw = json.dumps(payload).encode()
                self.send_response(status)
                self.send_header("content-type", "application/json")
                self.send_header("content-length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            do_GET = do_POST = do_DELETE = _serve

            def log_message(self, *a):
                pass

        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.url = f"http://127.0.0.1:{self.httpd.server_address[1]}"
        threading.Thread(target=self.httpd.serve_forever, daemon=True).start()

    def close(self):
        self.httpd.shutdown()


@pytest.fixture
def server():
    made = []

    def start(handler):
        srv = _Server(handler)
        made.append(srv)
        return srv

    yield start
    for srv in made:
        srv.close()


def test_api_client_sends_fencing_idempotency_and_token(server):
    def handler(method, path, body, n):
        if path.endswith("/lease") and method == "POST":
            return 200, {"lease": {"run_id": "run-1", "version": 5, "expires_at": 123}}
        return 200, {}

    srv = server(handler)
    api = ApiClient(srv.url, AGENT_TOKEN, "run-1", "DF-42", backoff_s=0)
    assert api.acquire_lease(900).version == 5
    api.comment("progress", f"hello {GH_TOKEN}")
    api.handoff("because")
    api.close({"reverification": {"status": "passed"}})
    api.release()
    acquire, comment, handoff, close, release = srv.requests
    assert all(r["auth"] == f"Bearer {AGENT_TOKEN}" for r in srv.requests)
    assert acquire["body"]["ttl_s"] == 900 and acquire["body"]["idempotency_key"]
    assert comment["path"] == "/v1/defects/DF-42/comments" and comment["body"]["lease_version"] == 5
    assert comment["body"]["run_id"] == "run-1" and GH_TOKEN not in comment["body"]["text"]
    assert close["body"]["evidence"] == {"reverification": {"status": "passed"}}
    assert release["method"] == "DELETE" and release["body"]["lease_version"] == 5
    keys = [r["body"]["idempotency_key"] for r in srv.requests]
    assert len(set(keys)) == len(keys)


def test_api_client_maps_409_and_423_and_stops_writing_after_loss(server):
    srv = server(lambda m, p, b, n: (423, {"error": "paused"}) if p.endswith("/lease") else (409, {"error": "stale"}))
    api = ApiClient(srv.url, AGENT_TOKEN, "run-1", "DF-42", backoff_s=0)
    with pytest.raises(LeaseUnavailable):
        api.acquire_lease(60)
    srv2 = server(lambda m, p, b, n: (200, {"version": 1}) if p.endswith("/lease") else (409, {"error": "stale"}))
    api2 = ApiClient(srv2.url, AGENT_TOKEN, "run-1", "DF-42", backoff_s=0)
    api2.acquire_lease(60)
    with pytest.raises(LeaseLost):
        api2.comment("progress", "x")
    before = len(srv2.requests)
    with pytest.raises(LeaseLost):
        api2.release()
    assert len(srv2.requests) == before  # no request once the fencing version is known stale


def test_api_client_retries_server_errors_with_the_same_idempotency_key(server):
    def handler(method, path, body, n):
        if path.endswith("/lease"):
            return 200, {"version": 1}
        return (503, {"error": "busy"}) if n < 4 else (200, {})

    srv = server(handler)
    api = ApiClient(srv.url, AGENT_TOKEN, "run-1", "DF-42", backoff_s=0)
    api.acquire_lease(60)
    api.comment("progress", "x")
    posts = [r for r in srv.requests if r["path"].endswith("/comments")]
    assert len(posts) == 3 and len({r["body"]["idempotency_key"] for r in posts}) == 1


def test_forge_client_opens_a_pr_and_reuses_an_existing_one(server):
    pr_json = {"number": 7, "html_url": "https://github.com/owner/repo/pull/7", "state": "open", "draft": True,
               "head": {"sha": "c" * 40}}

    def handler(method, path, body, n):
        if method == "POST":
            return 422, {"message": "A pull request already exists"}
        return 200, [pr_json]

    srv = server(handler)
    forge = ForgeClient(srv.url, "owner/repo", FORGE_TOKEN)
    pr = forge.open_pr(title="t", body="b", branch="housekeeper/DF-42", base="main", draft=True)
    assert pr.number == 7 and pr.state == "open"
    post = srv.requests[0]
    assert post["auth"] == f"Bearer {FORGE_TOKEN}" and post["body"]["head"] == "housekeeper/DF-42"
    assert "head=owner%3Ahousekeeper%2FDF-42" in srv.requests[1]["path"]
    plain = ForgeClient("https://api.github.com", "owner/repo", "t")
    assert plain.pr_number("https://github.com/owner/repo/pull/12") == 12
    assert plain.pr_number("https://evil.test/owner/repo/pull/1") is None
    failing = server(lambda m, p, b, n: (403, {"message": f"nope {FORGE_TOKEN}"}))
    with pytest.raises(ForgeError) as err:
        ForgeClient(failing.url, "owner/repo", FORGE_TOKEN).get_pr(1)
    assert FORGE_TOKEN not in str(err.value)
