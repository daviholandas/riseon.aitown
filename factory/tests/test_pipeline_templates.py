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


def test_catalog_offers_approved_dotnet_11_runtime() -> None:
    """A .NET 11 migration must be validatable in CI: approved catalog runtime, no placeholder digest."""
    bundle = json.loads(tools.factory_pipeline_template({"ecosystem": "catalog"}))
    image = bundle["catalog"]["runtimes"]["dotnet-11"]["image"]
    assert _PINNED_RE.search(image), image
    assert image in bundle["pinned_images"], image
    lock = yaml.safe_load((REPO_ROOT / "security/images.lock.yaml").read_text(encoding="utf-8"))
    name, digest = image.split("@")
    assert any(e["image"] == name and e["digest"] == digest for e in lock["images"]), image
    ci = (CANONICAL_DIR / "dotnet-app.woodpecker.yaml").read_text(encoding="utf-8")
    assert "dotnet-11" in ci
    assert "11.0-resolute@sha256:<digest>" not in ci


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


def test_list_templates_payload_includes_catalog_summary() -> None:
    summary = json.loads(tools.factory_pipeline_template({}))["catalog"]
    assert {"node-22", "dotnet-10"} <= set(summary["runtimes"])
    assert summary["services"] == ["postgres-17", "redis-7"]
    assert "postgres_service_restricted" in summary["recipes"]
    assert summary["pinned_image_count"] > 0
    assert 'ecosystem="catalog"' in summary["usage"]


def test_plugin_and_control_panel_import_without_pyyaml() -> None:
    """Reproduce Hermes's compat finder blocking PyYAML (`import yaml`)."""
    script = """
import importlib.util
import sys

class _BlockPyYAML:
    def find_spec(self, fullname, path, target=None):
        if fullname == "yaml" or fullname.startswith("yaml."):
            raise ModuleNotFoundError("No module named 'yaml'")
        return None

sys.meta_path.insert(0, _BlockPyYAML())
sys.modules.pop("yaml", None)

import plugin
from plugin import pipeline_templates as pt

cat = pt.load_catalog()
assert isinstance(cat, dict)
assert {"runtimes", "services", "recipes"} <= set(cat)
assert pt.list_templates_payload()["catalog"]["pinned_image_count"] > 0
assert pt.get_template_bundle("catalog")["ecosystem"] == "catalog"

try:
    pt._yaml_safe_load(":\\n  - [bad")
except ValueError:
    pass
else:
    raise AssertionError("expected ValueError for invalid YAML")

api_path = "plugin/dashboard/plugin_api.py"
spec = importlib.util.spec_from_file_location("hermes_dashboard_plugin_aitown_governance", api_path)
assert spec is not None and spec.loader is not None
mod = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = mod
spec.loader.exec_module(mod)
assert len(mod.router.routes) > 0
"""
    proc = subprocess.run(
        [sys.executable, "-c", script],
        cwd=str(FACTORY_ROOT),
        check=False,
        capture_output=True,
        text=True,
    )
    assert proc.returncode == 0, f"stdout={proc.stdout}\nstderr={proc.stderr}"


def test_security_templates_invoke_absolute_osv_scanner_path() -> None:
    sec_files = sorted(CANONICAL_DIR.glob("*.security.woodpecker.yaml"))
    assert sec_files, "expected security templates"
    for path in sec_files:
        doc = yaml.safe_load(path.read_text(encoding="utf-8"))
        osv_steps = [s for s in doc["steps"] if "ghcr.io/google/osv-scanner" in str(s.get("image") or "")]
        assert osv_steps, f"{path.name}: missing osv-scanner step"
        for step in osv_steps:
            cmds = [str(c).strip() for c in step.get("commands") or []]
            assert "/osv-scanner scan source --recursive ." in cmds, (path.name, cmds)
            assert not any(c.startswith("osv-scanner scan") for c in cmds), (path.name, cmds)
