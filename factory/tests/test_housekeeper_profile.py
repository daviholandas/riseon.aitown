"""Housekeeper omp profile (ADR-0013): one source of truth for the sandboxed runner and the operator's workstation.

The rendered YAML is also checked against the real omp binary (skipped when it is not installed): omp must report the
exact value for every rendered key, and every selector must exist in its catalog with a supported thinking level.
"""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
from pathlib import Path

import pytest

yaml = pytest.importorskip("yaml")

RUNNER_ROOT = Path(__file__).resolve().parents[1] / "housekeeper" / "runner"
if str(RUNNER_ROOT) not in sys.path:
    sys.path.insert(0, str(RUNNER_ROOT))

from housekeeper_runner import profile  # noqa: E402
from housekeeper_runner.profile import ProfileError  # noqa: E402

MM, GLM = "minimax-code/MiniMax-M4", "zai/glm-5.4"


def render(primary=MM, fallback=GLM, *, mode="runner") -> dict:
    return yaml.safe_load(profile.render_omp_config(primary, fallback, mode=mode))


def bare(selector: str) -> str:
    return selector.rsplit(":", 1)[0]


def chain_models(doc: dict) -> list[tuple[str, list[str]]]:
    """(role, [role model, *fallbacks]) without thinking suffixes."""
    roles, chains = doc["modelRoles"], doc["retry"]["fallbackChains"]
    return [(role, [bare(roles[role]), *map(bare, chains.get(role, []))]) for role in roles]


@pytest.mark.parametrize("mode", ["runner", "workstation"])
@pytest.mark.parametrize("primary,fallback", [(MM, GLM), (GLM, MM), ("minimax-code/MiniMax-M3", "zai/glm-4.7"),
                                              ("zai/glm-5.2", "minimax-code/MiniMax-M2.7")])
def test_every_chain_fails_over_to_the_other_provider_and_never_repeats_a_model(mode, primary, fallback):
    doc = render(primary, fallback, mode=mode)
    assert bare(doc["modelRoles"]["default"]) == primary
    assert doc["retry"]["fallbackChains"]["default"] == [f"{fallback}:high"]
    for role, models in chain_models(doc):
        assert len(models) == len(set(models)), (role, models)  # never the same underlying model twice
        if len(models) > 1:
            providers = [m.split("/")[0] for m in models]
            assert len(set(providers)) == len(providers), (role, models)  # each hop is another provider
    for role, chain in doc["retry"]["fallbackChains"].items():
        assert role in doc["modelRoles"]  # no chain for a role that does not exist
        assert chain[0].split("/")[0] != doc["modelRoles"][role].split("/")[0]


def test_levels_are_explicit_and_the_cheap_model_serves_smol_and_tiny():
    doc = render()
    assert doc["modelRoles"] == {"default": f"{MM}:high", "smol": "minimax-code/MiniMax-M3.1-Flash:low",
                                 "tiny": "minimax-code/MiniMax-M3.1-Flash:low"}
    assert doc["retry"]["fallbackChains"]["smol"] == ["zai/glm-4.7-flashx:low"]
    for selector in [*doc["modelRoles"].values(), *(s for c in doc["retry"]["fallbackChains"].values() for s in c)]:
        assert selector.rsplit(":", 1)[1] in {"low", "medium", "high", "max"}  # never a bare, `auto`-classified selector


def test_single_provider_hub_renders_no_fallback_chain():
    doc = render(MM, "")
    assert doc["retry"]["fallbackChains"] == {} and bare(doc["modelRoles"]["smol"]).startswith("minimax-code/")
    assert render(GLM, None, mode="workstation")["retry"]["fallbackChains"] == {}


@pytest.mark.parametrize("mode", ["runner", "workstation"])
def test_prewalk_is_off(mode):
    assert render(mode=mode)["prewalk"] == {"enabled": False, "auto": "off"}


def test_runner_profile_is_confined_to_the_tool_boundary():
    doc = render()
    assert profile.RUNNER_TOOLS.split(",") == ["read", "grep", "glob", "edit", "write", "bash", "ast_grep", "task"]
    for denied in ("web_search", "github", "browser"):
        assert doc[denied] == {"enabled": False}
    assert doc["memory"] == {"backend": "off"}
    # only the read-only explorer can be spawned: bundled scout/reviewer ship with web_search
    assert set(doc["task"]["disabledAgents"]) == {"task", "sonic", "scout", "reviewer", "security-reviewer"}
    agent = profile.render_explorer_agent()
    header = agent.split("---")[1]
    frontmatter = yaml.safe_load(header)
    assert frontmatter["tools"] == ["read", "grep", "glob", "ast_grep"] and frontmatter["model"] == ["@smol"]
    # compaction never reaches the third-party spotlight service nor the image-based snapcompact
    assert doc["compaction"]["methodOrder"] == ["shake", "soft"]


def test_workstation_profile_needs_nothing_from_the_hub_and_keeps_the_operators_tools():
    text = profile.render_omp_config(MM, GLM, mode="workstation")
    for forbidden in ("baseUrl", "apiKey", profile.PLACEHOLDER_KEY, "gateway", "http://", "https://", "disabledAgents",
                      "web_search", "github", "browser", "memory", "offline", "approvalMode"):
        assert forbidden not in text
    doc = yaml.safe_load(text)
    assert {"slow", "plan", "task", "reviewer"} <= set(doc["modelRoles"])
    # a second opinion comes from the other provider than the default model
    assert doc["modelRoles"]["reviewer"].startswith("zai/")


