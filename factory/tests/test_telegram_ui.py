"""Tests for the mobile-first interactive Telegram Control Panel UI (`plugin/telegram_ui.py`)."""
from __future__ import annotations

import json
import os
import stat
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

import plugin  # noqa: E402
from plugin import control_panel as cp  # noqa: E402
from plugin import telegram_ui, tools  # noqa: E402
from test_control_panel import FakeKanban, _make_ctx  # noqa: E402


class _RichKanban(FakeKanban):
    """Minimal extension of FakeKanban supporting archive, promote(assignee/unlink) and boards."""

    def snapshot(self, board=None):
        snap = super().snapshot(board=board)
        by_id = {c["id"]: c for c in self.cards if c["board"] == snap["board"]}
        enriched = []
        for c in snap["tasks"]:
            p_details = [
                {
                    "id": pid,
                    "title": (by_id.get(pid) or {}).get("title") or pid,
                    "status": (by_id.get(pid) or {}).get("status") or "done",
                    "assignee": (by_id.get(pid) or {}).get("assignee"),
                }
                for pid in (c.get("parents") or [])
            ]
            blocking = [p for p in p_details if p["status"] not in {"done", "archived"}]
            enriched.append({**c, "parent_details": p_details, "blocking_parents": blocking})
        snap["tasks"] = enriched
        return snap

    def transition_card(self, *, task_id, action, note=None, board=None, actor="operator", assignee=None, unlink_parents=False, repo=None):
        target = board or self.current
        card = next((c for c in self.cards if c["id"] == task_id and c["board"] == target), None)
        if card is None:
            raise KeyError(task_id)
        if action == "archive":
            card["status"] = "archived"
            card["last_actor"] = actor
            if note:
                card.setdefault("comments", []).append({"author": actor, "body": note})
            return {"board": target, "action": action, "actor": actor, "promoted_dependents": 0, "card": card}
        if action == "promote":
            unmet = [
                pid for pid in (card.get("parents") or [])
                if next((p["status"] for p in self.cards if p["id"] == pid), "done") not in {"done", "archived"}
            ]
            unlinked = []
            if unmet:
                if not unlink_parents:
                    raise ValueError(f"dependências pendentes: {unmet}")
                card["parents"] = [pid for pid in (card.get("parents") or []) if pid not in unmet]
                unlinked = unmet
            if assignee:
                card["assignee"] = assignee
            card["status"] = "ready"
            card["last_actor"] = actor
            return {"board": target, "action": action, "actor": actor, "promoted_dependents": 0, "unlinked_parents": unlinked, "card": card}
        res = super().transition_card(task_id=task_id, action=action, note=note, board=board, actor=actor)
        if action in {"unblock", "approve_gate", "complete"}:
            card["block_kind"] = None
            card["blocked_reason"] = None
            card["last_failure_error"] = None
        return res


def _flatten_buttons(buttons: list[list[dict[str, str]]]) -> list[dict[str, str]]:
    return [b for row in buttons for b in row]


def _assert_all_callbacks_valid(buttons: list[list[dict[str, str]]]) -> None:
    for btn in _flatten_buttons(buttons):
        if "callback_data" in btn:
            raw = btn["callback_data"].encode("utf-8")
            assert 0 < len(raw) <= 64, f"callback_data exceeds 64 bytes: {btn['callback_data']!r}"


@pytest.fixture(autouse=True)
def _reset_telegram_ui_state():
    telegram_ui._clear_test_state()
    yield
    telegram_ui._clear_test_state()


