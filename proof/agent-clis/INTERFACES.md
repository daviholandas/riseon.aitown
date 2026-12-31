# What the four programs really are

The list of the task was a guess. This is what the programs answered, and what
the factory has to keep. Everything here was measured with the fake provider on
this host, on the versions of the table in [README.md](README.md).

## 1. The stream formats

| CLI | Format | What the driver sends | What comes back |
|---|---|---|---|
| Claude Code | `claude -p --input-format stream-json --output-format stream-json` | One JSON object per line: `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"…"}]},"session_id":"…","uuid":"…","priority":"next","origin":{"kind":"human"}}` | One JSON object per line: `system`, `assistant`, `user`, `result` |
| Codex | `codex app-server --listen stdio://`, JSON-RPC 2.0 over stdio **without the `jsonrpc` field** | `initialize`, `initialized`, `thread/start`, `turn/start`, `turn/steer`, `turn/interrupt` | `thread/started`, `turn/started`, `item/started`, `item/completed`, `turn/completed`, `thread/tokenUsage/updated` |
| omp | `omp acp` (ACP over stdio; GLM on Z.AI via credential gateway in real mode, `--approval-mode=always-ask`) | `initialize`, `session/new`, `session/prompt`, `session/cancel`, `session/request_permission` | `session/update` with the chunks of the answer, `session/request_permission` |
| agy | `agy acp`, ACP 1 over stdio | The same as omp | The same as omp |

Two details of the Claude Code format that the factory needs:

- the message of the owner carries a `uuid` and a `priority`. With
  `priority: "next"` the CLI reads it **in the same turn**, as soon as the tool
  calls it is running finish; with the default priority it reads it only at the
  end of the turn.
- `origin: {"kind": "human"}` marks the message as coming from the owner. A
  message without it is treated as the output of a tool.

The Codex stream has no `jsonrpc` field: a client that sends `"jsonrpc":"2.0"`
is answered with an error. Its `turn/steer` is the way to send a message to a
running turn.

## 2. Codex takes dynamic tools, not MCP

Codex 0.180.0 does not expose the tools of an MCP server in a way the model
can call. The tools of a server reach the model as a **namespace**
(`mcp__sandbox`), and a direct call to one of them is answered with
`unsupported call: …`.

The driver therefore hands the four sandbox tools to Codex as **dynamic tools**
of `thread/start`:

```json
{"thread/start": {"cwd": "/home/agent", "dynamicTools": [
  {"type": "function", "name": "mcp__sandbox__sandbox_read_file",
   "description": "…", "inputSchema": {…}}
]}}
```

Codex then asks the driver to run them, with `item/tool/call`, and the driver
answers with the result of the tool. No MCP server and no bridge run inside
the container of Codex.

The three other programs take the MCP server of the sandbox over stdio, given
to them in the configuration (`--mcp-config` for Claude Code, `mcpServers` in
`session/new` for the ACP programs).

## 3. The MCP handshake changed

| Client | What it sends first | What the tool server of the proof answers |
|---|---|---|
| Claude Code 2.1.358 | `server/discover` (the stateless protocol of MCP 2026-07-28), then `tools/list` and `tools/call` with no `initialize` | `server/discover`, `initialize`, `tools/list` and `tools/call` |
| Codex 0.180.0 | `initialize` (it answers `server/discover` with an error) | `initialize` |
| omp 19.9.1 | `initialize` | `initialize` |
| agy 1.6.7 | `initialize` | `initialize` |

The tool server of the proof answers the four methods, so it works with a
client of either protocol. A server that only answers `initialize` does not
work with Claude Code 2.1.358, and a server that only answers
`server/discover` does not work with the others.

## 4. agy takes MCP over HTTP only

`agy acp` answers `initialize` with:

```json
{"agentCapabilities": {"mcpCapabilities": {"http": true}}}
```

and there is no `stdio` in it. A server of MCP over stdio in `session/new`
makes the process **exit**: the proof found that while building it. The
connector sends the server of the sandbox over HTTP instead:

```json
{"session/new": {"mcpServers": [{"name": "sandbox",
  "http": {"url": "http://…/mcp", "headers": []}}]}}
```

In the factory, the sandbox broker has to serve MCP over HTTP to agy.

## 5. Claude Code retries the quota error

When the provider answers HTTP 429, Claude Code **retries it by itself** (ten
times, with a backoff). The factory cannot tell "the agent is thinking" from
"the agent is being rate limited" by waiting: the turn stays open and no
answer comes.

The proof watches the stream of the CLI for the retry events
(`api_retry`), and stops the agent itself when the retries pile up. That is
how the takeover of the proof stops the first agent in the "quota" case, and
it is what the factory has to do with the real provider too.

The other two programs do not retry a quota error in the same way: Codex ends
the turn with `interrupted` when the factory interrupts it, and the ACP
programs end it with `cancelled`.

## The messages that reach a running turn

| CLI | The way to send a message to a running turn | What the proof measured |
|---|---|---|
| Claude Code | A `user` message of the stream with `priority: "next"` and a `uuid` | The message reached the model **1 request later**, before the end of the turn |
| Codex | `turn/steer` | The message reached the model **1 request later**, before the end of the turn |
| omp | The extension `_session/steering`, with `{"sessionId":…, "prompt":[{"type":"text","text":…}]}` | The message reached the model **1 request later**, before the end of the turn |

omp advertises the extension in its `initialize` answer, with
`_meta: {"steering": {"supported": true}}`. A plain `session/prompt` during a
turn **cancels** the turn instead of steering it.

A CLI that only takes the message at the end of the turn would need the
factory to stop the agent and start it again with the message. None of the
three does that: all of them read the message in the turn.

## The cancel

| CLI | How the factory stops it | How the turn ends |
|---|---|---|
| Claude Code | The interrupt of the stream | `error_during_execution` |
| Codex | `turn/interrupt` | `interrupted` |
| omp | `session/cancel` | `cancelled` |

A cancel that stops the turn of the CLI is not enough: the command the agent
started in the sandbox keeps running. The proof had to kill the **process
group** of the command inside the sandbox, not the client that asked for it.
