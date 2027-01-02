# Telegram messages and panel

How the factory writes to the owner in Telegram: one look for every message, an interactive panel that changes in place, and the same rules as before about who may do what.

## One message, two forms

`internal/tgview` builds every message of the dispatcher from blocks (title, fields, table, list, quote, collapsible details, footer) and returns two forms:

- **Rich:** the HTML of a Telegram rich message (`sendRichMessage`, and `editMessageText` with `rich_message`): headings, tables, collapsible blocks.
- **Plain:** the HTML of `sendMessage`.

The sender tries Rich. When Telegram answers 400 or 404 to it, the sender uses Plain for the same message. An alert is never lost because of its look.

Rules of the look:

- The title says what happened, with one icon. The phone shows it in the notification: `🔀 PR #12 pronto para o seu merge`, not `Precisa de você`.
- Then the facts as fields (project, task, stage with its bar, agent, since), then what the owner has to do in a quote, then long text inside details.
- Buttons come after the message. The main action is `primary`; confirming is `success`; cancelling or stopping is `danger`.
- Dates use `tg-time`, so they follow the clock of the phone.
- Text in Portuguese, short, without internal names. Every variable goes through `tgview.Text`, `Bold`, `Code` or `Link`, after the same cleaning as before (`sanitizeNotifyTitle`, `cleanOwnerText`).

| Icon | Meaning |
|---|---|
| 🔀 | A PR waits for the merge |
| 📝 | A specification or a sensitive item waits for approval |
| ❓ | An agent asks the owner |
| 🔑 | A login expired |
| 🚨 | A problem that stops work |
| ⏳ | Work waits, or a run shows no progress |
| 🔁 | Another agent took over |
| ✅ | Something ended well |
| ➡️ | A task moved (silent) |
| 🖥️ | A server |

## Buttons

`tgview.Button` has exactly one target:

| Target | `callback_data` | Rule |
|---|---|---|
| `url` | — | HTTPS only |
| `view` | `aitown:v:<view>` | Opens a screen of the panel. It only reads, so it never expires and works on an old message |
| `token` | `aitown:t:<26 characters>` | One-time choice the dispatcher keeps for five minutes. The only way to change something; every check runs again when it is pressed |

Callback data never carries text, titles or repository names. A task is referred to by `itemRef`: the first ten hexadecimal digits of SHA-256 of `<repo in lower case>#<number>`. A reference that matches no task, or two, opens an explanation.

## Views

| View | Screen |
|---|---|
| `home` | State of the factory: health, tasks by stage, what runs now with its agent and time, what waits for the owner, capacity of the agents, servers |
| `att[:<page>]` | What waits for the owner and the open problems, with the buttons of each one |
| `board` | The eight stages with counts; each stage is a button |
| `stage:<stage>[:<page>]` | Tasks of a stage |
| `item:<ref>` | A task: stage bar, agent, parts, tokens, PR and checks, problem and what to do |
| `move:<ref>` | The stages the task may go to, with new one-time buttons |
| `guide:<ref>` | The question for a guidance to the agent |
| `agents` | Each CLI: state, work now, limits, and the roles it serves |
| `metrics:<today\|7d\|30d>` | Runs, tokens and share in cache, average time, done, median lead time and wait for the owner, interventions (see [Delivery metrics](metrics.md)) |
| `servers` | `bright` and `handover` |
| `projects` | Connected projects |
| `health` | Problems of the factory itself: open, waiting for the owner and solved without them (see [Housekeeper](housekeeper.md)) |
| `new` | Models of a new task |
| `help` | What each command does |

`/painel` and `/status` open `home`, `/board` (and its former name `/quadro`) opens `board`, `/metricas` opens `metrics:today`, `/nova` without text opens `new`, `/ajuda` opens `help`. Every screen has **Atualizar** and **Home**.

## The command socket

`POST /v1/command` keeps its authentication and limits. Navigation (`view`) has its own budget of 60 a minute; commands and tokens keep 30, as do `move:` and `guide:`, which read GitHub.

Request: `{"owner", "update", "command", "args"}`. New commands: `view` with the view as `args`; `token` with the token; `answer` with `<token> <text>`.

Reply:

```json
{
  "text": "plain HTML, always present",
  "rich": "rich HTML",
  "rows": [[{"label": "Atualizar", "view": "home"}]],
  "toast": "short text shown over the chat",
  "ask": "<token of the question>"
}
```

- A reply to a button edits the message of the button. A reply to a command is a new message. When the edit fails for another reason than "message is not modified", the plugin sends a new message.
- A message that came from the notification queue is never edited: the alert stays in the chat and the screen opens below it. The plugin knows by the view: notifications use `view` with the prefix `open-` (`open-item:<ref>`), which the dispatcher treats as the same view.
- `ask` makes the plugin send the message as a question with `ForceReply`. The plugin keeps the number of that message with the token, for 30 minutes and at most 32 of them. The answer of the owner to that message goes to the dispatcher as `answer` and never reaches a conversation or a model. Any other message goes to Hermes as before.

## New task by questions

`/nova` asks one thing at a time: kind, project (only when there is more than one), title, each section of the form of that kind, then one screen with switches for the four sensitive areas and the priority, and the confirmation with everything that will be written. Switches start without an answer: the first press says yes, **Nenhuma destas** answers no for the rest, and the confirmation appears only when all have an answer. A sensitive area is never assumed. The draft lives in the memory of the dispatcher for 30 minutes. The text form of before keeps working.

## Notification route

`POST /notify/send` accepts `{"text", "silent", "rich", "rows"}`. `rows` may only have `url` and `view` buttons; the gateway refuses a `token`. The gateway builds the request itself, always to the configured chat, and does the fallback to plain. It keeps the answers it gave before.

## Watchdog

The Worker writes its own messages from its fixed vocabulary, because it has to work when the servers do not. It uses the same look and the same fallback. It has no buttons: its bot has no panel.
