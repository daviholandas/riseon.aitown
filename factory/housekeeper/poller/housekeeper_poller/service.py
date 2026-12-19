"""Poller service: long-poll Telegram, record accepted operator input via the API, notify on state changes."""
from __future__ import annotations

import logging
import os
import random
import signal
import sys
import threading
import time

from . import templates
from .api import ApiClient, ApiRejected, ApiUnavailable
from .config import Config, ConfigError
from .parsing import Command, parse_callback, parse_command, valid_defect_id
from .state import HEARTBEAT_FILE, State
from .telegram import TelegramClient, TelegramError

log = logging.getLogger("housekeeper_poller")

APPLIED_STATES = frozenset({"applied", "closed"})
REJECTED_STATES = frozenset({"rejected", "failed"})
HEALTH_MAX_AGE_S = 180


class _Interrupted(BaseException):
    """Raised from the SIGTERM handler only while blocked in a long poll (nothing is half-processed then)."""


def _is_int(value: object) -> bool:
    return isinstance(value, int) and not isinstance(value, bool)


class Backoff:
    def __init__(self, low: float, high: float, rng: random.Random | None = None) -> None:
        self._low, self._high, self._n = low, high, 0
        self._rng = rng or random.Random()

    def next_delay(self, floor: float = 0.0) -> float:
        delay = min(self._high, self._low * (2**self._n))
        self._n = min(self._n + 1, 30)
        return max(floor, delay * (0.8 + 0.4 * self._rng.random()))

    def reset(self) -> None:
        self._n = 0


