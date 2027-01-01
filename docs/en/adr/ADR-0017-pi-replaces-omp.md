# ADR-0017 — pi replaces omp

**Status** Accepted.

## Context

[ADR-0016](ADR-0016-agent-clis-and-coordinator.md) runs the factory's API-key models (Z.AI, MiniMax, Kilo) through `omp`. [pi](https://github.com/earendil-works/pi) does the same job: it is MIT licensed, runs the same providers, has a documented RPC mode and MCP built in, and is much smaller (a 124 MB binary instead of 394 MB; a 330 MB image instead of 969 MB).

## Decision

- pi takes the place of `omp` everywhere: the connector, the image, the gateway, the role orders, the dashboard and the command line. There is no alias.
- The connector speaks pi's own RPC protocol (`pi --mode rpc`). There is no ACP adapter. The ACP connector stays for `agy`.
- The role orders and the default models do not change. Z.AI is reached through the Coding Plan endpoint, the one Hermes uses, because pi knows the context window and limits of each model there.
- pi has no permission prompts. It starts with the sandbox tools only, and an extension shipped in the image blocks any other tool.
- State saved with `omp` is read as `pi`. The history keeps the name of the agent that did each run. An upgrade removes what `omp` left on the server, and the operator types no key again.

## Consequences

- pi was measured with a fake model only. The check with the real keys is pending.
- A tool result over 20 KB reaches the model with its middle removed. The agent is told to ask for less.
- A model that pi's catalog does not list is refused for Z.AI and MiniMax until pi is updated.
