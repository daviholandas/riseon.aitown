#!/usr/bin/env python3
"""Tests terraform/state.sh with fake age and terraform binaries.

Covers the same-filesystem backup warning, plan-only commands leaving the
encrypted state untouched, and apply updating both copies.
"""

from __future__ import annotations

import os
import pathlib
import subprocess
import tempfile

ROOT = pathlib.Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "state.sh"


def write_executable(path: pathlib.Path, content: str) -> None:
    path.write_text(content)
    path.chmod(0o755)


def fixture(tmp: pathlib.Path, state_dir: pathlib.Path, backup_dir: pathlib.Path, encrypted: pathlib.Path | None = None):
    bin_dir = tmp / "bin"
    bin_dir.mkdir()
    statepath = tmp / "statepath"
    write_executable(
        bin_dir / "age",
        """#!/usr/bin/env bash
set -euo pipefail
if [[ "$1" == "-d" ]]; then
  cat "${@: -1}"
else
  out=""; input=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -r) shift 2 ;;
      -o) out="$2"; shift 2 ;;
      *) input="$1"; shift ;;
    esac
  done
  cp "$input" "$out"
fi
""",
    )
    write_executable(
        bin_dir / "age-keygen",
        """#!/usr/bin/env bash
set -euo pipefail
if [[ "${1:-}" == "-y" ]]; then echo "age1fixturepublickey"; else cat >/dev/null; fi
""",
    )
    write_executable(
        bin_dir / "terraform",
        f"""#!/usr/bin/env bash
set -euo pipefail
state=""
for arg in "$@"; do
  case "$arg" in
    -backend-config=path=*) state="${{arg#-backend-config=path=}}";;
  esac
done
case "${{1:-}}" in
  init) printf '%s' "$state" > "{statepath}"; exit 0 ;;
  plan) printf 'state-after-plan\\n' > "$(cat "{statepath}")"; exit 0 ;;
  apply) printf 'state-after-apply\\n' > "$(cat "{statepath}")"; exit 0 ;;
  *) exit 2 ;;
esac
""",
    )
    if encrypted is not None:
        encrypted.write_text("state-before\n")
    env = {
        **os.environ,
        "PATH": f"{bin_dir}:{os.environ['PATH']}",
        "TF_STATE_AGE_KEY": str(tmp / "age.key"),
        "TF_STATE_DIR": str(state_dir),
        "TF_STATE_BACKUP_DIR": str(backup_dir),
        "TF_STATE_TMPDIR": str(tmp / "tmp"),
    }
    (tmp / "age.key").write_text("AGE-SECRET-KEY-FIXTURE\n")
    (tmp / "tmp").mkdir()
    return env


def test_same_filesystem_warning_and_plan_keeps_encrypted_state():
    with tempfile.TemporaryDirectory() as raw:
        tmp = pathlib.Path(raw)
        state_dir = tmp / "state"
        backup_dir = tmp / "backup"
        state_dir.mkdir()
        backup_dir.mkdir()
        encrypted = state_dir / "terraform.tfstate.age"
        env = fixture(tmp, state_dir, backup_dir, encrypted)
        result = subprocess.run(["bash", str(SCRIPT), "plan"], env=env, text=True, capture_output=True)
        assert result.returncode == 0, result.stderr
        assert "same filesystem" in result.stderr and "not a second copy" in result.stderr
        assert encrypted.read_text() == "state-before\n"
        assert not (backup_dir / "terraform.tfstate.age").exists()


def test_apply_updates_encrypted_state_and_second_copy():
    with tempfile.TemporaryDirectory() as raw:
        tmp = pathlib.Path(raw)
        state_dir = tmp / "state"
        backup_dir = tmp / "backup"
        state_dir.mkdir()
        backup_dir.mkdir()
        encrypted = state_dir / "terraform.tfstate.age"
        env = fixture(tmp, state_dir, backup_dir, encrypted)
        result = subprocess.run(["bash", str(SCRIPT), "apply"], env=env, text=True, capture_output=True)
        assert result.returncode == 0, result.stderr
        assert encrypted.read_text() == "state-after-apply\n"
        assert (backup_dir / "terraform.tfstate.age").read_text() == "state-after-apply\n"


def main():
    tests = [value for name, value in sorted(globals().items()) if name.startswith("test_")]
    for test in tests:
        test()
        print(f"ok: {test.__name__}")


if __name__ == "__main__":
    main()
