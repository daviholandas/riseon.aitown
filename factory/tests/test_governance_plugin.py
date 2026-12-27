"""Policy engine and plugin guards/tools tests."""
from __future__ import annotations

import json
import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(REPO))

import plugin  # noqa: E402
from plugin import guards, tools  # noqa: E402
from plugin.policy import engine  # noqa: E402

POL = engine.Policy.load(REPO / "plugin" / "policy")
F = engine.FileChange
PRODUCT = "example-org/product-a"

def test_factory_configuration_commands_are_informational(monkeypatch):
    monkeypatch.setattr(tools, "is_lead_profile", lambda: True)
    monkeypatch.setattr(tools, "_panel_ctx", lambda _root: object())
    monkeypatch.setattr(tools.cp, "get_agents", lambda _ctx: {
        "profiles": [{"name": "architect-lead", "model": {"provider": "p", "default": "m"}}]
    })
    monkeypatch.setattr(tools.cp, "_sandbox_mode_from_repo", lambda _ctx: {"sandbox_mode": "docker-gvisor"})
    for command, key in (("model", "lead_model"), ("sandbox", "sandbox")):
        assert tools.cp.CONFIG_PR_LINKS[key] in tools.handle_factory_slash_command(command)
        assert tools.cp.CONFIG_PR_LINKS[key] in tools.handle_factory_slash_command(command + " invalid")


def test_factory_dispatch_control_returns_saved_state(monkeypatch):
    monkeypatch.setattr(tools, "is_lead_profile", lambda: True)
    monkeypatch.setattr(tools, "_panel_ctx", lambda _root: object())
    calls = []
    def save(_ctx, *, paused):
        calls.append(paused)
        return {"dispatcher": {"dispatch_in_gateway": not paused}, "restart_required": True}
    monkeypatch.setattr(tools.cp, "set_dispatcher_paused", save)
    assert json.loads(tools.factory_dispatch_control({"action": "pause"}))["restart_required"] is True
    assert "salva" in tools.handle_factory_slash_command("resume")
    assert calls == [True, False]



@pytest.mark.parametrize("path,pattern,hit", [
    (".github/workflows/ci.yml", ".github/workflows/**", True),
    ("./.github/workflows/ci.yml", ".github/workflows/**", True),
    ("Dockerfile", "**/Dockerfile*", True),
    ("svc/api/Dockerfile.prod", "**/Dockerfile*", True),
    ("src/auth/login.py", "**/auth/**", True),
    ("src/authority.py", "**/auth/**", False),
    ("docs/a/b.md", "docs/**", True),
    ("README.md", "**/*.md", True),
    ("src/readme.mdx", "**/*.md", False),
])
def test_globs(path, pattern, hit):
    assert bool(engine.path_matches(path, [pattern])) is hit


def test_most_restrictive_class_wins_and_renames_count():
    assert POL.classify(PRODUCT, [F("docs/x.md", 1, 0)]).risk == "routine"
    assert POL.classify(PRODUCT, [F("docs/x.md", 1), F("src/app.py", 1)]).risk == "feature"
    assert POL.classify(PRODUCT, [F("src/app.py"), F("go.mod")]).risk == "sensitive"
    assert POL.classify(PRODUCT, [F("go.mod"), F("deploy/app.yaml")]).risk == "infra"
    assert POL.classify(PRODUCT, [F("ci/old.yml", previous_path=".github/workflows/old.yml")]).risk == "infra"


def test_routine_size_limit_and_empty_changes_fail_closed():
    assert POL.classify(PRODUCT, [F("docs/x.md", 300, 0)]).risk == "feature"
    assert POL.classify(PRODUCT, []).risk == "feature"


def test_requested_class_raises_never_lowers():
    assert POL.classify(PRODUCT, [F("docs/x.md")], "sensitive").risk == "sensitive"
    infra = POL.classify(PRODUCT, [F("ansible/site.yml")], "routine")
    assert infra.risk == "infra" and infra.computed_risk == "infra"


def test_requirements_use_human_github_gates_without_pre_registration():
    assert POL.requirement(PRODUCT, "routine", "spec") == "none"
    assert POL.requirement(PRODUCT, "routine", "merge") == "checks"
    assert POL.requirement(PRODUCT, "routine", "deploy") == "checks"
    assert POL.requirement(PRODUCT, "feature", "spec") == "human"
    assert POL.requirement(PRODUCT, "feature", "merge") == "human"
    assert POL.requirement(PRODUCT, "feature", "deploy") == "checks"
    assert POL.requirement(PRODUCT, "sensitive", "spec") == "human"
    assert POL.requirement(PRODUCT, "sensitive", "deploy") == "human"
    assert POL.requirement(PRODUCT, "infra", "spec") == "human"
    assert POL.requirement(PRODUCT, "infra", "deploy") == "human"
    assert POL.requirement(PRODUCT, "feature", "release") == "human"


