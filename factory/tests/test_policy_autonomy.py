"""Executable policy gate matrix and track `.spec/` / body-size enforcement tests."""
from __future__ import annotations

import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

from plugin import control_panel as cp  # noqa: E402
from plugin.policy import engine as policy_engine  # noqa: E402
from test_control_panel import FakeKanban, _make_ctx  # noqa: E402

REPO_SLUG = "example-org/demo-app"
F = policy_engine.FileChange


def test_default_policy_gates_matrix_matches_devsecops_autonomy():
    pol = policy_engine.Policy.load_default()
    pol_fn = policy_engine.load_default()
    assert pol.digest == pol_fn.digest

    assert pol.requirement(REPO_SLUG, "routine", "spec") == "none"
    assert pol.requirement(REPO_SLUG, "routine", "merge") == "checks"
    assert pol.requirement(REPO_SLUG, "routine", "deploy") == "checks"
    assert pol.requirement(REPO_SLUG, "routine", "release") == "human"

    assert pol.requirement(REPO_SLUG, "feature", "spec") == "human"
    assert pol.requirement(REPO_SLUG, "feature", "merge") == "human"
    assert pol.requirement(REPO_SLUG, "feature", "deploy") == "checks"
    assert pol.requirement(REPO_SLUG, "feature", "release") == "human"

    for risk in ("sensitive", "infra"):
        assert pol.requirement(REPO_SLUG, risk, "spec") == "human"
        assert pol.requirement(REPO_SLUG, risk, "merge") == "human"
        assert pol.requirement(REPO_SLUG, risk, "deploy") == "human"
        assert pol.requirement(REPO_SLUG, risk, "release") == "human"


def test_evaluate_gates_routine_automerge_requires_green_ci_and_independent_review():
    pol = policy_engine.Policy.load_default()

    ready = pol.evaluate_gates(
        REPO_SLUG,
        files=[F("docs/guide.md", additions=10, deletions=2)],
        ci_green=True,
        review_approved=True,
        independent_reviewer=True,
    )
    assert ready.risk == "routine"
    assert ready.requires_spec is False
    assert ready.auto_merge_eligible is True
    assert ready.allowed_to_automerge is True
    assert ready.deploy_staging_auto is True
    assert ready.deploy_production_human is True
    assert ready.missing_requirements == []
    assert ready.as_dict()["allowed_to_automerge"] is True

    # Missing any required gate blocks auto-merge.
    for flags, expected_missing in (
        ({"ci_green": False, "review_approved": True, "independent_reviewer": True}, "ci_green"),
        ({"ci_green": True, "review_approved": False, "independent_reviewer": True}, "review_approved"),
        ({"ci_green": True, "review_approved": True, "independent_reviewer": False}, "independent_reviewer"),
    ):
        dec = pol.evaluate_gates(REPO_SLUG, risk="routine", **flags)
        assert dec.auto_merge_eligible is False
        assert dec.allowed_to_automerge is False
        assert expected_missing in dec.missing_requirements


def test_evaluate_gates_feature_sensitive_infra_and_release_always_human():
    pol = policy_engine.Policy.load_default()

    # Feature: missing `.spec/` -> missing_requirements includes "spec"; staging auto, merge human.
    feat_no_spec = pol.evaluate_gates(
        REPO_SLUG,
        risk="feature",
        has_spec=False,
        ci_green=True,
        review_approved=True,
        independent_reviewer=True,
    )
    assert feat_no_spec.requires_spec is True
    assert "spec" in feat_no_spec.missing_requirements
    assert "human_merge_approval" in feat_no_spec.missing_requirements
    assert feat_no_spec.auto_merge_eligible is False
    assert feat_no_spec.allowed_to_automerge is False
    assert feat_no_spec.deploy_staging_auto is True
    assert feat_no_spec.deploy_production_human is True

    feat_with_spec = pol.evaluate_gates(
        REPO_SLUG,
        pol.classify(REPO_SLUG, [F("src/app.py", 20, 5)]),
        has_spec=True,
        ci_green=True,
        review_approved=True,
        independent_reviewer=True,
        human_merge_approved=True,
    )
    assert feat_with_spec.risk == "feature"
    assert feat_with_spec.missing_requirements == []
    assert feat_with_spec.auto_merge_eligible is False
    assert feat_with_spec.deploy_staging_auto is True
    assert feat_with_spec.deploy_production_human is True

    for risk in ("sensitive", "infra"):
        dec = pol.evaluate_gates(
            REPO_SLUG,
            risk=risk,
            has_spec=False,
            ci_green=True,
            review_approved=True,
            independent_reviewer=True,
        )
        assert dec.requires_spec is True
        assert set(["spec", "human_merge_approval"]) <= set(dec.missing_requirements)
        assert dec.auto_merge_eligible is False
        assert dec.deploy_staging_auto is False
        assert dec.deploy_production_human is True


