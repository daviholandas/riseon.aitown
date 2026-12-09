"""Risk classification of agent instruction files, CI/runtime definitions and test changes."""
from __future__ import annotations

import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

from plugin.policy import engine as policy_engine  # noqa: E402

SLUG = "example-org/demo-app"
F = policy_engine.FileChange
POL = policy_engine.Policy.load_default()


def risk(*files):
    return POL.classify(SLUG, list(files)).risk


def at_least(actual, floor):
    return policy_engine.RISK_ORDER.index(actual) >= policy_engine.RISK_ORDER.index(floor)


@pytest.mark.parametrize("path", [
    "AGENTS.md", "factory/profiles/engineer/SOUL.md", "skills/x/SKILL.md", "sub/dir/AGENTS.md", "CLAUDE.md",
    "GEMINI.md", ".cursorrules", ".cursor/rules/a.mdc", ".github/copilot-instructions.md", "docs/review.prompt.md",
    "src/prompts/system.txt", ".factory/project.yaml", "factory/profiles/reviewer/config.yaml",
    "Makefile", "Taskfile.yml", "justfile", "svc/Makefile",
])
def test_instruction_and_task_runner_files_are_at_least_sensitive(path):
    assert at_least(risk(F(path, additions=1)), "sensitive"), path


@pytest.mark.parametrize("path", [
    ".woodpecker.yaml", ".woodpecker.yml", ".woodpecker/ci.yaml", "build.woodpecker.yml", ".forgejo/workflows/ci.yml",
    ".gitea/workflows/ci.yml", "spoke/clusters/main/forge/forgejo.yaml", "clusters/main/app.yaml", "hub/compose.yaml",
    "docker-compose.override.yml", "renovate.json", "renovate.json5", ".renovaterc.json", ".mise.toml", "mise.toml",
    "x/templates/pipelines/build.yaml", ".sops.yaml",
])
def test_ci_and_runtime_definitions_are_infra(path):
    assert risk(F(path, additions=1)) == "infra", path


def test_rename_previous_path_is_covered_and_most_restrictive_wins():
    assert risk(F("docs/notes.md", additions=1, previous_path="AGENTS.md")) == "sensitive"
    assert risk(F("docs/notes.md", additions=1, previous_path=".woodpecker/ci.yaml")) == "infra"
    assert risk(F("docs/a.md", additions=1), F("AGENTS.md", additions=1), F(".woodpecker.yaml", additions=1)) == "infra"
    assert risk(F("tests/test_a.py", additions=3), F("AGENTS.md", additions=1)) == "sensitive"


def test_test_changes_only_routine_when_purely_additive():
    assert risk(F("tests/test_new.py", additions=40, deletions=0)) == "routine"
    assert risk(F("src/app_test.go", additions=10, deletions=0)) == "routine"
    assert risk(F("src/app_test.go", additions=10, deletions=1)) == "feature"      # modified existing test
    assert risk(F("src/app_test.go", additions=0, deletions=30)) == "feature"      # deleted test
    assert risk(F("tests/test_a.py", additions=0, deletions=0)) == "feature"       # unknown/empty: fail closed
    assert risk(F("tests/test_b.py", additions=5, previous_path="tests/test_a.py")) == "feature"  # moved test


@pytest.mark.parametrize("path", [
    "tests/conftest.py", "pkg/conftest.py", "src/testdata/a.json", "tests/fixtures/x.yaml", "pkg/test_helpers.py",
    "pkg/setup_test.go",
])
def test_test_infrastructure_is_at_least_feature_even_when_additive(path):
    assert at_least(risk(F(path, additions=3, deletions=0)), "feature"), path


def test_docs_stay_routine_and_docs_only_but_instruction_files_do_not():
    assert risk(F("docs/guide.md", additions=10, deletions=2)) == "routine"
    assert policy_engine.verification_scope([F("docs/guide.md")]) == "docs_only"
    assert policy_engine.verification_scope([F("AGENTS.md")]) == "full"
    assert "AGENTS.md" not in policy_engine.DOCS_ONLY_PATTERNS


def test_instruction_changes_deny_automerge():
    cls = POL.classify(SLUG, [F("AGENTS.md", additions=1)])
    dec = POL.evaluate_gates(SLUG, cls, has_spec=True, ci_green=True, review_approved=True, independent_reviewer=True)
    assert dec.auto_merge_eligible is False and dec.merge_requirement == "human"
