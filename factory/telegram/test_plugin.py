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
    def __init__(self, text, callback_data=None, url=None, api_kwargs=None):
        self.text = text
        self.callback_data = callback_data
        self.url = url
        self.style = (api_kwargs or {}).get("style")


class FakeMarkup:
    def __init__(self, rows):
        self.inline_keyboard = rows


class FakeForceReply:
    def __init__(self, selective=None, input_field_placeholder=None):
        self.selective = selective
        self.input_field_placeholder = input_field_placeholder


class FakeBadRequest(Exception):
    pass


class FakeEndPointNotFound(Exception):
    pass


class FakeMessageFilter:
    pass


class FakeApp:
    def __init__(self):
        self.handlers = []

    def add_handler(self, handler, group=0):
        self.handlers.append((group, handler))


def fake_telegram_modules():
    tg = SimpleNamespace(InlineKeyboardButton=FakeButton, InlineKeyboardMarkup=FakeMarkup, ForceReply=FakeForceReply)
    ext = SimpleNamespace(
        ApplicationHandlerStop=FakeStop,
        CallbackQueryHandler=FakeHandler,
        CommandHandler=FakeHandler,
        MessageHandler=FakeHandler,
        filters=SimpleNamespace(MessageFilter=FakeMessageFilter),
    )
    error = SimpleNamespace(BadRequest=FakeBadRequest, EndPointNotFound=FakeEndPointNotFound)
    return {"telegram": tg, "telegram.ext": ext, "telegram.error": error}


OWNER = 424242
TOKEN = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"


class Chat:
    """The private chat of the owner: it keeps what was sent and edited, and refuses what a test asks it to."""

    def __init__(self):
        self.log = []
        self.fail = {}
        self.next_id = 100
        self.context = SimpleNamespace(bot=SimpleNamespace(do_api_request=self.do_api_request))

    def _call(self, name, value):
        self.log.append((name, value))
        if name in self.fail:
            raise self.fail[name]
        self.next_id += 1
        return self.next_id

    async def do_api_request(self, endpoint, api_kwargs):
        return {"message_id": self._call(endpoint, api_kwargs), "rich_message": {}}

    async def reply_text(self, text, **kwargs):
        return SimpleNamespace(message_id=self._call("reply_text", dict(kwargs, text=text)))

    async def edit_message_text(self, text, **kwargs):
        self._call("edit_message_text", dict(kwargs, text=text))

    async def answer(self, text=None):
        self.log.append(("answer", text))

    def names(self):
        return [name for name, _ in self.log]

    def message(self, text=None, reply_to=None, user=OWNER, message_id=7, forward_origin=None):
        return SimpleNamespace(
            text=text, forward_origin=forward_origin, reply_text=self.reply_text, chat_id=OWNER, message_id=message_id,
            chat=SimpleNamespace(type="private"), from_user=SimpleNamespace(id=user, is_bot=False),
            reply_to_message=SimpleNamespace(message_id=reply_to) if reply_to else None, is_topic_message=False)

    def command(self, text, update_id=1):
        return self._update(update_id, self.message(text), None)

    def press(self, data, update_id=1):
        query = SimpleNamespace(data=data, answer=self.answer, edit_message_text=self.edit_message_text,
                                message=self.message())
        return self._update(update_id, None, query)

    def reply(self, text, to, update_id=1, **kwargs):
        message = self.message(text, reply_to=to, **kwargs)
        update = self._update(update_id, message, None)
        update.effective_user = message.from_user
        return update

    def _update(self, update_id, message, query):
        return SimpleNamespace(
            effective_chat=SimpleNamespace(type="private"), effective_user=SimpleNamespace(id=OWNER, is_bot=False),
            message=message, effective_message=message, callback_query=query, update_id=update_id)


