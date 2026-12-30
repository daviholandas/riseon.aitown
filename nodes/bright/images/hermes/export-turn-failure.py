"""Expose the pinned Hermes turn receipt's structured failure fields in --usage-file."""

from pathlib import Path

path = Path("/opt/hermes-agent/hermes_cli/oneshot.py")
source = path.read_text(encoding="utf-8")
anchor = '    "model", "provider", "session_id", "completed", "partial", "interrupted", "turn_exit_reason",\n'
assert source.count(anchor) == 1, "Audit the Hermes usage ledger after updating the pin"
path.write_text(source.replace(anchor, anchor + '    "failure_reason", "failure_resets_at",\n'), encoding="utf-8")
