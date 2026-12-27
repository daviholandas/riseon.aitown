"""Static invariants of the factory profile distributions."""
from __future__ import annotations

import importlib.util
import re
import stat
from pathlib import Path

import pytest
import yaml

REPO = Path(__file__).resolve().parent.parent
PROFILES = REPO / "profiles"
WORKERS = ["engineer", "reviewer"]
ALL = ["architect-lead", *WORKERS]
ALLOWED_SANDBOX_BACKENDS = {"aitown-sandbox", "aitown-docker-gvisor"}

spec = importlib.util.spec_from_file_location("install_profiles", REPO / "scripts" / "install_profiles.py")
assert spec and spec.loader
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)

import sys  # noqa: E402
sys.path.insert(0, str(REPO))
from evals.contracts import all_routes, cfg, family  # noqa: E402,F401  (shared with the offline contract evals)


def test_profile_set_is_exact():
    assert sorted(p.name for p in PROFILES.iterdir() if p.is_dir()) == sorted(ALL)
    registry = yaml.safe_load((REPO / "config" / "profiles.yaml").read_text(encoding="utf-8"))["profiles"]
    assert set(registry) == set(ALL)


@pytest.mark.parametrize("name", ALL)
def test_web_research_uses_gateway_without_keyless_fallback(name):
    web = cfg(name)["web"]
    for backend in ("backend", "search_backend", "extract_backend"):
        assert web[backend] == "firecrawl"
    assert web["keyless_fallback"] is False


def test_lead_policy_replaces_untrusted_web_settings():
    policy = installer.load_yaml(REPO / "config" / "config-policy" / "architect-lead.yaml")
    old = {"backend": "auto", "search_backend": "auto", "extract_backend": "auto", "keyless_fallback": True}
    installed = installer.apply_policy({"web": old}, policy)
    for key in old:
        assert installed["web"][key] == cfg("architect-lead")["web"][key]


def test_hub_telegram_api_and_file_downloads_use_the_gateway(monkeypatch):
    gateway = "http://aitown-credential-gateway:8080/telegram"
    monkeypatch.setenv("AITOWN_TELEGRAM_BOT_API_URL", gateway + "/")
    policy = installer.home_policy()
    assert policy["platforms.telegram.extra.base_url"] == gateway + "/bot"
    assert policy["platforms.telegram.extra.base_file_url"] == gateway + "/file/bot"


@pytest.mark.parametrize("name", ALL)
def test_distribution_manifest(name):
    manifest = yaml.safe_load((PROFILES / name / "distribution.yaml").read_text(encoding="utf-8"))
    assert manifest["name"] == name
    assert {"SOUL.md", "config.yaml", "profile.yaml", "skills/"} <= set(manifest["distribution_owned"])
    for rel in ("SOUL.md", "config.yaml", "profile.yaml"):
        assert (PROFILES / name / rel).is_file()


@pytest.mark.parametrize("name", ALL)
def test_no_credentials_or_runtime_state_shipped(name):
    forbidden = {"auth.json", ".env", "state.db", "memories", "sessions", "logs", "plugins"}
    for path in (PROFILES / name).rglob("*"):
        assert path.name not in forbidden, path
    secret = re.compile(r"(ghp_|github_pat_|sk-[A-Za-z0-9]{20}|AKIA[0-9A-Z]{16}|BEGIN [A-Z ]*PRIVATE KEY)")
    for path in (PROFILES / name).rglob("*"):
        if path.is_file():
            assert not secret.search(path.read_text(encoding="utf-8")), path


@pytest.mark.parametrize("name", ALL)
def test_claude_never_via_antigravity_and_no_hidden_router(name):
    for provider, model in all_routes(cfg(name)):
        if "claude" in model:
            assert provider in ("anthropic", "claude-subscription-directsdk-experimental"), (provider, model)
        assert not model.startswith("kilo-auto/"), model


@pytest.mark.parametrize("name", WORKERS)
def test_worker_fail_closed_baseline(name):
    c = cfg(name)
    a = c["approvals"]
    assert a["mode"] != "off"
    assert a["single_query_mode"] == a["cron_mode"] == a["unattended_mode"] == "deny"
    assert c["terminal"]["degraded_mode"] == "fail"
    k = c["kanban"]
    assert k["dispatch_profiles"] == [] and k["auto_decompose"] is False and k["dispatch_in_gateway"] is False
    disabled = set(c["agent"]["disabled_toolsets"])
    assert {"cronjob", "code_execution", "browser", "computer_use"} <= disabled
    assert "kanban" not in disabled
    d = c["delegation"]
    assert d["orchestrator_enabled"] is False and d["max_spawn_depth"] == 1 and d["subagent_auto_approve"] is False
    assert d.get("backend") == "model_map" and len(d.get("backends", {}).get("model_map", {}).get("options", [])) >= 2


