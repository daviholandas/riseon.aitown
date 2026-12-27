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

# ------------------------------------------------------------------ kanban-action conclude / archive guard

_DEFECT_CARD = {
    "id": "t_9",
    "title": "DF — toolchain:dotnet@11.0.101 (needs_capability)",
    "assignee": "architect-lead",
    "status": "triage",
}
_TRIAGE_CARD = {"id": "t_8", "title": "MT — Triagem Monitor -> Plan", "assignee": "architect-lead", "status": "triage"}


def _run_kanban_helper(req: dict, card: dict) -> tuple[int, dict, list[dict]]:
    """Run the real KANBAN_PY with only the kanban (card detail, transitions) and FactoryContext stubbed."""
    kanban_src = _extract_heredoc(HK_OPS_PATH.read_text(encoding="utf-8"), "KANBAN_PY")
    head, tail = kanban_src.split("\nreq = json.load(sys.stdin)", 1)
    head = head.replace('"/opt/aitown/factory/plugin"', repr(str(PLUGIN_DIR)))
    stub = f"""
import types
boards_stub = types.ModuleType("_aitown_ops_governance.boards")
boards_stub.get_card_detail = lambda _ctx, *, task_id, board=None, include_ci=False: {{"card": {card!r}}}
sys.modules["_aitown_ops_governance.boards"] = boards_stub
def _transition(_ctx, *, task_id, action, note=None, board=None, actor="operator"):
    print("CALL " + json.dumps({{"action": action, "note": note, "board": board}}), file=sys.stderr)
    return {{"card": {{"id": task_id, "status": "done" if action == "complete" else "kept"}}}}
cp.transition_card = _transition
cp.FactoryContext = lambda *a, **k: object()
req = {req!r}
"""
    proc = subprocess.run([sys.executable, "-c", head + stub + tail], capture_output=True, text=True, check=False)
    assert proc.stdout.strip(), f"stderr={proc.stderr!r}"
    calls = [json.loads(line[len("CALL "):]) for line in proc.stderr.splitlines() if line.startswith("CALL ")]
    return proc.returncode, json.loads(proc.stdout), calls


def test_conclude_completes_a_factory_defect_card_with_its_proof_note() -> None:
    rc, out, calls = _run_kanban_helper(
        {"op": "action", "board": "factory", "task_id": "t_9", "action": "conclude", "note_b64": "cHJvb2Y="},
        _DEFECT_CARD,
    )
    assert (rc, out["status"]) == (0, "ok")
    assert calls == [{"action": "complete", "note": "proof", "board": "factory"}]


def test_conclude_needs_a_proof_note_and_a_defect_card() -> None:
    rc, out, calls = _run_kanban_helper(
        {"op": "action", "board": "factory", "task_id": "t_9", "action": "conclude", "note_b64": ""}, _DEFECT_CARD
    )
    assert (rc, out["status"]) == (1, "error") and calls == []
    assert "nota de prova" in out["detail"]

    rc, out, calls = _run_kanban_helper(
        {"op": "action", "board": "factory", "task_id": "t_8", "action": "conclude", "note_b64": "cHJvb2Y="}, _TRIAGE_CARD
    )
    assert (rc, out["status"]) == (1, "error") and calls == []
    assert "defeito da factory" in out["detail"]

    rc, out, calls = _run_kanban_helper(
        {"op": "action", "board": "twomoney", "task_id": "t_9", "action": "conclude", "note_b64": "cHJvb2Y="}, _DEFECT_CARD
    )
    assert (rc, out["status"]) == (1, "error") and calls == []


def test_archive_refuses_a_defect_card_but_still_archives_other_factory_cards() -> None:
    # Recovery only proves a `done` defect closed: archiving one orphans the product cards it tracks.
    rc, out, calls = _run_kanban_helper(
        {"op": "action", "board": "factory", "task_id": "t_9", "action": "archive", "note_b64": ""}, _DEFECT_CARD
    )
    assert (rc, out["status"]) == (1, "error") and calls == []
    assert "conclude" in out["detail"]

    rc, out, calls = _run_kanban_helper(
        {"op": "action", "board": "factory", "task_id": "t_8", "action": "archive", "note_b64": ""}, _TRIAGE_CARD
    )
    assert (rc, out["status"]) == (0, "ok")
    assert calls == [{"action": "archive", "note": None, "board": "factory"}]
