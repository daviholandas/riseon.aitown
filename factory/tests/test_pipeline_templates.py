"""Tests for bundled Woodpecker pipeline templates, `factory_pipeline_template`, and onboarding cards."""
from __future__ import annotations

import json
import re
import subprocess
import sys
from pathlib import Path

import pytest
import yaml

from plugin import boards, tools

FACTORY_ROOT = Path(__file__).resolve().parents[1]
REPO_ROOT = FACTORY_ROOT.parent
CANONICAL_DIR = REPO_ROOT / "templates/pipelines/woodpecker"
BUNDLED_DIR = FACTORY_ROOT / "plugin/pipeline_templates/woodpecker"
PROFILES_DIR = FACTORY_ROOT / "profiles"


def test_bundled_templates_match_canonical_byte_for_byte() -> None:
    canonical = {p.name: p.read_bytes() for p in sorted(CANONICAL_DIR.iterdir()) if p.is_file()}
    bundled = {p.name: p.read_bytes() for p in sorted(BUNDLED_DIR.iterdir()) if p.is_file()}
    assert canonical, "expected canonical Woodpecker templates"
    assert set(bundled) == set(canonical)
    for name, expected in canonical.items():
        assert bundled[name] == expected, f"mismatch in {name}"


def test_list_templates_payload_exposes_all_ecosystems_and_delivery() -> None:
    payload = json.loads(tools.factory_pipeline_template({}))
    assert payload["forge"] == "woodpecker"
    ecosystems = {item["ecosystem"]: item for item in payload["ecosystems"]}
    assert set(ecosystems) == {"dotnet-app", "go-cli", "node-app", "python-app"}
    for eco, info in ecosystems.items():
        assert info["files"] == [".woodpecker/ci.yaml", ".woodpecker/security.yaml"]
        assert info["required_status_context"] == "ci/woodpecker/pr/security"
        assert info["pinned_images"], f"expected pinned images for {eco}"
        assert all("@sha256:" in img for img in info["pinned_images"]), eco
    delivery = payload["delivery_template"]
    assert delivery["name"] == "container-delivery"
    assert delivery["target_path"] == ".woodpecker/container-delivery.yaml"
    assert all("@sha256:" in img for img in delivery["pinned_images"])


def test_fetch_dotnet_template_bundle_and_optional_delivery() -> None:
    bundle = json.loads(tools.factory_pipeline_template({"ecosystem": "dotnet-app"}))
    assert bundle["ecosystem"] == "dotnet-app"
    assert set(bundle["files"]) == {".woodpecker/ci.yaml", ".woodpecker/security.yaml"}
    assert bundle["files"][".woodpecker/ci.yaml"] == (CANONICAL_DIR / "dotnet-app.woodpecker.yaml").read_text(encoding="utf-8")
    assert bundle["files"][".woodpecker/security.yaml"] == (CANONICAL_DIR / "dotnet-app.security.woodpecker.yaml").read_text(encoding="utf-8")
    assert "Draft PR" in bundle["notes"]

    with_delivery = json.loads(tools.factory_pipeline_template({"ecosystem": "dotnet-app", "include_delivery": True}))
    assert set(with_delivery["files"]) == {
        ".woodpecker/ci.yaml",
        ".woodpecker/security.yaml",
        ".woodpecker/container-delivery.yaml",
    }
    assert with_delivery["files"][".woodpecker/container-delivery.yaml"] == (
        CANONICAL_DIR / "container-delivery.woodpecker.yaml"
    ).read_text(encoding="utf-8")


def test_fetch_container_delivery_template_only() -> None:
    bundle = json.loads(tools.factory_pipeline_template({"ecosystem": "container-delivery"}))
    assert bundle["ecosystem"] == "container-delivery"
    assert list(bundle["files"]) == [".woodpecker/container-delivery.yaml"]
    assert bundle["files"][".woodpecker/container-delivery.yaml"] == (
        CANONICAL_DIR / "container-delivery.woodpecker.yaml"
    ).read_text(encoding="utf-8")


@pytest.mark.parametrize("bad", ["../go-cli", "unknown", "/etc/passwd", "go-cli.woodpecker.yaml"])
def test_invalid_or_traversal_ecosystem_returns_error_json(bad: str) -> None:
    result = json.loads(tools.factory_pipeline_template({"ecosystem": bad}))
    assert "error" in result and "files" not in result


def test_repo_onboarding_launch_embeds_woodpecker_template_catalog(monkeypatch, tmp_path: Path) -> None:
    captured: list[dict] = []

    class FakeKB:
        def create_card(self, *, title: str, body: str, assignee: str, **kwargs):
            card = {"id": "t_onboard", "title": title, "body": body, "assignee": assignee, "status": "ready", "priority": 2}
            captured.append(card)
            return card

    monkeypatch.setattr(boards.fp, "forge_provider_name", lambda: "forgejo")
    monkeypatch.setattr(boards, "verify_onboarding_target", lambda repo: None)
    monkeypatch.setattr(boards, "_kanban", lambda ctx: FakeKB())
    monkeypatch.setattr(boards, "_read_dispatcher_config", lambda ctx: {})
    monkeypatch.setattr(boards, "_enforce_card_readiness", lambda ctx, items: [])
    monkeypatch.setattr(boards, "_enforce_executable_policy", lambda *args, **kwargs: None)
    monkeypatch.setattr(boards, "_resolve_telegram_notify_target", lambda ctx: None)
    monkeypatch.setattr(boards, "discover_tracked_repos", lambda ctx: [])

    ctx = boards.FactoryContext(hermes_root=tmp_path)
    boards.launch_workflow(
        ctx,
        template_id="repo-onboarding",
        summary="Example App",
        repo="example/app",
        description="Onboard repository with standard contract.",
        auto_dispatch=False,
    )
    assert len(captured) == 1
    body = captured[0]["body"]
    for needle in (
        "dotnet-app", "factory_pipeline_template", ".woodpecker/ci.yaml", ".woodpecker/security.yaml",
        'ecosystem="catalog"', "services:",
    ):
        assert needle in body, needle