@pytest.mark.parametrize("name", WORKERS)
def test_worker_role_skill_autoloaded(name):
    skill = PROFILES / name / "skills" / f"factory-{name}" / "SKILL.md"
    front = yaml.safe_load(skill.read_text(encoding="utf-8").split("---")[1])
    assert front["name"] == f"factory-{name}"
    assert len(front["description"]) <= 80
    assert cfg(name)["skills"]["auto_load"] == [f"factory-{name}"]


def test_reviewer_family_differs_from_engineer_at_every_level():
    engineer = {family(model) for _, model in all_routes(cfg("engineer"))}
    reviewer = {family(model) for _, model in all_routes(cfg("reviewer"))}
    assert engineer.isdisjoint(reviewer), (engineer, reviewer)


def test_auxiliary_goal_judge_configured_and_disjoint():
    home = yaml.safe_load((REPO / "config" / "home.yaml").read_text(encoding="utf-8"))
    lead_policy = yaml.safe_load((REPO / "config" / "config-policy" / "architect-lead.yaml").read_text(encoding="utf-8"))
    expected_lead_judge = {
        "provider": "openai-codex",
        "model": "gpt-5.6-luna",
        "timeout": 60,
    }
    assert home["auxiliary"]["goal_judge"] == expected_lead_judge
    # Root home (--profile default) does not install antigravity-subscription-directsdk.
    assert home["auxiliary"]["goal_judge"]["provider"] != "antigravity-subscription-directsdk"
    assert lead_policy["enforce"]["auxiliary"]["goal_judge"] == expected_lead_judge
    assert cfg("architect-lead")["auxiliary"]["goal_judge"] == expected_lead_judge

    eng_judge = cfg("engineer")["auxiliary"]["goal_judge"]
    assert eng_judge == {
        "provider": "openai-codex",
        "model": "gpt-5.6-luna",
        "timeout": 60,
    }
    reviewer_families = {family(model) for _, model in all_routes(cfg("reviewer"))}
    assert family(eng_judge["model"]) not in reviewer_families


def test_removed_lead_skills_are_not_shipped():
    reg = yaml.safe_load((REPO / "config" / "profiles.yaml").read_text(encoding="utf-8"))["profiles"]
    for name in reg["architect-lead"]["remove_skills"]:
        assert not (PROFILES / "architect-lead" / "skills" / name).is_dir(), name


def test_home_policy_enables_parallel_workers_without_lead_or_default():
    home = yaml.safe_load((REPO / "config" / "home.yaml").read_text(encoding="utf-8"))["kanban"]
    assert home["dispatch_profiles"] == ["engineer", "reviewer"]
    assert set(home["dispatch_profiles"]) <= set(WORKERS)
    assert home["auto_decompose"] is False
    assert home["review_dispatch"] is True
    assert home["max_in_progress"] >= 2 and home["max_in_progress_per_profile"] >= 1


def dispatch_violations(dispatch: list[str], backend_of) -> list[str]:
    return sorted(name for name in dispatch if backend_of(name) not in ALLOWED_SANDBOX_BACKENDS)


def test_dispatch_guard_rejects_local_and_accepts_sandboxes():
    for name in WORKERS:
        assert dispatch_violations([name], lambda _: "local") == [name]
        assert dispatch_violations([name], lambda _: "aitown-k8s-sandbox") == [name]
        assert dispatch_violations([name], lambda _: "aitown-sandbox") == []
        assert dispatch_violations([name], lambda _: "aitown-docker-gvisor") == []
    assert dispatch_violations([], lambda _: "local") == []


def test_dispatched_workers_use_sandbox_backend():
    home = yaml.safe_load((REPO / "config" / "home.yaml").read_text(encoding="utf-8"))["kanban"]
    bad = dispatch_violations(home["dispatch_profiles"], lambda name: cfg(name).get("terminal", {}).get("backend"))
    assert not bad, f"{bad}: dispatch requires terminal.backend in {sorted(ALLOWED_SANDBOX_BACKENDS)}"