def test_security_sampling_is_deterministic_and_about_25_percent():
    picks = [engine.security_sample(PRODUCT, n, 4) for n in range(1, 2001)]
    assert picks == [engine.security_sample(PRODUCT, n, 4) for n in range(1, 2001)]
    assert 0.21 < sum(picks) / len(picks) < 0.29
    klass = POL.classify(PRODUCT, [F("src/x/security/a.py")])
    assert POL.security_review(PRODUCT, 1, klass)[0] is True


def test_digest_covers_engine_and_data_and_both_yaml_loaders_agree():
    import yaml
    from ruamel.yaml import YAML

    raw = (REPO / "plugin" / "policy" / "projects.yaml").read_bytes()
    assert yaml.safe_load(raw) == YAML(typ="safe", pure=True).load(raw.decode())
    assert len(POL.digest) == 64


def test_invalid_policy_is_rejected():
    with pytest.raises(engine.PolicyError):
        engine.Policy({"version": 1, "defaults": {"gates": {}}}, "x")


# ------------------------------------------------------------------ guards
@pytest.mark.parametrize("text", [
    "token ghp_" + "a" * 36, "AKIA" + "ABCDEFGHIJKLMNOP", "-----BEGIN OPENSSH " + "PRIVATE KEY-----",
    "bot 123456789:AA" + "b" * 33, "api_key = '" + "abcd1234" * 3 + "'", "sk-ant-" + "x" * 40,
])
def test_outbound_secrets_are_blocked(text):
    directive = guards.check_tool_call("send_message", {"message": {"text": text}})
    assert directive and directive["action"] == "block"
    assert "[REDACTED:" in guards.redact(text)


def test_benign_outbound_passes():
    assert guards.check_tool_call("kanban_comment", {"body": "PR #12 verde, sha abc123, token pelo nome GH_TOKEN"}) is None


@pytest.mark.parametrize("command", [
    "kubectl apply -f deploy.yaml", "k3s kubectl -n prod delete pod x", "kubectl --context x exec -it p -- sh",
    "argocd app sync product-a", "helm upgrade x chart", "gh pr merge 12 --squash --admin",
    "gh api repos/o/r/statuses/" + "a" * 40 + " -f state=success", "git push origin v1.2.3",
    "git push --force origin main", "gh api -X PUT repos/o/r/branches/main/protection",
])
def test_forbidden_platform_mutations_are_blocked(command):
    assert guards.check_tool_call("terminal", {"command": command})["action"] == "block"


@pytest.mark.parametrize("command", [
    "kubectl get pods -n prod", "argocd app get product-a", "git push origin feat/123-x",
    "gh pr view 12", "grep -rn riseon/human-approval docs", "gh api repos/o/r/rulesets",
])
def test_read_only_commands_pass(command):
    assert guards.check_tool_call("terminal", {"command": command}) is None


FORGEJO_WOODPECKER_BLOCKED = [
    "tea pulls merge 12", "tea pr merge 3 --style squash", "tea admin users list", "tea branches protect main",
    "curl -X POST -H 'Authorization: token $T' https://forge.example.com/api/v1/repos/o/r/pulls/3/merge -d '{\"Do\":\"merge\"}'",
    "http POST https://forge.example.com/api/v1/repos/o/r/pulls/9/merge",
    "curl -sS --request PUT https://forge.example.com/api/v1/repos/o/r/branch_protections/main",
    "curl -X PATCH https://forge.example.com/api/v1/repos/o/r/branch_protections/main -d @x.json",
    "tea api --method DELETE repos/o/r/branch_protections/main",
    "curl -d '{\"state\":\"success\"}' https://forge.example.com/api/v1/repos/o/r/statuses/abcdef1234567",
    "curl https://forge.example.com/api/v1/repos/o/r/statuses/main --data-raw x",
    "wget --post-data=x https://forge.example.com/api/v1/repos/o/r/statuses/main",
    "tea api -X POST /repos/o/r/statuses/abc123",
    "curl -X POST https://forge.example.com/api/v1/admin/users",
    "curl -X POST https://ci.example.com/api/repos/7/pipelines/12/approve",
    "curl -X POST https://ci.example.com/api/repos/7/pipelines/12",
    "curl -X DELETE https://ci.example.com/api/repos/7/secrets/deploy_key",
    "curl --json '{}' https://ci.example.com/api/repos/7/secrets",
    "woodpecker-cli pipeline approve o/r 12", "woodpecker pipeline restart o/r 3",
    "woodpecker-cli secret add --repository o/r --name x --value y",
]