def test_models_yml_has_an_override_only_for_providers_with_a_base_url():
    both = json.loads(profile.render_models_yml({"minimax-code": "http://gw/minimax", "zai": "http://gw/zai"}))
    assert both == {"providers": {"minimax-code": {"baseUrl": "http://gw/minimax", "apiKey": profile.PLACEHOLDER_KEY},
                                  "zai": {"baseUrl": "http://gw/zai", "apiKey": profile.PLACEHOLDER_KEY}}}
    only_zai = json.loads(profile.render_models_yml({"minimax-code": "", "zai": "http://gw/zai"}))
    assert list(only_zai["providers"]) == ["zai"]
    with pytest.raises(ProfileError):
        profile.render_models_yml({"minimax-code": "", "zai": " "})


@pytest.mark.parametrize("primary,fallback,why", [
    (MM, "minimax-code/MiniMax-M3", "other provider"),
    ("zai/glm-5.4", "zai/glm-5", "other provider"),
    ("openai/gpt-5", GLM, "provider"),
    ("MiniMax-M4", GLM, "provider"),
    ("minimax-code/MiniMax-M4:max", GLM, "provider"),  # the profile owns the thinking level
    (MM, "anthropic/claude", "provider"),
    ("zai/glm-5.3-flash", MM, "gateway"),  # omp calls it over /chat/completions, which the gateway does not serve
    (MM, "zai/glm-4.7-flash", "gateway"),  # no catalog price: --max-cost could not account its spend
])
def test_invalid_chains_are_rejected_for_the_runner(primary, fallback, why):
    with pytest.raises(ProfileError, match=why):
        profile.render_omp_config(primary, fallback, mode="runner")


def test_gateway_limits_do_not_apply_to_the_operators_own_login():
    assert "glm-5.3-flash" in profile.render_omp_config("zai/glm-5.3-flash", MM, mode="workstation")
    with pytest.raises(ProfileError):
        profile.render_omp_config(MM, "minimax-code/MiniMax-M3", mode="workstation")
    with pytest.raises(ProfileError):
        profile.render_omp_config(MM, GLM, mode="elsewhere")


def run_cli(*args: str) -> subprocess.CompletedProcess:
    env = {**os.environ, "PYTHONPATH": str(RUNNER_ROOT)}
    return subprocess.run([sys.executable, "-m", "housekeeper_runner", *args], env=env, capture_output=True, text=True,
                          timeout=60)


def test_omp_config_cli_prints_the_yaml_and_rejects_bad_chains():
    ok = run_cli("omp-config", "--mode", "workstation", "--primary", MM, "--fallback", GLM)
    assert ok.returncode == 0 and ok.stderr == ""
    assert ok.stdout == profile.render_omp_config(MM, GLM, mode="workstation")
    assert yaml.safe_load(run_cli("omp-config", "--mode", "runner").stdout)["modelRoles"]["default"] == f"{MM}:high"
    bad = run_cli("omp-config", "--mode", "runner", "--primary", MM, "--fallback", "minimax-code/MiniMax-M3")
    assert bad.returncode == 2 and bad.stdout == "" and "other provider" in bad.stderr
    unknown = run_cli("frobnicate")
    assert unknown.returncode == 2 and "unknown subcommand" in unknown.stderr


# --- the real omp ---------------------------------------------------------------------------------------------
needs_omp = pytest.mark.skipif(shutil.which("omp") is None, reason="omp is not installed")
RECORD_KEYS = {"modelRoles", "retry.fallbackChains", "task.agentSoftRequestBudget"}


def flatten(doc: dict, prefix: str = ""):
    for key, value in doc.items():
        path = prefix + key
        if isinstance(value, dict) and path not in RECORD_KEYS:
            yield from flatten(value, path + ".")
        else:
            yield path, value


def omp_json(tmp_path: Path, *args: str):
    agent = tmp_path / "agent"
    agent.mkdir(exist_ok=True)
    # the runner's own models.yml: a fresh agent dir without credentials lists only the providers it can use
    (agent / "models.yml").write_text(profile.render_models_yml({"minimax-code": "http://gw.invalid/minimax",
                                                                 "zai": "http://gw.invalid/zai"}))
    env = {**os.environ, "PI_CODING_AGENT_DIR": str(agent)}
    out = subprocess.run(["omp", *args, "--json"], env=env, capture_output=True, text=True, timeout=120)
    assert out.returncode == 0, out.stderr
    return json.loads(out.stdout)


@needs_omp
@pytest.mark.parametrize("mode", ["runner", "workstation"])
def test_real_omp_reports_every_rendered_value(tmp_path, mode):
    overlay = tmp_path / "overlay.yml"
    overlay.write_text(profile.render_omp_config(MM, GLM, mode=mode))
    effective = omp_json(tmp_path, "config", "list", "--config", str(overlay))
    mismatches = {key: (want, effective.get(key, {}).get("value", "<unknown key>"))
                  for key, want in flatten(profile.omp_settings(MM, GLM, mode=mode)) if
                  effective.get(key, {}).get("value", "<unknown key>") != want}
    assert mismatches == {}  # an unknown key or an invalid enum would read back as another value


@needs_omp
@pytest.mark.parametrize("primary,fallback", [(MM, GLM), (GLM, MM)])
def test_default_selectors_exist_in_the_catalog_with_the_rendered_levels_and_prices(tmp_path, primary, fallback):
    catalog = {m["selector"]: m for m in omp_json(tmp_path, "models", "--kind", "all")["models"]}
    doc = render(primary, fallback)
    selectors = [*doc["modelRoles"].values(), *(s for c in doc["retry"]["fallbackChains"].values() for s in c)]
    for selector in selectors:
        model, level = selector.rsplit(":", 1)
        assert model in catalog, model
        assert level in catalog[model]["thinking"], (model, level)  # supported exactly, not merely clamped
        assert catalog[model]["pricingStatus"] == "fixed"  # --max-cost can only account priced models
        assert catalog[model]["cost"]["input"] > 0