def test_worker_and_reviewer_skills_reference_pipeline_template_tool() -> None:
    skill_paths = [
        PROFILES_DIR / "engineer/skills/factory-engineer/SKILL.md",
        PROFILES_DIR / "engineer/skills/factory-devops/SKILL.md",
        PROFILES_DIR / "reviewer/skills/factory-reviewer/SKILL.md",
    ]
    for path in skill_paths:
        assert "factory_pipeline_template" in path.read_text(encoding="utf-8"), path


_PINNED_RE = re.compile(r"@sha256:[0-9a-f]{64}$")


def test_fetch_catalog_bundle_returns_parsed_yaml_and_pinned_images() -> None:
    bundle = json.loads(tools.factory_pipeline_template({"ecosystem": "catalog"}))
    assert bundle["ecosystem"] == "catalog"
    assert bundle["raw_yaml"] == (CANONICAL_DIR / "catalog.yaml").read_text(encoding="utf-8")
    catalog = bundle["catalog"]
    assert catalog == yaml.safe_load(bundle["raw_yaml"])
    entries = {**catalog["runtimes"], **catalog["services"]}
    for name in ("node-22", "dotnet-10", "postgres-17", "redis-7"):
        assert _PINNED_RE.search(entries[name]["image"]), name
        assert entries[name]["image"] in bundle["pinned_images"], name
    assert bundle["pinned_images"] == sorted(set(bundle["pinned_images"]))
    assert all(_PINNED_RE.search(img) for img in bundle["pinned_images"])


def test_catalog_services_are_restricted_non_root() -> None:
    services = json.loads(tools.factory_pipeline_template({"ecosystem": "catalog"}))["catalog"]["services"]
    assert services
    for name, service in services.items():
        context = service["backend_options"]["kubernetes"]["securityContext"]
        assert context["runAsNonRoot"] is True, name
        assert context["runAsUser"] > 0, name
        assert context["seccompProfile"]["type"] == "RuntimeDefault", name


@pytest.mark.parametrize("recipe", ["full_stack_composition", "postgres_service_restricted", "redis_service_restricted"])
def test_catalog_recipes_use_only_catalog_images(recipe: str) -> None:
    bundle = json.loads(tools.factory_pipeline_template({"ecosystem": "catalog"}))
    doc = yaml.safe_load(bundle["catalog"]["recipes"][recipe])
    blocks = [*doc.get("services", []), *doc["steps"]]
    for block in blocks:
        assert block["image"] in bundle["pinned_images"], block["name"]
    for service in doc.get("services", []):
        assert service["ports"], service["name"]


_TOP_LEVEL_PYYAML_RE = re.compile(r"^(?:import yaml\b|from yaml\b)", re.M)

# Hermes' Python environment ships `ruamel.yaml` only; the plugin must import and serve the catalog without PyYAML.
_RUAMEL_ONLY_SCRIPT = """
import importlib.abc
import json
import sys


class _BlockPyYAML(importlib.abc.MetaPathFinder):
    def find_spec(self, fullname, path=None, target=None):
        if fullname == "yaml" or fullname.startswith("yaml."):
            raise ModuleNotFoundError("No module named 'yaml'", name=fullname)
        return None


sys.meta_path.insert(0, _BlockPyYAML())
sys.modules.pop("yaml", None)
sys.path.insert(0, sys.argv[1])

from plugin import tools

bundle = json.loads(tools.factory_pipeline_template({"ecosystem": "catalog"}))
assert bundle.get("ecosystem") == "catalog", bundle
assert bundle.get("pinned_images"), bundle
assert all("@sha256:" in image for image in bundle["pinned_images"]), bundle["pinned_images"]
print("ruamel-only-ok")
"""


def test_no_plugin_module_imports_pyyaml_at_top_level() -> None:
    offenders = [
        str(path.relative_to(FACTORY_ROOT))
        for path in sorted((FACTORY_ROOT / "plugin").rglob("*.py"))
        if _TOP_LEVEL_PYYAML_RE.search(path.read_text(encoding="utf-8"))
    ]
    assert offenders == [], offenders


def test_plugin_tools_serve_catalog_without_pyyaml() -> None:
    pytest.importorskip("ruamel.yaml")
    proc = subprocess.run(
        [sys.executable, "-c", _RUAMEL_ONLY_SCRIPT, str(FACTORY_ROOT)],
        capture_output=True, text=True, cwd=str(FACTORY_ROOT),
    )
    assert proc.returncode == 0, proc.stdout + proc.stderr
    assert "ruamel-only-ok" in proc.stdout


def test_list_templates_payload_includes_catalog_summary() -> None:
    summary = json.loads(tools.factory_pipeline_template({}))["catalog"]
    assert {"node-22", "dotnet-10"} <= set(summary["runtimes"])
    assert summary["services"] == ["postgres-17", "redis-7"]
    assert "postgres_service_restricted" in summary["recipes"]
    assert summary["pinned_image_count"] > 0
    assert 'ecosystem="catalog"' in summary["usage"]
