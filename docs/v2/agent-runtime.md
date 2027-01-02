# Agent runtime

How the factory opens one agent CLI for each run ([ADR-0016](../en/adr/ADR-0016-agent-clis-and-coordinator.md)). The interfaces of each program, and what was measured, are in [agent-clis.md](agent-clis.md).

## Parts

```text
dispatcher ──unix──> agent-runtime ──unix──> agent-claude   (Claude Code + its login)
                          │        ──unix──> agent-codex    (Codex + its login)
                          │        ──unix──> agent-pi       (pi, keys in its gateway)
                          │        ──unix──> agent-agy      (agy + its login)
                          └─unix──> sandbox-broker ──> gVisor sandbox of the run
```

| Part | Has | Does not have |
|---|---|---|
| `agent-runtime` | The run, its time and token limits, its history and the sandbox tools | Network, logins, `docker.sock`, project files |
| `agent-<cli>` | One unmodified CLI, its own login and `agent-host` | The broker, project files, the dispatcher, another login |
| `agent-<cli>` network | An internal network with its own egress proxy and the hosts of its provider. pi has its own credential gateway instead | A route to another agent or to the internet |

The code is in `internal/agentrt` (contract and runtime), `internal/agentrt/connector/<cli>` (one connector each) and `internal/agenthost` (host). `internal/agentrt/contract.go` is the contract between them.

## A run

1. The dispatcher asks for a run with a role, one CLI, one model and the prompt.
2. The runtime creates the sandbox, and confirms gVisor and, for a read-only role, the read-only mount. Without that it refuses the run.
3. The host starts the CLI in an empty directory. The CLI has no tools of its own: it only has the sandbox tools, which travel back to the runtime.
4. The runtime follows the events, and ends the run on a limit, silence or a loop.
5. The answer must contain the JSON object of the role. When it does not, the runtime asks once more in the same session.
6. The sandbox is removed before the run ends. A sandbox that cannot be confirmed as removed makes the run fail.

One run uses one CLI and one model. Changing the agent is a new run, and only the dispatcher decides it.

## Runtime API

HTTP on `/run/agent-runtime/runtime.sock`, for the dispatcher only. Runs, receipts and traces keep the format of the Hermes runner.

| Request | Body | Answer |
|---|---|---|
| `POST /runs` | `id`, `role`, `cli`, `model`, `prompt`, `token_limit`, `timeout_seconds`, `memory_mb` | `202` with the receipt. The same request again returns the same run. `409` for another request with that id, `429` when nothing more fits now |
| `GET /runs/{id}` | | Receipt |
| `DELETE /runs/{id}` | | Stops the run and returns the receipt |
| `GET /runs/{id}/trace` | | `live`, `available`, `truncated`, `steps`, `diagnostics` |
| `POST /runs/{id}/messages` | `id`, `from` (`owner` or `lead`), `text` | `202` with the message. The same id is delivered once |
| `GET /runs/{id}/messages` | | `messages`: `id`, `state` (`sent`, `delivered`, `not_delivered`), `at` |
| `GET /clis` | | `clis`: `cli`, `version`, `available`, `signed_in`, `expires_at`, `checked_at`, `check_ok`, `check_error`, `models`, `running`, `max_runs` |
| `POST /clis/{cli}/check` | `model` | Runs one short task with the real login and returns the same object as `GET /clis` |
| `GET /healthz` | | `200` |

The receipt is the one of `internal/dispatch/runner.go`, plus `cli`. `failure_kind` is `quota`, `login`, `provider`, `agent` or `infra`, with `retry_at` when the CLI says when the quota returns. `stop_reason` is `token_limit`, `timeout`, `out_of_memory`, `silent`, `loop`, `no_delivery` or `no_room`. `no_room` means that the server was full after the request had been accepted: it is treated like `429`. agy reports tokens only at the end of a turn, so `token_limit` acts there at the end of the turn (pi reports them after each model call); `timeout_seconds` bounds the turn itself.

A CLI receives work only when `check_ok` is true: at least one check of the version in use passed, with any model. A check that fails with one model does not take away a CLI that passed with another. `models` lists the result of each model (`model`, `ok`, `checked_at`, `error`), and the answer of a check is about the model that was asked.

The login state is read in the background and kept for a short time, because asking a CLI means starting it. `GET /clis` always answers at once with the last known state.

## Many agents at the same time

