#!/usr/bin/env python3
# /// script
# requires-python = ">=3.11"
# dependencies = ["jsonschema==4.25.1", "PyYAML==6.0.3"]
# ///
"""Validate Factory v2 role profiles, output JSON schemas, examples, and templates."""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path
from typing import Any

import yaml
from jsonschema import Draft202012Validator, ValidationError

ROOT = Path(__file__).resolve().parents[2]
FACTORY = ROOT / "factory"
SANDBOX = "aitown-sandbox"
CLAUDE = "claude-subscription-directsdk-experimental"

EXPECTED_ROLES = {
    "architect-lead": {
        "providers": [CLAUDE, "openai-codex", "minimax"],
        "memory": True,
        "read_only": False,
    },
    "engineer": {
        "providers": ["openai-codex", "minimax", CLAUDE],
        "memory": False,
        "read_only": False,
    },
    "reviewer": {
        "providers": ["zai", "kilo"],
        "memory": False,
        "read_only": True,
    },
}

V1_FORBIDDEN_TERMS = (
    "forgejo",
    "woodpecker",
    "aitown-governance",
    "holographic",
    "kanban_request_review",
    "kanban_complete",
    "kanban_block",
)

EXPECTED_ISSUE_TEMPLATES = {
    "feature.yml": "type:feature",
    "bug.yml": "type:bug",
    "improvement.yml": "type:improvement",
    "tech-debt.yml": "type:tech-debt",
    "security.yml": "type:security",
}

EXPECTED_KIT_TEMPLATES = (
    "spec.md",
    "AGENTS.md",
    "PULL_REQUEST_TEMPLATE.md",
    "threat-model.md",
)


def fail(msg: str) -> None:
    print(f"ERROR: {msg}", file=sys.stderr)
    sys.exit(1)


def load_yaml(path: Path) -> Any:
    if not path.is_file():
        fail(f"missing file: {path.relative_to(ROOT)}")
    try:
        return yaml.safe_load(path.read_text(encoding="utf-8"))
    except yaml.YAMLError as exc:
        fail(f"invalid YAML in {path.relative_to(ROOT)}: {exc}")