def test_evaluate_gates_rejects_unknown_risk_and_never_automerge_above_routine():
    pol = policy_engine.Policy.load_default()
    with pytest.raises(policy_engine.PolicyError):
        pol.evaluate_gates(REPO_SLUG, risk="unknown")

    custom = policy_engine.Policy(
        {
            "version": 1,
            "defaults": {
                **pol.data["defaults"],
                "gates": {
                    **pol.data["defaults"]["gates"],
                    "feature": {"spec": "human", "merge": "checks", "deploy": "checks"},
                },
            },
            "projects": {},
        },
        "custom-digest",
    )
    dec = custom.evaluate_gates(
        REPO_SLUG,
        risk="feature",
        has_spec=True,
        ci_green=True,
        review_approved=True,
        independent_reviewer=True,
    )
    assert dec.auto_merge_eligible is False
    assert dec.allowed_to_automerge is False


def test_launch_workflow_and_create_card_enforce_spec_and_body_size(tmp_path, monkeypatch):
    monkeypatch.setattr(cp.boards, "verify_onboarding_target", lambda repo: {"repo": repo})
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)

    # feature-slice & architecture-initiative require a concrete `.spec/` reference.
    for tpl in ("feature-slice", "architecture-initiative"):
        with pytest.raises(ValueError, match=r"\.spec/"):
            cp.launch_workflow(
                ctx,
                template_id=tpl,
                summary="Implement checkout",
                repo=REPO_SLUG,
                description="Implement checkout endpoints without spec link",
                auto_dispatch=False,
            )
    assert kb.cards == []

    # Valid `.spec/` references succeed.
    res_feat = cp.launch_workflow(
        ctx,
        template_id="feature-slice",
        summary="Checkout slice",
        repo=REPO_SLUG,
        description="Implement per .spec/001-checkout.md",
        auto_dispatch=False,
    )
    res_arch = cp.launch_workflow(
        ctx,
        template_id="architecture-initiative",
        summary="Event bus ADR",
        repo=REPO_SLUG,
        description="First slice per .spec/002-event-bus.md",
        auto_dispatch=False,
    )
    assert len(res_feat["cards"]) == 1 and len(res_arch["cards"]) == 1

    # routine-fix and repo-onboarding do NOT require `.spec/`.
    res_routine = cp.launch_workflow(
        ctx,
        template_id="routine-fix",
        summary="Fix typo in docs",
        repo=REPO_SLUG,
        description="Add regression test in tests/test_docs.py",
        auto_dispatch=False,
    )
    res_onboard = cp.launch_workflow(
        ctx,
        template_id="repo-onboarding",
        summary="Onboard repo",
        repo=REPO_SLUG,
        description="Set up AGENTS.md, mise.toml and workflows",
        auto_dispatch=False,
    )
    assert len(res_routine["cards"]) == 1 and len(res_onboard["cards"]) == 1

    # create_card enforces `.spec/` when template or explicit risk_class requires spec.
    with pytest.raises(ValueError, match=r"\.spec/"):
        cp.create_card(
            ctx,
            title="Feature without spec",
            body="Implement src/api.py",
            assignee="engineer",
            repo=REPO_SLUG,
            workflow_template_id="feature-slice",
        )
    with pytest.raises(ValueError, match=r"\.spec/"):
        cp.create_card(
            ctx,
            title="Feature risk without spec",
            body="Implement src/api.py",
            assignee="engineer",
            repo=REPO_SLUG,
            risk_class="feature",
        )

    ok_card = cp.create_card(
        ctx,
        title="Routine card",
        body="Fix tests/test_unit.py",
        assignee="engineer",
        repo=REPO_SLUG,
        risk_class="routine",
    )
    assert ok_card["card"]["assignee"] == "engineer"

    # Giant Waterfall card bodies (> 4096 bytes) are rejected on both create_card and launch_workflow.
    huge_desc = "x" * 4500 + "\n.spec/giant.md"
    with pytest.raises(ValueError, match="4096 bytes"):
        cp.create_card(
            ctx,
            title="Giant card",
            body=huge_desc,
            assignee="engineer",
            repo=REPO_SLUG,
        )
    with pytest.raises(ValueError, match="4096 bytes"):
        cp.launch_workflow(
            ctx,
            template_id="routine-fix",
            summary="Giant workflow",
            repo=REPO_SLUG,
            description="y" * 4500,
            auto_dispatch=False,
        )