def test_plugins_pinned_to_full_sha_and_known_profiles():
    doc = yaml.safe_load((REPO / "config" / "plugins.yaml").read_text(encoding="utf-8"))
    plugins = doc["plugins"]
    retired = set(doc.get("retired_plugins") or [])
    assert {"antigravity-oauth", "antigravity-subscription-directsdk", "snyk", "bubblewrap", "hindsight"} <= retired
    assert retired.isdisjoint(set(plugins))
    for name in ALL:
        enabled = set(cfg(name).get("plugins", {}).get("enabled") or [])
        assert retired.isdisjoint(enabled), (name, enabled & retired)
    for name, s in plugins.items():
        assert set(s["profiles"]) <= set(ALL), name
        if s["source"].startswith("local:"):
            assert (REPO / s["source"][6:] / "plugin.yaml").is_file(), name
            assert "ref" not in s, "local plugins are pinned by the repository commit"
            continue
        assert re.fullmatch(r"[0-9a-f]{40}", s["ref"]), name
    assert plugins["advanced-delegation"]["profiles"] == ["architect-lead", "engineer", "reviewer"]
    assert plugins["hermes-security"]["profiles"] == ["architect-lead"]
    # The orchestrator also runs its terminal in a (credential-free) sandbox: no profile may stay on `local`.
    assert plugins["aitown-sandbox"]["profiles"] == ["architect-lead", "engineer", "reviewer"]
    assert plugins["aitown-governance"]["profiles"] == ["architect-lead", "engineer", "reviewer"]
    assert plugins["google"]["profiles"] == ["architect-lead", "engineer", "reviewer"]
    assert plugins["google"]["dashboard_home"] is True
    assert plugins["claude-subscription-directsdk-experimental"]["source"] == "claude-subscription-directsdk"
    assert plugins["claude-subscription-directsdk-experimental"]["profiles"] == ["architect-lead", "engineer"]
    assert plugins["claude-subscription-directsdk-experimental"]["dashboard_home"] is True
    assert plugins["hermes-mobile-app-connector"]["profiles"] == ["architect-lead"]
    assert plugins["hermes-mobile-app-connector"]["dashboard_home"] is True
    assert "claude-subscription-directsdk-experimental" not in cfg("reviewer")["plugins"]["enabled"]
    for prof_name in ALL:
        assert "claude-subscription-directsdk" not in cfg(prof_name)["plugins"]["enabled"], prof_name
    # Long-term memory is Lead-only (ADR-0009).
    assert plugins["holographic"]["profiles"] == ["architect-lead"]
    assert "hermes-mobile-app-connector" in cfg("architect-lead")["plugins"]["enabled"]
    lead = cfg("architect-lead")
    assert lead["memory"]["provider"] == "holographic"
    assert "holographic" in lead["plugins"]["enabled"]
    store = lead["plugins"]["hermes-memory-store"]
    assert store["db_path"] == "/var/lib/aitown/hermes-home/memory/factory_memory.db"
    assert store["embeddings"] == "off" and store["rerank"] == "off"
    assert store["experience"] == "on" and store["graph_expansion"] == "off"
    for worker in WORKERS:
        c = cfg(worker)
        assert "provider" not in c["memory"], worker
        assert c["memory"]["memory_enabled"] is False and c["memory"]["user_profile_enabled"] is False, worker
        assert {"memory", "session_search"} <= set(c["agent"]["disabled_toolsets"]), worker
        assert "holographic" not in c["plugins"]["enabled"], worker
        assert "hermes-memory-store" not in c["plugins"], worker
    for worker in WORKERS:
        assert "hermes-mobile-app-connector" not in cfg(worker)["plugins"]["enabled"]
    assert "security-guidance" in cfg("engineer")["plugins"]["enabled"]
    assert cfg("architect-lead")["plugins"]["entries"]["hermes-security"]["allow_gateway_injection"] is False
    expected_claude_settings = {
        "claude_config_dir": "/var/lib/aitown/hermes-home/claude",
        "max_concurrent": 2,
        "extra_usage": "stop",
        "claude_code_telemetry": False,
    }
    for prof_name in ("architect-lead", "engineer"):
        entries = cfg(prof_name)["plugins"]["entries"]
        assert "claude-subscription-directsdk" not in entries, prof_name
        assert entries["claude-subscription-directsdk-experimental"]["settings"] == expected_claude_settings, prof_name
    reviewer_provider = cfg("reviewer")["model"]["provider"]
    native_providers = {"nous", "openai-codex", "anthropic", "kilocode", "openrouter", "zai", "minimax"}
    plugin_providers = {
        "google": {"gemini", "google-ai-ultra"},
        "claude-subscription-directsdk-experimental": {"claude-subscription-directsdk-experimental"},
    }
    assert (
        reviewer_provider in native_providers
        or any(
            (reviewer_provider == n or reviewer_provider in plugin_providers.get(n, set()))
            and "reviewer" in s["profiles"]
            for n, s in plugins.items()
        )
    )


