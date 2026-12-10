"""AI Town factory policy engine (risk classification, gates, security sampling).

Pure stdlib + PyYAML or ruamel.yaml (Hermes ships the latter); deterministic;
no I/O besides loading the policy file.

Risk is computed from the PR's changed files as re-read from GitHub. A caller may
*raise* the class (e.g. a Kanban card marked `sensitive`) but never lower it.
"""
from __future__ import annotations

import hashlib
import re
from dataclasses import dataclass, field
from functools import lru_cache
from pathlib import Path
from typing import Iterable

RISK_ORDER = ("routine", "feature", "sensitive", "infra")
GATES = ("spec", "merge", "deploy", "release")
REQUIREMENTS = ("none", "checks", "human")
POLICY_FILE = "projects.yaml"
DOCS_ONLY_PATTERNS = (".spec/**/*.md", "docs/**/*.md", "README.md")
# Agent instruction/control files are never "docs", even under docs/ or .spec/ (defense in depth;
# the risk class for them comes from projects.yaml `risk_paths.sensitive`).
INSTRUCTION_FILE_PATTERNS = (
    "**/AGENTS.md", "**/CLAUDE.md", "**/GEMINI.md", "**/HERMES.md", "**/.hermes.md",
    "**/SOUL.md", "**/SKILL.md", "**/*.prompt.md", "**/prompts/**", "**/.cursor/**",
    "**/.claude/**", "**/.agents/**",
)


@lru_cache(maxsize=512)
def _glob_regex(pattern: str) -> re.Pattern:
    """Glob with `**` (any depth, including zero dirs), `*` and `?` (no `/`)."""
    out, i = [], 0
    while i < len(pattern):
        if pattern.startswith("**/", i):
            out.append("(?:.*/)?")
            i += 3
        elif pattern.startswith("**", i):
            out.append(".*")
            i += 2
        elif pattern[i] == "*":
            out.append("[^/]*")
            i += 1
        elif pattern[i] == "?":
            out.append("[^/]")
            i += 1
        else:
            out.append(re.escape(pattern[i]))
            i += 1
    return re.compile("^" + "".join(out) + "$")


def _load_yaml(raw: bytes):
    try:
        import yaml
    except ImportError:  # Hermes' own environment ships ruamel.yaml only
        from ruamel.yaml import YAML

        return YAML(typ="safe", pure=True).load(raw.decode("utf-8"))
    return yaml.safe_load(raw)


def path_matches(path: str, patterns: Iterable[str]) -> str | None:
    while path.startswith("./"):
        path = path[2:]
    path = path.lstrip("/")
    for pattern in patterns:
        if _glob_regex(pattern).match(path):
            return pattern
    return None


def _normalize_change_path(path: Any) -> str | None:
    if not isinstance(path, str):
        return None
    norm = path.strip()
    while norm.startswith("./"):
        norm = norm[2:]
    norm = norm.lstrip("/")
    if not norm or "\\" in norm or "\x00" in norm:
        return None
    if any(seg in ("", ".", "..") for seg in norm.split("/")):
        return None
    return norm


def is_docs_only_changes(files: Iterable[FileChange]) -> bool:
    """Return True when every changed path (and previous_path) is a safe root/docs/spec markdown file."""
    items = list(files)
    if not items:
        return False
    for f in items:
        candidates = [f.path]
        if f.previous_path is not None:
            candidates.append(f.previous_path)
        for candidate in candidates:
            norm = _normalize_change_path(candidate)
            if norm is None or path_matches(norm, DOCS_ONLY_PATTERNS) is None:
                return False
            if path_matches(norm, INSTRUCTION_FILE_PATTERNS) is not None:
                return False
    return True


def verification_scope(files: Iterable[FileChange]) -> str:
    """Classify local/CI verification scope from changed files: `'docs_only'` or `'full'`."""
    return "docs_only" if is_docs_only_changes(files) else "full"


def _merge(base: dict, override: dict) -> dict:
    out = dict(base)
    for key, value in override.items():
        out[key] = _merge(out[key], value) if isinstance(value, dict) and isinstance(out.get(key), dict) else value
    return out


