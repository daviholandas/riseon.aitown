#!/usr/bin/env python3
"""Re-pin tag-tracked Hermes plugins in factory/config/plugins.yaml to the commit their release tag points to.

Renovate tracks tagged plugins with the `git-tags` datasource (no GitHub token needed) and bumps only the
`version=` of their `# renovate:` line: for an annotated tag that datasource reports the tag object, not the
commit. This script resolves each tag with `git ls-remote` (the peeled commit for an annotated tag) and rewrites
the plugin's `ref:` plus its `# pinned: <version>` marker; tests/test_upstream_pins.py fails until both agree.
Branch-tracked plugins (`git-refs`) get commit digests from Renovate directly and are left untouched.

Usage: python3 factory/scripts/pin_plugins.py [--check] [--file PATH]
  --check  resolve and report, exit 1 if any ref differs from its tag (no writes)
"""
from __future__ import annotations

import argparse
import os
import re
import subprocess
import sys
from pathlib import Path

DEFAULT_FILE = Path(__file__).resolve().parents[1] / "config" / "plugins.yaml"
ANNOTATED = re.compile(
    r"^(?P<indent>[ \t]*)#\s*renovate:\s*datasource=git-tags\s+depName=(?P<url>\S+)\s+version=(?P<version>\S+)[ \t]*\n"
    r"(?P<ref_indent>[ \t]*)ref:[ \t]*(?P<ref>[0-9a-f]{40})(?:[ \t]*#[ \t]*pinned:[ \t]*(?P<pinned>\S+))?[ \t]*$",
    re.MULTILINE,
)


def resolve_tag(url: str, version: str) -> str:
    """Commit a release tag points to (peeled for annotated tags)."""
    if not re.fullmatch(r"https://[A-Za-z0-9.-]+/[\w.-]+/[\w.-]+", url) or not re.fullmatch(r"v?\d+\.\d+\.\d+", version):
        raise ValueError(f"refusing to resolve unexpected source {url!r} @ {version!r}")
    out = subprocess.run(
        ["git", "ls-remote", url, f"refs/tags/{version}", f"refs/tags/{version}^{{}}"],
        capture_output=True, text=True, timeout=60, check=True,
        env={**os.environ, "GIT_TERMINAL_PROMPT": "0"},
    ).stdout
    refs = dict(reversed(line.split("\t", 1)) for line in out.splitlines() if "\t" in line)
    sha = refs.get(f"refs/tags/{version}^{{}}") or refs.get(f"refs/tags/{version}")
    if not sha or not re.fullmatch(r"[0-9a-f]{40}", sha):
        raise LookupError(f"tag {version} not found in {url}")
    return sha


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--check", action="store_true")
    ap.add_argument("--file", type=Path, default=DEFAULT_FILE)
    args = ap.parse_args()

    text = args.file.read_text(encoding="utf-8")
    stale: list[str] = []

    def repin(m: re.Match[str]) -> str:
        sha = resolve_tag(m["url"], m["version"])
        if sha != m["ref"] or m["pinned"] != m["version"]:
            stale.append(f"{m['url']} {m['version']}: ref {m['ref'][:12]} -> {sha[:12]}")
        head = m.group(0).split("\n", 1)[0]
        return f"{head}\n{m['ref_indent']}ref: {sha}  # pinned: {m['version']}"

    updated = ANNOTATED.sub(repin, text)
    for line in stale:
        print(("STALE " if args.check else "PINNED ") + line)
    if args.check:
        return 1 if stale else 0
    if updated != text:
        args.file.write_text(updated, encoding="utf-8")
    print(f"{len(stale)} plugin ref(s) re-pinned" if stale else "All tag-tracked plugin refs already match their tags")
    return 0


if __name__ == "__main__":
    sys.exit(main())