def test_no_antigravity_routes_configured():
    home = yaml.safe_load((REPO / "config" / "home.yaml").read_text(encoding="utf-8"))
    assert not str(home.get("model", {}).get("provider") or "").startswith("antigravity-")
    assert not str(home.get("auxiliary", {}).get("goal_judge", {}).get("provider") or "").startswith("antigravity-")
    for name in ALL:
        for provider, model in all_routes(cfg(name)):
            assert not str(provider).startswith("antigravity-"), (name, provider, model)


def test_stage_source_strips_special_mode_bits():
    stage = installer.stage_source("engineer")
    try:
        for path in [stage, *stage.rglob("*")]:
            mode = path.stat().st_mode
            assert not mode & (stat.S_ISGID | stat.S_ISUID | stat.S_ISVTX), path
        assert (stage / "skills" / "factory-engineer" / "SKILL.md").read_bytes() == \
            (PROFILES / "engineer" / "skills" / "factory-engineer" / "SKILL.md").read_bytes()
    finally:
        installer.shutil.rmtree(stage.parent)


def test_is_subset():
    assert installer.is_subset({"a": {"b": [1]}}, {"a": {"b": [1], "c": 2}, "d": 3})
    assert not installer.is_subset({"a": {"b": [1]}}, {"a": {"b": [1, 2]}})
    assert not installer.is_subset({"a": 1}, None)


def test_souls_and_skills_are_in_english():
    portuguese_markers = (
        "Princípios Operacionais",
        "Sou o ",
        "Rápido e",
        "Lento e",
        "Criterioso:",
        "Auditoria criteriosa:",
        "Leitura e precisão",
        "Independência cética:",
    )
    for name in ALL:
        soul = (PROFILES / name / "SOUL.md").read_text(encoding="utf-8")
        assert "## Operating Principles" in soul, name
        for marker in portuguese_markers:
            assert marker not in soul, (name, marker)
        for skill in (PROFILES / name / "skills").rglob("SKILL.md"):
            text = skill.read_text(encoding="utf-8")
            for marker in portuguese_markers:
                assert marker not in text, (skill, marker)
        for opt in cfg(name).get("delegation", {}).get("backends", {}).get("model_map", {}).get("options", []):
            desc = str(opt.get("description") or "")
            for marker in portuguese_markers:
                assert marker not in desc, (name, opt.get("name"), desc)


def test_auxiliary_triage_specifier_and_decomposer_configured():
    home = yaml.safe_load((REPO / "config" / "home.yaml").read_text(encoding="utf-8"))
    lead_policy = yaml.safe_load((REPO / "config" / "config-policy" / "architect-lead.yaml").read_text(encoding="utf-8"))
    lead_cfg = cfg("architect-lead")
    expected_chain = [
        {"provider": "minimax", "model": "MiniMax-M3.1-Flash"},
        {"provider": "zai", "model": "glm-5.3-flash"},
        {"provider": "kilocode", "model": "qwen/qwen3.8-flash"},
    ]
    expected_slot = {
        "provider": "openai-codex",
        "model": "gpt-5.6-luna",
        "timeout": 120,
        "fallback_chain": expected_chain,
    }

    assert home["kanban"]["auto_decompose"] is False
    assert "default_assignee" not in home["kanban"]
    assert lead_cfg["kanban"]["auto_decompose"] is False
    assert lead_policy["enforce"]["kanban"]["auto_decompose"] is False
    assert "goal_judge" in lead_policy["enforce"]["auxiliary"]

    for aux_key in ("triage_specifier", "kanban_decomposer"):
        assert home["auxiliary"][aux_key] == expected_slot
        assert aux_key not in lead_policy["enforce"]["auxiliary"]
        assert lead_policy["defaults"]["auxiliary"][aux_key] == expected_slot
        assert lead_cfg["auxiliary"][aux_key] == expected_slot
        providers = {fb["provider"] for fb in expected_slot["fallback_chain"]}
        assert {"minimax", "zai", "kilocode"} <= providers
        assert expected_slot["provider"] not in providers
        assert not any(str(fb["provider"]).startswith("antigravity-") or str(fb["model"]).startswith("kilo-auto/") for fb in expected_slot["fallback_chain"])


