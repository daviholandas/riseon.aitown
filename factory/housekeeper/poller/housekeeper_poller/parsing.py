"""Strict operator input parsing. Anything that does not match exactly is not a command."""
from __future__ import annotations

import re
from dataclasses import dataclass

# Kanban ids are short ASCII tokens. 48 chars keeps "handoff:<id>" within Telegram's 64-byte callback_data cap.
DEFECT_ID_RE = re.compile(r"[A-Za-z0-9][A-Za-z0-9_-]{0,47}")

_BARE = {"status", "defects", "pause", "resume"}
_WITH_ID = {"retry", "handoff", "applied"}
_CALLBACK_ACTIONS = {"retry", "handoff"}

_COMMAND_RE = re.compile(r"/(?P<name>[a-z]+)(?:@[A-Za-z0-9_]{1,64})?(?:[ \t]+(?P<arg>\S+))?")
_CALLBACK_RE = re.compile(r"(?P<action>[a-z]+):(?P<id>[A-Za-z0-9][A-Za-z0-9_-]{0,47})")


@dataclass(frozen=True)
class Command:
    name: str
    defect_id: str | None = None


def valid_defect_id(value: object) -> bool:
    return isinstance(value, str) and DEFECT_ID_RE.fullmatch(value) is not None


def parse_command(text: object) -> Command | None:
    """Parse `/status`, `/defects`, `/pause`, `/resume`, `/retry|/handoff|/applied <id>`; else None."""
    if not isinstance(text, str) or len(text) > 256 or not text.isascii():
        return None
    match = _COMMAND_RE.fullmatch(text.strip())
    if not match:
        return None
    name, arg = match.group("name"), match.group("arg")
    if name in _BARE:
        return Command(name) if arg is None else None
    if name in _WITH_ID and arg is not None and valid_defect_id(arg):
        return Command(name, arg)
    return None


def parse_callback(data: object) -> Command | None:
    """Re-validate a button payload on receipt: exactly `retry:<id>` or `handoff:<id>`."""
    if not isinstance(data, str) or len(data) > 64 or not data.isascii():
        return None
    match = _CALLBACK_RE.fullmatch(data)
    if not match or match.group("action") not in _CALLBACK_ACTIONS:
        return None
    return Command(match.group("action"), match.group("id"))