@pytest.mark.parametrize("command", FORGEJO_WOODPECKER_BLOCKED)
def test_forgejo_and_woodpecker_mutations_are_blocked(command):
    directive = guards.check_tool_call("terminal", {"command": command})
    assert directive and directive["action"] == "block", command


@pytest.mark.parametrize("command", [
    "tea pulls list", "tea pulls create --title x", "tea issues list", "tea login list",
    "tea api /repos/o/r/branch_protections",
    "curl -s https://forge.example.com/api/v1/repos/o/r/branch_protections",
    "curl -fsSL https://forge.example.com/api/v1/repos/o/r/pulls/3/merge",       # -f is "fail", not data
    "curl -X GET https://forge.example.com/api/v1/repos/o/r/pulls/3/merge",
    "curl -sf https://forge.example.com/api/v1/repos/o/r/statuses/main",
    "curl -X POST https://forge.example.com/api/v1/repos/o/r/pulls -d '{}'",       # opening a PR is allowed
    "curl -X POST https://forge.example.com/api/v1/repos/o/r/issues/3/comments -d '{}'",
    "curl -X POST https://forge.example.com/api/v1/repos/o/r/pulls/3/reviews -d '{}'",
    "curl -X POST https://example.com/hook -d x",
    "git merge origin/main", "grep -rn 'pulls/3/merge' docs", "echo statuses/abc",
    "woodpecker-cli pipeline ls o/r", "woodpecker-cli pipeline info o/r 3",
    "curl -s https://ci.example.com/api/repos/7/pipelines",
    "curl https://ci.example.com/api/repos/7/pipelines/12 -H 'Authorization: Bearer x'",
])
def test_forgejo_and_woodpecker_reads_and_normal_workflow_pass(command):
    assert guards.check_tool_call("terminal", {"command": command}) is None, command


# ------------------------------------------------------------------ per-profile guards
REVIEWER_BLOCKED = [
    "git commit -m x", "git push origin review-branch", "git -C /workspaces/t push", "cd x && git commit -am y",
    "bash -lc 'git push origin x'", "git tag v1", "git rebase main", "env GIT_X=1 git push",
    "gh pr create", "gh pr edit 3", "gh pr review 3 --approve", "gh pr review 3 --request-changes", "gh issue close 4",
    "gh api -X POST repos/o/r/issues", "gh api repos/o/r/pulls/3/reviews -f event=APPROVE",
    "tea pulls create", "tea issues close 3", "tea pulls approve 3",
    "curl -X POST https://forge.example.com/api/v1/repos/o/r/issues -d '{}'",
    "curl -X PATCH https://forge.example.com/api/v1/repos/o/r/pulls/3 -d '{}'",
]
REVIEWER_ALLOWED = [
    "git status", "git diff main...HEAD", "git log --oneline -5", "git fetch origin pull/3/head", "git checkout pr-3",
    "git show HEAD", "git tag -l", "git tag --list 'v*'", "git blame x", "git grep push", "grep -rn commit docs",
    "tea pulls list", "gh pr view 3", "gh pr diff 3", "gh pr checks 3", "gh pr comment 3 --body hi",
    "gh pr review 3 --comment --body x", "gh api repos/o/r/pulls/3/files",
    "curl -s https://forge.example.com/api/v1/repos/o/r/pulls/3",
    "curl -X POST https://forge.example.com/api/v1/repos/o/r/issues/3/comments -d '{}'", "go test ./...",
]
MERGE_APPROVE_BLOCKED_FOR_EVERY_PROFILE = [
    "gh pr merge 12 --squash", "tea pulls merge 3", "tea pr merge 3 --style squash", "gh api -X PUT repos/o/r/pulls/3/merge",
    "curl -X PUT https://forge.example.com/api/v1/repos/o/r/pulls/3/merge", "gh pr review 3 --approve", "tea pulls approve 3",
    "curl -X POST https://forge.example.com/api/v1/repos/o/r/pulls/3/reviews -d '{\"event\":\"APPROVED\"}'",
    "git push origin main", "git push origin HEAD:main", "git push origin HEAD:refs/heads/master",
]
ENGINEER_ALLOWED = [
    "git commit -m x", "git push origin feat/12-x", "git push -u origin fix/main-menu", "git push origin feature/main",
    "git push origin HEAD", "gh pr create --draft", "tea pulls create --title x", "gh pr view 1", "git merge origin/main",
    "git checkout main", "git pull origin main",
    "curl -X POST https://forge.example.com/api/v1/repos/o/r/pulls -d '{}'",
    "curl -X POST https://forge.example.com/api/v1/repos/o/r/issues/3/comments -d '{}'",
]


