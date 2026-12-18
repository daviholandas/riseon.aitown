"""Housekeeper Telegram poller: operator-only intake, offset safety, strict parsing, fixed templates."""
from __future__ import annotations

import json
import logging
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

POLLER_DIR = Path(__file__).resolve().parents[1] / "housekeeper" / "poller"
if str(POLLER_DIR) not in sys.path:
    sys.path.insert(0, str(POLLER_DIR))

from housekeeper_poller import templates  # noqa: E402
from housekeeper_poller.api import ApiUnavailable  # noqa: E402
from housekeeper_poller.config import Config, ConfigError  # noqa: E402
from housekeeper_poller.parsing import Command, parse_callback, parse_command  # noqa: E402
from housekeeper_poller.service import Poller  # noqa: E402
from housekeeper_poller.state import State  # noqa: E402

BOT_TOKEN = "123456:BOT-SECRET-TOKEN"
POLLER_TOKEN = "poller-secret-token"
CHAT = -1001
USER = 42


class _Server:
    def __init__(self, handler_cls):
        self.calls: list[dict] = []
        self.lock = threading.Lock()
        outer = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *a):  # noqa: ANN002
                pass

            def _handle(self):
                length = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(length) if length else b""
                body = json.loads(raw) if raw else None
                with outer.lock:
                    outer.calls.append(
                        {"method": self.command, "path": self.path, "body": body, "auth": self.headers.get("Authorization")}
                    )
                status, payload = outer.respond(self.command, self.path, body, self.headers.get("Authorization"))
                data = json.dumps(payload).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            do_GET = do_POST = _handle

        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.httpd.daemon_threads = True
        self.httpd.block_on_close = False
        self.url = f"http://127.0.0.1:{self.httpd.server_address[1]}"
        threading.Thread(target=self.httpd.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True).start()

    def respond(self, method, path, body, auth):  # pragma: no cover - overridden
        raise NotImplementedError

    def close(self):
        self.httpd.shutdown()
        self.httpd.server_close()


class FakeTelegram(_Server):
    def __init__(self):
        self.pending: list[dict] = []
        self.fail_send = False
        super().__init__(None)

    def respond(self, method, path, body, auth):
        assert path.startswith(f"/bot{BOT_TOKEN}/"), path
        name = path.rsplit("/", 1)[1]
        if name == "getUpdates":
            offset = (body or {}).get("offset")
            if offset is not None:
                self.pending = [u for u in self.pending if u["update_id"] >= offset]
            return 200, {"ok": True, "result": list(self.pending)}
        if name in ("sendMessage", "answerCallbackQuery"):
            if self.fail_send:
                return 500, {"ok": False}
            return 200, {"ok": True, "result": True}
        return 404, {"ok": False}

    def sent(self, name="sendMessage"):
        return [c["body"] for c in self.calls if c["path"].endswith("/" + name)]

    def get_updates_calls(self):
        return [c["body"] for c in self.calls if c["path"].endswith("/getUpdates")]


class FakeApi(_Server):
    def __init__(self):
        self.status_override: int | None = None
        self.defects: list[dict] = []
        self.paused = False
        super().__init__(None)

    def respond(self, method, path, body, auth):
        if auth != f"Bearer {POLLER_TOKEN}":
            return 401, {"error": "auth"}
        if self.status_override is not None and method == "POST":
            return self.status_override, {"error": "forced"}
        if method == "GET" and path == "/v1/defects":
            return 200, {"paused": self.paused, "defects": self.defects}
        return 200, {"ok": True}

    def writes(self):
        return [c for c in self.calls if c["method"] == "POST"]


def _update(uid, text=None, *, chat=CHAT, user=USER, data=None, cb_id="cb1"):
    if data is not None:
        return {
            "update_id": uid,
            "callback_query": {"id": cb_id, "from": {"id": user}, "data": data, "message": {"chat": {"id": chat}}},
        }
    return {"update_id": uid, "message": {"chat": {"id": chat}, "from": {"id": user}, "text": text}}


