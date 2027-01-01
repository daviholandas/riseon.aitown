"""Unit tests for the deterministic AI Town Telegram command plugin."""

import asyncio
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import telegram as plugin  # noqa: E402


class FakeStop(Exception):
    pass


class FakeHandler:
    def __init__(self, *args, **kwargs):
        self.args = args
        self.kwargs = kwargs
        self.callback = args[1] if len(args) > 1 else args[0]


class FakeButton:
    def __init__(self, text, callback_data=None):
        self.text = text
        self.callback_data = callback_data


class FakeMarkup:
    def __init__(self, rows):
        self.inline_keyboard = rows


class FakeApp:
    def __init__(self):
        self.handlers = []

    def add_handler(self, handler, group=0):
        self.handlers.append((group, handler))


def fake_telegram_modules():
    tg = SimpleNamespace(InlineKeyboardButton=FakeButton, InlineKeyboardMarkup=FakeMarkup)
    ext = SimpleNamespace(
        ApplicationHandlerStop=FakeStop,
        CallbackQueryHandler=FakeHandler,
        CommandHandler=FakeHandler,
    )
    return {"telegram": tg, "telegram.ext": ext}


class TelegramPluginTests(unittest.TestCase):
    def test_menu_keeps_hermes_commands_in_owner_scope(self):
        calls = []

        async def original():
            calls.append("hermes")

        async def set_commands(commands, scope):
            calls.append((commands, scope))

        class Command:
            def __init__(self, name, description):
                self.name = name
                self.description = description

        class Scope:
            def __init__(self, chat_id):
                self.chat_id = chat_id

        adapter = SimpleNamespace(_register_command_menu=original, _bot=SimpleNamespace(set_my_commands=set_commands))
        modules = {
            "telegram": SimpleNamespace(BotCommand=Command, BotCommandScopeChat=Scope),
            "hermes_cli": SimpleNamespace(),
            "hermes_cli.commands_platforms": SimpleNamespace(
                telegram_menu_commands=lambda max_commands: ([('help', 'Help'), ('nova', 'old')], 0),
                telegram_menu_max_commands=lambda: 60),
        }
        with mock.patch.dict(sys.modules, modules):
            plugin.install_menu(adapter, "123")
            asyncio.run(adapter._register_command_menu())
        self.assertEqual(calls[0], "hermes")
        commands, scope = calls[1]
        self.assertEqual(scope.chat_id, 123)
        self.assertEqual([c.name for c in commands], list(plugin.COMMANDS) + ["help"])

    def test_register_gated_by_env(self):
        calls = []
        ctx = SimpleNamespace(register_telegram_handler=calls.append)
        with mock.patch.dict(os.environ, {}, clear=True):
            plugin.register(ctx)
        self.assertEqual(calls, [])
        with mock.patch.dict(os.environ, {"AITOWN_TELEGRAM_COMMANDS": "1"}, clear=True):
            plugin.register(ctx)
        self.assertEqual(calls, [plugin.wire])

    def _wire(self, owner="424242"):
        app = FakeApp()
        with mock.patch.dict(os.environ, {"AITOWN_TELEGRAM_OWNER": owner}, clear=True), \
             mock.patch.dict(sys.modules, fake_telegram_modules()):
            plugin.wire(app, None)
        self.assertEqual([g for g, _ in app.handlers], [-10, -10])
        self.assertTrue(all(h.kwargs.get("block") is True for _, h in app.handlers))
        return app.handlers[0][1].callback, app.handlers[1][1].callback

    def test_non_owner_group_bot_forwarded_and_edited_are_stopped_silently(self):
        cmd_cb, _ = self._wire()
        cases = [
            SimpleNamespace(effective_chat=SimpleNamespace(type="group"), effective_user=SimpleNamespace(id=424242, is_bot=False), message=SimpleNamespace(text="/quadro", forward_origin=None), callback_query=None, update_id=1),
            SimpleNamespace(effective_chat=SimpleNamespace(type="private"), effective_user=SimpleNamespace(id=999, is_bot=False), message=SimpleNamespace(text="/quadro", forward_origin=None), callback_query=None, update_id=2),
            SimpleNamespace(effective_chat=SimpleNamespace(type="private"), effective_user=SimpleNamespace(id=424242, is_bot=True), message=SimpleNamespace(text="/quadro", forward_origin=None), callback_query=None, update_id=3),
            SimpleNamespace(effective_chat=SimpleNamespace(type="private"), effective_user=SimpleNamespace(id=424242, is_bot=False), message=SimpleNamespace(text="/quadro", forward_origin=object()), callback_query=None, update_id=4),
            SimpleNamespace(effective_chat=SimpleNamespace(type="private"), effective_user=SimpleNamespace(id=424242, is_bot=False), message=None, callback_query=None, update_id=5),
            SimpleNamespace(effective_chat=SimpleNamespace(type="private"), effective_user=SimpleNamespace(id=424242, is_bot=False), message=SimpleNamespace(text=None, forward_origin=None), callback_query=None, update_id=6),
        ]
        with mock.patch.object(plugin, "request") as req_mock:
            for update in cases:
                with self.assertRaises(FakeStop):
                    asyncio.run(cmd_cb(update, None))
            req_mock.assert_not_called()

    def test_nova_command_renders_inline_buttons_and_stops(self):
        cmd_cb, _ = self._wire()
        replies = []

        async def reply_text(text, **kwargs):
            replies.append((text, kwargs))

        update = SimpleNamespace(
            effective_chat=SimpleNamespace(type="private"),
            effective_user=SimpleNamespace(id=424242, is_bot=False),
            message=SimpleNamespace(text="/nova@factorybot", forward_origin=None, reply_text=reply_text),
            callback_query=None,
            update_id=77,
        )
        with mock.patch.object(plugin, "request", return_value={"text": "Escolha um modelo"}) as req_mock:
            with self.assertRaises(FakeStop):
                asyncio.run(cmd_cb(update, None))
        req_mock.assert_called_once_with("nova", "", 424242, 77)
        self.assertEqual(len(replies), 1)
        markup = replies[0][1]["reply_markup"]
        self.assertEqual([row[0].callback_data for row in markup.inline_keyboard], [
            "aitown:nova:funcionalidade",
            "aitown:nova:erro",
            "aitown:nova:melhoria",
            "aitown:nova:debito",
            "aitown:nova:seguranca",
        ])

    def test_orientar_keeps_the_lines_of_the_text_and_offers_confirmation(self):
        cmd_cb, _ = self._wire()
        self.assertIn("orientar", plugin.COMMANDS)
        self.assertIn("orientar", [name for name, _ in plugin.MENU])
        replies = []

        async def reply_text(text, **kwargs):
            replies.append((text, kwargs))

        update = SimpleNamespace(
            effective_chat=SimpleNamespace(type="private"),
            effective_user=SimpleNamespace(id=424242, is_bot=False),
            message=SimpleNamespace(text="/orientar 12 mantenha o total\nsem arredondar", forward_origin=None,
                                    reply_text=reply_text),
            callback_query=None,
            update_id=95,
        )
        with mock.patch.object(plugin, "request", return_value={"text": "Enviar?", "confirmation": "A" * 26}) as req_mock:
            with self.assertRaises(FakeStop):
                asyncio.run(cmd_cb(update, None))
        req_mock.assert_called_once_with("orientar", "12 mantenha o total\nsem arredondar", 424242, 95)
        self.assertEqual(replies[0][1]["reply_markup"].inline_keyboard[0][0].callback_data, "aitown:confirm:" + "A" * 26)

    def test_confirmation_button_and_callback_answer_error_tolerance(self):
        _, btn_cb = self._wire()
        replies = []
        token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"

        async def answer():
            raise RuntimeError("transient telegram timeout")

        async def reply_text(text, **kwargs):
            replies.append((text, kwargs))

        update = SimpleNamespace(
            effective_chat=SimpleNamespace(type="private"),
            effective_user=SimpleNamespace(id=424242, is_bot=False),
            message=None,
            callback_query=SimpleNamespace(
                data="aitown:confirm:" + token,
                answer=answer,
                message=SimpleNamespace(reply_text=reply_text),
            ),
            update_id=88,
        )
        with mock.patch.object(plugin, "request", return_value={"text": "Confirmado", "confirmation": "A" * 26}) as req_mock:
            with self.assertRaises(FakeStop):
                asyncio.run(btn_cb(update, None))
        req_mock.assert_called_once_with("confirm", token, 424242, 88)
        self.assertEqual(len(replies), 1)
        self.assertEqual(replies[0][1]["reply_markup"].inline_keyboard[0][0].callback_data, "aitown:confirm:" + "A" * 26)

    def test_pick_buttons_render_and_dispatch_opaque_tokens_only(self):
        cmd_cb, btn_cb = self._wire()
        replies = []
        good_token = "B" * 24 + "23"

        async def reply_text(text, **kwargs):
            replies.append((text, kwargs))

        async def answer():
            pass

        update = SimpleNamespace(
            effective_chat=SimpleNamespace(type="private"),
            effective_user=SimpleNamespace(id=424242, is_bot=False),
            message=SimpleNamespace(text="/mover 12", forward_origin=None, reply_text=reply_text),
            callback_query=None,
            update_id=91,
        )
        answer_payload = {
            "text": "Qual etapa?",
            "buttons": [
                {"label": "Pronto", "token": good_token},
                {"label": "Bad", "token": "not-valid-token"},
                {"label": "   ", "token": "A" * 26},
            ],
        }
        with mock.patch.object(plugin, "request", return_value=answer_payload):
            with self.assertRaises(FakeStop):
                asyncio.run(cmd_cb(update, None))
        rows = replies[0][1]["reply_markup"].inline_keyboard
        self.assertEqual([(r[0].text, r[0].callback_data) for r in rows], [("Pronto", "aitown:pick:" + good_token)])

        btn_update = SimpleNamespace(
            effective_chat=SimpleNamespace(type="private"),
            effective_user=SimpleNamespace(id=424242, is_bot=False),
            message=None,
            callback_query=SimpleNamespace(
                data="aitown:pick:" + good_token,
                answer=answer,
                message=SimpleNamespace(reply_text=reply_text),
            ),
            update_id=92,
        )
        with mock.patch.object(plugin, "request", return_value={"text": "OK"}) as req_mock:
            with self.assertRaises(FakeStop):
                asyncio.run(btn_cb(btn_update, None))
        req_mock.assert_called_once_with("pick", good_token, 424242, 92)

    def test_request_rejects_bad_key_without_connecting(self):
        with tempfile.TemporaryDirectory() as tmp:
            p = Path(tmp)
            (p / "caller-key").write_text("not-a-valid-key\n", encoding="ascii")
            with mock.patch.object(plugin, "SECRETS", p):
                self.assertEqual(plugin.request("ajuda", "", 1, 1), {"text": plugin.UNAVAILABLE})

    def test_request_unix_socket_roundtrip_and_status_codes(self):
        import socketserver
        import threading
        from http.server import BaseHTTPRequestHandler

        key = "a" * 64
        seen = []
        mode = {"status": 200, "body": json.dumps({"text": "ok"}).encode("utf-8")}

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                length = int(self.headers.get("Content-Length", "0"))
                seen.append((self.path, self.headers.get("Authorization"), json.loads(self.rfile.read(length))))
                self.send_response(mode["status"])
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(mode["body"])

            def log_message(self, *_args):
                pass

        class UnixServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
            daemon_threads = True

        with tempfile.TemporaryDirectory() as tmp:
            p = Path(tmp)
            (p / "caller-key").write_text(key + "\n", encoding="ascii")
            server = UnixServer(str(p / "command.sock"), Handler)
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                with mock.patch.object(plugin, "SECRETS", p):
                    self.assertEqual(plugin.request("ajuda", "", 42, 9), {"text": "ok"})
                    self.assertEqual(seen[-1], ("/v1/command", f"Bearer {key}", {
                        "owner": 42, "update": 9, "command": "ajuda", "args": "",
                    }))
                    mode.update(status=403, body=b"")
                    self.assertEqual(plugin.request("ajuda", "", 42, 10), {})
                    mode.update(status=429, body=b"")
                    self.assertIn("ocupada", plugin.request("ajuda", "", 42, 11)["text"])
                    mode.update(status=200, body=b"not-json")
                    self.assertEqual(plugin.request("ajuda", "", 42, 12), {"text": plugin.UNAVAILABLE})
            finally:
                server.shutdown()
                server.server_close()


if __name__ == "__main__":
    unittest.main()