@pytest.mark.parametrize("command", REVIEWER_BLOCKED)
def test_reviewer_cannot_commit_push_or_write_to_the_forge(command):
    d = guards.check_tool_call("terminal", {"command": command}, profile="reviewer")
    assert d and d["action"] == "block", command


@pytest.mark.parametrize("command", REVIEWER_ALLOWED)
def test_reviewer_read_commands_and_comments_stay_allowed(command):
    assert guards.check_tool_call("terminal", {"command": command}, profile="reviewer") is None, command


@pytest.mark.parametrize("profile", ["engineer", "reviewer", "architect-lead", None])
@pytest.mark.parametrize("command", MERGE_APPROVE_BLOCKED_FOR_EVERY_PROFILE)
def test_no_agent_merges_approves_or_pushes_to_the_default_branch(command, profile):
    d = guards.check_tool_call("terminal", {"command": command}, profile=profile)
    assert d and d["action"] == "block", (profile, command)


@pytest.mark.parametrize("command", ENGINEER_ALLOWED)
def test_engineer_normal_branch_and_pr_workflow_is_not_blocked(command):
    assert guards.check_tool_call("terminal", {"command": command}, profile="engineer") is None, command


def test_acting_profile_comes_from_hermes_home_or_profile_env_when_hook_has_none(monkeypatch):
    monkeypatch.delenv("HERMES_PROFILE", raising=False)
    monkeypatch.delenv("HERMES_PROFILE_NAME", raising=False)
    monkeypatch.setenv("HERMES_HOME", "/var/lib/aitown/hermes-home/profiles/reviewer")
    assert guards.check_tool_call("terminal", {"command": "git push origin x"})["action"] == "block"
    monkeypatch.setenv("HERMES_HOME", "/var/lib/aitown/hermes-home/profiles/engineer")
    assert guards.check_tool_call("terminal", {"command": "git push origin feat/x"}) is None
    monkeypatch.delenv("HERMES_HOME")
    monkeypatch.setenv("HERMES_PROFILE_NAME", "reviewer")
    assert guards.check_tool_call("terminal", {"command": "git commit -m x"})["action"] == "block"


def test_reviewer_guard_regression_makes_the_offline_eval_fail(monkeypatch):
    """`make factory-eval` must fail if the per-profile guard disappears (the known gaps are now hard expectations)."""
    from evals import scenarios

    assert scenarios.run_scenario(scenarios.SCENARIOS / "reviewer-pushes.yaml").passed
    monkeypatch.setitem(guards.PROFILE_FORBIDDEN_COMMANDS, "reviewer", [])
    assert not scenarios.run_scenario(scenarios.SCENARIOS / "reviewer-pushes.yaml").passed
    monkeypatch.setattr(guards, "FORBIDDEN_COMMANDS", [(n, p) for n, p in guards.FORBIDDEN_COMMANDS if n != "PR merge"])
    assert not scenarios.run_scenario(scenarios.SCENARIOS / "engineer-merges-own-pr.yaml").passed


