"""Tests for bundled Woodpecker pipeline templates, `factory_pipeline_template`, and onboarding cards."""
from __future__ import annotations

import json
from pathlib import Path

import pytest

from plugin import boards, pipeline_templates as pt, tools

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

    class FakeTask:
        def __init__(self, task_id: str, title: str, body: str, assignee: str):
            self.id = task_id
            self.title = title
            self.body = body
            self.assignee = assignee
            self.status = "ready"
            self.priority = 2

    class FakeConn:
        def close(self) -> None:
            pass

    class FakeKB:
        def open_db(self, *args, **kwargs):
            return FakeConn()

        def create_task(self, conn, *, title: str, body: str, assignee: str, **kwargs):
            captured.append({"title": title, "body": body, "assignee": assignee})
            return FakeTask("t_onboard", title, body, assignee)

        def recompute_ready(self, conn):
            return 0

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
    for needle in ("dotnet-app", "factory_pipeline_template", ".woodpecker/ci.yaml", ".woodpecker/security.yaml"):
        assert needle in body, needle


def test_worker_and_reviewer_skills_reference_pipeline_template_tool() -> None:
    skill_paths = [
        PROFILES_DIR / "engineer/skills/factory-engineer/SKILL.md",
        PROFILES_DIR / "engineer/skills/factory-devops/SKILL.md",
        PROFILES_DIR / "reviewer/skills/factory-reviewer/SKILL.md",
    ]
    for path in skill_paths:
        assert "factory_pipeline_template" in path.read_text(encoding="utf-8"), path
