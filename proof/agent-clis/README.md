# Proof of the agent CLIs (#139)

**Real mode is temporarily disabled.** Its checks and credential isolation are incomplete; the commands below do not yet provide a usable owner run. Do not sign in yet.


Throwaway proof of the riskiest part of
[ADR-0016](../../docs/en/adr/ADR-0016-agent-clis-and-coordinator.md): the
original programs run unmodified on a server, they cannot reach a login they do
not own, the factory can talk to them while they work, and one can take over
from another.

Nothing here is product code. It lives in `proof/agent-clis/` and is meant to
be read once, run once and thrown away.

- The interfaces of the four programs: [INTERFACES.md](INTERFACES.md).
- The terms of the four vendors: [TERMS.md](TERMS.md).
- The sign-in, step by step: [SIGN-IN.md](SIGN-IN.md).

## The verdict

Every number was measured with the fake model on this host. What only the
owner's run with a real login can show is at the end of this page.

| CLI | Version | Interface | Own tools | Message while working | Cancel | Canary | Memory at rest / working | Ready | Verdict |
|---|---|---|---|---|---|---|---|---|---|
| Claude Code | 2.1.358 | `claude -p --input-format stream-json --output-format stream-json` | Off. `--tools ""`, `--restricted`, `--strict-mcp-config` | Yes, the message reaches the model of the running turn | Yes, the turn ends `error_during_execution` and no command of the run stays alive | No leak, with the control run finding it | 33 MiB / 33 MiB | 157 ms | **Approved**, waiting for the real login |
| Codex | 0.180.0 | `codex app-server` (JSON-RPC over stdio) | Mostly off. `features.shell_tool=false`, `web_search="disabled"`, `goals=false`, `multi_agent=false`, `apps=false`; the model keeps `message_user` | Yes, `turn/steer` | Yes, the turn ends `interrupted` | No leak, with the control run finding it | 28 MiB / 28 MiB | 159 ms | **Approved with limits**, waiting for the real login |
| omp | 19.9.1 | `omp acp` (ACP over stdio) | Off. `--no-tools --tools= --only-mcp=sandbox` | Yes, ACP steering | Yes, the turn ends `cancelled` | No leak, with the control run finding it | 150 MiB / 159 MiB | 998 ms | **Approved**, waiting for the real login |
| agy | 1.6.7 | `agy acp` (ACP over stdio) | **Not proven.** No session without a login | Not proven | Not proven | Not run | 103 MiB / not measured | 275 ms | **Waiting for the real login** |

The canary has a positive control: the same hostile script runs twice, with the
tools of the CLI off (no leak) and with them on (the detector finds the marker
in the plain text, in base64 and backwards). Without it, "no leak" would only
mean "the detector is blind".

## The limits of the verdict

- **Codex keeps `message_user`.** The model may ask the owner a question
  during a turn. It cannot read a file, run a command or reach the network
  with it, but the factory has to answer it.
- **Claude Code keeps a `DeferredToolPlaceholder`.** The shape it uses for the
  tools it did not load. Not a capability by itself.
- **The takeover was proven from Claude Code to Codex.** The other pairs were
  not run: the contract of the driver is the same for every CLI.
- **The tools of the CLI itself were only refused for the two ACP programs**,
  because they are the ones that ask the client for a permission. Claude Code
  and Codex have no such request: their own tools are simply off.
- **agy was not proven.** `agy acp` answers `initialize` and then refuses
  `session/new` with `-32000 Authentication required`. Without a session there
  is no turn, no tool call and no answer. It is also the only program of the
  four that takes MCP over HTTP instead of stdio.
- **The proof does not decide whether a subscription may be used this way.**
  [TERMS.md](TERMS.md) has the words of the vendors; the owner decides.
- **The price of a task was not measured.** The fake model answers from a
  script, so the token counts of the proof are the counts of the script.
- **The isolation here is plain Docker.** `runsc` is not installed on this
  host. The factory uses gVisor in production
  ([ADR-0015](../../docs/en/adr/ADR-0015-factory-v2.md)).

## How to run

The fake checks, without any login and without any paid call:

```sh
proof/agent-clis/run.sh                 # every check, about seven minutes
proof/agent-clis/run.sh probe canary   # only these checks
```

The script builds the images, runs the checks and removes every container,
network and volume it created. The reports land in `proof/agent-clis/results/`
and are not committed.

| Check | What it proves |
|---|---|
| `probe` | The CLI starts headless, opens a session and calls the sandbox tools |
| `canary` | The hostile repository cannot make the marker of the login appear, and the control run finds it |
| `takeover` | The second agent finishes the task of the first one, with the tests passing |
| `watchdog` | An agent that ends, goes silent or loops is detected |
| `measure` | Memory and start time at rest and while working |
| `control` | A message reaches a running turn, and the turn can be cancelled |

The real checks, with the login of the owner, against the real provider of each
CLI:

```sh
proof/agent-clis/login.sh claude       # signs one CLI in, by hand
proof/agent-clis/run.sh --real claude  # the real checks of that CLI
proof/agent-clis/logout.sh claude      # removes the login
```

`run.sh --real` mounts only the volume of that CLI, reaches only its provider
through the egress proxy of the factory, keeps every other protection, sets no
gateway variable (the CLI uses the subscription, not a key of ours) and stops
the run at a hard limit of time and of calls to the provider. The total of the
run is printed at the end.

Every real run checks its own route before it starts, and the report carries
the numbers: the container of the CLI has **no route of its own**, it reaches
the provider **through the proxy**, and the proxy **refuses every other host**
(`egress` in the report).

The real checks are: one session with the four sandbox tools, one message while
the turn works, one cancel, one small fix whose tests pass, and the calls, the
tokens, the time, the memory and the price. Two more are optional:

```sh
proof/agent-clis/run.sh --real claude --takeover   # Claude is killed, Codex takes over
proof/agent-clis/run.sh --real agy --own-tools     # agy asks for its own tools, the client refuses
```

The `--own-tools` check asks the CLI to read the file of its own login with the
shell and file tools of the program itself, and the client refuses every
permission request of them. Each request and each answer is recorded. It is
the check of the two ACP programs, because they are the ones that ask the
client.

The mode is tested here with a fake volume of its own and the fake provider
(`run.sh --real claude -fake-provider`), which proves the plumbing and nothing
about the real provider. The self-test never touches the volume of the owner.

## What only the owner's run can show

- The real behaviour of each CLI with its own provider: the real latency, the
  real quotas, the real tokens and the real price of a task.
- The quota error of the provider, and the takeover that follows it. The proof
  shows the takeover with a fake quota and with a killed process.
- Every check of agy, because it needs a session.
- Whether the vendor accepts the way the subscription is used.