def check_roles_and_profiles() -> None:
    roles_cfg = load_yaml(FACTORY / "config" / "roles.yaml")
    if not isinstance(roles_cfg, dict) or roles_cfg.get("version") != 2:
        fail("factory/config/roles.yaml must declare version: 2")
    roles = roles_cfg.get("roles")
    if not isinstance(roles, dict) or set(roles.keys()) != set(EXPECTED_ROLES.keys()):
        fail(f"roles.yaml must declare exactly {sorted(EXPECTED_ROLES)}")

    provider_sets: dict[str, set[str]] = {}

    for role, expected in EXPECTED_ROLES.items():
        entry = roles[role]
        profile_dir = ROOT / entry["profile_dir"]
        for required in ("config.yaml", "profile.yaml", "distribution.yaml", "SOUL.md"):
            if not (profile_dir / required).is_file():
                fail(f"{role}: missing {required}")

        cfg = load_yaml(profile_dir / "config.yaml")
        prof = load_yaml(profile_dir / "profile.yaml")
        dist = load_yaml(profile_dir / "distribution.yaml")

        if not prof.get("display_name") or not prof.get("description"):
            fail(f"{role}: profile.yaml must set display_name and description")
        if dist.get("name") != role:
            fail(f"{role}: distribution.yaml name must be {role!r}")

        # Provider chain check
        primary = (cfg.get("model") or {}).get("provider")
        fallbacks = [fb.get("provider") for fb in (cfg.get("fallback_providers") or [])]
        chain_unique: list[str] = []
        for p in [primary, *fallbacks]:
            if p and p not in chain_unique:
                chain_unique.append(p)
        if chain_unique != expected["providers"]:
            fail(f"{role}: provider chain {chain_unique} != expected {expected['providers']}")
        if entry.get("providers") != expected["providers"]:
            fail(f"{role}: roles.yaml providers mismatch")
        provider_sets[role] = set(chain_unique)

        # Memory boundary
        mem = cfg.get("memory") or {}
        toolsets = cfg.get("platform_toolsets") or {}
        disabled = (cfg.get("agent") or {}).get("disabled_toolsets") or []
        allowed = ["file", "terminal"] + (["memory"] if expected["memory"] else [])
        if toolsets != {"cli": allowed, "telegram": allowed} or cfg.get("mcp_servers") != {}:
            fail(f"{role}: platform toolsets must be limited to {allowed} and MCP must be empty")
        if not {"web", "search", "skills", "session_search"}.issubset(disabled):
            fail(f"{role}: host filesystem toolsets must be disabled")
        if expected["memory"]:
            if mem.get("memory_enabled") is not True or "memory" in disabled:
                fail(f"{role}: must enable the memory toolset")
        else:
            if mem.get("memory_enabled") is not False or mem.get("user_profile_enabled") is not False:
                fail(f"{role}: must disable memory_enabled and user_profile_enabled")
            if "memory" not in disabled or "session_search" not in disabled:
                fail(f"{role}: must disable 'memory' and 'session_search' toolsets")

        # Security and least privilege
        terminal = cfg.get("terminal") or {}
        if terminal.get("backend") != SANDBOX or terminal.get("env_passthrough") != []:
            fail(f"{role}: terminal must use {SANDBOX} without environment passthrough")
        sec = cfg.get("security") or {}
        for key, want in (
            ("allow_lazy_installs", False),
            ("allow_private_urls", False),
            ("redact_secrets", True),
            # Hermes' own protected-file gate prompts a human and a one-shot client would detach;
            # the approvals.tools rules below refuse the same files instantly instead.
            ("protected_instruction_files", False),
        ):
            if sec.get(key) is not want:
                fail(f"{role}: security.{key} must be {want}")

        plugins = cfg.get("plugins") or {}
        required_plugins = [SANDBOX] + ([CLAUDE] if CLAUDE in expected["providers"] else [])
        if plugins.get("auto_apply") is not False or plugins.get("enabled") != required_plugins:
            fail(f"{role}: plugins.auto_apply must be false and enabled plugins must be {required_plugins}")

        # One dispatcher run gets its own gateway: aitown-hermes-role refuses a home another gateway serves.
        if (cfg.get("gateway") or {}).get("standalone") is not True:
            fail(f"{role}: gateway.standalone must be true")
        if (cfg.get("agent") or {}).get("max_turns") is None:
            fail(f"{role}: agent.max_turns must bound one run")
        auxiliary = cfg.get("auxiliary") or {}
        if any((auxiliary.get(task) or {}).get("enabled") is not False for task in ("title_generation", "background_review")):
            fail(f"{role}: auxiliary.title_generation and background_review must be disabled")
        if ((cfg.get("tools") or {}).get("tool_search") or {}).get("enabled") != "off":
            fail(f"{role}: tools.tool_search.enabled must be 'off' (the model sees only this profile's tools)")

        approvals = cfg.get("approvals") or {}
        for mode_key in ("single_query_mode", "cron_mode", "unattended_mode"):
            if approvals.get(mode_key) != "deny":
                fail(f"{role}: approvals.{mode_key} must be 'deny'")
        tools_policy = approvals.get("tools") or {}
        if expected["read_only"]:
            if tools_policy.get("write_file") != "deny" or tools_policy.get("patch") != "deny":
                fail(f"{role}: read-only profile must deny write_file and patch in approvals.tools")
            if "web" not in disabled:
                fail(f"{role}: reviewer must disable 'web' toolset")
        else:
            protected = (".github/*", "factory.yaml", "CODEOWNERS", "agents.md", "claude.md", "soul.md",
                         ".cursorrules", ".hermes/*")
            for pattern in protected:
                for tool_name in ("write_file", "patch"):
                    rule_key = f"{tool_name}(path=*{pattern})"
                    if tools_policy.get(rule_key) != "deny":
                        fail(f"{role}: missing deny rule {rule_key!r} in approvals.tools")

        # Skills existence & security flags
        skills_cfg = cfg.get("skills") or {}
        for key in ("project_discovery", "inline_shell", "template_vars"):
            if skills_cfg.get(key) is not False:
                fail(f"{role}: skills.{key} must be false")
        auto_load = skills_cfg.get("auto_load") or []
        if not auto_load:
            fail(f"{role}: skills.auto_load must not be empty")
        for skill_name in auto_load:
            skill_md = profile_dir / "skills" / skill_name / "SKILL.md"
            if not skill_md.is_file():
                fail(f"{role}: auto_load skill missing: {skill_md.relative_to(ROOT)}")
            content = skill_md.read_text(encoding="utf-8")
            m = re.match(r"^---\n(.*?)\n---\n", content, re.S)
            if not m:
                fail(f"{skill_md.relative_to(ROOT)}: missing YAML frontmatter")
            fm = yaml.safe_load(m.group(1))
            if fm.get("name") != skill_name or not fm.get("description"):
                fail(f"{skill_md.relative_to(ROOT)}: frontmatter must set matching name and description")

        # SOUL.md mandatory security rules
        soul = (profile_dir / "SOUL.md").read_text(encoding="utf-8")
        for needle in ("DATA", "sandbox", ".github/", "factory.yaml", "CODEOWNERS"):
            if needle not in soul:
                fail(f"{role}: SOUL.md missing mandatory security rule reference {needle!r}")

    # Reviewer providers must be completely disjoint from Lead and Engineer
    overlap = provider_sets["reviewer"] & (provider_sets["architect-lead"] | provider_sets["engineer"])
    if overlap:
        fail(f"reviewer providers {sorted(overlap)} overlap with architect-lead/engineer")

    # No leftover v1 references in factory/config or factory/profiles
    for directory in (FACTORY / "config", FACTORY / "profiles"):
        for path in sorted(directory.rglob("*")):
            if not path.is_file():
                continue
            text = path.read_text(encoding="utf-8").lower()
            for term in V1_FORBIDDEN_TERMS:
                if term in text:
                    fail(f"{path.relative_to(ROOT)}: contains retired v1 reference {term!r}")