A task may have any number of agents ([ADR-0016](../en/adr/ADR-0016-agent-clis-and-coordinator.md)). The runtime does not know about tasks or plans: for it, they are independent runs.

- Each run has its own sandbox, working directory, process and project copy (`/workspaces/<run id>`), also when two runs use the same CLI.
- The Lead decides how many agents a task has and which ones start together. Nobody sets a number of agents in the configuration.
- The factory only says what fits now. `max_runs` of each CLI is calculated from the memory of the server at installation, and the broker refuses a sandbox that does not fit in the free memory. The Lead sees this capacity when it plans.
- `429` means "later", not a failure. The dispatcher keeps the run in its queue and shows the reason.

## Host protocol

One connection to `/run/agent/host.sock` is one process. Both sides send one JSON object per line.

| Direction | Object |
|---|---|
| Runtime → host | `{"type":"start","run_id","args","env","files","mcp"}`: first line. `args` may contain `{{mcp}}`, which the host replaces by the endpoint, in `args` and in the content of `files` |
| Runtime → host | `{"type":"login"}`: first line of a login query; answered by `{"type":"login","signed_in","expires_at","version"}` |
| Runtime → host | `{"type":"stdin","data"}`, `{"type":"mcp","conn","data"}`, `{"type":"kill"}` |
| Host → runtime | `{"type":"started","mcp","work_dir"}`, `{"type":"stdout","data"}`, `{"type":"stderr","data"}`, `{"type":"mcp","conn","data"}`, `{"type":"exit","code"}`, `{"type":"error","message"}` |

- `data` of `stdin`, `stdout` and `stderr` is a string with one line, without the newline. `data` of `mcp` is the JSON-RPC message itself. `conn` is a string chosen by the host, and a reply uses the `conn` of its request. `files` are in base64.
- The context of a launch limits only the start. After that the process lives until it ends, is killed or the connection closes.
- The program is fixed by the image. The runtime only gives arguments, and the host refuses any variable outside its allowlist.
- Closing the connection kills the process group and removes the working directory.
- The login stays in the volume of the container. No message of the protocol can carry it.

## Boundaries

The container of a CLI is the security boundary, not each process inside it. All runs of that CLI share one login by design, so a separate user for each run would not protect what matters most there.

- Only the unmodified CLI runs in the container. It has no tools of its own, and no command of a project or an agent runs there: those run in the gVisor sandbox of the run.
- Inside the container, runs are kept apart so that they do not mix: own directory, own endpoint and own temporary files. The host gives no capability or extra privilege for that.
- A stdio endpoint accepts only a process that descends from the CLI of its own run. The host checks the process id of the peer. An HTTP endpoint has a random path and listens only on the loopback.
- **agy is off until it is approved.** It has tools of its own that read files without asking, and its login is a file of the same user. They are kept out in layers: the image ships an agent with no built-in tool and a settings file that denies file, terminal and web access, which `agent-host` restores before each run; the repository never enters its container; the connector refuses every permission request outside the sandbox server and ends the run, as a failure of the agent, on any such tool call in the stream; the first prompt waits for the sandbox tools. What is left and the measurements are in [agent-clis.md](agent-clis.md#agy). The runtime registers it always, so that it can be signed in to and checked, and gives it a run only with `AITOWN_AGENT_AGY_APPROVED=1`; until then `GET /clis` shows it as not available.
- **Accepted risk:** a CLI with a flaw that lets somebody take it over could reach the other runs of the same CLI, and its login. It could not reach another CLI, another login, the broker or the dispatcher.

## pi

The connector (`internal/agentrt/connector/pi`) runs `pi --mode rpc` ([ADR-0017](../en/adr/ADR-0017-pi-replaces-omp.md)). Each run gets its own HOME and configuration directory with the provider of its model (pointing at the pi gateway, with a placeholder key), the sandbox MCP server and its settings. Built-in tools, extensions of the project, skills, prompt templates and context files are off; only the guard extension of the image is loaded, and it blocks every tool that is not a sandbox tool. The run fails as `infra` when the guard or the sandbox tools are missing, because pi would go on without them.

## Changing the agent

| `failure_kind` | The dispatcher |
|---|---|
| `quota`, `login`, `provider` | Changes the agent at once and tells the owner |
| `agent` | Tries once more with the same agent, then changes |
| `infra` | Does not change the agent: if the stop remains, the [Housekeeper](housekeeper.md) investigates |
