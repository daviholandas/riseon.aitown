"""Factory Housekeeper writer client (ADR-0013): snapshot push, intent apply + ack, operator override, lease display."""
from __future__ import annotations

import json
import socket
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

from plugin import control_panel as cp  # noqa: E402
from plugin import gates_and_blockers as gb  # noqa: E402
from plugin import housekeeper_client as hc  # noqa: E402
from plugin import telegram_ui  # noqa: E402
from test_attention import _factory_with_defects  # noqa: E402
from test_control_panel import FakeKanban, _make_ctx  # noqa: E402

TOKEN = "writer-token-for-tests"
GITHUB_TOKEN = "ghp_" + "A1b2C3d4E5" * 4


class FakeApi:
    """In-process stand-in for the Housekeeper API's writer routes; records every request."""

    def __init__(self):
        self.requests: list[dict] = []
        self.intents: list[dict] = []
        self.defects: list[dict] = []
        self.fail_status: int | None = None
        api = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def _serve(self):
                length = int(self.headers.get("Content-Length") or 0)
                body = json.loads(self.rfile.read(length) or b"null") if length else None
                api.requests.append({"method": self.command, "path": self.path, "auth": self.headers.get("Authorization"), "body": body})
                if self.headers.get("Authorization") != f"Bearer {TOKEN}":
                    return self._send(401, {"error": "unauthorized"})
                if api.fail_status:
                    return self._send(api.fail_status, {"error": "boom"})
                if self.command == "GET" and self.path == "/v1/intents":
                    return self._send(200, {"intents": api.intents})
                if self.command == "GET" and self.path == "/v1/defects":
                    return self._send(200, {"paused": False, "defects": api.defects})
                return self._send(200, {"ok": True})

            def _send(self, status, payload):
                raw = json.dumps(payload).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            do_GET = do_PUT = do_POST = _serve

        self._server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self._server.server_address[1]}"
        threading.Thread(target=self._server.serve_forever, daemon=True).start()

    def close(self):
        self._server.shutdown()
        self._server.server_close()

    def calls(self, method: str, prefix: str) -> list[dict]:
        return [r for r in self.requests if r["method"] == method and r["path"].startswith(prefix)]


@pytest.fixture(autouse=True)
def _clean_state(monkeypatch):
    monkeypatch.delenv(hc.ENV_API_URL, raising=False)
    monkeypatch.delenv(hc.ENV_WRITER_TOKEN, raising=False)
    hc.reset_state()
    yield
    hc.reset_state()


@pytest.fixture
def api(monkeypatch):
    server = FakeApi()
    monkeypatch.setenv(hc.ENV_API_URL, server.url)
    monkeypatch.setenv(hc.ENV_WRITER_TOKEN, TOKEN)
    yield server
    server.close()


def _defect_body(fingerprint="needs_capability:docker_down", owner="architect-lead", affected=(("demo", "12"),)):
    lines = "\n".join(f"- `{b}` #{i} Card {i}" for b, i in affected)
    return (
        f"Fingerprint: {fingerprint}\nCategoria: needs_capability\nCausa: docker_down\nResponsável: {owner}\n"
        f"Board de origem: demo\n\n## Evidência (redigida)\nfailed with {GITHUB_TOKEN}\n\n## Cartões afetados\n{lines}\n"
    )


def _defect(kb, title="DF — docker down", **kw):
    return kb.create_card(title=title, body=_defect_body(**kw), assignee="architect-lead", board=gb.FACTORY_BOARD)


def _tick(ctx, kb, **kw):
    return hc.run_tick(ctx, kanban=kb, transition_fn=cp.transition_card, force=True, **kw)


# ------------------------------------------------------------------ off by default