def _populated_ctx(tmp_path: Path, monkeypatch) -> tuple[_RichKanban, cp.FactoryContext]:
    kb = _RichKanban()
    kb.boards.append({"slug": "product-api", "name": "Product API", "description": ""})
    ctx = _make_ctx(tmp_path, kanban=kb)
    c_gate = kb.create_card(
        title="Merge feature <script>&\"auth\"",
        assignee="engineer",
        board="default",
        repo="acme/api",
        body="PR: https://forge.internal.acme.test/acme/api/pulls/7\nToken ghp_abcdefghijklmnopqrstuvwxyz0123456789",
    )
    c_gate["status"] = "review"
    c_gate["pr_url"] = "https://forge.internal.acme.test/acme/api/pulls/7"
    c_gate["last_run_summary"] = "Build OK · testes 100%"

    c_blk = kb.create_card(title="Gate spec API", assignee="architect-lead", blocked=True)
    c_blk["block_kind"] = "needs_input"
    c_blk["blocked_reason"] = "Escolha entre Postgres ou SQLite?"

    c_triage = kb.create_card(title="Ideia em triagem", assignee="engineer", triage=True)
    c_child = kb.create_card(title="Filho aguardando pai", assignee="engineer", parents=(c_blk["id"],))
    c_child["status"] = "todo"
    _ = c_triage

    long_id_card = kb.create_card(title="Cartão com ID gigante", assignee="engineer", blocked=True)
    long_id_card["id"] = "task_" + "x" * 38
    long_id_card["block_kind"] = "needs_input"
    long_id_card["blocked_reason"] = "Confirmar limite."

    monkeypatch.setattr(cp.metrics, "_collect_host_metrics", lambda _ctx: {
        "load_1m": 0.4, "load_percent": 20, "mem_used_gb": 3.2, "mem_total_gb": 8.0,
        "mem_used_percent": 40, "disk_used_gb": 20.0, "disk_total_gb": 50.0, "disk_used_percent": 40,
    })
    monkeypatch.setattr(cp.metrics, "_collect_victoriametrics", lambda _ctx: {
        "available": True, "targets_up": 12, "targets_total": 12, "vm_rows": 5000, "k3s_running_pods": 28,
    })
    monkeypatch.setattr(cp.fp, "observer_available", lambda: True)
    monkeypatch.setattr(cp.fp, "deploy_status", lambda *_a: [
        {"name": "app-staging", "namespace": "products", "sync": "Synced", "health": "Healthy", "revision": "abcdef123456"},
        {"name": "forgejo", "namespace": "forge", "sync": "Synced", "health": "Healthy", "revision": "987654fedcba"},
    ])
    monkeypatch.setattr(cp.fp, "kubectl_get", lambda *_a: {"items": []})
    monkeypatch.setattr(cp.fp, "runtime_events", lambda *_a: [])
    return kb, ctx


def test_all_renderers_html_escaping_redaction_brt_and_url_guard(tmp_path: Path, monkeypatch):
    _kb, ctx = _populated_ctx(tmp_path, monkeypatch)

    # Home view: valid internal domain shows Tailnet URL button; example/empty omits it.
    html_home, btns_home = telegram_ui.render_home_view(ctx, internal_domain="internal.acme.test")
    _assert_all_callbacks_valid(btns_home)
    assert "🏭 <b>AI Town Factory</b>" in html_home
    assert "██░░░░ 40%" in html_home
    assert "🔔 Atenção (3)" in [b["text"] for b in _flatten_buttons(btns_home)]
    url_btns = [b for b in _flatten_buttons(btns_home) if "url" in b]
    assert url_btns and url_btns[0]["url"] == "https://hermes.internal.acme.test"

    _, btns_ex = telegram_ui.render_home_view(ctx, internal_domain="internal.example.com")
    assert not any("url" in b for b in _flatten_buttons(btns_ex))

    # Attention view: escapes <script>&", redacts secret tokens, caps callbacks <= 64 bytes even for 43-char IDs.
    html_att, btns_att = telegram_ui.render_attention_view(ctx, page=0)
    _assert_all_callbacks_valid(btns_att)
    assert "<script>" not in html_att and "&lt;script&gt;&amp;&quot;auth&quot;" in html_att
    assert "ghp_abcdefghijklmnopqrstuvwxyz0123456789" not in html_att
    assert "<blockquote expandable>" in html_att

    # Paginate to the 43-char task ID page and verify callback_data still <= 64 bytes.
    html_att_last, btns_att_last = telegram_ui.render_attention_view(ctx, page=2)
    _assert_all_callbacks_valid(btns_att_last)
    assert "Cartão com ID gigante" in html_att_last

    # Queue, Flow, Delivery, Metrics, Probes, Boards, Help
    for idx, fn in enumerate([
        lambda: telegram_ui.render_queue_view(ctx, page=1),
        lambda: telegram_ui.render_flow_view(ctx),
        lambda: telegram_ui.render_delivery_view(ctx),
        lambda: telegram_ui.render_metrics_view(ctx),
        lambda: telegram_ui.render_probes_view(ctx),
        lambda: telegram_ui.render_boards_view(ctx),
        lambda: telegram_ui.render_help_view(internal_domain="internal.acme.test"),
    ]):
        text, btns = fn()
        assert text and "<no value>" not in text, f"view #{idx} failed"
        _assert_all_callbacks_valid(btns)
        if idx == 4:  # probes view carries BRT timestamp
            assert "BRT" in text