class Poller:
    def __init__(self, cfg: Config, *, state: State | None = None, stop: threading.Event | None = None) -> None:
        self.cfg = cfg
        self.state = state or State(cfg.state_dir)
        self.stop = stop or threading.Event()
        self.api = ApiClient(cfg.api_url, cfg.api_token, cfg.http_timeout_s)
        self.tg = TelegramClient(cfg.telegram_base, cfg.bot_token, cfg.http_timeout_s)
        self._in_long_poll = False

    # ------------------------------------------------------------------ authorization
    def authorized(self, chat_id: object, user_id: object) -> bool:
        return _is_int(chat_id) and _is_int(user_id) and chat_id == self.cfg.chat_id and user_id in self.cfg.user_ids

    # ------------------------------------------------------------------ update handling
    def poll_once(self) -> int:
        """Fetch one batch and process it in order. Returns the number of updates confirmed.

        The offset moves past an update only after the API acknowledged it (or the update was ignored or
        definitively rejected). Any API/transport failure leaves the offset unchanged and propagates.
        """
        self._in_long_poll = True
        try:
            if self.stop.is_set():
                return 0
            updates = self.tg.get_updates(self.state.offset, self.cfg.long_poll_s)
        finally:
            self._in_long_poll = False
        confirmed = 0
        for update in sorted((u for u in updates if _is_int(u.get("update_id"))), key=lambda u: u["update_id"]):
            if self.stop.is_set():
                break
            self.handle_update(update)
            self.state.offset = update["update_id"] + 1
            self.state.save()
            confirmed += 1
        return confirmed

    def handle_update(self, update: dict) -> None:
        uid = update["update_id"]
        cb = update.get("callback_query")
        msg = update.get("message")
        if isinstance(cb, dict):
            cb_msg = cb.get("message") if isinstance(cb.get("message"), dict) else {}
            chat = cb_msg.get("chat") if isinstance(cb_msg.get("chat"), dict) else {}
            sender = cb.get("from") if isinstance(cb.get("from"), dict) else {}
            if not self.authorized(chat.get("id"), sender.get("id")):
                log.info("update %s ignored: not from the operator", uid)
                return
            self._handle_callback(uid, cb, chat["id"], sender["id"])
        elif isinstance(msg, dict):
            chat = msg.get("chat") if isinstance(msg.get("chat"), dict) else {}
            sender = msg.get("from") if isinstance(msg.get("from"), dict) else {}
            if not self.authorized(chat.get("id"), sender.get("id")):
                log.info("update %s ignored: not from the operator", uid)
                return
            text = msg.get("text")
            if not isinstance(text, str):
                log.info("update %s ignored: no text", uid)
                return
            command = parse_command(text)
            if command is None:
                self._reply(chat["id"], templates.UNKNOWN_INPUT)
                return
            self._execute(uid, chat["id"], sender["id"], command)
        else:
            log.info("update %s ignored: unsupported type", uid)

    def _handle_callback(self, uid: int, cb: dict, chat_id: int, user_id: int) -> None:
        cb_id = cb.get("id")
        command = parse_callback(cb.get("data"))
        if command is None:
            log.info("update %s callback rejected: invalid payload", uid)
            self._answer(cb_id, templates.INVALID_ACTION)
            return
        ok = self._execute(uid, chat_id, user_id, command)
        self._answer(cb_id, templates.CALLBACK_RECORDED if ok else templates.CALLBACK_REJECTED)

    def _execute(self, uid: int, chat_id: int, user_id: int, command: Command) -> bool:
        """Run one validated command. True when the API accepted it; False on a definitive API rejection."""
        name = command.name
        try:
            if name == "status":
                self._reply(chat_id, templates.status_text(self.api.list_defects()))
            elif name == "defects":
                self._reply(chat_id, templates.defects_text(self.api.list_defects()))
            elif name in ("pause", "resume"):
                self.api.control(update_id=uid, chat_id=chat_id, user_id=user_id, action=name)
                log.info("update %s: control %s recorded", uid, name)
                self._reply(chat_id, templates.control_done_text(name))
            else:
                assert command.defect_id is not None
                self.api.operator_input(
                    command.defect_id, update_id=uid, chat_id=chat_id, user_id=user_id, action=name
                )
                log.info("update %s: operator input %s recorded", uid, name)
                self._reply(chat_id, templates.action_done_text(name, command.defect_id))
        except ApiRejected as exc:
            log.warning("update %s: API rejected %s (HTTP %s)", uid, name, exc.status)
            self._reply(chat_id, templates.rejected_text(exc.status))
            return False
        return True

    # ------------------------------------------------------------------ Telegram output (best effort)
    def _reply(self, chat_id: int, text: str, markup: dict | None = None) -> None:
        try:
            self.tg.send_message(chat_id, text, markup)
        except TelegramError as exc:
            log.warning("reply failed: %s", exc.reason)

    def _answer(self, cb_id: object, text: str) -> None:
        if not isinstance(cb_id, str) or not cb_id:
            return
        try:
            self.tg.answer_callback(cb_id, text)
        except TelegramError as exc:
            log.warning("callback answer failed: %s", exc.reason)

    # ------------------------------------------------------------------ notifications
    @staticmethod
    def _observe(defect: dict) -> dict:
        closure = defect.get("closure_request")
        closure_key = state_name = None
        if isinstance(closure, dict):
            state_name = closure.get("state") if isinstance(closure.get("state"), str) else "unknown"
            closure_key = f"{closure.get('request_id')}:{state_name}"
        deferred = defect.get("deferred")
        at = deferred.get("at") if isinstance(deferred, dict) else None
        return {
            "handoff": defect.get("handoff") is True,
            "deferred_at": at if _is_int(at) else (0 if isinstance(deferred, dict) else None),
            "closure": closure_key,
            "closure_state": state_name,
        }

    def notify_once(self) -> int:
        """Send fixed-template notifications for state changes; returns how many were sent."""
        payload = self.api.list_defects()
        raw = payload.get("defects")
        defects = [d for d in raw if isinstance(d, dict) and valid_defect_id(d.get("id"))] if isinstance(raw, list) else []
        seeding = not self.state.initialized
        seen = self.state.seen
        sent = 0
        try:
            present = set()
            for d in defects:
                did = d["id"]
                present.add(did)
                cur = self._observe(d)
                entry = dict(seen.get(did) or {"handoff": False, "deferred_at": None, "closure": None, "closure_state": None})
                if not seeding:
                    if cur["handoff"] and not entry.get("handoff"):
                        self._send_notification("handoff", d)
                        sent += 1
                        entry["handoff"] = True
                        seen[did] = entry
                    if cur["deferred_at"] is not None and cur["deferred_at"] != entry.get("deferred_at"):
                        self._send_notification("deferred", d)
                        sent += 1
                        entry["deferred_at"] = cur["deferred_at"]
                        seen[did] = entry
                    if cur["closure_state"] in APPLIED_STATES and cur["closure"] != entry.get("closure"):
                        self._send_notification("applied", d)
                        sent += 1
                        entry["closure"], entry["closure_state"] = cur["closure"], cur["closure_state"]
                        seen[did] = entry
                entry.update({k: cur[k] for k in ("handoff", "deferred_at", "closure", "closure_state")})
                entry["title"] = d.get("title") if isinstance(d.get("title"), str) else None
                entry["category"] = d.get("category") if isinstance(d.get("category"), str) else None
                seen[did] = entry
            for did in [k for k in seen if k not in present]:
                entry = seen[did]
                closing = entry.get("closure") is not None and entry.get("closure_state") not in (
                    APPLIED_STATES | REJECTED_STATES
                )
                if closing and not seeding:
                    self._send_notification("closed", {"id": did, "title": entry.get("title"), "category": entry.get("category")})
                    sent += 1
                del seen[did]
            self.state.initialized = True
        finally:
            self.state.save()
        return sent

    def _send_notification(self, kind: str, defect: dict) -> None:
        text, markup = templates.notification(kind, defect)
        self.tg.send_message(self.cfg.chat_id, text, markup)
        log.info("notification %s sent", kind)

    # ------------------------------------------------------------------ main loop
    def run(self) -> None:
        backoff = Backoff(self.cfg.backoff_min_s, self.cfg.backoff_max_s)
        notify_backoff = Backoff(self.cfg.backoff_min_s, self.cfg.backoff_max_s)
        next_notify = 0.0
        notify_error = False
        log.info("poller started")
        while not self.stop.is_set():
            self.state.heartbeat()
            try:
                self.poll_once()
                backoff.reset()
            except _Interrupted:
                break
            except (ApiUnavailable, TelegramError) as exc:
                reason = getattr(exc, "reason", str(exc))
                floor = getattr(exc, "retry_after", 0.0)
                delay = backoff.next_delay(floor)
                log.warning("update processing failed (%s); retrying in %.1fs", reason, delay)
                self.stop.wait(delay)
                continue
            if time.monotonic() >= next_notify and not self.stop.is_set():
                try:
                    self.notify_once()
                    notify_backoff.reset()
                    next_notify = time.monotonic() + self.cfg.notify_interval_s
                    notify_error = False
                except (ApiUnavailable, TelegramError) as exc:
                    delay = notify_backoff.next_delay(getattr(exc, "retry_after", 0.0))
                    next_notify = time.monotonic() + max(delay, 0.0)
                    if not notify_error:
                        log.warning("notification cycle failed (%s)", getattr(exc, "reason", exc))
                    notify_error = True
        log.info("poller stopped")

    def install_signal_handlers(self) -> None:
        def handler(signum: int, _frame: object) -> None:
            self.stop.set()
            if self._in_long_poll:
                raise _Interrupted

        signal.signal(signal.SIGTERM, handler)
        signal.signal(signal.SIGINT, handler)


def healthcheck(state_dir: str) -> int:
    try:
        age = time.time() - os.stat(os.path.join(state_dir, HEARTBEAT_FILE)).st_mtime
    except OSError:
        return 1
    return 0 if age < HEALTH_MAX_AGE_S else 1


def main(argv: list[str]) -> int:
    logging.basicConfig(level=logging.INFO, stream=sys.stderr, format="%(asctime)s %(levelname)s %(message)s")
    state_dir = os.environ.get("HOUSEKEEPER_POLLER_STATE_DIR", "").strip() or "/var/lib/housekeeper-poller"
    if argv == ["--healthcheck"]:
        return healthcheck(state_dir)
    if argv:
        print("usage: python -m housekeeper_poller [--healthcheck]", file=sys.stderr)
        return 2
    try:
        cfg = Config.from_env()
    except ConfigError as exc:
        print(f"housekeeper-poller: configuration error: {exc}", file=sys.stderr)
        return 2
    poller = Poller(cfg)
    poller.install_signal_handlers()
    poller.run()
    return 0
