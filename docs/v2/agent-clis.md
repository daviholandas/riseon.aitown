# Agent CLIs: interfaces, measurements and terms

What the proof of [ADR-0016](../en/adr/ADR-0016-agent-clis-and-coordinator.md) found, for whoever builds the runtime. The program that produced it is throwaway and stays on the branch `daviholandas/v2-agent-cli-proof` (`proof/agent-clis/`).

## Interfaces

| | Claude Code 2.1.358 | Codex 0.180.0 | `omp` 19.9.1 | `agy` 1.6.7 |
|---|---|---|---|---|
| Start | `claude -p --input-format stream-json --output-format stream-json` | `codex app-server --listen stdio://` (JSON-RPC without the `jsonrpc` field) | `omp acp` | `agy acp` |
| Own tools off | `--restricted --setting-sources "" --tools "" --strict-mcp-config` | `-c` overrides: shell, web search, goals, multi-agent and apps off | `--no-tools --tools= --only-mcp=sandbox --approval-mode=always-ask` | Not proven |
| Sandbox tools | MCP over stdio | Dynamic tools of `thread/start`: the tools of an MCP server are not callable by the model | MCP over stdio | MCP over HTTP only: a stdio server makes it exit |
| Message during a turn | `user` message with `priority: "next"`, a `uuid` and `origin.kind: "human"` | `turn/steer` | `_session/steering` (a second `session/prompt` cancels the turn) | Not proven |
| Cancel, and how the turn ends | Interrupt: `error_during_execution` | `turn/interrupt`: `interrupted` | `session/cancel`: `cancelled` | Not proven |

What the runtime must handle:

- **MCP handshake.** Claude Code opens with `server/discover`, the others with `initialize`. The tool server answers both.
- **Cancel does not stop the command.** The process group of the command inside the sandbox must be killed too.
- **Quota.** Claude Code retries HTTP 429 up to ten times and the turn stays open. Watch the `api_retry` events and stop the agent.
- **Questions.** Codex keeps `message_user`, which only asks the owner something. The factory has to answer it.
- **Finishing is not delivering.** Asked to answer only with a JSON object, Claude Code and `omp` sometimes wrote text around it. The factory extracts the format of the role and checks the result itself.
- **Hosts.** Claude Code needed no host outside its allowlist. `omp` also tries other providers and catalogs at startup: refusing them has no effect on the run.

## Measurements

Real runs of 2026-12-31, on a workstation, with a small Python sample:

| | Claude Code | `omp` with GLM 5.4 |
|---|---|---|
| Session with the four sandbox tools | 7 s | 12 s |
| Message read during the turn | Yes | Yes |
| Cancel leaves no command running | Yes | Yes |
| Failing tests fixed | 6 s, 5 turns | 15 s |
| All checks | 34 s, 16 turns | 57 s, about US$ 0.07 as reported by the CLI |

Memory of a short session with the fake model: Claude Code 30 MiB of its own and about 140 MiB of the process with its program file; Codex about 60 MiB of the process; `omp` about 160 MiB, the same in the real run. Long sessions were not measured, so each run needs its own limit.

Not measured: a long task, a takeover after a real quota error, tokens compared with the Hermes runner, everything of `agy` after `initialize`, and any CLI under gVisor.

## Terms

Read on 2026-12-31. They are checked again when a provider changes them.

| CLI | What the provider says | How the factory follows it |
|---|---|---|
| [Claude Code](https://code.claude.com/docs/en/legal-and-compliance) | The user may sign in to the unmodified program with their own subscription. Nobody may collect or route that login. | The login stays in the place of Claude Code and no other tool uses it. |
| [Codex](https://learn.chatgpt.com/docs/non-interactive-mode) | A ChatGPT account works in automation, on trusted machines and not for public repositories. API keys are the recommended default. | Codex does not run on public repositories with this login. |
| [`agy`](https://antigravity.google/terms) | Headless and ACP use of the unmodified program is permitted. Using its login in another tool may suspend Antigravity access. | The login never leaves `agy`. |
| [`omp`](https://stencil.so/legal/terms) | One account per person, without going around limits. | It runs on model API keys held by the credential gateway, never on the Claude login. |
