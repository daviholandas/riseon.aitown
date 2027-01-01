#!/usr/bin/env python3
"""Tests terraform/tokens.sh with a real age key and SOPS file and synthetic tokens."""

from __future__ import annotations

import os
import pathlib
import shutil
import subprocess
import tempfile

ROOT = pathlib.Path(__file__).resolve().parents[1]
CF, GH, HOST = ("synthetic-cloudflare-0001", "synthetic-github-000001", "synthetic-hostinger-01")


def main() -> None:
    with tempfile.TemporaryDirectory() as raw:
        tmp = pathlib.Path(raw)
        work = tmp / "terraform"
        work.mkdir()
        shutil.copy2(ROOT / "tokens.sh", work / "tokens.sh")
        key, store = tmp / "keys.txt", tmp / "private" / "tokens.enc.json"
        subprocess.run(["age-keygen", "-o", str(key)], check=True, capture_output=True)
        for name in ("state.sh", "reinstall-vps.sh"):
            (work / name).write_text(
                "#!/usr/bin/env bash\n"
                'echo "$1|${CLOUDFLARE_API_TOKEN:-}|${GITHUB_TOKEN:-}|${HOSTINGER_API_TOKEN:-}|${TF_STATE_AGE_KEY:-}"\n'
            )
            (work / name).chmod(0o755)
        env = {k: v for k, v in os.environ.items() if not k.endswith("_TOKEN")}
        env |= {"TF_STATE_AGE_KEY": str(key), "AITOWN_TOKENS_FILE": str(store)}

        def call(*args: str, text: str = "", extra: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
            return subprocess.run(
                [str(work / "tokens.sh"), *args], input=text, text=True, capture_output=True, env=env | (extra or {})
            )

        missing = call("run", str(work / "state.sh"), "plan")
        assert missing.returncode != 0 and "is not saved" in missing.stderr, missing

        saved = call("save", text=f"{CF}\n{GH}\n\n")
        assert saved.returncode == 0, saved.stderr
        assert "HOSTINGER_API_TOKEN: missing" in saved.stdout, saved.stdout
        refused = call("save", text="short\n\n\n")
        assert refused.returncode != 0 and "nothing was saved" in refused.stderr, refused
        # Enter keeps the saved tokens, and a new one replaces only itself.
        again = call("save", text=f"\n\n{HOST}\n")
        assert again.returncode == 0 and "missing" not in again.stdout, again

        clear = store.read_text()
        for output in (saved, again):
            clear += output.stdout + output.stderr
        assert not any(token in clear for token in (CF, GH, HOST)), "a token appeared in clear"
        assert store.stat().st_mode & 0o777 == 0o600
        assert [p.name for p in store.parent.iterdir()] == [store.name], "a temporary file was left behind"

        # Each command receives only its own tokens, even when the shell already exported another one.
        state = call("run", str(work / "state.sh"), "plan", extra={"HOSTINGER_API_TOKEN": "from-the-shell"})
        assert state.stdout.strip() == f"plan|{CF}|{GH}||{key}", state
        reinstall = call("run", str(work / "reinstall-vps.sh"), "--id")
        assert reinstall.stdout.strip() == f"--id|||{HOST}|{key}", reinstall
        other = call("run", "/usr/bin/env")
        assert other.returncode != 0 and CF not in other.stdout, other
    print("tokens tests passed")


if __name__ == "__main__":
    main()