def test_empty_attention_and_empty_queue_states(tmp_path: Path, monkeypatch):
    kb = _RichKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    html_att, btns_att = telegram_ui.render_attention_view(ctx)
    assert "Tudo em dia!" in html_att
    _assert_all_callbacks_valid(btns_att)

    html_q, btns_q = telegram_ui.render_queue_view(ctx)
    assert "Nenhum cartão aberto" in html_q
    _assert_all_callbacks_valid(btns_q)


def test_interactive_callbacks_confirm_promote_unblock_dispatch_board_and_notes(tmp_path: Path, monkeypatch):
    kb, ctx = _populated_ctx(tmp_path, monkeypatch)
    monkeypatch.setattr(cp.boards, "nudge_dispatcher", lambda _ctx, **_kw: {"board": "default", "dispatch": {"spawned": 1, "promoted": 1}})

    # Navigation tab -> flow -> board switch -> dispatch
    out_flow = telegram_ui.handle_callback_data(ctx, "aitown:v:flow")
    assert "Fluxo DevSecOps" in out_flow.html_text
    out_brd = telegram_ui.handle_callback_data(ctx, "aitown:brd:product-api")
    assert kb.current == "product-api" and "product-api" in out_brd.toast
    telegram_ui.handle_callback_data(ctx, "aitown:brd:default")
    out_disp = telegram_ui.handle_callback_data(ctx, "aitown:act:dispatch")
    assert "1 iniciado(s)" in out_disp.toast

    # 2-step approve confirmation & confirm execution on card #1 (review)
    out_ask = telegram_ui.handle_callback_data(ctx, "aitown:ask:app:1:att:0")
    assert "Confirmar ação?" in out_ask.html_text
    out_do = telegram_ui.handle_callback_data(ctx, "aitown:do:app:1:att:0")
    assert kb._card("default", "1")["status"] == "done" and "aprovado" in out_do.toast

    # Unblock card #2 directly
    out_unb = telegram_ui.handle_callback_data(ctx, "aitown:do:unb:2:att:0")
    assert kb._card("default", "2")["status"] == "ready" and "destravado" in out_unb.toast

    # Promote triage card #3 to reviewer, unlink+promote child #4, archive #3 after 2-step confirm
    out_pmr = telegram_ui.handle_callback_data(ctx, "aitown:do:pmr:3:q:0")
    assert kb._card("default", "3")["assignee"] == "reviewer" and kb._card("default", "3")["status"] == "ready"
    assert "reviewer" in out_pmr.toast

    out_unl = telegram_ui.handle_callback_data(ctx, "aitown:do:unl:4:q:1")
    assert kb._card("default", "4")["status"] == "ready" and not kb._card("default", "4")["parents"]
    assert "desvinculado" in out_unl.toast

    out_ask_arc = telegram_ui.handle_callback_data(ctx, "aitown:ask:arc:3:q:0")
    assert "Arquivar" in out_ask_arc.html_text
    out_arc = telegram_ui.handle_callback_data(ctx, "aitown:do:arc:3:q:0")
    assert kb._card("default", "3")["status"] == "archived" and "arquivado" in out_arc.toast

    # ForceReply adjustment flow on long-ID card
    long_tok = telegram_ui._encode_ref("task_" + "x" * 38)
    out_note = telegram_ui.handle_callback_data(ctx, f"aitown:note:chg:{long_tok}:att:0")
    assert out_note.mode == "prompt_note" and out_note.task_id == "task_" + "x" * 38

    telegram_ui.register_pending_note("123", "456", task_id=out_note.task_id, src="att", page=0, prompt_message_id=777)
    # Normal unrelated message without matching reply_to_message_id is ignored
    assert telegram_ui.has_pending_note("123", "456", reply_to_message_id=None, text="olá") is False
    # Matching reply is consumed cleanly
    assert telegram_ui.has_pending_note("123", "456", reply_to_message_id=777, text="Faltou teste") is True
    status, payload = telegram_ui.consume_pending_note("123", "456", "Faltou teste", reply_to_message_id=777)
    assert status == "apply" and payload["note"] == "Faltou teste" and payload["task_id"] == "task_" + "x" * 38

    # Cancelar clears pending note even without reply_to_message_id
    telegram_ui.register_pending_note("123", "456", task_id="1", prompt_message_id=888)
    st_cancel, _ = telegram_ui.consume_pending_note("123", "456", "cancelar")
    assert st_cancel == "cancelled"
    assert telegram_ui.has_pending_note("123", "456", reply_to_message_id=888, text="oi") is False