def test_engineer_and_reviewer_skills_support_spec_draft_pr_and_docs_only_verification():
    eng_skill = (PROFILES / "engineer" / "skills" / "factory-engineer" / "SKILL.md").read_text(encoding="utf-8")
    eng_lower = eng_skill.lower()
    assert "spec / docs-only diff" in eng_lower
    assert "gh pr create --draft" in eng_lower and "tea pulls create" in eng_lower
    assert "never docs-only" in eng_lower and "root `agents.md`" not in eng_lower
    assert "gitleaks" in eng_lower
    assert "baseline-red" in eng_lower

    rev_skill = (PROFILES / "reviewer" / "skills" / "factory-reviewer" / "SKILL.md").read_text(encoding="utf-8")
    rev_lower = rev_skill.lower()
    assert "100% spec/docs pr" in rev_lower
    assert "docs_only" in rev_lower
    assert "gitleaks" in rev_lower
    assert "root `agents.md`" not in rev_lower and "never `docs_only`" in rev_lower


def test_engineer_and_reviewer_skills_github_app_git_and_goal_mode_block_guidance():
    eng_skill = (PROFILES / "engineer" / "skills" / "factory-engineer" / "SKILL.md").read_text(encoding="utf-8")
    eng_lower = eng_skill.lower()
    assert "before first push run `gh auth setup-git`" not in eng_lower
    assert "do **not** run `gh auth setup-git`" in eng_lower
    assert "/etc/gitconfig" in eng_lower
    assert "permissions.push=false" in eng_lower
    assert "github_write" in eng_lower
    assert "needs_input" in eng_lower
    assert "goal_mode" not in eng_lower

    rev_skill = (PROFILES / "reviewer" / "skills" / "factory-reviewer" / "SKILL.md").read_text(encoding="utf-8")
    rev_lower = rev_skill.lower()
    assert "github_checks_read" in rev_lower
    assert "goal_mode" not in rev_lower


def test_engineer_and_reviewer_skills_workflow_write_and_audit_guardrails():
    eng_skill = (PROFILES / "engineer" / "skills" / "factory-engineer" / "SKILL.md").read_text(encoding="utf-8")
    eng_lower = eng_skill.lower()
    assert "version: 1.8.0" in eng_lower
    assert "github_workflows_write" in eng_lower
    assert "pull_request_target" in eng_lower
    assert "gitleaks" in eng_lower and "trivy" in eng_lower and "opengrep" not in eng_lower
    assert ".woodpecker/**" in eng_lower and ".forgejo/workflows/**" in eng_lower
    assert "risk=infra" in eng_lower
    assert "adr-0010" not in eng_lower

    rev_skill = (PROFILES / "reviewer" / "skills" / "factory-reviewer" / "SKILL.md").read_text(encoding="utf-8")
    rev_lower = rev_skill.lower()
    assert "version: 1.8.0" in rev_lower
    assert ".github/workflows/**" in rev_lower
    for audited in (".woodpecker/**", ".woodpecker.y*ml", ".forgejo/workflows/**", "agents.md", "skill.md", "soul.md"):
        assert audited in rev_lower, audited
    assert "/workspaces/<task-id>/review" in rev_lower and "/workspace/review-" not in rev_lower
    assert "adr-0010" not in rev_lower and "opengrep" not in rev_lower
    assert "pull_request_target" in rev_lower
    assert "gitleaks" in rev_lower and "trivy" in rev_lower
    assert "kanban_request_changes" in rev_lower
    assert "goal_mode" not in rev_lower


def test_architect_lead_skill_documents_canonical_defect_card_contract():
    lead_skill = (PROFILES / "architect-lead" / "skills" / "factory-architect-lead" / "SKILL.md").read_text(
        encoding="utf-8"
    )
    assert "version: 1.4.0" in lead_skill
    assert "factory-defect:<fingerprint>" in lead_skill
    assert "Fingerprint:" in lead_skill
    assert "--allow-instruction" not in lead_skill
    assert "[allow-instruction-write=<target>]" not in lead_skill


def test_lazy_plugin_installs_and_auto_apply_are_disabled_everywhere():
    home = yaml.safe_load((REPO / "config" / "home.yaml").read_text(encoding="utf-8"))
    lead_policy = yaml.safe_load((REPO / "config" / "config-policy" / "architect-lead.yaml").read_text(encoding="utf-8"))
    assert home["security"]["allow_lazy_installs"] is False
    assert home["plugins"]["auto_apply"] is False
    assert lead_policy["enforce"]["security"]["allow_lazy_installs"] is False
    assert lead_policy["enforce"]["plugins"]["auto_apply"] is False
    for name in ALL:
        c = cfg(name)
        assert c["security"]["allow_lazy_installs"] is False, name
        assert c["plugins"]["auto_apply"] is False, name


# ------------------------------------------------------------------ credential isolation (least privilege)
SECRET_NAME_RE = re.compile(r"(?i)(TOKEN|SECRET|PASSWORD|PASSKEY|API_KEY|APP_PRIVATE)")


