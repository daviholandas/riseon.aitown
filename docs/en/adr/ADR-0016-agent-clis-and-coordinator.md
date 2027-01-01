# ADR-0016 — Agent CLIs coordinated by Hermes

> Since [ADR-0017](ADR-0017-pi-replaces-omp.md), pi takes the place of `omp` in this decision.

**Status** Accepted. The proof in [#139](https://github.com/daviholandas/riseon.aitown/issues/139) was accepted by the owner on 2026-12-31, with the limits below.

## Context

Every role runs today inside Hermes, one short run at a time. The owner can stop a run but cannot talk to it. A provider failure, a server failure and a failing test look alike, and most of them end on the owner's workstation.

The development flow itself works and does not change: Backlog → Refinement → Ready → In progress → Code review → Pull request → Staging → Done.

## Decision

### Hermes asks, the factory applies

Hermes is the Lead and the coordinator. It talks to the owner through Telegram and the dashboard, refines items, writes specifications and asks for agents to be started, guided or stopped.

The dispatcher applies the requests with fixed rules and no model. Only it changes stages, requires approvals, opens agents, sandboxes and pull requests, and controls quota, limits and production. The factory keeps working when Hermes is down.

### One CLI for each role

| Role | First | Fallback |
|---|---|---|
| Lead and coordinator | Hermes with GLM | Hermes with MiniMax |
| Engineer | Claude Code | Codex, then `omp` |
| Reviewer, read-only | `agy` | `omp`, then Codex |
| Housekeeper | `omp` | Codex |

This is the starting configuration. The owner changes it on the Agentes screen. The Reviewer never uses the same provider as the agent that wrote the change.

One contract covers every CLI: start, follow, send a message, cancel and final result. A connector translates it to the interface of each program: ACP for `omp` and `agy`, and the structured interfaces of Claude Code and Codex.

### The factory decides who acts on a failure

| Type | First to act |
|---|---|
| Infrastructure | Housekeeper |
| Provider | Factory, by changing the agent |
| Task | Agent, then the Lead |
| Decision | Owner |

When an agent is replaced, the conversation does not move. The next one receives the branch with the saved work, the specification, a summary and the last test result.

### The Lead orchestrates, the agents execute

Decided by the owner on 2027-01-01. It replaces the first version of this section, which limited a task to two agents writing and two reading.

The Lead works as a technical lead does: it fixes the contract between the parts, divides the work, starts the agents, follows them, reviews what each one delivers, sends it back or divides it again when it is not good, and joins the result. The number of agents is the Lead's choice for each task. A small task is the same flow with one agent.

- The owner sees the plan and accepts it with the approval of the task. Changing the plan inside the approved scope needs no new approval.
- There is no fixed number of agents. What runs at the same time depends on the free memory of the server and on the quota of each CLI. The other parts wait in a queue, and the dashboard says why.
- Agents do not start other agents. Only the Lead asks, and the dispatcher applies.
- The task has one token budget, and the owner decides when it ends.
- The joined result goes through the normal checks, Code review and pull request.

### The factory gets the larger server

`bright` moves to the 4 vCPU and 16 GB server, and `handover` to the 2 vCPU and 8 GB one. The names follow the role.

## Security rules

- Each CLI runs unmodified, isolated, with only its own login and access to its own provider. A login is never copied to another tool. The Claude login leaves Hermes.
- Project files and commands stay in the gVisor sandbox, without credentials. A CLI whose own tools cannot be turned off or confined does not work with project code.
- Only the sandbox broker uses `docker.sock`.
- Only the owner and the Lead send instructions to a running agent, and each message shows its author. The Lead stays inside the approved scope. Repository text and command output never enter that channel.
- A message or a request from Hermes never counts as an approval.

## Result of the proof

| CLI | Result | What was run |
|---|---|---|
| Claude Code 2.1.358 | Approved | Every check, with a real login |
| `omp` 19.9.1 | Approved | Every check, with GLM through the credential gateway |
| Codex 0.180.0 | Approved with limits | Every check and the takeover, with a fake model only |
| `agy` 1.6.7 | Not approved yet | It opens no session without a login |

The owner accepted real runs of Claude Code and `omp` as enough to start the runtime. Three rules follow:

- A CLI receives work only after its own check passes with its real login on the server. This is how Codex and `agy` enter.
- Until `agy` passes, `omp` is the first Reviewer. The Reviewer still never uses the provider of the agent that wrote the change.
- A hostile repository did not reach a login in Claude Code, Codex or `omp`. These cases become automated tests of the runtime, which also repeats them under gVisor: the proof ran in plain Docker.

A takeover after a real quota error and the cost of a task compared with the Hermes runner were not measured. Interfaces, measurements and terms are in [agent-clis.md](../../v2/agent-clis.md).

## Consequences

- The board, dispatcher, sandboxes, credential gateway and GitHub integration are kept. The Hermes one-shot runner is replaced after the new runtime passes the same tests.
- CLI logins cannot be hidden behind the credential gateway as API keys are, because the original programs hold them. This is a new risk that isolation must cover, and the proof tests it with hostile repositories.
- Subscriptions have quotas, and providers may restrict automated use. Every role has a fallback, and the terms are checked again in the proof.
- There are more programs to pin, verify and update, and more memory in use.
- Products have less room on the smaller server and need their own limits.

## Alternatives

- **Keep everything inside Hermes.** Simpler, but one failure stops every role, and the owner cannot talk to the agent that is working.
- **Let Hermes control the flow.** Rejected: a wrong or manipulated model could skip a stage or an approval.
- **Let the model control the stages too.** Rejected: the Lead plans and coordinates the work inside a task, but the stages of the flow are fixed and applied by code.
- **Install Orca on the server.** Its model of one connector per CLI is the reference here, but it is a workstation tool and does not provide the factory's approvals and isolation.

## Order

1. [Stable base and server swap](https://github.com/daviholandas/riseon.aitown/milestone/1)
2. [Agents as CLIs](https://github.com/daviholandas/riseon.aitown/milestone/2)
3. [Housekeeper](https://github.com/daviholandas/riseon.aitown/milestone/3)
4. [Delivery and cost](https://github.com/daviholandas/riseon.aitown/milestone/4)

This changes the machine assignment of [ADR-0015](ADR-0015-factory-v2.md). The rest of that decision stays in force.