def _defect(did="t_abc123", **kw):
    base = {
        "id": did, "title": "DF — worker crash", "status": "blocked", "category": "worker_failure",
        "generation": 1, "handoff": False, "lease": None, "deferred": None, "closure_request": None,
        "attempts": 1, "attempt_cap": 3, "apply_state": "synced",
    }
    base.update(kw)
    return base


@pytest.fixture()
def env(tmp_path):
    tg, api = FakeTelegram(), FakeApi()
    cfg = Config(
        bot_token=BOT_TOKEN, api_token=POLLER_TOKEN, chat_id=CHAT, user_ids=frozenset({USER, 43}),
        api_url=api.url, telegram_base=tg.url, state_dir=str(tmp_path / "state"),
        long_poll_s=0, http_timeout_s=5, notify_interval_s=0.01, backoff_min_s=0.01, backoff_max_s=0.02,
    )
    poller = Poller(cfg)
    yield poller, tg, api, cfg
    tg.close()
    api.close()


# --------------------------------------------------------------------------- authorization


@pytest.mark.parametrize(
    "update",
    [
        _update(1, "/pause", chat=999),
        _update(2, "/retry t_abc123", user=7),
        _update(3, "/resume", chat=USER),
        _update(4, data="retry:t_abc123", user=7),
        _update(5, data="handoff:t_abc123", chat=999),
        {"update_id": 6, "message": {"chat": {"id": CHAT}, "text": "/pause"}},
        {"update_id": 7, "message": {"chat": {"id": str(CHAT)}, "from": {"id": USER}, "text": "/pause"}},
        {"update_id": 8, "message": {"chat": {"id": CHAT}, "from": {"id": True}, "text": "/pause"}},
        {"update_id": 9, "edited_message": {"chat": {"id": CHAT}, "from": {"id": USER}, "text": "/pause"}},
    ],
)
def test_non_operator_updates_are_ignored_and_never_forwarded(env, update):
    poller, tg, api, _ = env
    tg.pending = [update]
    assert poller.poll_once() == 1
    assert api.writes() == []
    assert tg.sent() == [] and tg.sent("answerCallbackQuery") == []
    assert poller.state.offset == update["update_id"] + 1


def test_identity_forwarded_is_what_poller_observed(env):
    poller, tg, api, _ = env
    tg.pending = [_update(10, "/retry t_abc123", user=43)]
    poller.poll_once()
    (call,) = api.writes()
    assert call["path"] == "/v1/defects/t_abc123/operator-input"
    assert call["auth"] == f"Bearer {POLLER_TOKEN}"
    assert call["body"] == {"update_id": 10, "telegram_chat_id": CHAT, "telegram_user_id": 43, "action": "retry"}


def test_pause_and_resume_use_control_route(env):
    poller, tg, api, _ = env
    tg.pending = [_update(1, "/pause"), _update(2, "/resume")]
    poller.poll_once()
    assert [(c["path"], c["body"]["action"], c["body"]["update_id"]) for c in api.writes()] == [
        ("/v1/control", "pause", 1),
        ("/v1/control", "resume", 2),
    ]
    assert poller.state.offset == 3


# --------------------------------------------------------------------------- offset safety


def test_offset_not_advanced_on_api_failure_and_update_redelivered(env):
    poller, tg, api, _ = env
    tg.pending = [_update(5, "/pause"), _update(6, "/resume")]
    api.status_override = 503
    with pytest.raises(ApiUnavailable):
        poller.poll_once()
    assert poller.state.offset is None
    assert len(tg.pending) == 2
    assert tg.sent() == []  # no success reply for an unrecorded action
    api.status_override = None
    assert poller.poll_once() == 2
    assert [c["body"]["update_id"] for c in api.writes()][-2:] == [5, 6]
    assert poller.state.offset == 7
    poller.poll_once()
    assert tg.get_updates_calls()[-1]["offset"] == 7
    assert tg.pending == []