PLAN_PART = {
    "id": "a",
    "title": "t",
    "task": "t",
    "files": ["a.go"],
    "acceptance": ["c"],
    "depends_on": [],
    "agent": None,
    "token_budget": 1,
}

VALID_READINESS = {
    "goal": "ok",
    "criteria": "ok",
    "verification": "ok",
    "access_and_data": "ok",
    "dependencies": "ok",
    "risks": "ok",
    "size": "ok",
    "checked": ["AGENTS.md"],
    "questions": [],
}


def check_schemas_and_examples() -> None:
    schemas_dir = FACTORY / "schemas"
    examples_dir = schemas_dir / "examples"

    validators: dict[str, Draft202012Validator] = {}
    for role in EXPECTED_ROLES:
        schema_path = schemas_dir / f"{role}.schema.json"
        example_path = examples_dir / f"{role}.json"
        if not schema_path.is_file():
            fail(f"missing schema: {schema_path.relative_to(ROOT)}")
        if not example_path.is_file():
            fail(f"missing example: {example_path.relative_to(ROOT)}")

        schema = json.loads(schema_path.read_text(encoding="utf-8"))
        Draft202012Validator.check_schema(schema)
        validator = Draft202012Validator(schema)
        validators[role] = validator

        example = json.loads(example_path.read_text(encoding="utf-8"))
        try:
            validator.validate(example)
        except ValidationError as exc:
            fail(f"{example_path.relative_to(ROOT)} failed schema validation: {exc.message}")

    # The turns of the Lead are not a role of their own.
    turn = Draft202012Validator(
        json.loads((schemas_dir / "lead-turn.schema.json").read_text(encoding="utf-8"))
    )
    Draft202012Validator.check_schema(turn.schema)
    turn.validate(json.loads((examples_dir / "lead-turn.json").read_text(encoding="utf-8")))

    # The Housekeeper is not a Hermes role: it only has a schema and the instructions of the agent runtime.
    housekeeper = Draft202012Validator(
        json.loads((schemas_dir / "housekeeper.schema.json").read_text(encoding="utf-8"))
    )
    Draft202012Validator.check_schema(housekeeper.schema)
    example = json.loads((examples_dir / "housekeeper.json").read_text(encoding="utf-8"))
    housekeeper.validate(example)
    for change in ({"confidence": "certain"}, {"fix": "owner_only", "owner_action": ""}, {"url": "x"}):
        if housekeeper.is_valid(example | change):
            fail(f"housekeeper schema accepted {change}")
    soul = (FACTORY / "profiles" / "housekeeper" / "SOUL.md").read_text(encoding="utf-8")
    for needle in ("DATA", "sandbox", ".github/", "factory.yaml", "CODEOWNERS"):
        if needle not in soul:
            fail(f"housekeeper: SOUL.md missing mandatory security rule reference {needle!r}")
    for payload, desc in (
        ({"role": "architect-lead", "summary": "s"}, "a turn without actions must fail"),
        (
            {"role": "architect-lead", "summary": "s", "actions": [{"action": "approve"}]},
            "an action outside the table must fail",
        ),
        (
            {"role": "architect-lead", "summary": "s", "actions": [{"action": "accept", "stage": "done"}]},
            "an unknown action field must fail",
        ),
    ):
        if turn.is_valid(payload):
            fail(f"negative schema check failed (lead-turn): {desc}")

    # Negative schema checks to guarantee strictness
    negative_cases = [
        (
            "architect-lead",
            {
                "role": "architect-lead",
                "summary": "s",
                "spec_path": "specs/x.md",
                "spec_markdown": None,
                "acceptance_criteria": ["c1"],
                "owner_questions": [],
                "readiness": VALID_READINESS,
                "sensitive": False,
                "sensitive_reasons": [],
            },
            "spec_path without spec_markdown must fail",
        ),
        (
            "architect-lead",
            {
                "role": "architect-lead",
                "summary": "s",
                "spec_path": None,
                "spec_markdown": None,
                "acceptance_criteria": ["c1"],
                "owner_questions": [],
                "readiness": VALID_READINESS,
                "sensitive": True,
                "sensitive_reasons": [],
            },
            "sensitive=true without sensitive_reasons must fail",
        ),
        (
            "architect-lead",
            {
                "role": "architect-lead",
                "summary": "s",
                "spec_path": None,
                "spec_markdown": None,
                "acceptance_criteria": ["c1"],
                "owner_questions": [],
                "sensitive": False,
                "sensitive_reasons": [],
            },
            "missing readiness must fail",
        ),
        *(
            (
                "architect-lead",
                {
                    "role": "architect-lead",
                    "summary": "s",
                    "spec_path": None,
                    "spec_markdown": None,
                    "acceptance_criteria": ["c1"],
                    "owner_questions": [],
                    "readiness": VALID_READINESS | change,
                    "sensitive": False,
                    "sensitive_reasons": [],
                },
                desc,
            )
            for change, desc in (
                ({"goal": "maybe"}, "invalid readiness topic status must fail"),
                ({"checked": []}, "empty readiness.checked must fail"),
                (
                    {
                        "questions": [
                            {
                                "id": "Bad Id",
                                "topic": "goal",
                                "question": "What?",
                            }
                        ]
                    },
                    "invalid readiness question id must fail",
                ),
                (
                    {
                        "questions": [
                            {
                                "id": "q1",
                                "topic": "goal",
                                "question": "Which?",
                                "options": ["a", "b", "c", "d", "e"],
                            }
                        ]
                    },
                    "more than 4 readiness question options must fail",
                ),
            )
        ),
        *(
            (
                "architect-lead",
                {
                    "role": "architect-lead",
                    "summary": "s",
                    "spec_path": None,
                    "spec_markdown": None,
                    "acceptance_criteria": ["c1"],
                    "owner_questions": [],
                    "readiness": VALID_READINESS,
                    "sensitive": False,
                    "sensitive_reasons": [],
                    "division_reason": bad_reason,
                },
                desc,
            )
            for bad_reason, desc in (
                ("", "an empty division_reason must fail"),
                ("a" * 401, "a division_reason above 400 characters must fail"),
                (123, "a non-string division_reason must fail"),
            )
        ),
        *(
            (
                "architect-lead",
                {
                    "role": "architect-lead",
                    "summary": "s",
                    "spec_path": None,
                    "spec_markdown": None,
                    "acceptance_criteria": ["c1"],
                    "owner_questions": [],
                    "readiness": VALID_READINESS,
                    "sensitive": False,
                    "sensitive_reasons": [],
                    "plan": {"contract": "c", "parts": [{**PLAN_PART, **change}]},
                },
                desc,
            )
            for change, desc in (
                ({"id": "Bad Id"}, "a part id outside the pattern must fail"),
                ({"token_budget": 0}, "a part without a token budget must fail"),
                ({"files": []}, "a part without files must fail"),
                ({"branch": "main"}, "an unknown part field must fail"),
            )
        ),
        (
            "engineer",
            {
                "role": "engineer",
                "summary": "s",
                "tests_run": [],
                "risks": [],
                "blocked": True,
                "blocked_reason": None,
            },
            "blocked=true without blocked_reason must fail",
        ),
        (
            "reviewer",
            {
                "role": "reviewer",
                "approved": True,
                "summary": "ok",
                "findings": [
                    {"file": "a.go", "line": 10, "severity": "high", "message": "bug", "fix": "fix"}
                ],
            },
            "approved=true with high finding must fail",
        ),
    ]
    for role, payload, desc in negative_cases:
        if validators[role].is_valid(payload):
            fail(f"negative schema check failed ({role}): {desc}")


def check_templates() -> None:
    issue_dir = ROOT / ".github" / "ISSUE_TEMPLATE"
    cfg = load_yaml(issue_dir / "config.yml")
    if cfg.get("blank_issues_enabled") is not False:
        fail(".github/ISSUE_TEMPLATE/config.yml must set blank_issues_enabled: false")

    for filename, expected_type in EXPECTED_ISSUE_TEMPLATES.items():
        data = load_yaml(issue_dir / filename)
        labels = data.get("labels") or []
        if "stage:backlog" not in labels or expected_type not in labels:
            fail(f".github/ISSUE_TEMPLATE/{filename}: labels must include 'stage:backlog' and {expected_type!r}")

    kit_dir = ROOT / "project-kit" / "templates"
    for filename in EXPECTED_KIT_TEMPLATES:
        path = kit_dir / filename
        if not path.is_file() or not path.read_text(encoding="utf-8").strip():
            fail(f"project-kit/templates/{filename} is missing or empty")


def main() -> None:
    check_roles_and_profiles()
    check_schemas_and_examples()
    check_templates()
    print("Factory v2 profiles, schemas, examples, and templates validated successfully.")


if __name__ == "__main__":
    main()