def test_telegram_command_routing_all_subcommands(tmp_path: Path, monkeypatch):
    _kb, ctx = _populated_ctx(tmp_path, monkeypatch)

    html_root, _ = telegram_ui.handle_telegram_command(ctx, "factory", "", internal_domain="internal.acme.test")
    assert "AI Town Factory" in html_root

    html_att, _ = telegram_ui.handle_telegram_command(ctx, "factory", "atencao")
    assert "Aprovação de Merge" in html_att

    html_att_direct, _ = telegram_ui.handle_telegram_command(ctx, "factory_atencao", "")
    assert "Aprovação de Merge" in html_att_direct

    html_q, _ = telegram_ui.handle_telegram_command(ctx, "factory_fila", "all")
    assert "todos os boards" in html_q

    html_card, btns_card = telegram_ui.handle_telegram_command(ctx, "factory_card", "engineer | Novo endpoint")
    assert "Novo endpoint" in html_card
    _assert_all_callbacks_valid(btns_card)


def test_authorization_fail_closed(tmp_path: Path, monkeypatch):
    monkeypatch.delenv("TELEGRAM_ALLOWED_USERS", raising=False)
    empty_home = tmp_path / "empty-home"
    empty_home.mkdir()
    assert telegram_ui.is_authorized_telegram_user("99887766", hermes_root=empty_home) is False
    assert telegram_ui.is_authorized_telegram_user("", hermes_root=empty_home) is False

    # Env allowlist works when adapter absent
    (empty_home / ".env").write_text("TELEGRAM_ALLOWED_USERS=99887766,11223344\n", encoding="utf-8")
    assert telegram_ui.is_authorized_telegram_user("99887766", hermes_root=empty_home) is True
    assert telegram_ui.is_authorized_telegram_user("55555555", hermes_root=empty_home) is False

    # Adapter _is_callback_user_authorized takes precedence
    adapter = SimpleNamespace(_is_callback_user_authorized=lambda uid, **_kw: uid == "4242")
    assert telegram_ui.is_authorized_telegram_user("4242", adapter=adapter, hermes_root=empty_home) is True
    assert telegram_ui.is_authorized_telegram_user("99887766", adapter=adapter, hermes_root=empty_home) is False