def test_spec_paths_are_never_routine_and_keep_human_merge_and_docs_stay_routine():
    import json
    from plugin import tools

    pol = policy_engine.Policy.load_default()

    spec_small = pol.classify(REPO_SLUG, [F(".spec/dotnet11-upgrade.md", additions=46, deletions=0)])
    assert spec_small.risk == "feature"
    spec_dec = pol.evaluate_gates(
        REPO_SLUG,
        spec_small,
        has_spec=True,
        ci_green=True,
        review_approved=True,
        independent_reviewer=True,
    )
    assert spec_dec.merge_requirement == "human"
    assert spec_dec.auto_merge_eligible is False

    specs_dir = pol.classify(REPO_SLUG, [F("specs/foo.md", additions=12, deletions=0)])
    assert specs_dir.risk == "feature"

    rename_from_spec = pol.classify(REPO_SLUG, [F("docs/a.md", additions=1, deletions=0, previous_path=".spec/a.md")])
    assert rename_from_spec.risk == "feature"

    spec_sec = pol.classify(REPO_SLUG, [F(".spec/security/a.md", additions=10, deletions=0)])
    assert spec_sec.risk == "sensitive"

    for routine_path in ("docs/guide.md", "README.md"):
        rt = pol.classify(REPO_SLUG, [F(routine_path, additions=10, deletions=2)])
        assert rt.risk == "routine", routine_path

    # governance_classify exposes verification_scope accurately
    docs_out = json.loads(tools.governance_classify({"repo": REPO_SLUG, "paths": [".spec/dotnet11-upgrade.md", "docs/guide.md"]}))
    assert docs_out["verification_scope"] == "docs_only"
    assert docs_out["risk"] == "feature"

    full_out = json.loads(tools.governance_classify({"repo": REPO_SLUG, "paths": [".spec/dotnet11-upgrade.md", "src/App.cs"]}))
    assert full_out["verification_scope"] == "full"


@pytest.mark.parametrize(
    "changes,expected_docs_only",
    [
        ([F(".spec/dotnet11-upgrade.md")], True),
        ([F(".spec/sub/plan.md"), F("docs/arch.md"), F("README.md")], True),
        # Agent instruction files are never docs-only (full verification scope), even under docs/.
        ([F("AGENTS.md")], False),
        ([F("docs/arch.md"), F("AGENTS.md")], False),
        ([F("docs/AGENTS.md")], False),
        ([F("docs/prompts/system.md")], False),
        ([F("docs/guide.md", previous_path="AGENTS.md")], False),
        ([F("./docs/nested/a.md"), F("/README.md")], True),
        ([F(".spec/a.md"), F("src/Program.cs")], False),
        ([F("docs/guide.md"), F("Makefile")], False),
        ([F("docs/guide.md"), F(".github/workflows/ci.yml")], False),
        ([F("docs/CODEOWNERS")], False),
        ([F("docs/guide.md", previous_path="src/old.cs")], False),
        ([F(".spec/a.md", previous_path="")], False),
        ([F(".spec/../secret.md")], False),
        ([F("docs/a\\b.md")], False),
        ([], False),
    ],
)
def test_docs_only_verification_scope_contract(changes, expected_docs_only):
    assert policy_engine.is_docs_only_changes(changes) is expected_docs_only
    expected_scope = "docs_only" if expected_docs_only else "full"
    assert policy_engine.verification_scope(changes) == expected_scope
