"""Handle AI Town Telegram updates before Hermes admits a conversation."""

import asyncio
import http.client
import json
import os
import re
import socket
import time
import warnings
from collections import OrderedDict
from pathlib import Path


# "quadro" is the former name of "board": it still works and is not in the menu.
COMMANDS = ("painel", "projeto", "nova", "mover", "orientar", "board", "quadro", "status", "metricas", "ajuda")
SECRETS = Path("/run/aitown-telegram")
CALLBACK_PREFIX = "aitown:"
# A view of a notification: the alert stays in the chat and the screen opens below it.
OPEN_PREFIX = "open-"
UNAVAILABLE = "A fábrica está indisponível. Tente de novo em instantes."
BUSY = "A fábrica está ocupada. Tente novamente em instantes."
# The grammar of buttons is the one of internal/tgview/keyboard.go.
TOKEN = r"[A-Z2-7]{26}"
VIEW = r"[a-z][a-z0-9-]{0,15}(?::[a-z0-9-]{1,16}){0,3}"
TOKEN_RE = re.compile(TOKEN)
VIEW_RE = re.compile(VIEW)
CALLBACK = re.compile(rf"^(?=.{{1,64}}\Z){CALLBACK_PREFIX}(?:v:{VIEW}|t:{TOKEN})\Z")
STYLES = ("primary", "success", "danger")
# Both forms of a message and its keyboard, escaped as JSON.
MAX_REPLY = 512 * 1024
ASK_TTL = 30 * 60
ASK_MAX = 32


