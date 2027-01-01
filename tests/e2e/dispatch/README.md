# Dispatcher end-to-end proof

Drives the **real** dispatcher flow with the real images: `aitown/dispatcher`, `aitown/hermes`,
`aitown/sandbox-broker`, `aitown/sandbox-egress-proxy` (three times: dispatcher, Hermes and sandbox
egress) and `aitown/credential-gateway`, in the topology of `nodes/bright/compose.factory.yaml`
(`compose.e2e.yaml`). GitHub, the git remote and the LLM are fakes inside the test container; no
real GitHub, no real provider, no production host.

```bash
tests/e2e/dispatch/run.sh                    # build, start, run, tear down
E2E_MEMORY_LOG="$PWD/bin/dispatch-memory.tsv" tests/e2e/dispatch/run.sh
E2E_AGENTS=1 tests/e2e/dispatch/run.sh       # the flow with the agent runtime configured
```

Use a disposable 2-vCPU, 8-GiB VM with Docker Compose v2, a Go toolchain, OpenSSL,
and `runsc` registered in Docker. Memory sampling reads the guest's cgroup v2
and `/proc` and requires permission to inspect the fixture's processes. The TSV
reports the Hermes cgroup PID, the role and run ID, memory usage and limit,
anonymous memory, file cache, and each `memory.events` counter. Keep the TSV
outside the disposable fixture directory.

`E2E_SKIP_BUILD=1` reuses local production image builds.
`E2E_SKIP_FAKE_BUILD=1` also reuses the fixture image. Use an explicit disposable
`E2E_DIR` with `E2E_KEEP=1` to inspect a failed run and the same directory with
`E2E_DOWN=1` to remove it. `E2E_TEST_RUN` accepts a Go test selection expression.

## What the fakes are

| Fake | How |
| --- | --- |
| GitHub API | `fakes.go`, in memory: issues, labels, timeline, GraphQL body check, installation tokens, pull requests, reviews, check runs |
| git remote | a real bare repository served over HTTPS by `git http-backend`, reached by the dispatcher through its own egress proxy with the production allowlist (`api.github.com`, `github.com`) |
| LLM | Anthropic Messages API (lead, engineer) and OpenAI-compatible chat completions (reviewer), scripted per role |

The dispatcher's egress proxy resolves `api.github.com` and `github.com` to the test container
(`192.0.2.10`, TEST-NET-1, which the proxy's SSRF policy does not block) and the dispatcher trusts
only the throwaway CA of the run. The fixture mounts it as the system certificate bundle so the
dispatcher's Git subprocess trusts it too. The Hermes profiles are patched at start to use
`anthropic` and `zai` pointed at the fake LLM on `hermes-net`, and the production fallback lists
stay in place: MiniMax and Kilo also point at the fake. Fixture profiles shorten the provider
retry policy so a sustained outage produces a terminal receipt within the test.

Hermes keeps a credential pool in the root home's `auth.json`, shared by every run. A key that
answered 401 is recorded as exhausted there, and the next run of that provider no longer reaches
the fake: one such run was observed going to the provider's public default URL with the fixture's
placeholder key. Every scenario that injects a 401 therefore removes the file when it ends.

## What is proven

| Scenario | Assertion |
| --- | --- |
| Feature flow | created in the dashboard → Lead writes the specification → owner approves → Engineer changes a file in the sandbox and the repository test runs there → branch pushed and draft PR opened → required check green → Reviewer reads in a read-only sandbox → PR leaves draft and moves to Pull request → PR merged → Homologação |
| Bug | goes from Backlog to Pronto and runs Engineer with no approval action and no Lead run |
| Sensitive item | waits for the owner even with a specification |
| Sensitive path | a diff under `sensitive_paths` of the default branch blocks before any pull request |
| Sandbox out of memory | a command beyond the sandbox limit is killed with the whole sandbox, the plugin recreates it once with the same files and the run publishes its pull request; the run history shows the event |
| Sandbox out of memory again | three kills in one run end it: the agent is told to stop, nothing is published, and the item is blocked with a reason that names memory |
| Stop | stops a run with a live gateway, an active runsc sandbox and terminal output |
| Restart | the watchdog's ten-second restart and explicit SIGKILL interrupt live reviews; each yields a factory error, keeps the item and PR, and permits retry on the same head |
| Task in parts (`E2E_AGENTS=1`) | a plan of three parts, two without dependencies → owner approves → parts joined into one pull request → review → merge → part branches deleted |
| Provider failures | with no fallback left, HTTP 503, 429, 401 and 404 from the primary each end the run with the fixed pt-BR action, the provider name and a validated quota reset; no provider text reaches the board |
| Provider fallback | the primary answers 429 or 401 and the next provider of the role's chain completes the run: Reviewer on Kilo (same PR, read-only sandbox), Engineer and Lead on MiniMax; the board shows the provider and model that worked |
| Contract correction | a Lead or Engineer answer outside the contract is corrected once by a second run; the history names the field, and the Engineer's work is kept and published |
| Run history | the history of a real run holds its commands, the rejected field and the provider switch with its reason, and a secret printed by a command is redacted |
| Chosen model | the owner's model for a role replaces the profile's chain in the next run; a provider the role may not use and a stale version are refused |
| Isolation | Hermes and a sandbox cannot reach the dispatcher API by address and see no GitHub credential |
| Cleanup | no sandbox container, no run home and no run gateway left behind |

## With the agent runtime

`E2E_AGENTS=1` sets `DISPATCHER_AGENTS_SOCKET` on the dispatcher and runs `agents_test.go`: the test
container serves a fake of the API in [agent-runtime.md](../../../docs/v2/agent-runtime.md), whose runs
write into the checkouts. It proves each row of the "When to change" table of
[dispatcher.md](../../../docs/v2/dispatcher.md) with the real dispatcher and git: quota changes the agent
at once with the saved work, a stuck agent is tried twice, failing CI goes back to the Lead, memory keeps
the agent and a question goes to the owner. It also sends a message to a run that is working and finds it
in the delivered branch. The real runtime, its connectors and the sandbox are not
part of it.

## Not part of this proof

Caddy, Headscale, the metrics route (`metrics-query`) and the toolchain sync (`sandbox-toolchains-init`)
are not started: the dispatcher API is reached directly on `dispatcher-web`, and the engineer's test
is a repository script instead of a synced toolchain.