@pytest.mark.parametrize("name", ALL)
def test_no_profile_runs_its_terminal_on_the_hermes_host(name):
    c = cfg(name)
    assert c["terminal"]["backend"] in ALLOWED_SANDBOX_BACKENDS, name
    assert c["terminal"]["degraded_mode"] == "fail", name
    assert "aitown-sandbox" in c["plugins"]["enabled"], name


def test_lead_config_policy_enforces_sandboxed_terminal():
    policy = yaml.safe_load((REPO / "config" / "config-policy" / "architect-lead.yaml").read_text(encoding="utf-8"))
    term = policy["enforce"]["terminal"]
    assert term["backend"] in ALLOWED_SANDBOX_BACKENDS and term["degraded_mode"] == "fail"
    assert "aitown-sandbox" in policy["union"]["plugins.enabled"]
    assert "aitown-sandbox" in policy["remove_from_list"]["plugins.disabled"]


@pytest.mark.parametrize("name", ALL)
def test_profiles_do_not_list_secrets_for_passthrough_or_carry_dead_forward_keys(name):
    term = cfg(name)["terminal"]
    # Hermes never reads `sandbox_forward_env` for a plugin provider: it was a silent, misleading no-op.
    assert "sandbox_forward_env" not in term, name
    leaked = [v for v in term.get("env_passthrough") or [] if SECRET_NAME_RE.search(v)]
    assert not leaked, f"{name}: secret-looking names in terminal.env_passthrough: {leaked}"


def test_hermes_security_stays_lead_only_by_design():
    doc = yaml.safe_load((REPO / "config" / "plugins.yaml").read_text(encoding="utf-8"))
    assert doc["plugins"]["hermes-security"]["profiles"] == ["architect-lead"]
    for worker in WORKERS:
        assert "hermes-security" not in cfg(worker)["plugins"]["enabled"]
    text = (REPO / "config" / "plugins.yaml").read_text(encoding="utf-8")
    assert "not a prompt-injection guard" in text  # the reason is documented next to the pin


def test_no_stale_adr_reference_or_auto_edit_assumptions_in_agent_texts():
    roots = [REPO / "profiles", REPO / "plugin" / "panel.yaml"]
    files = [p for r in roots for p in ([r] if r.is_file() else r.rglob("*")) if p.is_file() and p.suffix in {".md", ".yaml"}]
    assert files
    for p in files:
        text = p.read_text(encoding="utf-8")
        assert "ADR-0010" not in text, p
        assert "automerge.yml" not in text, p
        assert "without blocking for scope permission" not in text, p


def test_engineer_and_onboarding_texts_require_human_merge_for_infra_and_instruction_files():
    eng = (REPO / "profiles" / "engineer" / "skills" / "factory-engineer" / "SKILL.md").read_text(encoding="utf-8")
    for needle in ("AGENTS.md", "mise.toml", ".woodpecker/**", "compose", "Draft PR", "kanban_request_review", "human merge"):
        assert needle in eng, needle
    # Infra/sensitive PRs go to review as Draft, not to a pre-review block or a direct-write probe.
    assert "attempt `write_file`/`patch` directly" not in eng
    assert "workflow_template_id" not in eng
    panel = (REPO / "plugin" / "panel.yaml").read_text(encoding="utf-8")
    onboarding = panel[panel.index("id: repo-onboarding"):]
    assert "Draft PR" in onboarding and "merge humano" in onboarding and "nunca automerge" in onboarding


def test_onboarding_and_role_texts_carry_the_wave1_contract():
    def skill(profile: str, name: str) -> str:
        return (REPO / "profiles" / profile / "skills" / name / "SKILL.md").read_text(encoding="utf-8")

    panel = yaml.safe_load((REPO / "plugin" / "panel.yaml").read_text(encoding="utf-8"))
    onboarding = next(t for t in panel["workflow_templates"] if t["id"] == "repo-onboarding")["steps"][0]["instructions"]
    for needle in ('factory_pipeline_template', 'ecosystem="catalog"', "services:", "ci_repo_not_activated",
                   "kanban_request_review", "baseline-red"):
        assert needle in onboarding, needle

    eng = skill("engineer", "factory-engineer")
    for needle in ('ecosystem="catalog"', "ci_repo_not_activated", "services:", "dual-mode"):
        assert needle in eng, needle
    devops = skill("engineer", "factory-devops")
    assert 'ecosystem="catalog"' in devops and "services:" in devops
    reviewer = skill("reviewer", "factory-reviewer")
    for needle in ("baseline-red onboarding, human merge required", 'ecosystem="catalog"', "services:"):
        assert needle in reviewer, needle
    for name in ("factory-architect-lead", "factory-planning"):
        text = skill("architect-lead", name)
        for needle in ("ci_repo_not_activated", "services:", "meso-loop"):
            assert needle in text, (name, needle)


