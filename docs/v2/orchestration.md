# Orchestration

How one Lead and any number of agents do a task ([ADR-0016](../en/adr/ADR-0016-agent-clis-and-coordinator.md), issues #143, #144 and #145). It builds on [agent-runtime.md](agent-runtime.md) and [dispatcher.md](dispatcher.md), and needs the agent runtime. Without it, every item keeps the flow of one agent.

**The Lead asks, the dispatcher applies.** A request of the Lead is data: the dispatcher checks it with fixed rules, and applies or refuses it. Both are written in the history of the task with their author.

## Words

| Word | Meaning |
|---|---|
| Part | A piece of the task that one agent does alone, with its own branch, runs and messages |
| Plan | The parts of a task, what each one waits for and the contract between them |
| Lead turn | A short run of the Lead that reads what happened and answers with actions |
| Coordinator | The interactive Hermes that talks to the owner. It is the same role, by another door |

## Readiness check before Pronto

Every task passes the Lead's readiness check in Refinamento before it can enter Pronto, including bugs and small tasks (which keep `spec_path: null` and `spec_markdown: null`, with criteria only). This works identically with the agent runtime and in Hermes-only mode.

- The Lead inspects the repository read-only and uses `github_read` first, records what it inspected in `readiness.checked`, and evaluates seven topics (`goal`, `criteria`, `verification`, `access_and_data`, `dependencies`, `risks`, `size`) as `ok`, `missing`, or `na`.
- Missing items are stored as state in `record.Readiness` (`checking`, `questions`, or `ready`), never written as `## Questions for the owner` text in the specification. Each question has `id`, `topic`, `question`, and optional up to 4 `options`.
- The card (`board.Item`) exposes `readiness` with only `state` and `open_questions`, and its `problem` says what is missing. `board.Detail` exposes the full `readiness` object.
- Answering requires all questions of the current round together via `POST /api/v1/items/{owner}/{repo}/{number}/readiness/answers` with `{"content_version","answers":[{"id","answer"}]}`. `"Não se aplica"` is valid. Answers become owner instructions for the next Lead run and are included in the published specification (`## Owner decisions`). On Telegram, questions arrive in one message and are answered one by one with confirmation; sensitive tasks get a dashboard link only.
- There is no bypass: `moves()`, Telegram, and `stage:ready` on GitHub all refuse Pronto until the check for the current text digest is `ready`. A `stage:ready` label set on GitHub moves the task back to Refinamento, records why, and runs the check.
- A task that does not need approval moves to Pronto automatically after passing when the owner had moved it to Refinamento or Pronto.
- At most two rounds of questions are allowed. On the third result, the Lead must write the specification (or criteria) listing anything still missing as risks, and the task waits for the owner's approval (including bugs and small tasks).
- Editing the task text after a check (via the dashboard edit button or on GitHub) goes through the same single path (`invalidateReadinessIfChangedLocked`), invalidates the previous check, and passes a bounded diff summary to the next Lead run so it only asks about what changed. Editing while questions are open closes them and counts as the answer to that round; after the second round it sets `force_spec` so the task waits for owner approval. Trust rules (`instructions`, `authorizedReady`) are unchanged.
- Sending a task back to Refinamento or Backlog creates a fresh `Readiness` state (`checking`, `rounds: 0`, no open questions, no `force_spec`, `notified_round: 0`), keeps former answers for the Lead, and sets `auto_ready: true`. Even an older task with a previous Engineer run and no `Readiness` must pass the check again. Returning to Em desenvolvimento keeps the approval and existing check while the text is unchanged.
- `owner_turn` always holds the Lead in `leadShouldRun` before any other rule. Calling `POST .../refine` while readiness questions are open is refused with HTTP 409; `refine` only releases `owner_turn`.
- `owner_action: "answer_readiness"` is only exposed while open questions exist on an unblocked task in Refinamento; answers are refused for archived, deleted, closing, closed, or returning tasks.
- History records `readiness_questions`, `readiness_answered`, `readiness_ready`, and `readiness_invalidated` once each (surviving restarts).
- If the Lead is unavailable, the task waits in Refinamento with the reason and is retried like any other run.
- Legacy tasks from before this change with a recorded approval (`ReadyDigest`) or an Engineer run already started continue without re-running the check until returned to Refinamento or Backlog.
- `board.TaskMetrics` counts `missing_info_stops` (Engineer runs stopped with `problem_type: "decision"` asked by the agent) and `readiness_rounds`.

## Plan

The specification of the Lead may bring a plan. No plan, or a plan with one part, is today's flow.

- `contract`: the interfaces between the parts, in text. Every part receives it.
- `parts`: `id` (`^[a-z][a-z0-9-]{0,23}$`, unique, not `engineer`, `lead` or `owner`), `title`, `task`, `files` (paths or globs the part may change), `acceptance`, `depends_on` (ids), `agent` (`cli`, `provider` and `model`, or null for the configured order) and `token_budget`.

The dispatcher refuses a plan with a cycle, an unknown or repeated id, an agent that is not allowed for the Engineer, budgets above what is left of the task, or authors that leave too few independent reviewers (1 for a common task, 2 for a sensitive task; a member with no `agent` counts as the first usable member of the engineering team order). Two parts that can run together may not name the same file; globs that may overlap are a warning that the owner sees.

The plan is written in the specification in the issue, as a table and as a block of data. The digest the owner approves covers it, so an approval accepts the parts and their cost. A change inside the approved scope does not change the issue: it is in the history. A change of scope goes back to refinement and needs a new approval.

There is no setting and no limit with a number of agents.

### Division reason and owner choice

With the agent runtime, the Lead always returns `division_reason` (Brazilian Portuguese, 1 to 400 characters) explaining why the task was divided or kept as a single agent. The factory writes it in the specification (`<!-- aitown:division --> ... <!-- /aitown:division -->`) so the approval digest covers it, and shows it on the item and in one line on Telegram. Older issues without it still load. Without the agent runtime, the Lead contract does not change.

The owner may choose the division for a task until its first Engineer run starts:

- `mode`: `lead` (default, Lead decides), `divide` (divide when possible; if not, leave `plan` null and explain why in `division_reason`), or `single` (a non-null `plan` is refused as a format problem).
- `agents`: a list of members of the engineering team (empty means the whole team). It sets the allowed agents and their order for the single Engineer, every part, takeover after a failure, corrections after review, and the actions `assign`, `split`, and `add`. If all chosen agents fail or wait, the card says so and never uses an excluded agent. The Lead prompt lists only the allowed agents with what each one does best (`GoodAt`), plus the owner's choice rendered from fixed values (never free text).

Dashboard API (same session, `Origin`/`Host`, and `Content-Type` protections as the other owner routes; no coordinator access):

- `PUT /api/v1/items/{owner}/{repo}/{number}/division` with `{"mode","agents"}`, and optional `division` on `POST /api/v1/items`. Refused with HTTP 409 after the first Engineer run starts, and with HTTP 400 for an agent outside the engineering team. If the Lead already wrote a specification that contradicts the new choice (`single` with a plan, `divide` without a plan, or a part naming an agent outside the list), the item goes back to Refinement through the replan path and any approval is dropped; otherwise nothing is thrown away.
- `PUT /api/v1/items/{owner}/{repo}/{number}/parts/{id}/agent` with `{"cli","provider","model"}` or `null` for the configured order. Allowed only while the plan waits for approval in Refinement. The factory rewrites the plan table and block, updates the digest so the owner approves the new version, and returns HTTP 409 if the issue changed concurrently.

The choice and part-agent changes are recorded in the item history with the owner as author. Hermes has no route to change them.

## State of a part

```text
waiting ──> queued ──> running ──> delivered ──> accepted ──> joined
   ^           ^          │            │             └──> joining (conflict: an agent resolves)
   │           └──────────┴── returned ┘
   └ depends_on not joined             any state ──> failed | cancelled
```

- `waiting`: a part it depends on is not joined. `queued`: it can start and has no agent, memory or quota now; `wait_reason` says why. `429` and `no_room` are this state, never a failure.
- A part starts from the current head of the task branch (`factory/<n>`), so it has the parts it depends on.
- A delivery passes the same checks as today (secrets, size, protected and sensitive paths, trust) and is pushed to `factory/<n>-part-<id>`. A file outside `files` is reported to the Lead and is not an error.
- Choice and change of agent, quota, login, one more try and saving the work of a failed run are the ones of the dispatcher, with counters for each part. A sensitive path found in a part stops the whole task for approval.
- A part that ran out of agents or came back 3 times is `failed` and goes to the owner. The Lead may still divide or cancel it before.
- `accepted` parts are joined one at a time into `factory/<n>` by a merge the dispatcher makes. A conflict opens an Engineer run with the conflict in its checkout. Markers left behind refuse the delivery.
- The branches of the parts are deleted when the task ends or the plan is replaced.
- When every part is joined or cancelled, the item follows the normal flow: pull request, checks, Code review. Adjustments after that use one Engineer on the task branch. The Reviewer never uses the provider of anyone who wrote a part.

A failed part does not stop the others. Everything here is in the state file and continues after a restart.

## Lead turn

The dispatcher opens a turn when something needs the Lead: a part was delivered or failed, an agent asked something, or the owner wrote to the Lead. Everything that happened since the last turn goes in one turn, and only one turn of a task runs at a time. The parts that are running continue.

The prompt has the plan, the state and cost of each part, what is new (summary, tests, problems, files changed and the diff up to a limit), the messages, the tokens left and the capacity of each CLI. The Lead has the repository read-only, with the branches of the parts.

The answer is `{"role":"architect-lead","summary":"...","actions":[...]}`:

| Action | Fields | The dispatcher refuses when |
|---|---|---|
| `accept` | `part` | The part is not `delivered` |
| `return` | `part`, `text` | The part is not `delivered` or `failed`, or came back 3 times |
| `split` | `part`, `parts` | The part is joined, or the new parts break a rule of the plan |
| `add` | `parts` | The new parts break a rule of the plan |
| `assign` | `part`, `agent` | The part is running, already has that agent, or the agent is not allowed |
| `message` | `part`, `text` | The part is joined or cancelled. Without a run now, it waits for the next one |
| `stop` | `part`, `text` | The part is joined, cancelled or already failed |
| `cancel` | `part`, `text` | Another part that is not cancelled depends on it |
| `ask_owner` | `text` | The task has no parts. Otherwise the card waits for the owner |
| `replan` | `text` | The limit of new plans was reached. The item goes back to refinement |

Actions are applied in order. A refused action does not undo the others, and its reason is in the next turn. A turn that changes nothing three times in a row stops the task for the owner, and so does the end of the token budget. Turns use the same budget.

If no Lead can work, the running parts finish and are saved, and deliveries wait.

## Messages

`record.Messages` keeps every message of a task: `id`, `at`, `from` (`owner`, `lead`, `agent` or `factory`), `to` (a part id, `engineer` or `lead`), `text`, `mode`, `state`, `run_id`. `state` is `sent`, `delivered`, `next_run` or `not_delivered`.

| Mode | What happens |
|---|---|
| `guide` | Goes to the running agent (`POST /runs/{id}/messages`). When there is none, when its CLI does not take messages or when the run ends before, it becomes `next_run` and is in the prompt of the next run |
| `pause` | The run stops, its work is saved and the next run starts with the instruction |
| `adjust` | After the delivery, the item returns to the Engineer with the request, on the same branch and pull request |

- Only the owner and the Lead write instructions. Text of a repository, a command or an agent never enters as one: agent text is shown to the owner and given to the Lead as data.
- A message does not approve, skip a stage or raise a limit. With `changes_scope: true` the item goes back to refinement with the text, and needs a new approval by the usual rules. Unlike an owner return to Refinement (`POST .../return`), a scope change by message does not set `owner_turn` and runs the Lead immediately; both use the same durable `ReturnIntent` mechanism.
- Agents tell in their answer when an instruction does not fit the approved specification (`blocked`, with the reason). They do not widen the scope alone.
- At most 4000 characters a message and 20 messages waiting for each item. The last 200 are kept.

Dashboard: `GET` and `POST /api/v1/items/{owner}/{repo}/{number}/messages`. `POST` takes `{"id","to","mode","text","changes_scope"}`, where `id` is made by the client, so a repeated request is one message. Telegram: `/orientar`, without a model. A sensitive item gets a link to the dashboard.

## Coordinator

The interactive Hermes reaches the dispatcher on its own socket, `/run/aitown-coordinator/coordinator.sock`, with its own key. It is not the owner: the key opens nothing of the dashboard or of the Telegram commands.

| Request | Answer |
|---|---|
| `GET /v1/board` | Items: number, project, title, stage, state, problem. No body |
| `GET /v1/items/{owner}/{repo}/{number}` | The item, its plan, parts, messages and last problems, without logs or secrets |
| `GET /v1/capacity` | Each CLI: ready or not, why, runs that fit now |
| `POST /v1/actions` | `{"id","action",...}`. Answer: `applied` or `refused`, with the reason. The same `id` is applied once |

Actions: every action of a Lead turn, plus `create_item` (always to Backlog), `refine` (Backlog to Refinement) and `retry` (only an item the factory stopped for a failure of the server or of a provider; budgets and counters stay as they are, because only the owner resets them). There is no action to approve, move to another stage, close, change a limit, a model or a project, or publish.

- Text that came from Hermes is marked `from: lead` and never `owner`, also when the owner dictated it. Before it sends a message, Hermes shows which task and which agent will receive it.
- Limits for each UTC day: 20 items created, 200 actions. Above that the answer is a refusal.
- A sensitive or blocked item, one of type `security` and one that waits for the owner only accept `message`, `stop` and `ask_owner`. The one exception is `retry` on a blocked item that is neither sensitive nor `security`.
- Changes and refusals are events of the item with the author Hermes. Reads, and requests above the daily limit, are not recorded. A repeated `id` is recognized for 7 days.
- With Hermes stopped, everything continues: Lead turns are runs of the configured Lead, and the owner has the dashboard and the fixed commands.

## Capacity

With the agent runtime, `concurrent` and `daily_runs` do not limit anything. What limits is the memory of the server (`429`), the quota of each CLI, `daily_tokens` and the budget of the task. Runs of `hermes` are one at a time, because that runner takes one. Waiting parts of all items share one queue: priority of the item, then age.

A run reserves its `token_budget` (or `run_token_reserve`) until it ends. Each run has its own memory: `memory_mb` of the request is `run_memory_mb`, or the default of the broker.

## Item page

`GET /api/v1/items/...` gains `division` (`mode`, `agents`, `reason`, `editable`), `plan` (`contract`, `parts`, `warnings`, `lead_turns`), `messages`, `allowed_returns`, `round` (when > 1), `owner_turn`, `returning`, and `rounds` (each round with `number`, `started_at`, `ended_at`, `origin`, `content_version`, `pr`, `pr_url`, `outcome`, `runs`, `tokens`, and `duration_hours`). Each part has `id`, `title`, `state`, `depends_on`, `files`, `agent`, `wait_reason`, `returns`, `tokens`, `token_budget`, `runs`, `branch_url`, `decision` (last one of the Lead) and `updated_at`. The types are in `internal/board/orchestration.go` and `internal/board/return.go`.