REPLY = {"text": "<b>Painel</b>", "rich": "<h3>Painel</h3>",
         "rows": [[{"label": "Atualizar", "view": "home"}, {"label": "Web", "url": "https://example.com"}],
                  [{"label": "Confirmar", "style": "success", "token": TOKEN}]]}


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
        self.assertEqual([c.name for c in commands], [c for c in plugin.COMMANDS if c != "quadro"] + ["help"])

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
        self.assertEqual([g for g, _ in app.handlers], [-10, -10, -10])
        self.assertTrue(all(h.kwargs.get("block") is True for _, h in app.handlers))
        self.handlers = [h for _, h in app.handlers]
        return app.handlers[0][1].callback, app.handlers[1][1].callback

    def _run(self, callback, chat, update, answer, stops=True):
        with mock.patch.object(plugin, "request", return_value=answer) as req_mock:
            if stops:
                with self.assertRaises(FakeStop):
                    asyncio.run(callback(update, chat.context))
            else:
                asyncio.run(callback(update, chat.context))
        return req_mock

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

    def test_command_sends_a_rich_message_with_its_keyboard_and_stops(self):
        cmd_cb, _ = self._wire()
        chat = Chat()
        req = self._run(cmd_cb, chat, chat.command("/nova@factorybot", 77), REPLY)
        req.assert_called_once_with("nova", "", OWNER, 77)
        self.assertEqual(chat.names(), ["sendRichMessage"])
        sent = chat.log[0][1]
        self.assertEqual(sent["chat_id"], OWNER)
        self.assertEqual(sent["rich_message"], {"html": "<h3>Painel</h3>", "skip_entity_detection": True})
        rows = sent["reply_markup"].inline_keyboard
        self.assertEqual([(b.text, b.callback_data, b.url, b.style) for row in rows for b in row], [
            ("Atualizar", "aitown:v:home", None, None),
            ("Web", None, "https://example.com", None),
            ("Confirmar", "aitown:t:" + TOKEN, None, "success"),
        ])

    def test_orientar_keeps_the_lines_of_the_text(self):
        cmd_cb, _ = self._wire()
        self.assertIn("orientar", plugin.COMMANDS)
        self.assertIn("orientar", [name for name, _ in plugin.MENU])
        self.assertEqual((plugin.COMMANDS[0], plugin.MENU[0][0]), ("painel", "painel"))
        chat = Chat()
        req = self._run(cmd_cb, chat, chat.command("/orientar 12 mantenha o total\nsem arredondar", 95), {"text": "Enviar?"})
        req.assert_called_once_with("orientar", "12 mantenha o total\nsem arredondar", OWNER, 95)
        self.assertEqual(chat.names(), ["reply_text"])
        self.assertEqual(chat.log[0][1]["parse_mode"], "HTML")

    def test_buttons_edit_the_message_and_dispatch_views_and_tokens(self):
        _, btn_cb = self._wire()
        for data, command, args in (("aitown:v:stage:in-progress:2", "view", "stage:in-progress:2"),
                                    ("aitown:t:" + TOKEN, "token", TOKEN)):
            chat = Chat()
            req = self._run(btn_cb, chat, chat.press(data, 92), dict(REPLY, toast="Feito"))
            req.assert_called_once_with(command, args, OWNER, 92)
            # The spinner stops after the dispatcher answered, then the message changes in place.
            self.assertEqual(chat.names(), ["answer", "editMessageText"])
            self.assertEqual(chat.log[0][1], "Feito")
            self.assertEqual((chat.log[1][1]["chat_id"], chat.log[1][1]["message_id"]), (OWNER, 7))

    def test_a_view_of_a_notification_opens_below_the_alert(self):
        _, btn_cb = self._wire()
        chat = Chat()
        req = self._run(btn_cb, chat, chat.press("aitown:v:open-item:0123456789"), REPLY)
        self.assertEqual(req.call_args.args[:2], ("view", "open-item:0123456789"))
        self.assertEqual(chat.names(), ["answer", "sendRichMessage"])

    def test_rich_refusal_falls_back_to_plain(self):
        cmd_cb, btn_cb = self._wire()
        for error in (FakeBadRequest("Rich_message_invalid"), FakeEndPointNotFound("sendRichMessage")):
            chat = Chat()
            chat.fail = {"sendRichMessage": error, "editMessageText": error}
            self._run(cmd_cb, chat, chat.command("/painel"), REPLY)
            self._run(btn_cb, chat, chat.press("aitown:v:home"), REPLY)
            self.assertEqual(chat.names(), ["sendRichMessage", "reply_text", "answer", "editMessageText", "edit_message_text"])
            self.assertEqual(chat.log[1][1]["text"], REPLY["text"])
            self.assertEqual(chat.log[4][1]["parse_mode"], "HTML")

    def test_a_timeout_does_not_send_twice(self):
        cmd_cb, _ = self._wire()
        chat = Chat()
        chat.fail = {"sendRichMessage": RuntimeError("timed out")}
        self._run(cmd_cb, chat, chat.command("/painel"), REPLY)
        self.assertEqual(chat.names(), ["sendRichMessage"])

    def test_not_modified_sends_nothing_and_other_edit_failures_send_anew(self):
        _, btn_cb = self._wire()
        chat = Chat()
        chat.fail = {"editMessageText": FakeBadRequest("Message is not modified: the same")}
        self._run(btn_cb, chat, chat.press("aitown:v:home"), REPLY)
        self.assertEqual(chat.names(), ["answer", "editMessageText"])
        for error in (FakeBadRequest("Message can't be edited"), RuntimeError("timed out")):
            chat = Chat()
            chat.fail = {"editMessageText": error, "edit_message_text": error}
            self._run(btn_cb, chat, chat.press("aitown:v:home"), REPLY)
            self.assertEqual(chat.names()[-1], "sendRichMessage")

    def test_a_busy_or_unavailable_factory_only_shows_a_toast(self):
        cmd_cb, btn_cb = self._wire()
        for text in (plugin.BUSY, plugin.UNAVAILABLE):
            chat = Chat()
            self._run(btn_cb, chat, chat.press("aitown:v:home"), {"text": text})
            self.assertEqual(chat.log, [("answer", text)])
            self._run(cmd_cb, chat, chat.command("/painel"), {"text": text})
            self.assertEqual(chat.names(), ["answer", "reply_text"])

    def test_the_spinner_stops_when_the_request_fails_or_is_refused(self):
        _, btn_cb = self._wire()
        chat = Chat()
        with mock.patch.object(plugin, "request", side_effect=RuntimeError("boom")):
            with self.assertRaises(FakeStop):
                asyncio.run(btn_cb(chat.press("aitown:v:home"), chat.context))
        self.assertEqual(chat.log, [("answer", None)])
        chat = Chat()
        self._run(btn_cb, chat, chat.press("aitown:v:home"), {})
        self.assertEqual(chat.log, [("answer", None)])

    def test_callback_answer_error_is_tolerated(self):
        _, btn_cb = self._wire()
        chat = Chat()
        update = chat.press("aitown:t:" + TOKEN, 88)

        async def answer(text=None):
            raise RuntimeError("transient telegram timeout")

        update.callback_query.answer = answer
        req = self._run(btn_cb, chat, update, REPLY)
        req.assert_called_once_with("token", TOKEN, OWNER, 88)
        self.assertEqual(chat.names(), ["editMessageText"])

    def test_keyboard_drops_buttons_outside_the_grammar(self):
        cmd_cb, _ = self._wire()
        chat = Chat()
        bad = [{"label": "Bad", "token": "not-valid-token"}, {"label": "   ", "token": TOKEN},
               {"label": "Two", "token": TOKEN, "view": "home"}, {"label": "None"},
               {"label": "Http", "url": "http://example.com"}, {"label": "View", "view": "Home;drop"},
               {"label": "Newline", "token": TOKEN + "\n"}, "text"]
        rows = [[item] for item in bad[:7]] + [bad[7:], "row", [{"label": "Ok", "view": "home"}]]
        self._run(cmd_cb, chat, chat.command("/painel"), {"text": "x", "rich": "x", "rows": rows})
        self.assertEqual([[b.text for b in row] for row in chat.log[0][1]["reply_markup"].inline_keyboard], [["Ok"]])

    def test_callback_pattern_follows_the_button_grammar(self):
        good = ["v:home", "v:att:3", "v:stage:pull-request:2", "v:open-item:0123456789", "v:metrics:7d",
                "v:a:b:c:d", "t:" + TOKEN, "t:" + "2" * 26]
        bad = ["v:", "v:Home", "v:1home", "v:home:", "v:a:b:c:d:e", "v:" + "a" * 17, "v:home\n", "v:a:" + "b" * 17,
               "t:" + TOKEN[:25], "t:" + TOKEN + "A", "t:" + TOKEN.lower(), "t:" + TOKEN + "\n", "confirm:" + TOKEN,
               "pick:" + TOKEN, "nova:erro", "v:aaaaaaaaaaaaaaaa:bbbbbbbbbbbbbbbb:cccccccccccccccc:dddddd"]
        for data in good:
            self.assertTrue(plugin.CALLBACK.match("aitown:" + data), data)
        for data in bad:
            self.assertFalse(plugin.CALLBACK.match("aitown:" + data), data)
        # The Go side writes the same rules.
        source = (Path(__file__).resolve().parents[2] / "internal" / "tgview" / "keyboard.go").read_text(encoding="utf-8")
        self.assertIn("`^" + plugin.VIEW.replace("(?:", "(") + "$`", source)
        self.assertIn("`^" + plugin.TOKEN + "$`", source)
        for value in ('viewPrefix  = "aitown:v:"', 'pickPrefix  = "aitown:t:"', "maxCallback = 64"):
            self.assertIn(value, source)

    def _ask(self, buttons=False):
        cmd_cb, _ = self._wire()
        answers = self.handlers[2]
        chat = Chat()
        reply = {"text": "Título?", "rich": "<h3>Título?</h3>", "ask": TOKEN}
        if buttons:
            reply["rows"] = [[{"label": "Pular", "token": "B" * 26}]]
        self._run(cmd_cb, chat, chat.command("/nova"), reply)
        return chat, answers.args[0], answers.callback

    def test_a_question_is_sent_with_force_reply_and_its_buttons_apart(self):
        chat, matches, _ = self._ask(buttons=True)
        self.assertEqual(chat.names(), ["sendRichMessage", "reply_text"])
        force = chat.log[0][1]["reply_markup"]
        self.assertTrue(force.selective)
        self.assertTrue(force.input_field_placeholder)
        self.assertEqual(chat.log[1][1]["reply_markup"].inline_keyboard[0][0].text, "Pular")
        self.assertTrue(matches.filter(chat.message("Relatório", reply_to=101)))

    def test_the_reply_to_a_question_goes_to_the_dispatcher_only(self):
        chat, matches, callback = self._ask()
        # Text that looks like a command is still the text of the answer.
        update = chat.reply("/tmp is full\nand /quadro too", to=101, update_id=9)
        self.assertTrue(matches.filter(update.message))
        chat.log.clear()
        req = self._run(callback, chat, update, {"text": "Agora a descrição", "ask": "C" * 26})
        req.assert_called_once_with("answer", TOKEN + " /tmp is full\nand /quadro too", OWNER, 9)
        self.assertEqual(chat.names(), ["reply_text"])
        self.assertIsInstance(chat.log[0][1]["reply_markup"], FakeForceReply)
        # A second reply to the same question never becomes a conversation: the dispatcher says it was used.
        req = self._run(callback, chat, chat.reply("again", to=101), {"text": "Já respondida"})
        self.assertEqual(req.call_count, 1)

    def test_other_replies_go_through_to_hermes(self):
        chat, matches, callback = self._ask()
        others = [chat.reply("olá", to=55), chat.reply("olá", to=None), chat.reply("olá", to=101, user=999)]
        for update in others:
            self.assertFalse(matches.filter(update.message))
            # No stop: the later groups still see the message.
            req = self._run(callback, chat, update, REPLY, stops=False)
            req.assert_not_called()
        with mock.patch.object(plugin.time, "monotonic", return_value=plugin.time.monotonic() + plugin.ASK_TTL + 1):
            self.assertFalse(matches.filter(chat.message("tarde", reply_to=101)))

    def test_edited_forwarded_and_non_text_answers_are_swallowed(self):
        chat, _, callback = self._ask()
        edited = chat.reply("novo", to=101)
        edited.message = None
        for update in (edited, chat.reply("x", to=101, forward_origin=object()), chat.reply(None, to=101)):
            req = self._run(callback, chat, update, REPLY)
            req.assert_not_called()

    def test_questions_kept_are_bounded(self):
        cmd_cb, _ = self._wire()
        matches = self.handlers[2].args[0]
        chat = Chat()
        for _ in range(plugin.ASK_MAX + 1):
            self._run(cmd_cb, chat, chat.command("/nova"), {"text": "?", "ask": TOKEN})
        self.assertFalse(matches.filter(chat.message("a", reply_to=101)))
        self.assertTrue(matches.filter(chat.message("a", reply_to=102)))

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
                    big = {"text": "x" * 40000, "rich": "<" * 60000}
                    mode.update(status=200, body=json.dumps(big).encode("utf-8"))
                    self.assertEqual(plugin.request("ajuda", "", 42, 13), big)
                    mode.update(status=200, body=b"not-json")
                    self.assertEqual(plugin.request("ajuda", "", 42, 12), {"text": plugin.UNAVAILABLE})
            finally:
                server.shutdown()
                server.server_close()


if __name__ == "__main__":
    unittest.main()
