"""Workstation brief (`python -m housekeeper_runner brief`): same renderer as the runner, nothing duplicated."""
from __future__ import annotations

import json
import sys
from pathlib import Path

import pytest

RUNNER_ROOT = Path(__file__).resolve().parents[1] / "housekeeper" / "runner"
if str(RUNNER_ROOT) not in sys.path:
    sys.path.insert(0, str(RUNNER_ROOT))

from housekeeper_runner import brief, render  # noqa: E402

AGENTS_MD = "# AGENTS.md\n\n## Overview\n\nnever shown\n\n## Quality Gate Before Finishing\n\n1. Run `make test`.\n\n## Other\n\nx\n"
TOKEN = "ghp_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8"


def _defect(**over):
    d = {"id": "d-1", "title": "broken", "status": "open", "category": "needs_capability", "body": f"log {TOKEN}",
         "lease": {"run_id": "secret-run"}, "operator_inputs": [{"telegram_user_id": "1"}], "comments": [{"at": 1, "text": "hi"}]}
    d.update(over)
    return d


def _run(tmp_path, defect, agents=AGENTS_MD, capsys=None):
    repo = tmp_path / "repo"
    repo.mkdir(exist_ok=True)
    if agents is not None:
        (repo / "AGENTS.md").write_text(agents)
    src = tmp_path / "defect.json"
    src.write_text(json.dumps(defect))
    out = tmp_path / "task.md"
    code = brief.main(["--repo-dir", str(repo), "--defect-file", str(src), "--out", str(out)])
    return code, out


def test_brief_is_the_runner_task_plus_workstation_note(tmp_path):
    code, out = _run(tmp_path, _defect())
    assert code == 0
    text = out.read_text()
    expected = render.render_task(_defect(), render.load_playbook("needs_capability"), "## Quality Gate Before Finishing\n\n1. Run `make test`.",
                                  branch="housekeeper/d-1")
    assert text.startswith(expected)
    assert "## Workstation session" in text
    assert "never shown" not in text
    # Redaction and the whitelist are the runner's own: no token, lease or operator identity reaches the task.
    assert TOKEN not in text and "secret-run" not in text and "telegram_user_id" not in text


def test_brief_refuses_what_the_runner_would_hand_off(tmp_path, capsys):
    assert _run(tmp_path, _defect(category="nonsense"))[0] == 3
    assert _run(tmp_path, _defect(), agents="# no gate here\n")[0] == 3
    assert "Quality Gate" in capsys.readouterr().err


def test_brief_reads_stdin_and_rejects_bad_input(tmp_path, monkeypatch, capsys):
    repo = tmp_path / "repo"
    repo.mkdir()
    (repo / "AGENTS.md").write_text(AGENTS_MD)
    import io
    monkeypatch.setattr(sys, "stdin", io.StringIO(json.dumps(_defect())))
    assert brief.main(["--repo-dir", str(repo), "--out", str(tmp_path / "t.md")]) == 0
    monkeypatch.setattr(sys, "stdin", io.StringIO("[1]"))
    assert brief.main(["--repo-dir", str(repo)]) == 2
    monkeypatch.setattr(sys, "stdin", io.StringIO("not json"))
    assert brief.main(["--repo-dir", str(repo)]) == 2
    assert brief.main(["--repo-dir", str(tmp_path / "missing")]) == 2
