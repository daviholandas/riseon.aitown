"""Small persisted state: confirmed Telegram offset and notification dedupe. Atomic, 0600, tolerant of damage."""
from __future__ import annotations

import json
import logging
import os
import tempfile
from pathlib import Path

log = logging.getLogger("housekeeper_poller")

STATE_FILE = "state.json"
HEARTBEAT_FILE = "heartbeat"
MAX_SEEN = 1000


class State:
    def __init__(self, directory: str) -> None:
        self._dir = Path(directory)
        self._path = self._dir / STATE_FILE
        self.offset: int | None = None
        self.initialized = False
        self.seen: dict[str, dict] = {}
        self._load()

    def _load(self) -> None:
        try:
            raw = json.loads(self._path.read_text())
        except FileNotFoundError:
            return
        except (OSError, ValueError):
            log.warning("state file unreadable; starting fresh (replays are idempotent)")
            return
        if not isinstance(raw, dict):
            return
        off = raw.get("offset")
        self.offset = off if isinstance(off, int) and not isinstance(off, bool) and off >= 0 else None
        self.initialized = raw.get("initialized") is True
        seen = raw.get("seen")
        if isinstance(seen, dict):
            self.seen = {k: v for k, v in seen.items() if isinstance(k, str) and isinstance(v, dict)}

    def save(self) -> None:
        self._dir.mkdir(parents=True, exist_ok=True)
        while len(self.seen) > MAX_SEEN:
            self.seen.pop(next(iter(self.seen)))
        payload = json.dumps(
            {"version": 1, "offset": self.offset, "initialized": self.initialized, "seen": self.seen},
            separators=(",", ":"),
        )
        fd, tmp = tempfile.mkstemp(dir=self._dir, prefix=".state-")
        try:
            with os.fdopen(fd, "w") as fh:
                fh.write(payload)
                fh.flush()
                os.fsync(fh.fileno())
            os.chmod(tmp, 0o600)
            os.replace(tmp, self._path)
        except BaseException:
            try:
                os.unlink(tmp)
            except OSError:
                pass
            raise

    def heartbeat(self) -> None:
        try:
            self._dir.mkdir(parents=True, exist_ok=True)
            (self._dir / HEARTBEAT_FILE).touch()
        except OSError:
            pass