def test_home_policy_enables_gateway_webapp_and_bounded_trusted_proxies():
    import ipaddress

    home = yaml.safe_load((REPO / "config" / "home.yaml").read_text(encoding="utf-8"))
    webapp = home["webapp"]
    assert webapp["enabled"] is True
    assert webapp["host"] == "0.0.0.0"
    assert webapp["port"] == 9119

    proxies = home["dashboard"]["trusted_proxies"]
    assert isinstance(proxies, list) and proxies
    for entry in proxies:
        assert isinstance(entry, str) and entry != "*"
        net = ipaddress.ip_network(entry, strict=False)
        assert net.prefixlen > 0


@pytest.mark.parametrize("name", WORKERS)
def test_worker_profiles_keep_env_passthrough_empty_for_multiplex_safety(name):
    # Under gateway.multiplex_profiles=true, Hermes resolves terminal.env_passthrough strictly against
    # profiles/<role>/.env, deleting container-level AITOWN_FORGEJO_URL/AITOWN_FORGE_PROVIDER/MISE_* from workers.
    assert cfg(name)["terminal"]["env_passthrough"] == [], name


def test_baseline_quarantine_and_ratchet_contracts_in_souls_and_skills():
    def read(*parts: str) -> str:
        return PROFILES.joinpath(*parts).read_text(encoding="utf-8")

    for profile in WORKERS:
        soul = read(profile, "SOUL.md")
        for needle in ("baseline-red", "baseline-remediation"):
            assert needle in soul, (profile, needle)

    eng = read("engineer", "skills", "factory-engineer", "SKILL.md")
    for needle in ("baseline-remediation", "aitown repo harden", "status: [success, failure]"):
        assert needle in eng, needle
    reviewer = read("reviewer", "skills", "factory-reviewer", "SKILL.md")
    for needle in (
        "baseline-remediation",
        "approve-recommendation (baseline-remediation ratchet, human merge required)",
        "aitown repo harden",
        "status: [success, failure]",
    ):
        assert needle in reviewer, needle
    for name in ("factory-planning", "factory-architect-lead"):
        text = read("architect-lead", "skills", name, "SKILL.md")
        for needle in ("baseline-remediation", "aitown repo harden"):
            assert needle in text, (name, needle)


def test_reviewer_has_resilient_kilocode_fallbacks_with_disjoint_families():
    allowed_active_providers = {"openai-codex", "minimax", "zai", "kilocode"}
    for name in ALL:
        for provider, model in all_routes(cfg(name)):
            assert provider in allowed_active_providers, (name, provider, model)

    rev = cfg("reviewer")
    assert (rev["model"]["provider"], rev["model"]["default"]) == ("zai", "glm-5.4")
    root_fbs = {(fb["provider"], fb["model"]) for fb in rev.get("fallback_providers") or []}
    assert ("zai", "glm-5.3-flash") in root_fbs
    assert ("kilocode", "xiaomi/mimo-v2.6-pro") in root_fbs
    assert ("kilocode", "qwen/qwen3.8-flash") in root_fbs

    opts = {opt["name"]: opt for opt in rev["delegation"]["backends"]["model_map"]["options"]}
    assert opts["deep"]["model"] == "glm-5.4"
    fast_fbs = {(fb["provider"], fb["model"]) for fb in opts["fast"]["fallback_providers"]}
    deep_fbs = {(fb["provider"], fb["model"]) for fb in opts["deep"]["fallback_providers"]}
    assert ("kilocode", "qwen/qwen3.8-flash") in fast_fbs
    assert ("kilocode", "xiaomi/mimo-v2.6-pro") in deep_fbs

    engineer_families = {family(model) for _, model in all_routes(cfg("engineer"))}
    reviewer_families = {family(model) for _, model in all_routes(rev)}
    assert engineer_families == {"openai", "minimax"}
    assert reviewer_families == {"zhipu", "xiaomi", "qwen"}
    assert engineer_families.isdisjoint(reviewer_families)

    # Optional connectors stay installed/enabled even while out of active fallback chains.
    for name in ALL:
        assert "google" in cfg(name)["plugins"]["enabled"], name
    for name in ("architect-lead", "engineer"):
        assert "claude-subscription-directsdk-experimental" in cfg(name)["plugins"]["enabled"], name