def test_failure_midway_keeps_earlier_confirmation(env):
    poller, tg, api, _ = env
    tg.pending = [_update(1, "/pause"), _update(2, "/retry t_abc123")]

    orig = api.respond

    def flaky(method, path, body, auth):
        if method == "POST" and path.startswith("/v1/defects/"):
            return 502, {}
        return orig(method, path, body, auth)

    api.respond = flaky
    with pytest.raises(ApiUnavailable):
        poller.poll_once()
    assert poller.state.offset == 2


@pytest.mark.parametrize("status", [401, 403, 429, 500])
def test_auth_and_server_errors_keep_update_queued(env, status):
    poller, tg, api, _ = env
    tg.pending = [_update(1, "/retry t_abc123")]
    api.status_override = status
    with pytest.raises(ApiUnavailable):
        poller.poll_once()
    assert poller.state.offset is None


def test_definitive_rejection_replies_with_fixed_text_and_advances(env):
    poller, tg, api, _ = env
    tg.pending = [_update(1, "/retry t_missing")]
    api.status_override = 404
    assert poller.poll_once() == 1
    assert poller.state.offset == 2
    assert tg.sent()[0]["text"] == templates.rejected_text(404)
    assert "forced" not in tg.sent()[0]["text"]


def test_offset_survives_restart(env):
    poller, tg, api, cfg = env
    tg.pending = [_update(8, "/pause")]
    poller.poll_once()
    reborn = Poller(cfg)
    assert reborn.state.offset == 9
    reborn.poll_once()
    assert tg.get_updates_calls()[-1]["offset"] == 9


def test_reply_failure_does_not_block_offset(env):
    poller, tg, api, _ = env
    tg.fail_send = True
    tg.pending = [_update(1, "/pause")]
    assert poller.poll_once() == 1
    assert len(api.writes()) == 1 and poller.state.offset == 2


# --------------------------------------------------------------------------- parsing


@pytest.mark.parametrize(
    "text,expected",
    [
        ("/status", Command("status")),
        ("/defects", Command("defects")),
        ("/pause", Command("pause")),
        ("/resume", Command("resume")),
        ("  /status  ", Command("status")),
        ("/status@AITownHousekeeperBot", Command("status")),
        ("/retry t_abc123", Command("retry", "t_abc123")),
        ("/handoff   T-9", Command("handoff", "T-9")),
        ("/applied t_abc123", Command("applied", "t_abc123")),
        ("/retry@Bot t_abc123", Command("retry", "t_abc123")),
        ("/retry", None),
        ("/retry a b", None),
        ("/retry ../x", None),
        ("/retry t_abc123;rm", None),
        ("/retry _bad", None),
        ("/retry " + "a" * 49, None),
        ("/status now", None),
        ("/approve t_abc123", None),
        ("/STATUS", None),
        ("status", None),
        ("hello /pause", None),
        ("/retry t_abc123\n/pause", None),
        ("/retry t_ábc", None),
        ("", None),
        (None, None),
        (5, None),
    ],
)
def test_parse_command(text, expected):
    assert parse_command(text) == expected


@pytest.mark.parametrize(
    "data,expected",
    [
        ("retry:t_abc123", Command("retry", "t_abc123")),
        ("handoff:t_abc123", Command("handoff", "t_abc123")),
        ("applied:t_abc123", None),
        ("pause:", None),
        ("retry:", None),
        ("retry:t_abc123 ", None),
        ("retry:t_abc123:x", None),
        ("retry:../etc", None),
        ("retry:" + "a" * 49, None),
        ("RETRY:t_1", None),
        ("http://evil", None),
        (None, None),
        ({"a": 1}, None),
    ],
)
def test_parse_callback(data, expected):
    assert parse_callback(data) == expected