def test_proactive_action_cards_dedup_prune_cap_and_disable(tmp_path: Path, monkeypatch):
    kb, ctx = _populated_ctx(tmp_path, monkeypatch)
    monkeypatch.setattr(telegram_ui.panel_core, "_resolve_telegram_notify_target", lambda _root: ("99887766", "99887766"))

    sent: list[tuple[str, str, list]] = []

    def fake_send(chat_id: str, html_text: str, buttons: list) -> bool:
        _assert_all_callbacks_valid(buttons)
        sent.append((chat_id, html_text, buttons))
        return True

    # 5 active cards total -> capped at 3 on first tick
    res1 = telegram_ui.notify_pending_actions(ctx, sender=fake_send)
    assert res1["sent"] == 3 and len(sent) == 3
    state_file = ctx.hermes_root / telegram_ui.NOTIFY_STATE_FILENAME
    assert state_file.is_file()
    assert (stat.S_IMODE(os.stat(state_file).st_mode) & 0o777) == 0o600

    # Second tick emits the remaining 2 unseen cards, then third tick is completely deduplicated
    res2 = telegram_ui.notify_pending_actions(ctx, sender=fake_send)
    assert res2["sent"] == 2 and len(sent) == 5
    res3 = telegram_ui.notify_pending_actions(ctx, sender=fake_send)
    assert res3["sent"] == 0 and len(sent) == 5

    # Resolve worker card (long_id_card) then re-block it later -> key pruned cleanly and notifies again
    long_id = "task_" + "x" * 38
    kb.transition_card(task_id=long_id, action="unblock", actor="operator")
    telegram_ui.notify_pending_actions(ctx, sender=fake_send)
    saved = json.loads(state_file.read_text(encoding="utf-8"))
    assert not any(f":{long_id}:" in k for k in saved)
    kb.block_card(task_id=long_id, reason="Nova pergunta?", kind="needs_input")
    res4 = telegram_ui.notify_pending_actions(ctx, sender=fake_send)
    assert res4["sent"] == 1

    # Feature toggle disables notifications cleanly
    monkeypatch.setenv("AITOWN_TELEGRAM_ACTION_CARDS", "0")
    res_off = telegram_ui.notify_pending_actions(ctx, sender=fake_send)
    assert res_off == {"sent": 0, "skipped": "disabled"}

    # Missing runtime without explicit sender is safe no-op
    monkeypatch.delenv("AITOWN_TELEGRAM_ACTION_CARDS", raising=False)
    assert telegram_ui.notify_pending_actions(ctx)["skipped"] == "runtime_unavailable"


def test_plugin_registers_telegram_handler_only_for_lead(monkeypatch):
    class _StubCtx:
        def __init__(self):
            self.tg_factories = []
            self.tools = {}
            self.commands = {}
            self.hooks = {}

        def register_tool(self, *, name, **kw):
            self.tools[name] = kw

        def register_command(self, name, fn, **kw):
            self.commands[name] = (fn, kw)

        def register_telegram_handler(self, factory):
            self.tg_factories.append(factory)

        def register_hook(self, name, fn, **_kw):
            self.hooks[name] = fn

    monkeypatch.setattr(tools, "is_lead_profile", lambda: True)
    lead_ctx = _StubCtx()
    plugin.register(lead_ctx)
    assert lead_ctx.tg_factories == [telegram_ui.install_telegram_handlers]

    monkeypatch.setattr(tools, "is_lead_profile", lambda: False)
    worker_ctx = _StubCtx()
    plugin.register(worker_ctx)
    assert worker_ctx.tg_factories == []


