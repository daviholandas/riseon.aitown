"""Handle AI Town Telegram updates before Hermes admits a conversation."""

import asyncio
import http.client
import json
import os
import re
import socket
from pathlib import Path


COMMANDS = ("projeto", "nova", "mover", "quadro", "status", "metricas", "ajuda")
TEMPLATES = (
    ("Funcionalidade", "funcionalidade"),
    ("Erro", "erro"),
    ("Melhoria", "melhoria"),
    ("Débito técnico", "debito"),
    ("Segurança", "seguranca"),
)
SECRETS = Path("/run/aitown-telegram")
CALLBACK_PREFIX = "aitown:"
UNAVAILABLE = "A fábrica está indisponível. Tente de novo em instantes."
CONFIRMATION = re.compile(r"[A-Z2-7]{26}")
CALLBACK = re.compile(r"^aitown:(confirm:[A-Z2-7]{26}|pick:[A-Z2-7]{26}|nova:(?:funcionalidade|erro|melhoria|debito|seguranca))$")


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
                return {"text": "A fábrica está ocupada. Tente novamente em instantes."}
            if response.status == 200:
                data = json.loads(response.read(32769))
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


def wire(application, _adapter):
    from telegram import InlineKeyboardButton, InlineKeyboardMarkup
    from telegram.ext import ApplicationHandlerStop, CallbackQueryHandler, CommandHandler

    owner = os.environ.get("AITOWN_TELEGRAM_OWNER", "")

    async def handle(update, _context):
        try:
            chat = update.effective_chat
            user = update.effective_user
            if chat is None or user is None or user.is_bot or chat.type != "private" or str(user.id) != owner:
                return
            query = update.callback_query
            if query:
                try:
                    await query.answer()
                except Exception:
                    pass
                command, args = query.data.removeprefix(CALLBACK_PREFIX).split(":", 1)
                message = query.message
            else:
                # Edited and forwarded messages do not create new commands.
                message = update.message
                if message is None or message.forward_origin is not None or not isinstance(message.text, str):
                    return
                first, *rest = message.text.split(maxsplit=1)
                command, args = first[1:].split("@", 1)[0].lower(), rest[0] if rest else ""
            if message is None:
                return
            answer = await asyncio.to_thread(request, command, args, user.id, update.update_id)
            if not answer.get("text"):
                return
            token = answer.get("confirmation", "")
            raw_buttons = answer.get("buttons")
            buttons = []
            if isinstance(token, str) and CONFIRMATION.fullmatch(token):
                buttons.append([InlineKeyboardButton("Confirmar", callback_data=CALLBACK_PREFIX + "confirm:" + token)])
            elif isinstance(raw_buttons, list):
                for item in raw_buttons[:10]:
                    if (isinstance(item, dict) and isinstance(item.get("label"), str) and item["label"].strip()
                            and isinstance(item.get("token"), str) and CONFIRMATION.fullmatch(item["token"])):
                        buttons.append([InlineKeyboardButton(item["label"].strip()[:48],
                                                             callback_data=CALLBACK_PREFIX + "pick:" + item["token"])])
            elif command == "nova" and not args:
                buttons.extend([InlineKeyboardButton(label, callback_data=CALLBACK_PREFIX + "nova:" + name)]
                               for label, name in TEMPLATES)
            await message.reply_text(answer["text"], parse_mode="HTML", disable_web_page_preview=True,
                                     reply_markup=InlineKeyboardMarkup(buttons) if buttons else None)
        finally:
            # Stop every later PTB group, including observers and Hermes conversation intake.
            # The callback is blocking, so PTB honors the stop within the same update.
            raise ApplicationHandlerStop

    application.add_handler(CommandHandler(COMMANDS, handle, block=True), group=-10)
    application.add_handler(CallbackQueryHandler(handle, pattern=CALLBACK, block=True), group=-10)