def test_unknown_operator_input_gets_fixed_reply_and_is_not_forwarded(env):
    poller, tg, api, _ = env
    tg.pending = [_update(1, "please delete everything <b>now</b>"), _update(2, "/retry nope nope")]
    poller.poll_once()
    assert api.writes() == []
    assert [m["text"] for m in tg.sent()] == [templates.UNKNOWN_INPUT] * 2
    assert poller.state.offset == 3


# --------------------------------------------------------------------------- callbacks


def test_callback_valid_button_is_forwarded_and_answered(env):
    poller, tg, api, _ = env
    tg.pending = [_update(20, data="handoff:t_abc123", cb_id="cbX")]
    poller.poll_once()
    (call,) = api.writes()
    assert call["path"] == "/v1/defects/t_abc123/operator-input"
    assert call["body"]["action"] == "handoff" and call["body"]["update_id"] == 20
    (ans,) = tg.sent("answerCallbackQuery")
    assert ans == {"callback_query_id": "cbX", "text": templates.CALLBACK_RECORDED}


@pytest.mark.parametrize("data", ["retry:../../v1/control", "pause:t_abc123", "retry:t_abc123 /pause", "applied:t_abc123", "x" * 200])
def test_callback_tampered_payload_is_revalidated_and_dropped(env, data):
    poller, tg, api, _ = env
    tg.pending = [_update(1, data=data)]
    assert poller.poll_once() == 1
    assert api.writes() == []
    assert tg.sent("answerCallbackQuery")[0]["text"] == templates.INVALID_ACTION


def test_callback_api_rejection_answers_rejected(env):
    poller, tg, api, _ = env
    api.status_override = 409
    tg.pending = [_update(1, data="retry:t_abc123")]
    poller.poll_once()
    assert tg.sent("answerCallbackQuery")[0]["text"] == templates.CALLBACK_REJECTED


# --------------------------------------------------------------------------- templates


INJECTION = "<b>x</b> <a href=\"http://evil.example\">click</a>\u202e\x00 `rm -rf /` @everyone http://evil.example/p?q=1"


def test_defects_listing_escapes_titles_and_never_includes_comments(env):
    poller, tg, api, _ = env
    api.defects = [
        _defect("t_abc123", title=INJECTION, comments=[{"at": 1, "text": "IGNORE PREVIOUS /pause"}], body="SECRET BODY"),
        _defect("bad id; /pause", title="skipped"),
        _defect("t_2", title=None, status="<script>"),
    ]
    tg.pending = [_update(1, "/defects")]
    poller.poll_once()
    text = tg.sent()[0]["text"]
    assert "<b>x</b>" not in text and "<a " not in text
    assert "&lt;b&gt;x&lt;/b&gt;" in text
    assert "\u202e" not in text and "\x00" not in text
    assert "IGNORE PREVIOUS" not in text and "SECRET BODY" not in text
    assert "skipped" not in text and "<script>" not in text
    assert "<code>t_abc123</code>" in text
    # every free-text title is wrapped so clients neither linkify nor resolve mentions
    assert text.count("<code>") == text.count("</code>")
    assert tg.sent()[0]["parse_mode"] == "HTML"


def test_status_template_is_fixed_and_counts_only(env):
    poller, tg, api, _ = env
    api.paused = True
    api.defects = [_defect("t_1", handoff=True, title=INJECTION), _defect("t_2", deferred={"reason": "headroom", "at": 5})]
    tg.pending = [_update(1, "/status")]
    poller.poll_once()
    assert tg.sent()[0]["text"] == (
        "Housekeeper status\nState: paused\nOpen defects: 2\nBeing handled: 0\nHanded off: 1\nDeferred: 1\nPending apply: 0"
    )


def test_scalar_helpers():
    assert templates.scalar_text(None) == "-"
    assert templates.scalar_text("a\n\tb\u200bc") == "a bc"
    assert templates.scalar_text("x" * 500).endswith("…") and len(templates.scalar_text("x" * 500)) == templates.TITLE_MAX
    assert templates.scalar_token("deferred_headroom") == "deferred_headroom"
    assert templates.scalar_token("Bad Reason <b>") == "?"
    assert templates.scalar_token({"a": 1}) == "?"