def test_install_telegram_handlers_with_stub_ptb(monkeypatch):
    import types

    class _Btn:
        def __init__(self, *, text, callback_data=None, url=None):
            self.text, self.callback_data, self.url = text, callback_data, url

    class _Markup:
        def __init__(self, keyboard):
            self.inline_keyboard = keyboard

    class _ForceReply:
        def __init__(self, **_kw):
            pass

    class _BadRequest(Exception):
        pass

    class _MessageFilter:
        pass

    class _CallbackQueryHandler:
        def __init__(self, cb, *, pattern=None):
            self.cb, self.pattern = cb, pattern

    class _CommandHandler:
        def __init__(self, command, cb):
            self.command, self.cb = command, cb

    class _MessageHandler:
        def __init__(self, flt, cb):
            self.flt, self.cb = flt, cb

    tg_mod = types.ModuleType("telegram")
    tg_mod.InlineKeyboardButton = _Btn
    tg_mod.InlineKeyboardMarkup = _Markup
    tg_mod.ForceReply = _ForceReply
    err_mod = types.ModuleType("telegram.error")
    err_mod.BadRequest = _BadRequest
    ext_mod = types.ModuleType("telegram.ext")
    ext_mod.CallbackQueryHandler = _CallbackQueryHandler
    ext_mod.CommandHandler = _CommandHandler
    ext_mod.MessageHandler = _MessageHandler
    ext_mod.filters = SimpleNamespace(MessageFilter=_MessageFilter)

    monkeypatch.setitem(sys.modules, "telegram", tg_mod)
    monkeypatch.setitem(sys.modules, "telegram.error", err_mod)
    monkeypatch.setitem(sys.modules, "telegram.ext", ext_mod)
    monkeypatch.setattr(tools, "is_lead_profile", lambda: True)

    class _NativeApp:
        # Mirror PTB TelegramApplication's __slots__ (no __dict__, no __weakref__).
        __slots__ = ("bot", "handlers")

        def __init__(self):
            self.bot = object()
            self.handlers = []

        def add_handler(self, h):
            self.handlers.append(h)

    app = _NativeApp()
    adapter = SimpleNamespace(_is_callback_user_authorized=lambda *_a, **_kw: True)
    telegram_ui.install_telegram_handlers(app, adapter)
    # Idempotent second install does not duplicate handlers
    telegram_ui.install_telegram_handlers(app, adapter)

    cb_handlers = [h for h in app.handlers if isinstance(h, _CallbackQueryHandler)]
    cmd_handlers = [h for h in app.handlers if isinstance(h, _CommandHandler)]
    msg_handlers = [h for h in app.handlers if isinstance(h, _MessageHandler)]
    assert len(cb_handlers) == 1 and cb_handlers[0].pattern == r"^aitown:"
    assert len(cmd_handlers) == len(tools.FACTORY_SLASH_SUBCOMMANDS)
    assert len(msg_handlers) == 1
    assert telegram_ui.get_live_telegram_runtime()[0] is app.bot

    # Test _PendingNoteFilter ignores slashes & unrelated messages, accepts matching ForceReply
    flt = msg_handlers[0].flt
    user = SimpleNamespace(id="42")
    chat = SimpleNamespace(id="100")
    assert flt.filter(SimpleNamespace(text="/factory", from_user=user, chat=chat, reply_to_message=None)) is False
    assert flt.filter(SimpleNamespace(text="normal chat", from_user=user, chat=chat, reply_to_message=None)) is False
    telegram_ui.register_pending_note(100, 42, task_id="1", prompt_message_id=555)
    assert flt.filter(SimpleNamespace(text="fix typo", from_user=user, chat=chat, reply_to_message=SimpleNamespace(message_id=555))) is True


def test_proactive_action_card_dedups_factory_mt_card_across_product_boards(tmp_path: Path, monkeypatch):
    kb = FakeKanban()
    kb.create_board("sampleapp", name="SampleApp", switch=True)
    kb.create_board("otherapp", name="OtherApp", switch=False)
    kb.create_board("factory", name="Factory", switch=False)
    kb.create_card(
        board="factory",
        title="MT — Triagem Monitor -> Plan",
        assignee="architect-lead",
        triage=True,
        body="- renovate_failed_jobs: renovate-1 (BackoffLimitExceeded) [f1]",
    )
    ctx = _make_ctx(tmp_path, kanban=kb)
    monkeypatch.setattr(telegram_ui.panel_core, "_resolve_telegram_notify_target", lambda _root: ("99887766", "99887766"))

    sent: list[tuple[str, str, list]] = []

    def fake_send(chat_id: str, html_text: str, buttons: list) -> bool:
        _assert_all_callbacks_valid(buttons)
        sent.append((chat_id, html_text, buttons))
        return True

    r1 = telegram_ui.notify_pending_actions(ctx, board="sampleapp", sender=fake_send)
    r2 = telegram_ui.notify_pending_actions(ctx, board="otherapp", sender=fake_send)
    assert r1["sent"] == 1 and r2["sent"] == 0
    assert len(sent) == 1
    assert "<code>factory</code>" in sent[0][1]
    assert "sampleapp" not in sent[0][1]


