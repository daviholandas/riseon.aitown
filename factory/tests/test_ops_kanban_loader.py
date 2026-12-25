"""Regression tests for standalone package loading in aitown-hk-ops and aitown-hk-apply."""
from __future__ import annotations

import json
import re
import subprocess
import sys
from pathlib import Path

FACTORY_ROOT = Path(__file__).resolve().parents[1]
REPO_ROOT = FACTORY_ROOT.parent
PLUGIN_DIR = FACTORY_ROOT / "plugin"

HK_OPS_PATH = REPO_ROOT / "ansible/roles/hub_ops/files/aitown-hk-ops"
HK_APPLY_PATH = REPO_ROOT / "ansible/roles/hub_ops/files/aitown-hk-apply"
VALID_HK_OPS_PATH = REPO_ROOT / "internal/security/testdata/valid/ansible/roles/hub_ops/files/aitown-hk-ops"
VALID_HK_APPLY_PATH = REPO_ROOT / "internal/security/testdata/valid/ansible/roles/hub_ops/files/aitown-hk-apply"


def _extract_heredoc(text: str, var_name: str) -> str:
    match = re.search(rf"read -r -d '' {re.escape(var_name)} <<'PY' \|\| true\n(.*?)\nPY\n", text, re.S)
    assert match is not None, f"Could not extract {var_name} heredoc"
    return match.group(1)


def _extract_apply_reprobe(text: str) -> str:
    match = re.search(
        r"reprobe_capabilities\(\) \{\n\s*if /usr/bin/docker exec -i aitown-hermes python3 -c '\n(.*?)\n' >&2; then",
        text,
        re.S,
    )
    assert match is not None, "Could not extract reprobe_capabilities Python snippet"
    return match.group(1)


def _run_snippet(code: str, tmp_path: Path | None = None) -> dict:
    script = code
    if tmp_path is not None:
        script = f"import sys\nsys.path.insert(0, {str(tmp_path)!r})\n" + script
    proc = subprocess.run(
        [sys.executable, "-c", script],
        capture_output=True,
        text=True,
        check=False,
    )
    assert proc.returncode == 0, f"stdout={proc.stdout!r}\nstderr={proc.stderr!r}"
    return json.loads(proc.stdout)


def test_scripts_do_not_append_plugin_dir_to_sys_path() -> None:
    forbidden = 'sys.path.append("/opt/aitown/factory/plugin")'
    for path in (HK_OPS_PATH, HK_APPLY_PATH, VALID_HK_OPS_PATH, VALID_HK_APPLY_PATH):
        text = path.read_text(encoding="utf-8")
        assert forbidden not in text, f"Found forbidden sys.path.append in {path}"

    hk_ops_text = HK_OPS_PATH.read_text(encoding="utf-8")
    assert forbidden not in _extract_heredoc(hk_ops_text, "KANBAN_PY")
    assert forbidden not in _extract_heredoc(hk_ops_text, "REPROBE_PY")
    assert forbidden not in _extract_apply_reprobe(HK_APPLY_PATH.read_text(encoding="utf-8"))


def test_valid_fixtures_match_production_scripts() -> None:
    assert VALID_HK_OPS_PATH.read_text(encoding="utf-8") == HK_OPS_PATH.read_text(encoding="utf-8")
    assert VALID_HK_APPLY_PATH.read_text(encoding="utf-8") == HK_APPLY_PATH.read_text(encoding="utf-8")


def test_kanban_loader_imports_package_without_shadowing_tools(tmp_path: Path) -> None:
    dummy_tools = tmp_path / "tools.py"
    dummy_tools.write_text('MARKER = "external-tools"\n', encoding="utf-8")

    kanban_src = _extract_heredoc(HK_OPS_PATH.read_text(encoding="utf-8"), "KANBAN_PY")
    loader_src = kanban_src.split("\nreq = json.load(sys.stdin)", 1)[0]
    loader_src = loader_src.replace('"/opt/aitown/factory/plugin"', repr(str(PLUGIN_DIR)))

    probe = loader_src + """
import importlib, json, sys, tools as top_level_tools
siblings = ["boards", "decisions", "metrics", "guards", "instruction_guard", "project_contract", "tools"]
loaded = {}
for name in siblings:
    mod = importlib.import_module(f"{_pkg_name}.{name}")
    loaded[name] = mod.__package__
print(json.dumps({
    "plugin_in_sys_path": _pkg_dir in sys.path,
    "cp_package": cp.__package__,
    "transition_callable": callable(cp.transition_card),
    "siblings": loaded,
    "top_level_tools_marker": top_level_tools.MARKER,
    "plugin_tools_is_distinct": importlib.import_module(f"{_pkg_name}.tools") is not top_level_tools,
}))
"""
    result = _run_snippet(probe, tmp_path=tmp_path)
    assert result["plugin_in_sys_path"] is False
    assert result["cp_package"] == "_aitown_ops_governance"
    assert result["transition_callable"] is True
    assert all(pkg == "_aitown_ops_governance" for pkg in result["siblings"].values())
    assert result["top_level_tools_marker"] == "external-tools"
    assert result["plugin_tools_is_distinct"] is True


def test_reprobe_loader_imports_boards_and_project_contract() -> None:
    reprobe_src = _extract_heredoc(HK_OPS_PATH.read_text(encoding="utf-8"), "REPROBE_PY")
    loader_src = reprobe_src.split("\ntry:\n", 1)[0]
    loader_src = loader_src.replace('"/opt/aitown/factory/plugin"', repr(str(PLUGIN_DIR)))

    probe = loader_src + """
import json, sys
print(json.dumps({
    "plugin_in_sys_path": _pkg_dir in sys.path,
    "pkg_name": _pkg_name,
    "boards_package": boards.__package__,
    "contract_package": project_contract.__package__,
    "has_factory_context": callable(boards.FactoryContext),
    "has_probe": callable(project_contract.probe_executor_capabilities),
}))
"""
    result = _run_snippet(probe)
    assert result["plugin_in_sys_path"] is False
    assert result["pkg_name"] == "_aitown_ops_governance"
    assert result["boards_package"] == "_aitown_ops_governance"
    assert result["contract_package"] == "_aitown_ops_governance"
    assert result["has_factory_context"] is True
    assert result["has_probe"] is True


def test_apply_reprobe_loader_imports_boards_and_project_contract() -> None:
    apply_src = _extract_apply_reprobe(HK_APPLY_PATH.read_text(encoding="utf-8"))
    loader_src = apply_src.split("\nproject_contract.probe_executor_capabilities(", 1)[0]
    loader_src = loader_src.replace('"/opt/aitown/factory/plugin"', repr(str(PLUGIN_DIR)))

    probe = loader_src + """
import json, sys
print(json.dumps({
    "plugin_in_sys_path": _pkg_dir in sys.path,
    "pkg_name": _pkg_name,
    "boards_package": boards.__package__,
    "contract_package": project_contract.__package__,
    "has_factory_context": callable(boards.FactoryContext),
    "has_probe": callable(project_contract.probe_executor_capabilities),
}))
"""
    result = _run_snippet(probe)
    assert result["plugin_in_sys_path"] is False
    assert result["pkg_name"] == "_aitown_apply_governance"
    assert result["boards_package"] == "_aitown_apply_governance"
    assert result["contract_package"] == "_aitown_apply_governance"
    assert result["has_factory_context"] is True
    assert result["has_probe"] is True
