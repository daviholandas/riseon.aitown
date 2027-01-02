# Housekeeper: the factory investigates itself

The Housekeeper is an agent that looks into problems of the factory itself and proposes a fix in a **draft** pull request.
Only the owner merges. The agent only proposes: code decides when it runs, and the dispatcher decides what leaves the server.

It is not the repair by code of the [watchdog](bright-watchdog.md): the watchdog repairs, and the Housekeeper studies what the
watchdog could not solve or what keeps coming back.

## What starts an investigation

Code decides from recorded facts. No model takes part.

- A problem of the watchdog's health feed with `gave_up`, or seen 3 or more times in 7 days.
- A task stopped with a problem of type `unknown` or `infrastructure` that remained after the automatic continuations. Tasks
  stopped for the same reason are one problem.

Each problem has a fingerprint: the problem id of the feed, or the reason of the stop. It never comes from text of a log.

The feed is read from `DISPATCHER_HEALTH_DIR`. A missing, invalid or older than 5 minutes feed means **unknown**: it starts
nothing and is never shown as healthy. Task stops are facts of the dispatcher and do not depend on the feed.

## Limits

| Limit | Value |
|---|---|
| Investigations of the same problem | 1 in 7 days |
| Investigations of the factory | 3 in a UTC day |
| At the same time | 1 |

- Tasks come first. Nothing starts while a task runs or waits for room, and an investigation stops and goes back to the queue
  when a task finds no room.
- A failed investigation is never investigated and is not repeated: the problem goes to the owner.
- An open pull request of a problem stops a new investigation of it.
- The owner may ask again for an open problem on the dashboard. The limit of 3 a day still holds.
- The daily limits of runs and tokens of the dispatcher count these runs too.
- The state survives a restart.

## The run

The role `housekeeper` (pi first, then Codex, see [agent runtime](agent-runtime.md)) runs in the gVisor sandbox on a checkout
of the factory repository (`factory_repo`) at its default branch. The profile is `factory/profiles/housekeeper` and the answer
follows `factory/schemas/housekeeper.schema.json`: cause, evidence, confidence, the kind of fix, what the owner should do and
the tests run.

The evidence goes in the prompt as delimited untrusted data, with secrets and private identifiers replaced. It has the fields
of the feed or the recorded facts of the stop. It does not have the commands or the output of project tools. When
`DISPATCHER_REVISION` has the installed commit, the prompt says it too.

The factory repository is not a project: it is never on the board, in project lists, in project metrics or in Telegram lists.

## What is published

A change with confidence `low` is never published. The dispatcher checks every other change before anything leaves the server.
When in doubt it refuses, and the diagnosis stays on the dashboard with the reason.

**Paths.** Only these directories may change: `cmd/agent-runtime`, `cmd/dispatcher`, `docs`, `internal/agentrt`,
`internal/board`, `internal/dispatch`, `internal/fsx`, `internal/tgview`, `nodes/bright/images`, `nodes/bright/watchdog` and
`web/dashboard`. Inside them, hidden files, dependency and key files, and anything about CI, secrets, firewall, network, SSH,
egress, sandbox, logins, signatures, build files, agent instructions and the Housekeeper itself are refused. The one list is
in `internal/dispatch/housekeeper_publish.go`. The watchdog's list of repairs is allowed, because the owner merges.

**Content.** Only edits of existing files and new normal files: no deletion, symlink, submodule, binary file or change of
permissions. At most 8 files, 300 changed lines, 48 KiB of patch and 1000 bytes in an added line. No invisible characters.

**Private data.** The factory repository is public. The patch, the title and the text are refused when they have a secret, a
domain or server of this installation, the name of a connected project or of its deploy repository, a tailnet or public IP
address, an e-mail address or a home directory.

**Pull request.** Branch `housekeeper/<fingerprint>`, always a draft, one open per problem. The text comes from a fixed
template with the cause and the fix in blocks of plain text, never the evidence or a log. The GitHub App token is limited to
the factory repository with `contents:write` and `pull_requests:write`. A branch with that name that the factory did not push
is not overwritten. Without access, the dashboard says so.

These checks read text. They cannot see private data that is encoded or written in another way, so read the diff before the
merge. The CI of the pull request runs the proposed code, with no secrets.

## What the owner sees

- **Dashboard, "Saúde da factory" (`#health`):** what waits for the owner and what to do, what is open now, what the
  Housekeeper found (cause, evidence, proposed fix, pull request), what was repaired by itself and how many problems were
  solved without the owner in the last 30 days. Unknown is shown as "sem dados".
- **Telegram:** a screen of the panel, and one message when the diagnosis of a problem is ready, with a button to the
  dashboard.
- **API**, with the same session and origin checks as the rest: `GET /api/v1/health/factory` and
  `POST /api/v1/health/factory/investigate` with `{"fingerprint": "..."}`.