def security_sample(repo: str, pr: int, modulus: int) -> bool:
    """Deterministic, reproducible sampling: sha256("repo#pr") mod N == 0.

    Python's hash() is salted per process, so it must never be used here.
    """
    if modulus <= 1:
        return True
    digest = hashlib.sha256(f"{repo.lower()}#{int(pr)}".encode()).hexdigest()
    return int(digest, 16) % modulus == 0


@dataclass(frozen=True)
class FileChange:
    path: str
    additions: int = 0
    deletions: int = 0
    previous_path: str | None = None


@dataclass
class Classification:
    risk: str
    computed_risk: str
    reasons: list[str] = field(default_factory=list)
    changed_lines: int = 0

    def as_dict(self) -> dict:
        return {"risk": self.risk, "computed_risk": self.computed_risk,
                "reasons": self.reasons, "changed_lines": self.changed_lines}


@dataclass
class GateDecision:
    """Executable gate decision derived from the policy for a repository and risk class."""

    risk: str
    spec_requirement: str
    merge_requirement: str
    deploy_requirement: str
    release_requirement: str
    requires_spec: bool
    auto_merge_eligible: bool
    deploy_staging_auto: bool
    deploy_production_human: bool
    allowed_to_automerge: bool
    missing_requirements: list[str] = field(default_factory=list)
    reasons: list[str] = field(default_factory=list)

    def as_dict(self) -> dict:
        return {
            "risk": self.risk,
            "spec_requirement": self.spec_requirement,
            "merge_requirement": self.merge_requirement,
            "deploy_requirement": self.deploy_requirement,
            "release_requirement": self.release_requirement,
            "requires_spec": self.requires_spec,
            "auto_merge_eligible": self.auto_merge_eligible,
            "deploy_staging_auto": self.deploy_staging_auto,
            "deploy_production_human": self.deploy_production_human,
            "allowed_to_automerge": self.allowed_to_automerge,
            "missing_requirements": list(self.missing_requirements),
            "reasons": list(self.reasons),
        }


class PolicyError(ValueError):
    pass