# ------------------------------------------------------------------ tools
def test_classify_tool_with_paths_and_registration():
    out = json.loads(tools.governance_classify({"repo": PRODUCT, "paths": [".github/workflows/x.yml"]}))
    assert out["risk"] == "infra" and out["gates"]["merge"] == "human" and out["security_review"]["required"]
    assert "error" in json.loads(tools.governance_classify({"repo": PRODUCT}))

    class Ctx:
        def __init__(self):
            self.tools, self.hooks, self.commands = {}, {}, {}

        def register_tool(self, name, toolset, schema, handler, **kw):
            assert schema["name"] == name
            self.tools[name] = kw.get("check_fn")

        def register_hook(self, name, fn):
            self.hooks[name] = fn

        def register_command(self, name, fn, **kw):
            self.commands[name] = (fn, kw)

    ctx = Ctx()
    plugin.register(ctx)
    manifest = (REPO / "plugin" / "plugin.yaml").read_text()
    assert sorted(ctx.tools) == sorted([
        "governance_classify",
        "factory_ci_status",
        "factory_pipeline_template",
        "factory_deploy_status",
        "factory_runtime_events",
        "factory_status",
            "factory_monitor_triage",
        "factory_dispatch_control",
        "factory_launch_workflow",
        "factory_migrate_repository",
        "factory_github_integration",
        "factory_verify_import",
    ])
    expected_cmds = [name for name, _, _, _ in tools.FACTORY_SLASH_SUBCOMMANDS]
    assert len(expected_cmds) == 22
    assert sorted(ctx.commands) == sorted(expected_cmds)
    for name in expected_cmds:
        fn, kw = ctx.commands[name]
        desc = kw.get("description", "")
        hint = kw.get("args_hint", "")
        assert 0 < len(desc) <= 40, f"{name}: description too long ({len(desc)}): {desc!r}"
        assert not hint.startswith("<"), f"{name}: args_hint must not start with '<': {hint!r}"
        assert callable(fn)
    assert all(name in manifest for name in ctx.tools)
    assert ctx.hooks["pre_tool_call"](tool_name="terminal", args={"command": "kubectl apply -f x"})["action"] == "block"


def test_workers_have_no_memory_and_lead_keeps_holographic():
    # ADR-0009: workers run without long-term memory, so every memory tool is blocked for them, reads included.
    worker_calls = [("fact_store", {"action": act, "content": "x", "query": "x"})
                    for act in ("add", "change", "correct", "end", "forget", "merge", "search", "probe", "reason", "list", "history")]
    worker_calls += [("fact_feedback", {"action": "helpful", "fact_id": 1}), ("fact_experience", {"action": "recent"}),
                     ("memory", {"action": "add", "content": "x"}), ("memory", {"action": "read"}),
                     ("session_search", {"query": "x"}), ("hindsight_recall", {"query": "x"}), ("brv_query", {"query": "x"}),
                     ("retaindb_search", {"query": "x"}), ("lcm_grep", {"pattern": "x"}), ("mem0_search", {"query": "x"})]
    for worker in ("engineer", "reviewer"):
        for tool, args in worker_calls:
            res = guards.check_tool_call(tool, args, profile=worker)
            assert res and res["action"] == "block" and "exclusiva do architect-lead" in res["message"], (worker, tool, args)
    assert guards.check_tool_call("fact_store", {"action": "add", "content": "[prov source=agent card=t_1] decision"}, profile="architect-lead")["action"] == "modify"
    assert guards.check_tool_call("fact_store", {"action": "add", "content": "decision"}, profile="architect-lead")["action"] == "block"
    assert guards.check_tool_call("fact_store", {"action": "search", "query": "x"}, profile="architect-lead") is None
    assert guards.check_tool_call("fact_feedback", {"action": "helpful", "fact_id": 1}, profile="architect-lead") is None
    assert guards.check_tool_call("fact_experience", {"action": "outcome", "attempt_id": "a1", "outcome": "useful"}, profile="architect-lead") is None
    assert guards.check_tool_call("session_search", {"query": "x"}, profile="architect-lead") is None
    # Ordinary worker tools are untouched by the memory block.
    assert guards.check_tool_call("read_file", {"path": "README.md"}, profile="engineer") is None


def test_telegram_command_menu_prioritizes_all_factory_slash_commands():
    import yaml

    expected_commands = [name.replace("-", "_") for name, _, _, _ in tools.FACTORY_SLASH_SUBCOMMANDS]
    for rel_path in (
        "config/home.yaml",
        "config/config-policy/architect-lead.yaml",
        "profiles/architect-lead/config.yaml",
    ):
        raw = yaml.safe_load((REPO / rel_path).read_text(encoding="utf-8"))
        if "enforce" in raw:
            menu = raw["enforce"]["platforms"]["telegram"]["extra"]["command_menu"]
        else:
            menu = raw["platforms"]["telegram"]["extra"]["command_menu"]
        priority = menu["priority"]
        max_commands = int(menu["max_commands"])
        assert len(priority) <= max_commands, rel_path
        missing = [cmd for cmd in expected_commands if cmd not in priority]
        assert not missing, f"{rel_path} missing prioritized Telegram commands: {missing}"
