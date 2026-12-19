"""Deterministic Telegram poller for the Factory Housekeeper operator channel (ADR-0013 section 5).

Stdlib only. No LLM, no inbound port, no webhook. Agent-authored text never reaches a Telegram message,
a command, a link target or a callback payload.
"""
from __future__ import annotations

__version__ = "1.0.0"