class Policy:
    def __init__(self, data: dict, digest: str):
        if not isinstance(data, dict) or data.get("version") != 1:
            raise PolicyError("policy version must be 1")
        self.data = data
        self.digest = digest
        self._validate()

    # ------------------------------------------------------------ loading
    @classmethod
    def load(cls, policy_dir: str | Path) -> "Policy":
        policy_dir = Path(policy_dir)
        raw = (policy_dir / POLICY_FILE).read_bytes()
        data = _load_yaml(raw)
        engine = Path(__file__).read_bytes()
        digest = hashlib.sha256(b"engine\0" + engine + b"\0policy\0" + raw).hexdigest()
        return cls(data, digest)

    @classmethod
    def load_default(cls) -> "Policy":
        return cls.load(Path(__file__).resolve().parent)

    def _validate(self) -> None:
        defaults = self.data.get("defaults") or {}
        if not isinstance(defaults, dict):
            raise PolicyError("defaults must be a mapping")
        for risk in RISK_ORDER:
            gates = (defaults.get("gates") or {}).get(risk)
            if not isinstance(gates, dict):
                raise PolicyError(f"defaults.gates.{risk} missing")
            for gate in ("spec", "merge", "deploy"):
                if gates.get(gate) not in REQUIREMENTS:
                    raise PolicyError(f"defaults.gates.{risk}.{gate} must be one of {REQUIREMENTS}")
        if defaults.get("release") not in REQUIREMENTS:
            raise PolicyError("defaults.release must be one of none|checks|human")
        if "routine_max_changed_lines" in defaults and int(defaults["routine_max_changed_lines"]) < 0:
            raise PolicyError("defaults.routine_max_changed_lines must be >= 0")
        if "security_sampling_modulus" in defaults and int(defaults["security_sampling_modulus"]) < 1:
            raise PolicyError("defaults.security_sampling_modulus must be >= 1")
        projects = self.data.get("projects") or {}
        if not isinstance(projects, dict):
            raise PolicyError("projects must be a mapping")
        for repo, cfg in projects.items():
            if not re.fullmatch(r"[A-Za-z0-9-]+/[A-Za-z0-9._-]+", str(repo)):
                raise PolicyError(f"invalid project key {repo!r}")
            if not isinstance(cfg, dict):
                raise PolicyError(f"project {repo!r} override must be a mapping")
            for risk, r_gates in (cfg.get("gates") or {}).items():
                if risk not in RISK_ORDER:
                    raise PolicyError(f"project {repo!r}: unknown risk {risk!r}")
                if not isinstance(r_gates, dict):
                    raise PolicyError(f"project {repo!r}: gates.{risk} must be a mapping")
                for gate, req in r_gates.items():
                    if gate not in ("spec", "merge", "deploy"):
                        raise PolicyError(f"project {repo!r}: unknown gate {gate!r}")
                    if req not in REQUIREMENTS:
                        raise PolicyError(f"project {repo!r}: gates.{risk}.{gate} must be one of {REQUIREMENTS}")
            if "release" in cfg and cfg["release"] not in REQUIREMENTS:
                raise PolicyError(f"project {repo!r}: release must be one of {REQUIREMENTS}")
            if "routine_max_changed_lines" in cfg and int(cfg["routine_max_changed_lines"]) < 0:
                raise PolicyError(f"project {repo!r}: routine_max_changed_lines must be >= 0")
            if "security_sampling_modulus" in cfg and int(cfg["security_sampling_modulus"]) < 1:
                raise PolicyError(f"project {repo!r}: security_sampling_modulus must be >= 1")

    # ------------------------------------------------------------ queries
    def known(self, repo: str) -> bool:
        return repo.lower() in {k.lower() for k in (self.data.get("projects") or {})}

    def project(self, repo: str) -> dict:
        projects = {k.lower(): v for k, v in (self.data.get("projects") or {}).items()}
        return _merge(self.data.get("defaults") or {}, projects.get(repo.lower()) or {})

    def classify(self, repo: str, files: Iterable[FileChange], requested: str | None = None) -> Classification:
        p = self.project(repo)
        paths = p.get("risk_paths") or {}
        files = list(files)
        reasons: list[str] = []
        computed = "routine"
        changed = sum(f.additions + f.deletions for f in files)

        def bump(risk: str, why: str):
            nonlocal computed
            reasons.append(why)
            if RISK_ORDER.index(risk) > RISK_ORDER.index(computed):
                computed = risk

        if not files:
            bump("feature", "no changed files reported (fail-closed above routine)")
        for f in files:
            for candidate in filter(None, (f.path, f.previous_path)):
                for risk in ("infra", "sensitive", "feature"):
                    hit = path_matches(candidate, paths.get(risk) or [])
                    if hit:
                        bump(risk, f"{candidate} matches {risk} pattern {hit}")
                        break
                else:
                    if path_matches(candidate, p.get("routine_paths") or []):
                        continue
                    test_hit = path_matches(candidate, p.get("test_paths") or [])
                    if test_hit:
                        # Tests may stay routine only when purely additive (never weakened/removed/moved).
                        if candidate != f.path:
                            bump("feature", f"{candidate} (previous path of a rename) is an existing test file")
                        elif f.deletions > 0 or f.additions <= 0:
                            bump("feature", f"{candidate} modifies or deletes existing test code ({test_hit}); only additive test changes are routine")
                    else:
                        bump("feature", f"{candidate} is outside routine paths")
        limit = int(p.get("routine_max_changed_lines", 0))
        if computed == "routine" and changed > limit:
            bump("feature", f"{changed} changed lines > routine limit {limit}")

        risk = computed
        if requested is not None:
            if requested not in RISK_ORDER:
                raise PolicyError(f"unknown risk class {requested!r}")
            if RISK_ORDER.index(requested) > RISK_ORDER.index(computed):
                risk = requested
                reasons.append(f"raised to {requested} by request (never lowered)")
        return Classification(risk=risk, computed_risk=computed, reasons=reasons, changed_lines=changed)

    def requirement(self, repo: str, risk: str, gate: str) -> str:
        if gate not in GATES:
            raise PolicyError(f"unknown gate {gate!r}")
        p = self.project(repo)
        if gate == "release":
            return p["release"]
        return p["gates"][risk][gate]

    def security_review(self, repo: str, pr: int, classification: Classification) -> tuple[bool, str]:
        if classification.risk in ("sensitive", "infra"):
            return True, f"mandatory for {classification.risk}"
        modulus = int(self.project(repo).get("security_sampling_modulus", 4))
        if security_sample(repo, pr, modulus):
            return True, f"sampled (sha256(repo#pr) mod {modulus} == 0)"
        return False, f"not sampled (1 in {modulus})"

    def check_policy(self, repo: str) -> dict:
        p = self.project(repo)
        return {"require_green_checks": bool(p.get("require_green_checks", True)),
                "ignored_checks": list(p.get("ignored_checks") or [])}

    def evaluate_gates(
        self,
        repo: str,
        classification: Classification | str | None = None,
        *,
        risk: str | None = None,
        files: Iterable[FileChange] | None = None,
        requested_risk: str | None = None,
        has_spec: bool = False,
        ci_green: bool = False,
        review_approved: bool = False,
        independent_reviewer: bool = False,
        human_merge_approved: bool = False,
    ) -> GateDecision:
        """Evaluate executable spec, merge, staging deploy, and production release gates."""
        if isinstance(classification, Classification):
            resolved_risk = classification.risk
        elif isinstance(classification, str):
            resolved_risk = classification
        elif files is not None:
            resolved_risk = self.classify(repo, files, requested_risk).risk
        else:
            resolved_risk = risk if risk is not None else requested_risk

        if resolved_risk not in RISK_ORDER:
            raise PolicyError(f"unknown risk class {resolved_risk!r}")

        spec_req = self.requirement(repo, resolved_risk, "spec")
        merge_req = self.requirement(repo, resolved_risk, "merge")
        deploy_req = self.requirement(repo, resolved_risk, "deploy")
        release_req = self.requirement(repo, resolved_risk, "release")
        require_green = bool(self.check_policy(repo).get("require_green_checks", True))

        requires_spec = spec_req != "none"
        deploy_staging_auto = deploy_req == "checks"
        deploy_production_human = (release_req == "human") or (deploy_req == "human")

        missing: list[str] = []
        reasons: list[str] = []

        if requires_spec and not has_spec:
            missing.append("spec")
            reasons.append(f"spec requirement ({spec_req}) unmet: missing .spec/ reference")
        if require_green and not ci_green:
            missing.append("ci_green")
            reasons.append("required CI checks are not green")

        if merge_req == "checks":
            if not review_approved:
                missing.append("review_approved")
                reasons.append("independent review approval required before checks auto-merge")
            if not independent_reviewer:
                missing.append("independent_reviewer")
                reasons.append("reviewer must be independent from author model family")
        elif merge_req == "human" and not human_merge_approved:
            missing.append("human_merge_approval")
            reasons.append(f"risk {resolved_risk} requires manual human merge")

        auto_merge_eligible = (
            merge_req == "checks"
            and resolved_risk == "routine"
            and ci_green is True
            and review_approved is True
            and independent_reviewer is True
            and (not requires_spec or has_spec)
        )
        if auto_merge_eligible:
            reasons.append("eligible for protected auto-merge (routine, green CI, independent review approved)")
        elif merge_req == "checks" and resolved_risk != "routine":
            reasons.append(f"auto-merge denied: risk {resolved_risk} is above routine")

        return GateDecision(
            risk=resolved_risk,
            spec_requirement=spec_req,
            merge_requirement=merge_req,
            deploy_requirement=deploy_req,
            release_requirement=release_req,
            requires_spec=requires_spec,
            auto_merge_eligible=auto_merge_eligible,
            deploy_staging_auto=deploy_staging_auto,
            deploy_production_human=deploy_production_human,
            allowed_to_automerge=auto_merge_eligible,
            missing_requirements=missing,
            reasons=reasons,
        )


def load_default() -> Policy:
    return Policy.load_default()