class CommandConnection(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(str(SECRETS / "command.sock"))


def request(command, args, owner, update):
    connection = CommandConnection("localhost", timeout=20)
    try:
        key = (SECRETS / "caller-key").read_text(encoding="ascii").strip()
        if not re.fullmatch(r"[a-f0-9]{64}", key):
            return {"text": UNAVAILABLE}
        body = json.dumps({"owner": owner, "update": update, "command": command, "args": args}, ensure_ascii=False)
        connection.request("POST", "/v1/command", body.encode("utf-8"),
                           {"Content-Type": "application/json", "Authorization": f"Bearer {key}"})
        with connection.getresponse() as response:
            if response.status == 403:
                return {}
            if response.status == 429:
                return {"text": BUSY}
            if response.status == 200:
                data = json.loads(response.read(MAX_REPLY + 1))
                if isinstance(data, dict) and isinstance(data.get("text"), str):
                    return data
    except (OSError, ValueError, http.client.HTTPException):
        pass
    finally:
        connection.close()
    return {"text": UNAVAILABLE}


def register(ctx):
    if os.environ.get("AITOWN_TELEGRAM_COMMANDS") == "1":
        ctx.register_telegram_handler(wire)


MENU = (
    ("painel", "Abrir o painel"),
    ("projeto", "Conectar projeto"), ("nova", "Criar task"),
    ("mover", "Mover task"), ("orientar", "Orientar um agente"),
    ("board", "Ver o board"), ("status", "Ver estado da fábrica"),
    ("metricas", "Ver métricas"), ("ajuda", "Ver comandos da fábrica"),
)


def install_menu(adapter, owner):
    if adapter is None or not owner.isdecimal() or int(owner) <= 0:
        return
    original = adapter._register_command_menu

    async def register_menu():
        from telegram import BotCommand, BotCommandScopeChat
        from hermes_cli.commands_platforms import telegram_menu_commands, telegram_menu_max_commands

        await original()
        commands, _ = await asyncio.to_thread(telegram_menu_commands, max_commands=telegram_menu_max_commands())
        names = {name for name, _ in MENU}
        combined = list(MENU) + [(name, description) for name, description in commands if name not in names]
        await adapter._bot.set_my_commands(
            [BotCommand(name, str(description or "")[:256]) for name, description in combined[:100]],
            scope=BotCommandScopeChat(chat_id=int(owner)),
        )

    adapter._register_command_menu = register_menu


def wire(application, _adapter):
    from telegram import ForceReply, InlineKeyboardButton, InlineKeyboardMarkup
    from telegram.error import BadRequest, EndPointNotFound
    from telegram.ext import ApplicationHandlerStop, CallbackQueryHandler, CommandHandler, MessageHandler, filters

    owner = os.environ.get("AITOWN_TELEGRAM_OWNER", "")
    install_menu(_adapter, owner)
    # PTB knows editMessageText but not yet its rich_message, so the raw call is on purpose.
    warnings.filterwarnings("ignore", message=r"Please use 'Bot\.editMessageText'")
    # Questions waiting for a text: message id -> (token, until). The dispatcher uses each token once.
    asks = OrderedDict()

    def allowed(chat, user):
        return (chat is not None and user is not None and not user.is_bot and chat.type == "private"
                and str(user.id) == owner)

    def button(item):
        if not isinstance(item, dict):
            return None
        label = item.get("label")
        targets = [(name, item[name]) for name in ("url", "view", "token") if item.get(name)]
        if not isinstance(label, str) or not label.strip() or len(targets) != 1:
            return None
        name, value = targets[0]
        if not isinstance(value, str):
            return None
        options = {}
        if name == "url" and value.startswith("https://"):
            options["url"] = value
        elif name == "view" and VIEW_RE.fullmatch(value) and len(CALLBACK_PREFIX + "v:" + value) <= 64:
            options["callback_data"] = CALLBACK_PREFIX + "v:" + value
        elif name == "token" and TOKEN_RE.fullmatch(value):
            options["callback_data"] = CALLBACK_PREFIX + "t:" + value
        else:
            return None
        if item.get("style") in STYLES:
            options["api_kwargs"] = {"style": item["style"]}
        return InlineKeyboardButton(label.strip()[:48], **options)

    def keyboard(rows):
        if not isinstance(rows, list):
            return None
        out = []
        for row in rows[:12]:
            buttons = [b for b in map(button, row[:4] if isinstance(row, list) else []) if b is not None]
            if buttons:
                out.append(buttons)
        return InlineKeyboardMarkup(out) if out else None

    def rich_call(bot, method, answer, markup, **target):
        target["rich_message"] = {"html": answer["rich"], "skip_entity_detection": True}
        if markup is not None:
            target["reply_markup"] = markup
        return bot.do_api_request(method, api_kwargs=target)

    async def send(bot, message, answer, markup):
        """Send a new message and return its id. Only a refusal falls back: a timeout may have delivered."""
        if isinstance(answer.get("rich"), str) and answer["rich"]:
            target = {"chat_id": message.chat_id}
            if getattr(message, "is_topic_message", False):
                target["message_thread_id"] = message.message_thread_id
            try:
                sent = await rich_call(bot, "sendRichMessage", answer, markup, **target)
                return sent.get("message_id") if isinstance(sent, dict) else None
            except (BadRequest, EndPointNotFound):
                pass
        sent = await message.reply_text(answer["text"], parse_mode="HTML", disable_web_page_preview=True,
                                        reply_markup=markup)
        return getattr(sent, "message_id", None)

    async def edit(bot, query, answer, markup):
        """Change the message of the button. False means a new message is needed."""
        forms = []
        if isinstance(answer.get("rich"), str) and answer["rich"]:
            forms.append(lambda: rich_call(bot, "editMessageText", answer, markup,
                                           chat_id=query.message.chat_id, message_id=query.message.message_id))
        forms.append(lambda: query.edit_message_text(answer["text"], parse_mode="HTML",
                                                     disable_web_page_preview=True, reply_markup=markup))
        for form in forms:
            try:
                await form()
                return True
            except (BadRequest, EndPointNotFound) as error:
                if "message is not modified" in str(error).lower():
                    return True
            except Exception:
                return False
        return False

    async def deliver(bot, message, answer, query=None):
        markup = keyboard(answer.get("rows"))
        token = answer.get("ask")
        if isinstance(token, str) and TOKEN_RE.fullmatch(token):
            # A message takes one kind of keyboard, so the buttons of a question go in a second one.
            message_id = await send(bot, message, answer, ForceReply(selective=True,
                                                                     input_field_placeholder="Escreva a resposta"))
            if message_id is not None:
                asks[message_id] = (token, time.monotonic() + ASK_TTL)
                while len(asks) > ASK_MAX:
                    asks.popitem(last=False)
            if markup is not None:
                await message.reply_text("Ou use um botão:", reply_markup=markup)
            return
        if query is None or not await edit(bot, query, answer, markup):
            await send(bot, message, answer, markup)

    async def handle(update, context):
        try:
            chat = update.effective_chat
            user = update.effective_user
            if not allowed(chat, user):
                return
            query = update.callback_query
            if query:
                if not CALLBACK.match(query.data):
                    return
                kind, args = query.data.removeprefix(CALLBACK_PREFIX).split(":", 1)
                command = "view" if kind == "v" else "token"
                message = query.message
            else:
                # Edited and forwarded messages do not create new commands.
                message = update.message
                if message is None or message.forward_origin is not None or not isinstance(message.text, str):
                    return
                first, *rest = message.text.split(maxsplit=1)
                command, args = first[1:].split("@", 1)[0].lower(), rest[0] if rest else ""
            answer = {}
            try:
                if message is not None:
                    answer = await asyncio.to_thread(request, command, args, user.id, update.update_id)
            finally:
                if query:
                    # Telegram shows a spinner on the button until this, so it also goes after a failure.
                    failed = answer.get("text") in (BUSY, UNAVAILABLE)
                    toast = answer.get("text") if failed else answer.get("toast")
                    try:
                        await query.answer(text=str(toast)[:200] if toast else None)
                    except Exception:
                        pass
            if not answer.get("text"):
                return
            if query:
                # A busy factory keeps the screen as it is: the toast said why.
                if answer["text"] in (BUSY, UNAVAILABLE):
                    return
                if command == "view" and args.startswith(OPEN_PREFIX):
                    query = None
            await deliver(context.bot, message, answer, query)
        finally:
            # Stop every later PTB group, including observers and Hermes conversation intake.
            # The callback is blocking, so PTB honors the stop within the same update.
            raise ApplicationHandlerStop

    def question(message):
        """The token of the question the owner replies to, or None."""
        if message is None or not allowed(message.chat, message.from_user):
            return None
        replied = message.reply_to_message
        token, until = asks.get(replied.message_id, (None, 0)) if replied else (None, 0)
        return token if until > time.monotonic() else None

    class Answers(filters.MessageFilter):
        # Any other message does not match, and goes to Hermes untouched.
        def filter(self, message):
            return question(message) is not None

    async def handle_answer(update, context):
        message = update.effective_message
        token = question(message)
        if token is None:
            return
        # An answer never reaches a conversation or a model, whatever happens next.
        try:
            if update.message is None or message.forward_origin is not None:
                return
            if not isinstance(message.text, str):
                await message.reply_text("Responda com texto.")
                return
            answer = await asyncio.to_thread(request, "answer", f"{token} {message.text}",
                                             update.effective_user.id, update.update_id)
            if answer.get("text"):
                await deliver(context.bot, message, answer)
        finally:
            raise ApplicationHandlerStop

    application.add_handler(CommandHandler(COMMANDS, handle, block=True), group=-10)
    application.add_handler(CallbackQueryHandler(handle, pattern=CALLBACK, block=True), group=-10)
    application.add_handler(MessageHandler(Answers(), handle_answer, block=True), group=-10)
