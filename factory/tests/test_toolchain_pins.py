"""The local validation toolchain in `.mise.toml` must match what CI installs.

`make validate` runs the same linters and scanners as CI (`scripts/validate.sh`), and `.mise.toml` is where the
workstation gets them. CI installs the scanners from `.github/actions/setup-scanners/action.yml` (version + SHA-256, not
tracked by Renovate) and the IaC linters from `.github/workflows/validate.yml`. If one side moves alone, a local green
run stops meaning a green CI run, so these checks fail the PR that lets them drift.
"""
from __future__ import annotations

import re
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
MISE = ROOT / ".mise.toml"
SETUP_SCANNERS = ROOT / ".github" / "actions" / "setup-scanners" / "action.yml"
VALIDATE_WORKFLOW = ROOT / ".github" / "workflows" / "validate.yml"

# tool name in setup-scanners -> key in .mise.toml [tools]
SCANNER_TOOLS = {
    "gitleaks": "gitleaks",
    "trivy": "trivy",
    "kubeconform": "kubeconform",
    "osv-scanner": "osv-scanner",
    "actionlint": "actionlint",
    "govulncheck": "go:golang.org/x/vuln/cmd/govulncheck",
}


def _mise_tools() -> dict:
    return tomllib.loads(MISE.read_text(encoding="utf-8"))["tools"]


def _version(entry: object) -> str:
    return entry["version"] if isinstance(entry, dict) else str(entry)


def _ci_scanner_version(tool: str) -> str:
    text = SETUP_SCANNERS.read_text(encoding="utf-8")
    block = re.search(rf"^\s+{re.escape(tool)}\)\n(.*?);;", text, re.MULTILINE | re.DOTALL)
    assert block, f"{tool} has no case branch in {SETUP_SCANNERS.relative_to(ROOT)}"
    version = re.search(r"(?:/download/|@)v(\d+(?:\.\d+)+)", block.group(1))
    assert version, f"{tool} branch pins no version"
    return version.group(1)


def test_mise_scanners_match_the_versions_ci_installs():
    tools = _mise_tools()
    for ci_name, mise_name in SCANNER_TOOLS.items():
        assert mise_name in tools, f"{mise_name} must be declared in .mise.toml so `make validate` can run it"
        assert _version(tools[mise_name]) == _ci_scanner_version(ci_name), (
            f"{mise_name}: .mise.toml and .github/actions/setup-scanners/action.yml must pin the same version "
            "(and the CI SHA-256 must be refreshed with it)"
        )


SANDBOX_MISE = ROOT / "hub" / "sandbox" / "mise.toml"


def test_sandbox_toolchains_keep_the_node_22_line_next_to_the_default():
    """A worker mounts `/toolchains` read-only and cannot install a toolchain on demand, so `toolchain:node@22` is
    only satisfiable when the sandbox image pre-provisions the Node 22 LTS line (defect
    needs_capability:toolchain:node@22)."""
    tools = tomllib.loads(SANDBOX_MISE.read_text(encoding="utf-8"))["tools"]
    node = tools["node"]
    versions = node if isinstance(node, list) else [node]
    assert all(re.fullmatch(r"\d+\.\d+\.\d+", v) for v in versions), (
        "hub/sandbox/mise.toml must pin exact Node versions so `make hub-toolchains-sync` stays reproducible"
    )
    assert [v for v in versions if v.startswith("22.")], (
        "hub/sandbox/mise.toml must keep a Node 22 LTS entry: a sandbox worker cannot install it on demand"
    )
    assert not versions[0].startswith("22."), (
        "the first entry provides the unversioned `node` command and must stay the default line"
    )


def test_mise_iac_linters_match_the_versions_ci_installs():
    tools = _mise_tools()
    workflow = VALIDATE_WORKFLOW.read_text(encoding="utf-8")
    ansible_lint = re.search(r"ansible-lint==(\S+)", workflow)
    ansible_core = re.search(r"ansible-core==(\S+)", workflow)
    assert ansible_lint and ansible_core, "validate.yml no longer pins the IaC linters in one `uv pip install`"

    assert _version(tools["pipx:ansible-lint"]) == ansible_lint.group(1)
    # ansible-lint runs in its own venv, so the ansible-core it uses is pinned there; it must stay the one CI uses
    # and the one the `ansible-core` tool provides for the playbooks.
    uvx_args = tools["pipx:ansible-lint"]["uvx_args"]
    assert f"--with ansible-core=={ansible_core.group(1)}" in uvx_args
    assert _version(tools["ansible-core"]) == ansible_core.group(1)
    for tool in ("shellcheck", "pipx:yamllint"):
        assert tool in tools, f"{tool} must be declared in .mise.toml so `make validate` can run it"