def test_instruction_write_approval_one_tap_telegram_flow(tmp_path: Path, monkeypatch):
    kb = _RichKanban()
    card = kb.create_card(
        title="Onboarding: App",
        assignee="engineer",
        blocked=True,
        body="Repo: acme/app",
    )
    card["block_kind"] = "needs_input"
    card["blocked_reason"] = (
        "Escrita protegida de AGENTS.md bloqueada pelo controle determinístico de escrita; "
        "solicito [allow-instruction-write=AGENTS.md]."
    )
    ctx = _make_ctx(tmp_path, kanban=kb)
    monkeypatch.setattr(telegram_ui.panel_core, "_resolve_telegram_notify_target", lambda _root: ("99887766", "99887766"))

    # Attention view exposes one-tap authorization button instead of approve-and-complete.
    html_att, btns_att = telegram_ui.render_attention_view(ctx)
    _assert_all_callbacks_valid(btns_att)
    flat_att = _flatten_buttons(btns_att)
    assert "Autorização de Instrução" in html_att
    auth_btn = next(b for b in flat_att if "Autorizar AGENTS.md" in b["text"])
    assert auth_btn["callback_data"] == f"aitown:ask:aiw:{card['id']}:att:0:ag"
    assert any("Destravar (sem autorizar)" in b["text"] for b in flat_att)
    assert not any(b["text"] == "✅ Aprovar" for b in flat_att)

    # Proactive Action Card also carries the same button.
    sent: list[tuple[str, str, list]] = []
    res_n = telegram_ui.notify_pending_actions(ctx, sender=lambda c, h, b: (sent.append((c, h, b)) or True))
    assert res_n["sent"] == 1
    _assert_all_callbacks_valid(sent[0][2])
    assert any(b["callback_data"] == f"aitown:ask:aiw:{card['id']}:att:0:ag" for b in _flatten_buttons(sent[0][2]))

    # Step 1: confirmation screen clarifies scope and human-merge boundary.
    out_ask = telegram_ui.handle_callback_data(ctx, f"aitown:ask:aiw:{card['id']}:att:0:ag")
    assert "AGENTS.md" in out_ask.html_text and "Draft PR" in out_ask.html_text and "merge humano" in out_ask.html_text
    assert any(b["callback_data"] == f"aitown:do:aiw:{card['id']}:att:0:ag" for b in _flatten_buttons(out_ask.buttons))

    # Tampered/unknown target codes fail closed without mutating the card.
    out_bad_ask = telegram_ui.handle_callback_data(ctx, f"aitown:ask:aiw:{card['id']}:att:0:zz")
    assert "inválido" in out_bad_ask.toast and card["status"] == "blocked"
    out_bad_do = telegram_ui.handle_callback_data(ctx, f"aitown:do:aiw:{card['id']}:att:0:soul")
    assert "inválido" in out_bad_do.toast and card["status"] == "blocked"

    # Step 2: confirm executes transition_card with allow_instruction_write=['AGENTS.md'].
    out_do = telegram_ui.handle_callback_data(ctx, f"aitown:do:aiw:{card['id']}:att:0:ag")
    assert "autorizado (AGENTS.md)" in out_do.toast
    assert card["status"] == "ready"
    assert any(
        "[allow-instruction-write=AGENTS.md]" in c["body"] and c["author"] == "operator (telegram)"
        for c in card["comments"]
    )