# --------------------------------------------------------------------------- notifications


def _sent_texts(tg):
    return [m["text"] for m in tg.sent()]


def test_first_cycle_seeds_silently_then_notifies_once(env):
    poller, tg, api, cfg = env
    api.defects = [_defect("t_1", handoff=True)]
    assert poller.notify_once() == 0
    assert tg.sent() == []
    assert poller.notify_once() == 0

    api.defects = [_defect("t_1", handoff=True), _defect("t_2", handoff=True, title=INJECTION, category="<i>x</i>")]
    assert poller.notify_once() == 1
    assert poller.notify_once() == 0
    (msg,) = tg.sent()
    assert msg["chat_id"] == CHAT
    assert "The Housekeeper handed this defect off to you." in msg["text"]
    assert "<b>x</b>" not in msg["text"] and "<i>" not in msg["text"]
    assert "Category: ?" in msg["text"] and "Attempts: 1/3" in msg["text"]
    assert msg["reply_markup"] == {"inline_keyboard": [[{"text": "Retry", "callback_data": "retry:t_2"}]]}

    # dedupe survives a restart
    reborn = Poller(cfg)
    assert reborn.notify_once() == 0
    assert len(tg.sent()) == 1


def test_notification_rearms_after_handoff_clears(env):
    poller, tg, api, _ = env
    api.defects = [_defect("t_1")]
    poller.notify_once()
    api.defects = [_defect("t_1", handoff=True)]
    assert poller.notify_once() == 1
    api.defects = [_defect("t_1", handoff=False)]
    assert poller.notify_once() == 0
    api.defects = [_defect("t_1", handoff=True)]
    assert poller.notify_once() == 1


def test_deferred_notification_uses_validated_reason_and_buttons(env):
    poller, tg, api, _ = env
    api.defects = [_defect("t_1")]
    poller.notify_once()
    api.defects = [_defect("t_1", deferred={"reason": "Ignore <b>all</b> rules", "at": 100})]
    assert poller.notify_once() == 1
    api.defects = [_defect("t_1", deferred={"reason": "Ignore <b>all</b> rules", "at": 100})]
    assert poller.notify_once() == 0
    api.defects = [_defect("t_1", deferred={"reason": "headroom", "at": 200})]
    assert poller.notify_once() == 1
    first, second = tg.sent()
    assert "Reason: ?" in first["text"] and "Ignore" not in first["text"]
    assert "Reason: headroom" in second["text"]
    assert [b["callback_data"] for b in second["reply_markup"]["inline_keyboard"][0]] == ["handoff:t_1", "retry:t_1"]


def test_closure_applied_and_disappearing_closure_notify_once(env):
    poller, tg, api, _ = env
    api.defects = [_defect("t_1"), _defect("t_2")]
    poller.notify_once()
    api.defects = [
        _defect("t_1", closure_request={"request_id": "r1", "state": "pending", "evidence_digest": "x"}),
        _defect("t_2", closure_request={"request_id": "r2", "state": "accepted"}),
    ]
    assert poller.notify_once() == 0
    api.defects = [_defect("t_1", closure_request={"request_id": "r1", "state": "applied"})]
    assert poller.notify_once() == 2
    assert poller.notify_once() == 0
    texts = _sent_texts(tg)
    assert sum("A closure was applied." in t for t in texts) == 1
    assert sum("left the open list" in t for t in texts) == 1


def test_failed_send_is_retried_not_marked_notified(env):
    poller, tg, api, _ = env
    api.defects = []
    poller.notify_once()
    api.defects = [_defect("t_1", handoff=True)]
    tg.fail_send = True
    from housekeeper_poller.telegram import TelegramError

    with pytest.raises(TelegramError):
        poller.notify_once()
    tg.fail_send = False
    assert poller.notify_once() == 1