def test_reviewer_ships_sdlc_review_skill_for_kanban_review_lane():
    skill_path = PROFILES / "reviewer" / "skills" / "sdlc-review" / "SKILL.md"
    assert skill_path.is_file()
    raw = skill_path.read_text(encoding="utf-8")
    front = yaml.safe_load(raw.split("---")[1])
    assert front["name"] == "sdlc-review"
    assert len(front["description"]) <= 80
    shipped = installer.shipped_skill_dirs("reviewer")
    assert "factory-reviewer" in shipped
    assert "sdlc-review" in shipped
    for needle in ("read-only", "kanban_show", "kanban_complete", "kanban_request_changes", "kanban_block", "factory-reviewer"):
        assert needle in raw, needle


# --- Anti-bureaucracy regression tests (Wave A) -------------------------------------------------

REVIEWER_GOVERNANCE_LINE = (
    "model-family independence is enforced deterministically by platform governance outside the sandbox; "
    "do not inspect or block on author model config."
)


def _reviewer_texts() -> dict[Path, str]:
    paths = [
        PROFILES / "reviewer" / "SOUL.md",
        PROFILES / "reviewer" / "skills" / "factory-reviewer" / "SKILL.md",
        PROFILES / "reviewer" / "skills" / "sdlc-review" / "SKILL.md",
    ]
    return {path: path.read_text(encoding="utf-8") for path in paths}


def test_reviewer_never_verifies_or_blocks_on_author_model_family():
    # The only sanctioned mention of model family is the platform-governance line; every other
    # sentence about families or model config is bureaucracy that guarantees blocked reviews.
    for path, text in _reviewer_texts().items():
        assert REVIEWER_GOVERNANCE_LINE in text.lower(), path
        for line in text.lower().splitlines():
            if "famil" in line or "model config" in line:
                assert REVIEWER_GOVERNANCE_LINE in line, (path, line)
            if "kanban_block" in line:
                assert "model" not in line and "famil" not in line, (path, line)
            if re.search(r"(verify|confirm|check|inspect)[^.\n]*\bauthor\b[^.\n]*\bmodel\b", line):
                assert REVIEWER_GOVERNANCE_LINE in line, (path, line)


def test_repo_onboarding_is_never_stopped_at_kanban_block_before_review():
    # Draft PR -> kanban_request_review is the only path; ci_repo_not_activated is the one capability stop.
    for rel in (
        ("engineer", "skills", "factory-engineer"),
        ("architect-lead", "skills", "factory-architecture"),
        ("architect-lead", "skills", "factory-discovery"),
        ("architect-lead", "skills", "factory-planning"),
    ):
        path = PROFILES.joinpath(*rel, "SKILL.md")
        for line in path.read_text(encoding="utf-8").splitlines():
            if "repo-onboarding" in line and "kanban_block" in line:
                assert "ci_repo_not_activated" in line, (path, line)


def test_retired_bureaucracy_is_absent_from_every_profile_text():
    for name in ALL:
        for path in [PROFILES / name / "SOUL.md", *(PROFILES / name / "skills").rglob("*.md")]:
            text = path.read_text(encoding="utf-8")
            assert "allow-instruction" not in text, path
            assert "goal_mode: true" not in text, path
            assert "goal_max_turns" not in text, path
            assert "ADR-0010" not in text and "opengrep" not in text.lower(), path
            assert "without blocking for scope permission" not in text, path


def test_prompt_bloat_ceilings():
    def size(*parts: str) -> int:
        return len(PROFILES.joinpath(*parts).read_bytes())

    assert size("engineer", "skills", "factory-engineer", "SKILL.md") <= 9000
    assert size("reviewer", "skills", "factory-reviewer", "SKILL.md") <= 7500
    assert size("architect-lead", "skills", "factory-architect-lead", "SKILL.md") <= 8000
    assert size("architect-lead", "skills", "factory-planning", "SKILL.md") <= 7000


def test_skills_direct_workflow_launcher_and_needs_input_for_human_merge():
    lead = (PROFILES / "architect-lead" / "skills" / "factory-architect-lead" / "SKILL.md").read_text(encoding="utf-8")
    assert "factory_launch_workflow(template_id=...)" in lead
    assert "rather than raw `kanban_create`" in lead

    planning = (PROFILES / "architect-lead" / "skills" / "factory-planning" / "SKILL.md").read_text(encoding="utf-8")
    assert "factory_launch_workflow(template_id=...)" in planning
    assert "rather than raw `kanban_create`" in planning

    eng = (PROFILES / "engineer" / "skills" / "factory-engineer" / "SKILL.md").read_text(encoding="utf-8")
    assert 'kanban_block(kind="needs_input")' in eng
    assert 'never `kind="capability"`' in eng
    assert "human merge is required" in eng
