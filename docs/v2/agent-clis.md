# Agent CLIs: interfaces, measurements and terms

What the proof of [ADR-0016](../en/adr/ADR-0016-agent-clis-and-coordinator.md) found, for whoever builds the runtime. The program that produced it is throwaway and stays on the branch `daviholandas/v2-agent-cli-proof` (`proof/agent-clis/`).

`omp`, which the proof also measured, was replaced by pi ([ADR-0017](../en/adr/ADR-0017-pi-replaces-omp.md)); the pi column and its numbers come from later runs, described below.

## Interfaces

| | Claude Code 2.1.358 | Codex 0.180.0 | pi 1.12.0 | `agy` 1.6.7 |
|---|---|---|---|---|
| Start | `claude -p --input-format stream-json --output-format stream-json` | `codex app-server --listen stdio://` (JSON-RPC without the `jsonrpc` field) | `pi --mode rpc` (JSON lines) | `agy acp` |
| Own tools off | `--restricted --setting-sources "" --tools "" --strict-mcp-config` | `-c` overrides: shell, web search, goals, multi-agent and apps off | `--no-builtin-tools --tools 'mcp__sandbox__*'` and the guard extension of the image | Not proven |
| Sandbox tools | MCP over stdio | Dynamic tools of `thread/start`: the tools of an MCP server are not callable by the model | MCP over stdio, declared directly as `mcp__sandbox__<tool>` | MCP over HTTP only: a stdio server makes it exit |
| Message during a turn | `user` message with `priority: "next"`, a `uuid` and `origin.kind: "human"` | `turn/steer` | `steer` | Not proven |
| Cancel, and how the turn ends | Interrupt: `error_during_execution` | `turn/interrupt`: `interrupted` | `clear_queue`, then `abort`: `agent_settled` | Not proven |

What the runtime must handle:

- **MCP handshake.** Claude Code opens with `server/discover`, the others with `initialize`. The tool server answers both.
- **Cancel does not stop the command.** The process group of the command inside the sandbox must be killed too.
- **Quota.** Claude Code retries HTTP 429 up to ten times and the turn stays open. Watch the `api_retry` events and stop the agent.
- **Questions.** Codex keeps `message_user`, which only asks the owner something. The factory has to answer it.
- **Finishing is not delivering.** Asked to answer only with a JSON object, Claude Code sometimes wrote text around it. The factory extracts the format of the role and checks the result itself.
- **Hosts.** Claude Code needed no host outside its allowlist. pi with `PI_OFFLINE=1` makes no request besides the model calls.
- **pi fails open.** When the MCP server does not start, pi goes on without tools and only sends a notification. The connector ends the run as `infra`.
- **Large tool results.** pi keeps 20 KB of an MCP result (start and end) and saves the rest in a file the agent cannot read.

## Measurements

Real runs of 2026-12-31, on a workstation, with a small Python sample:

| | Claude Code |
|---|---|
| Session with the four sandbox tools | 7 s |
| Message read during the turn | Yes |
| Cancel leaves no command running | Yes |
| Failing tests fixed | 6 s, 5 turns |
| All checks | 34 s, 16 turns |

Memory of a short session with the fake model: Claude Code 30 MiB of its own and about 140 MiB of the process with its program file; Codex about 60 MiB of the process. Long sessions were not measured, so each run needs its own limit.

Not measured: a long task, a takeover after a real quota error, tokens compared with the Hermes runner, everything of `agy` after `initialize`, and any CLI under gVisor.

### pi

Measured on 2027-01-01 on a workstation, with the program of the release, a fake model provider and no network to any real provider. In the image, in containers without network: a run through each of the three providers, a message during a turn, a cancel that leaves no command running, two sessions at once, a forced call of another tool (blocked), a missing guard or sandbox tool (refused), a model pi does not have (refused), a quota, a login, a server and an unknown model error, a dead process, and a repository with hostile `.pi` configuration that had no effect.

Memory of one process after 20 tool calls: about 84 MiB of its own, 138 MiB of peak resident memory with its program file, 117 MiB of peak for the container. Image: 330 MB (95 MB compressed).

**Pending:** a check with the real keys, so that the endpoints, the model names and the error texts of the three providers are confirmed, and a run under gVisor.

## Terms

Read on 2026-12-31. They are checked again when a provider changes them.

| CLI | What the provider says | How the factory follows it |
|---|---|---|
| [Claude Code](https://code.claude.com/docs/en/legal-and-compliance) | The user may sign in to the unmodified program with their own subscription. Nobody may collect or route that login. | The login stays in the place of Claude Code and no other tool uses it. |
| [Codex](https://learn.chatgpt.com/docs/non-interactive-mode) | A ChatGPT account works in automation, on trusted machines and not for public repositories. API keys are the recommended default. | Codex does not run on public repositories with this login. |
| [`agy`](https://antigravity.google/terms) | Headless and ACP use of the unmodified program is permitted. Using its login in another tool may suspend Antigravity access. | The login never leaves `agy`. |
| [pi](https://github.com/earendil-works/pi/blob/main/LICENSE) | MIT licensed program; no account. The terms of each model provider apply to its key. | It runs on model API keys held by the credential gateway, never on the Claude login. |