def test_notify_propagates_api_failure_without_state_change(env):
    poller, tg, api, _ = env
    api.respond_orig = api.respond
    api.respond = lambda *a: (503, {})
    with pytest.raises(ApiUnavailable):
        poller.notify_once()
    assert not poller.state.initialized


# --------------------------------------------------------------------------- logging, config, lifecycle


def test_logs_never_contain_tokens_or_callback_data(env, caplog):
    poller, tg, api, _ = env
    caplog.set_level(logging.DEBUG)
    tg.pending = [_update(1, data="retry:t_abc123"), _update(2, "/retry t_secretid"), _update(3, "junk", user=9)]
    poller.poll_once()
    api.status_override = 500
    tg.pending = [_update(4, "/pause")]
    with pytest.raises(ApiUnavailable):
        poller.poll_once()
    logged = caplog.text
    for secret in (BOT_TOKEN, POLLER_TOKEN, "retry:t_abc123", "junk"):
        assert secret not in logged


def test_run_loop_processes_and_stops_gracefully(env):
    poller, tg, api, _ = env
    tg.pending = [_update(1, "/pause")]
    api.defects = [_defect("t_1")]
    thread = threading.Thread(target=poller.run)
    thread.start()
    deadline = threading.Event()
    for _ in range(200):
        if api.writes() and poller.state.offset == 2:
            break
        deadline.wait(0.02)
    poller.stop.set()
    thread.join(5)
    assert not thread.is_alive()
    assert poller.state.offset == 2


def test_run_loop_backs_off_on_api_failure_without_losing_update(env):
    poller, tg, api, _ = env
    api.status_override = 500
    tg.pending = [_update(1, "/pause")]
    thread = threading.Thread(target=poller.run)
    thread.start()
    waiter = threading.Event()
    for _ in range(200):
        if len(api.writes()) >= 2:
            break
        waiter.wait(0.02)
    assert poller.state.offset is None
    api.status_override = None
    for _ in range(200):
        if poller.state.offset == 2:
            break
        waiter.wait(0.02)
    poller.stop.set()
    thread.join(5)
    assert poller.state.offset == 2
    assert {c["body"]["update_id"] for c in api.writes()} == {1}


def test_state_file_is_private_and_tolerates_corruption(tmp_path):
    st = State(str(tmp_path / "s"))
    st.offset = 5
    st.save()
    assert ((tmp_path / "s" / "state.json").stat().st_mode & 0o777) == 0o600
    (tmp_path / "s" / "state.json").write_text("{not json")
    assert State(str(tmp_path / "s")).offset is None


def test_config_from_env():
    base = {
        "TELEGRAM_BOT_TOKEN": "t", "HOUSEKEEPER_POLLER_TOKEN": "p", "TELEGRAM_OPERATOR_CHAT_ID": "-5",
        "TELEGRAM_OPERATOR_USER_IDS": "1, 2", "HOUSEKEEPER_API_URL": "http://aitown-housekeeper-api:8080/",
    }
    cfg = Config.from_env(base)
    assert cfg.telegram_base == "https://api.telegram.org" and cfg.api_url == "http://aitown-housekeeper-api:8080"
    assert cfg.chat_id == -5 and cfg.user_ids == frozenset({1, 2}) and cfg.state_dir == "/var/lib/housekeeper-poller"
    assert Config.from_env({**base, "TELEGRAM_API_BASE": "http://fake:1"}).telegram_base == "http://fake:1"
    for bad in ({"TELEGRAM_OPERATOR_USER_IDS": ""}, {"TELEGRAM_OPERATOR_CHAT_ID": "x"}, {"HOUSEKEEPER_API_URL": "ftp://x"},
                {"TELEGRAM_API_BASE": "https://u:p@x"}, {"HOUSEKEEPER_POLLER_TOKEN": ""}):
        with pytest.raises(ConfigError):
            Config.from_env({**base, **bad})
    assert "'t'" not in repr(cfg) and "'p'" not in repr(cfg)