def test_feature_is_a_noop_unless_url_and_token_are_both_set(monkeypatch, tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _defect(kb)

    def boom(*a, **k):
        raise AssertionError("no network call expected while the feature is off")

    monkeypatch.setattr(hc.urllib.request, "build_opener", boom)
    assert not hc.enabled() and hc.from_env() is None
    assert _tick(ctx, kb) is None
    assert hc.lease_index() == {}
    assert hc.notify_operator_override(card["id"], board=gb.FACTORY_BOARD, action="approve_gate", actor="operator") is False

    monkeypatch.setenv(hc.ENV_API_URL, "http://housekeeper-api:8080")  # token still unset
    assert not hc.enabled() and _tick(ctx, kb) is None
    monkeypatch.setenv(hc.ENV_WRITER_TOKEN, TOKEN)
    monkeypatch.setenv(hc.ENV_API_URL, "file:///etc/passwd")  # only http(s) is a valid API URL
    assert hc.from_env() is None

    # The attention payload is unchanged while the feature is off.
    kb2, ctx2, _ = _factory_with_defects(tmp_path / "b")
    monkeypatch.delenv(hc.ENV_WRITER_TOKEN)
    att = cp.get_attention(ctx2)
    assert all("housekeeper" not in e for e in att["needs_you"] + att["factory_defects"] + att["parked_queue"])


# ------------------------------------------------------------------ snapshot

def test_tick_pushes_redacted_snapshot_of_open_defect_cards(api, tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    first = _defect(kb)
    done = _defect(kb, "DF — old one", fingerprint="needs_capability:old")
    done["status"] = "done"
    kb.create_card(title="Not a defect", body="Fingerprint: x", assignee="engineer", board=gb.FACTORY_BOARD)
    kb.add_comment(board=gb.FACTORY_BOARD, task_id=first["id"], body=f"operator note {GITHUB_TOKEN}", author="operator")
    recurrence = _defect(kb)  # same fingerprint again: generation 2
    kb.create_card(title="Product card", assignee="engineer", board="demo")

    assert _tick(ctx, kb)["snapshot"] == 2

    (put,) = api.calls("PUT", "/v1/snapshot")
    assert put["auth"] == f"Bearer {TOKEN}"
    snap = put["body"]
    assert set(snap) == {"taken_at", "defects"} and abs(snap["taken_at"] - time.time()) < 60
    by_id = {d["id"]: d for d in snap["defects"]}
    assert set(by_id) == {first["id"], recurrence["id"]}  # no done card, no non-defect card, no product card
    d = by_id[first["id"]]
    assert set(d) == {"id", "title", "status", "assignee", "fingerprint", "generation", "category", "cause", "owner",
                      "source_board", "affected", "body", "comments"}
    assert d["title"] == "DF — docker down" and d["assignee"] == "architect-lead" and d["status"] == "ready"
    assert d["fingerprint"] == "needs_capability:docker_down" and d["generation"] == 1 and by_id[recurrence["id"]]["generation"] == 2
    assert (d["category"], d["cause"], d["owner"], d["source_board"]) == ("needs_capability", "docker_down", "architect-lead", "demo")
    assert d["affected"] == [{"board": "demo", "id": "12"}]
    assert isinstance(d["generation"], int)
    assert GITHUB_TOKEN not in json.dumps(snap) and "[REDACTED:github_token]" in d["body"]
    assert d["comments"] == [{"at": 0, "text": "operator note [REDACTED:github_token]"}]


def test_unreadable_kanban_never_pushes_an_empty_snapshot(api, tmp_path):
    class Down(FakeKanban):
        def snapshot(self, board=None):
            return {"board": board, "tasks": [], "kanban_unavailable": True}

    kb = Down()
    out = _tick(_make_ctx(tmp_path, kanban=kb), kb)
    assert out["snapshot"] == "kanban_unavailable" and api.calls("PUT", "/v1/snapshot") == []


def test_tick_is_throttled(api, tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    assert hc.run_tick(ctx, kanban=kb, transition_fn=cp.transition_card) is not None
    assert hc.run_tick(ctx, kanban=kb, transition_fn=cp.transition_card) is None
    assert len(api.calls("PUT", "/v1/snapshot")) == 1


# ------------------------------------------------------------------ intents

def test_comment_and_close_intents_are_applied_then_acked(api, tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _defect(kb)
    tid = card["id"]
    api.intents = [
        {"id": "i1", "kind": "comment", "defect_id": tid, "text": f"[housekeeper-checkpoint=run-7] looking {GITHUB_TOKEN}",
         "actor": "housekeeper:run-7", "run_id": "run-7", "created_at": 1},
        {"id": "i2", "kind": "close", "defect_id": tid, "actor": "housekeeper:run-7", "run_id": "run-7", "created_at": 2,
         "evidence": {"pr_url": "https://example.test/pr/1", "merge_sha": "a" * 40, "reverification": "probe ready"}},
    ]

    out = _tick(ctx, kb)
    assert out["intents"] == {"applied": 2, "failed": 0, "unacked": 0}

    comments = kb.list_comments(board=gb.FACTORY_BOARD, task_id=tid)
    note = next(c for c in comments if "[housekeeper-intent=i1]" in c["body"])
    assert note["author"] == "housekeeper:run-7" and GITHUB_TOKEN not in note["body"] and "looking" in note["body"]
    closure = next(c for c in comments if "[housekeeper-intent=i2]" in c["body"])
    assert closure["author"] == "housekeeper:run-7"
    assert "merge_sha: " + "a" * 40 in closure["body"] and "reverification: probe ready" in closure["body"]
    assert card["status"] == "done" and card["last_actor"] == "housekeeper:run-7"

    acks = {r["path"]: r["body"] for r in api.calls("POST", "/v1/intents/")}
    assert acks["/v1/intents/i1/ack"]["result"] == "applied" and acks["/v1/intents/i2/ack"]["result"] == "applied"
    assert api.calls("POST", "/v1/defects/") == []  # the housekeeper's own closure is not an operator override
    assert api.calls("PUT", "/v1/snapshot")[0]["body"]["defects"] == []  # card closed: no longer open


def test_intents_are_idempotent_and_failures_are_acked_as_failed(api, tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _defect(kb)
    other = kb.create_card(title="Plain factory card", assignee="engineer", board=gb.FACTORY_BOARD)
    api.intents = [
        {"id": "c1", "kind": "comment", "defect_id": card["id"], "text": "once", "run_id": "r1"},
        {"id": "bad1", "kind": "comment", "defect_id": "999", "text": "x", "run_id": "r1"},
        {"id": "bad2", "kind": "close", "defect_id": other["id"], "run_id": "r1", "evidence": {}},
        {"id": "bad3", "kind": "teleport", "defect_id": card["id"], "run_id": "r1"},
        {"id": "bad4", "kind": "comment", "defect_id": card["id"], "text": "  ", "run_id": "r1"},
    ]
    _tick(ctx, kb)
    api.requests.clear()
    _tick(ctx, kb)  # redelivery after a lost ack: must not duplicate the comment

    texts = [c["body"] for c in kb.list_comments(board=gb.FACTORY_BOARD, task_id=card["id"])]
    assert len([t for t in texts if "[housekeeper-intent=c1]" in t]) == 1
    acks = {r["path"].split("/")[3]: r["body"] for r in api.calls("POST", "/v1/intents/")}
    assert acks["c1"]["result"] == "applied" and acks["c1"]["detail"] == "already applied"
    assert all(acks[i]["result"] == "failed" and acks[i]["detail"] for i in ("bad1", "bad2", "bad3", "bad4"))
    assert other["status"] == "ready"  # a non-defect card is never closed through an intent


def test_close_intent_on_an_already_closed_card_is_failed(api, tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _defect(kb)
    kb.transition_card(task_id=card["id"], action="approve_gate", board=gb.FACTORY_BOARD, actor="operator")
    api.intents = [{"id": "z", "kind": "close", "defect_id": card["id"], "run_id": "r", "evidence": {"a": "b"}}]
    _tick(ctx, kb)
    (ack,) = api.calls("POST", "/v1/intents/")
    assert ack["body"]["result"] == "failed" and "already done" in ack["body"]["detail"]


# ------------------------------------------------------------------ resilience

def test_api_down_never_raises_and_cards_fall_back_to_the_operator_flow(monkeypatch, tmp_path):
    sock = socket.socket()
    sock.bind(("127.0.0.1", 0))
    port = sock.getsockname()[1]
    sock.close()  # nothing listens here
    monkeypatch.setenv(hc.ENV_API_URL, f"http://127.0.0.1:{port}")
    monkeypatch.setenv(hc.ENV_WRITER_TOKEN, TOKEN)
    kb, ctx, _ = _factory_with_defects(tmp_path)

    out = _tick(ctx, kb)
    assert "intents_error" in out and "snapshot_error" in out
    assert TOKEN not in json.dumps(out)
    assert hc.lease_index() == {}
    att = cp.get_attention(ctx)
    assert all(e["housekeeper"] is None for e in att["factory_defects"])
    defect_id = att["factory_defects"][0]["task_id"]
    res = cp.transition_card(ctx, task_id=defect_id, action="approve_gate", board=gb.FACTORY_BOARD, actor="operator")
    assert res["card"]["status"] == "done"  # the operator path works with the API down


def test_api_errors_are_swallowed(api, tmp_path):
    api.fail_status = 500
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    _defect(kb)
    out = _tick(ctx, kb)
    assert "500" in out["intents_error"] and "500" in out["snapshot_error"]
    assert hc.lease_index() == {}


def test_override_not_delivered_is_retried_on_the_next_tick(monkeypatch, tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _defect(kb)
    server = FakeApi()
    monkeypatch.setenv(hc.ENV_WRITER_TOKEN, TOKEN)
    monkeypatch.setenv(hc.ENV_API_URL, server.url)
    server.fail_status = 503
    assert hc.notify_operator_override(card["id"], board=gb.FACTORY_BOARD, action="archive", actor="operator") is False
    server.fail_status = None
    try:
        _tick(ctx, kb)
        overrides = server.calls("POST", f"/v1/defects/{card['id']}/operator-override")
        assert len(overrides) == 2 and overrides[0]["body"]["idempotency_key"] == overrides[1]["body"]["idempotency_key"]
        server.requests.clear()
        _tick(ctx, kb)
        assert server.calls("POST", "/v1/defects/") == []  # delivered once, no longer pending
    finally:
        server.close()


# ------------------------------------------------------------------ operator override

def test_operator_transition_of_a_defect_card_calls_operator_override(api, tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _defect(kb)
    product = kb.create_card(title="Product", assignee="engineer", board="demo")

    cp.transition_card(ctx, task_id=product["id"], action="approve_gate", board="demo", actor="operator")
    assert api.calls("POST", "/v1/defects/") == []  # product cards are not defects

    cp.transition_card(ctx, task_id=card["id"], action="approve_gate", board=gb.FACTORY_BOARD, actor="operator (telegram)", note="ok")
    (call,) = api.calls("POST", "/v1/defects/")
    assert call["path"] == f"/v1/defects/{card['id']}/operator-override" and call["auth"] == f"Bearer {TOKEN}"
    assert set(call["body"]) == {"reason", "idempotency_key"}
    assert "approve_gate" in call["body"]["reason"] and "operator (telegram)" in call["body"]["reason"]
    assert call["body"]["idempotency_key"]


def test_every_operator_card_path_reports_the_override(api, tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    cards = [_defect(kb, f"DF — d{i}", fingerprint=f"needs_capability:d{i}") for i in range(3)]
    cp.transition_card(ctx, task_id=cards[0]["id"], action="unblock", board=gb.FACTORY_BOARD, actor="operator (telegram)")
    cp.transition_card(ctx, task_id=cards[1]["id"], action="archive", board=gb.FACTORY_BOARD, actor="operator (telegram)")
    cp.batch_transition_cards(ctx, task_ids=[cards[2]["id"]], action="approve_gate", board=gb.FACTORY_BOARD, actor="operator")
    paths = sorted(r["path"] for r in api.calls("POST", "/v1/defects/"))
    assert paths == sorted(f"/v1/defects/{c['id']}/operator-override" for c in cards)


# ------------------------------------------------------------------ lease display

def _lease_defect(defect_id, *, expires_in=600, **extra):
    return {"id": defect_id, "lease": {"run_id": "run-42", "version": 3, "expires_at": int(time.time()) + expires_in},
            "handoff": False, "deferred": None, **extra}


def test_live_lease_marks_attention_items_without_changing_existing_fields(api, tmp_path):
    kb, ctx, _ = _factory_with_defects(tmp_path)
    plain = cp.get_attention(ctx)
    operator_owned = [n for n in plain["needs_you"] if n["factory_defect"]]
    assert operator_owned
    leased, free = operator_owned[0]["task_id"], operator_owned[1]["task_id"]
    api.defects = [_lease_defect(leased)]
    hc.reset_state()

    att = cp.get_attention(ctx)
    by_id = {n["task_id"]: n for n in att["needs_you"]}
    hk = by_id[leased]["housekeeper"]
    assert hk["state"] == "handling" and hk["run_id"] == "run-42" and hk["label"] == "Being handled by the Housekeeper"
    assert by_id[free]["housekeeper"] is None
    assert not any("housekeeper" in n for n in att["needs_you"] if not n["factory_defect"])
    assert {d["task_id"]: d["housekeeper"] is not None for d in att["factory_defects"]}[leased] is True
    # Existing consumers keep working: every legacy field (including the override commands) is still there.
    legacy = {k: v for k, v in by_id[leased].items() if k != "housekeeper"}
    before = next(n for n in plain["needs_you"] if n["task_id"] == leased)
    assert legacy == {k: v for k, v in before.items() if k != "housekeeper"} and before["housekeeper"] is None
    assert by_id[leased]["commands"]["approve"] == f"/factory approve {leased}"


@pytest.mark.parametrize("override", [
    {"handoff": True},
    {"deferred": {"reason": "no headroom", "at": 1}},
    {"expires_in": -5},
    {"lease": None},
])
def test_handed_off_deferred_or_expired_leases_fall_back_to_the_operator_flow(api, tmp_path, override):
    kb, ctx, _ = _factory_with_defects(tmp_path)
    target = next(n["task_id"] for n in cp.get_attention(ctx)["needs_you"] if n["factory_defect"])
    api.defects = [_lease_defect(target, **override)] if "lease" not in override else [{"id": target, **override}]
    hc.reset_state()
    att = cp.get_attention(ctx)
    assert next(n for n in att["needs_you"] if n["task_id"] == target)["housekeeper"] is None


def test_telegram_attention_card_has_no_approval_buttons_while_leased(api, tmp_path, monkeypatch):
    kb, ctx, _ = _factory_with_defects(tmp_path)
    target = next(n["task_id"] for n in cp.get_attention(ctx)["needs_you"] if n["factory_defect"])
    api.defects = [_lease_defect(target)]
    hc.reset_state()

    def card_for(task_id):
        item = next(n for n in cp.get_attention(ctx)["needs_you"] if n["task_id"] == task_id)
        return telegram_ui._attention_card_html_and_buttons(item, board="default", src="att", page=0, total=1)

    lines, buttons = card_for(target)
    text = "\n".join(lines)
    assert "Being handled by the Housekeeper" in text and "run-42" in text and f"/factory approve {target}" in text
    assert buttons == []

    other = next(n["task_id"] for n in cp.get_attention(ctx)["needs_you"] if n["factory_defect"] and n["task_id"] != target)
    other_lines, other_buttons = card_for(other)
    assert "Being handled by the Housekeeper" not in "\n".join(other_lines)
    assert {b["text"] for row in other_buttons for b in row} >= {"✅ Aprovar", "🔓 Destravar"}

    # No proactive action card is sent for a leased defect while it is being handled.
    sent: list[str] = []
    monkeypatch.setattr(telegram_ui.panel_core, "_resolve_telegram_notify_target", lambda root: ("1", None))
    telegram_ui.notify_pending_actions(ctx, sender=lambda chat, html_text, btns: sent.append(html_text) or True)
    assert sent and not any(f"#{target}</b>" in s for s in sent)
    assert any(f"#{other}</b>" in s for s in sent)


def test_operator_override_refreshes_lease_display_immediately(api, tmp_path):
    kb, ctx, _ = _factory_with_defects(tmp_path)
    target = next(n["task_id"] for n in cp.get_attention(ctx)["needs_you"] if n["factory_defect"])
    api.defects = [_lease_defect(target)]
    hc.reset_state()
    assert target in hc.lease_index()
    api.defects = []  # the API revoked the lease after the override
    cp.transition_card(ctx, task_id=target, action="unblock", board=gb.FACTORY_BOARD, actor="operator")
    assert target not in hc.lease_index()
