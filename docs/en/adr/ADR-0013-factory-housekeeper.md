[English](ADR-0013-factory-housekeeper.md) | [Português](../../pt-BR/adr/ADR-0013-factory-housekeeper.md)

# ADR-0013: Factory Housekeeper — Ephemeral Isolated omp Runner on the Hub for Factory Defects

- **Status:** Accepted (implemented, opt-in; live-Hub verification pending)
- **Scope:** `factory/housekeeper/{api,poller,runner}/` (defect API, poller, runner with task renderer and playbooks), `factory/plugin/housekeeper_client.py`, `hub/compose.yaml` (profile `housekeeper`: `housekeeper-api`, `housekeeper-poller`, `housekeeper-gateway`, `housekeeper-egress-proxy`, `housekeeper-scheduler`), `hub/housekeeper/`, `hub/images/{housekeeper,housekeeper-hub}/`, `internal/sandboxbroker` (housekeeper profile), `internal/housekeeper`, `cmd/housekeeper-scheduler`, `internal/secrets`, `internal/security`, `cmd/aitown/housekeeper_ops.go` (the workstation commands), `factory/plugin/{__init__,boards,decisions,telegram_ui,tools}.py`, `factory/plugin/desktop/plugin.js`, `.github/workflows/hub-images.yml`, `security/images.lock.yaml`, `secrets/examples/`, `docs/{en,pt-BR}/{software-factory,security-model,architecture,hub-stack}.md`, `docs/{en,pt-BR}/runbooks/{secrets,housekeeper}.md`

## Context

### What exists today (verified in this repository)

When a product card stops for a factory-scope cause (`needs_capability`, `needs_credential`, `worker_failure`, recurring `transient`, `policy_conflict`), `route_factory_defects` upserts one `DF — …` card per fingerprint on the `factory` board and links the affected product cards once (`factory/plugin/gates_and_blockers.py`, also `factory/plugin/decisions.py`). The card asks for an outside-in fix: a change to `riseon.aitown` (plugin, profiles, sandbox toolchains, egress allowlists, Spoke policies) or to credentials, applied from outside the running factory.

Closing a defect card does **not** by itself resume the affected product cards. `recover_blocked_cards` resumes a factory-scope card only after its defect card is `done`, and for capability and policy conflicts only after a ready capability probe; before any unblock the card's own requirements are re-verified with a live repository probe, and without a Kanban handle no defect can be proven closed at all (`factory/plugin/gates_and_blockers.py`, `factory/plugin/decisions.py`). That existing gate stays the only path that resumes product cards.

By design no factory agent can act on these cards:

- the dispatcher and the meso-loop skip the `factory` board (`factory/plugin/__init__.py`, `factory/plugin/meso_loop.py`), and `route_factory_defects` returns immediately when the board in view is `factory`;
- the Hub `hermes` container cannot change the factory: it mounts `../factory` read-only, has no `docker.sock`, sits on `internal-net` and `hermes-net` (both `internal: true`) and holds no real provider credential — the LLM keys, the Telegram bot token and the Woodpecker token live in `credential-gateway`, which injects them on fixed upstream routes (ADR-0010, `hub/compose.yaml`, `hub/credential-gateway/routes.yaml`).

The Hub already runs ephemeral, isolated worker containers: `sandbox-broker` is the only component besides Komodo that holds `docker.sock`, and it creates sandboxes under a fixed policy — `runsc` (gVisor) only, a single allowlisted image, `cap_drop: ALL`, read-only rootfs, tmpfs scratch, an internal sandbox network with no direct route out, egress only through `sandbox-egress-proxy` against a package-registry allowlist, per-task workspace subpaths, a TTL with reaping, and ceilings on concurrency, memory, CPUs, PIDs and exec time (`internal/sandboxbroker/policy.go`, `internal/sandboxbroker/server.go`, `hub/compose.yaml`, `hub/sandbox/egress-allowlist.yaml`). It also rejects credential-shaped environment names (`*_API_KEY`, `TELEGRAM`, `WOODPECKER`, `ADMIN`, `APP_PRIVATE`, `DASHBOARD_PASSWORD`, …), so a sandbox created through it cannot be handed the bot token or an LLM key by name.

Today every defect waits for the operator.

### Options evaluated

| Option | Fit |
|---|---|
| New Hermes agent inside the Hub `hermes` container | It would need write access to the factory, deploy rights and outbound networks: the exact capabilities ADR-0010 removes from Hermes. It would also be an agent editing its own guardrails from inside the box meant to contain it. |
| omp on the workstation, through an Orca terminal and a Telegram bot | Outside-in, but needs a long-lived interactive session, an Orca terminal and the workstation online. Rejected: the housekeeper must not depend on Orca or on an operator machine. |
| Ephemeral Hermes on the Spoke, as a Kubernetes CronJob | Superseded by the operator's decision. It puts a runner on the Spoke, competes with product builds for CI and image admission, depends on unverified Tailscale/Headscale and Pod Security premises, and pays a Pod per schedule tick even with an empty queue. |
| **Ephemeral, isolated omp container on the Hub, created by a trusted scheduler** (chosen) | One short-lived container per task, on the Hub where the defect state already lives, with no Spoke runner and no Orca dependency. The container is created and reaped by a trusted component, never by the agent, and it reaches the Hub's live factory only through the existing protected paths. |

For the board, GitHub Projects/Issues was rejected: it would duplicate state the `factory` board already owns (fingerprint deduplication, recurrence generations, recovery) and would publish defect evidence outside the repository's own access rules. Note that branch and pull-request evidence is visible to whoever can read the forge that hosts `riseon.aitown`; the visibility of that forge is an S0 question, not an assumption of this ADR.

## Objectives

The housekeeper exists to shorten the time between a defect card and a reviewed, verified fix, and to do so at a bounded, measured cost. The objectives are:

- **Agility.** One task per run: the scheduler admits at most one defect, starts one ephemeral container, and destroys it when the run ends. No long-lived session, no queue draining, no multi-defect batch.
- **Efficiency.** A lightweight runner image and a lean context: only the redacted defect, the playbook for its category and the repository gate summary enter the run; no long-term memory (ADR-0009) and no transcript carried between runs. Image size, context size, wall-clock, tokens and cost are measured per run and reported; no size or speed target is committed before measurement.
- **No Orca dependency.** The run is a non-interactive, one-shot invocation of `omp` in a container, with no terminal multiplexer, no workstation and no interactive approval (verified against omp 19.8.2, see Resolved decisions).
- **Bounded, configurable caps.** Wall-clock, token, cost, concurrency, lease TTL, attempts per fingerprint and leases per day are configuration, not constants. Every value is calibrated from the benchmark in §8; the numbers in this ADR are initial defaults, not commitments.
- **Cheap verification.** Heavyweight tests and builds are deferred to Spoke CI when it is available. A run may execute focused checks on the Hub only when the scheduler admits them as safe (§3). A run never claims a verified fix when the required checks did not run.
- **Admission, not optimism.** The scheduler checks Hub resource headroom and worker priority before every run and defers fail closed when they are not satisfied.
- **No permanent mandatory human closure gate.** Closure is a server-verified request; a human is required only for the gates in §1 and where the API cannot verify evidence out of band.

## S0 findings

### Verified in this repository

1. **A trusted container-lifecycle path exists on the Hub.** `sandbox-broker` holds `docker.sock`, enforces `runsc`, a single allowlisted image, `cap_drop: ALL`, read-only rootfs, an internal sandbox network, egress only via `sandbox-egress-proxy`, per-task workspace subpaths, TTL reaping, and ceilings `BROKER_MAX_CONCURRENT=3`, 2 GiB, 1.5 vCPU, 512 PIDs, TTL 3600 s, exec 600 s default / 1800 s max (`internal/sandboxbroker/policy.go`, `internal/sandboxbroker/server.go`, `hub/compose.yaml`). Its default policy comment describes an 8 GB Hub VPS. The housekeeper runs inside this broker as a second, separately served policy profile (see Resolved decisions).
2. **Sandbox egress is package registries only.** `hub/sandbox/egress-allowlist.yaml` allows Go, Node, Python, Rust, .NET and Java registries and nothing else by default; `github.com`, `api.github.com`, `raw.githubusercontent.com` and release assets are explicitly **not** allowed, and `allowed_tailnet_hosts` is empty. A housekeeper container therefore has no path to a forge or an LLM endpoint today; any such path is a deliberate, reviewed change.
3. **Credential-shaped names are refused in sandbox environments.** `internal/sandboxbroker/policy.go` blocks `*_API_KEY`, `AITOWN_*_LEAD_TOKEN`, `ADMIN`, `APP_TOKEN`, `APP_PRIVATE`, `WOODPECKER`, `TELEGRAM` and `DASHBOARD_PASSWORD`, so a broker-created container cannot be handed the bot token or a provider key through its environment.
4. **Hermes is confined and credential-free.** No `docker.sock`, read-only `../factory`, internal networks only, placeholders plus `*_BASE_URL` values pointing at `credential-gateway` (ADR-0010, `hub/compose.yaml`).
5. **The credential gateway injects on fixed upstreams.** The caller never picks the host, caller-side credential headers are dropped, private/loopback/link-local/metadata ranges are refused, Tailnet is used only where a route sets `tailnet: true`, and an unset credential answers `503` (`hub/credential-gateway/routes.yaml`). No housekeeper route exists today.
6. **Hub images are built, scanned, signed and digest-pinned.** `.github/workflows/hub-images.yml` pushes to GHCR by digest with a Trivy gate and keyless cosign; `security/images.lock.yaml` is cross-referenced by `aitown security audit --static`; `hub/compose.yaml` pulls every Hub image by digest.
7. **The Hub's own metrics come from a trusted host component.** `node-exporter` reads a textfile directory written by a host systemd timer (ansible role `hub_ops`), described in `hub/compose.yaml` as the only component allowed to talk to Docker for day-2 metrics. Run metrics must be produced by trusted components, not by the agent container.
8. **Kanban access is in-process and `hermes-home` is not neutral.** The factory adapter reaches the Kanban through the in-process `hermes_cli.kanban_db*` modules with `HERMES_HOME` pinned (`factory/plugin/boards.py`), and `hub/compose.yaml` points `CLAUDE_CONFIG_DIR` into `hermes-home`. A second writer to the same Kanban database is not verified as safe, and a read-write mount of `hermes-home` would expose Hermes credentials and sessions.

### Resolved decisions

The preconditions that S0 left open are decided as follows; each keeps its fail-closed default where the live system cannot confirm the input.

| Topic | Resolution |
|---|---|
| Non-interactive omp | One-shot print mode: `omp -p --no-session --mode json --max-time <s> --max-cost <usd> --output-schema <file> --no-tools --tools read,grep,glob,edit,write,bash,ast_grep,task`, the task passed as a file, no TTY and no interactive approver. Verified against omp 19.8.2: exit `3` means the cost cap was reached, `4` a schema violation. The outcome of a run is read from the defect API, never from the exit code. |
| omp packaging | A pinned release binary (`security/artifacts.lock.yaml`) in `hub/images/housekeeper/` next to `git`, Python and a hash-locked `pytest`; not layered on the Hermes image. `hub-images.yml` builds, scans and signs it and smoke-tests it as non-root, read-only, without network and with `cap_drop: ALL`. |
| omp credential path | A throwaway `models.yml` overrides the base URL of each of the two providers (`HOUSEKEEPER_MINIMAX_BASE_URL`, `HOUSEKEEPER_ZAI_BASE_URL`) with the matching route of `housekeeper-gateway` and pins a placeholder key, verified against omp 19.8.2. The dedicated, budgeted provider keys, one per provider, live only in that second gateway instance. No LLM key enters the runner. |
| LLM providers and omp profile | Exactly two providers, MiniMax (omp provider `minimax-code`) and Z.ai (`zai`): a primary model on one and a fallback on the other, by default `minimax-code/MiniMax-M4` and `zai/glm-5.4`, set with `HOUSEKEEPER_MODEL` and `HOUSEKEEPER_FALLBACK_MODEL`. These models are **not benchmark-backed** and are to be chosen by measurement (§8). One source, `factory/housekeeper/runner/housekeeper_runner/profile.py`, renders both the runner's omp profile and the operator's workstation overlay: roles `default`, `smol` and `tiny` with fallback chains to the other provider (never the same model twice), `maxRetries` 3 and `maxDelayMs` 30000, prewalk off because no native judge model exists for these providers, `edit.mode: replace`, compaction `shake` then `soft` at 120000 tokens, the tools above with a custom read-only `explorer` subagent on the cheap model and the bundled agents disabled, and `ast_edit`, `lsp` and `eval` off. The runner passes neither `--offline` (it disables the cross-provider fallback) nor `--model`. Models that omp calls over `/chat/completions`, or that have no catalog price so `--max-cost` could not count them, are refused. `internal/housekeeper/omp_e2e_test.go` runs a real omp against the real gateway routes with a local fake upstream (routes, Bearer injection, the placeholder never leaving the runner, fallback on a retryable error, `--max-cost` stopping with exit `3`). Details: [housekeeper runbook §8](../runbooks/housekeeper.md#8-the-omp-profile). |
| Defect API hosting | Option A: a separate `housekeeper-api` service (stdlib Python, SQLite in WAL mode) that never writes the Kanban database and mounts neither `hermes-home` nor `docker.sock`. Option B was not pursued. |
| Kanban data path | No shared volume. The factory plugin, the single Kanban writer, pushes a redacted snapshot of the open `DF — …` cards, drains and acknowledges queued intents, and reports operator transitions, all with the writer token. The client is a silent no-op unless both `AITOWN_HOUSEKEEPER_API_URL` and `HOUSEKEEPER_WRITER_TOKEN` are set. |
| Scheduler | A second named profile `housekeeper` of `sandbox-broker`, served on its own socket shared only with the scheduler (fixed image, network, limits, `runsc`, one-shot create, wait and reap), plus a separate non-docker service `cmd/housekeeper-scheduler` that decides admission: headroom read from the host, refusal while any product sandbox is active, concurrency, caps and pause state from the API. Limits are policy, never request fields. |
| Network path | Networks `housekeeper-net` and `housekeeper-ops-net` (both `internal: true`); a second credential gateway with exactly two LLM routes, `minimax` and `zai` (Bearer injected, `POST` to the exact path `/v1/messages` only); a second egress proxy (`hub/housekeeper/egress-allowlist.yaml`: GitHub, the Go and the Python registries). The Hermes and sandbox allowlists are unchanged. |
| Forge, checks and closure | The forge is GitHub. The runner token can push branches and open pull requests only. An optional read-only token lets the API verify the merge and the checks on the merge commit out of band; without it a repository-change closure is rejected and handed off. A fix that needs deployment also needs an operator `applied` and a liveness hook that defaults to "cannot verify". The runner re-runs only allowlisted focused checks itself; heavyweight checks stay with CI. |
| Telegram channel | Long polling, no inbound port, no webhook. The poller advances its offset only after the API acknowledged the update. |
| Operator channel without the bot | `aitown housekeeper status\|defects\|pause\|resume\|handoff\|retry\|applied` and `aitown housekeeper work <defect-id>`, run on the operator's workstation. Each command opens a short-lived SSH port-forward to the API container's address on `aitown-housekeeper-ops-net`, so the API stays unpublished. Control calls use the poller-scope token and the read-only brief of `work` the agent-scope token, both from the workstation's decrypted SOPS profiles and never in an argument, the environment or a log. Calls carry `source: workstation`. `work` renders the same task as the runner, hands the defect off first so the runner does not pick it, and starts interactive omp with the operator's own MiniMax and Z.ai login: no gateway, no sandbox. |
| Caps | Configuration with initial defaults, not commitments: the API grants at most 3 leases per fingerprint and 12 per day with 1 concurrent lease; the broker profile bounds a run at 900 s of omp time, USD 2.0, a 1200 s container TTL, 2 GiB, 1 CPU and 256 PIDs; the scheduler ticks every 120 s and applies headroom floors. They stay unvalidated until the §8 benchmark exists. |

### Still unverified on a live Hub

Everything above is covered by unit tests and static checks only. These items need a live Hub before the housekeeper is relied on:

- a runner container created by the broker profile under gVisor (`runsc`) on a real Docker host, including the pinned-hosts networking;
- Hub headroom with product workers and Hermes running, and the measured cost of one run;
- the branch-protection demonstration of §1: a push and a merge with the runner credential must both be refused (`aitown configure housekeeper protect --live` runs it on a throwaway branch protected with the same payload and never writes the default branch; it has not been run against a live repository yet);
- Telegram's update retention window;
- the benchmark of omp against Hermes and of the model choices (§8);
- the workstation commands: they assume the Hub host can route to the Docker network `aitown-housekeeper-ops-net`, which has not been tried;
- the omp profile against the real container and providers: whether `--max-cost` counts the spend of `explorer` subagents, whether MiniMax and Z.ai accept the `anthropic-beta` values omp sends, and `ast_grep` inside the container;
- concurrent behaviour of the plugin writer: applying intents against the Kanban database while the Hermes dispatcher runs.

## Decision

### 1. Roles, capabilities and gates

The housekeeper diagnoses a defect, prepares a fix on a branch, opens a pull request on `riseon.aitown`, defers heavyweight verification to CI, reverifies the cause where it can, and **requests** closure with evidence. The gates below do not rely on the agent obeying instructions.

| Gate | Mechanism | What must hold, and what must be verified |
|---|---|---|
| Protected merge | A forge credential scoped to branch push, pull-request creation and check reading, with no merge, administration or workflow permission. | Those permissions do **not** by themselves forbid a merge. The gate is repository configuration: branch protection on the default branch with required review and required status checks, the credential excluded from every bypass list, and `CODEOWNERS` review for the protected paths. S1 must demonstrate that a push and a merge to the default branch with that credential fail; if either succeeds, the runner is not enabled (fail closed). **Single-owner mode:** the credential may be the repository owner's own fine-grained token (`Contents` and `Pull requests` read and write, no `Administration`), because GitHub reports the account role, not the token's scope, so a role check cannot refuse an owner's token usefully. Capability probes replace it: the token's `hooks` and default-branch `protection` endpoints must answer `403` or `404`, and the read-only token's bogus-SHA ref creation must too; a classic token on an `admin` or `maintain` account is still refused. In that mode the push is still demonstrated refused, but the merge is a recorded finding, not a guarantee: the token's account can merge its own pull request once the required checks pass. GitHub forbids an author approving their own pull request, so the default required approval is 0 (a pull request is still required, with strict checks, enforcement for administrators, no force push, no deletion and no bypass); the operator merges manually and the runner code never calls a merge endpoint. A separate machine account or a GitHub App restores a technical merge gate. |
| Host and container lifecycle | The agent container is created, bounded and reaped by a trusted scheduler. | The agent never holds `docker.sock`, never talks to Komodo, never mounts a host path, and cannot request its own privileges. The container spec is fixed by the scheduler's policy: `runsc`, `cap_drop: ALL`, read-only rootfs, non-root, no `hermes-home`, no age key, internal network with an explicit egress allowlist. S3 must show that a run cannot widen its own limits. |
| Credentials | The agent holds no age key and no administrative access to any provider. | `needs_credential` defects end in an operator checklist and a handoff. |
| Destructive actions and deploy | The agent has no SSH, Komodo, Argo CD or Kubernetes write access. | Hub and Spoke changes are applied by the operator through the existing paths. |
| Operator override | The operator can retake any defect at any time. | An operator `handoff` or `retry` revokes a live lease by bumping its fencing version, and any operator transition performed through the existing Hub bot must invalidate the housekeeper lease for that card (S2). |

`CODEOWNERS` assigns to the operator `factory/housekeeper/**`, `hub/images/housekeeper/**`, the scheduler and broker policy paths, `hub/credential-gateway/**`, `hub/sandbox/egress-allowlist.yaml`, `hub/compose.yaml`, `.github/**` and every Spoke policy path the housekeeper may propose to change. A pull request touching them is never presented as ready by the housekeeper; it hands the card off instead.

There is no permanent requirement that a human confirm every closure. Closure is server-verified (§2); a human is required only for the gates above and where the API cannot verify the evidence out of band.

### 2. Defect API

The defect API is the only channel between the runner and the Hub's factory state. Option (A) was implemented; option (B) is kept only as the alternative both had to satisfy with the same contract:

- **(A) a separate Hub service** (`housekeeper-api`) that owns its state and never writes the Kanban database; or
- **(B) a Hermes plugin route inside the existing Hermes process**, if S1 verifies that a plugin can register exact token routes and a machine-credential provider. The runner must not receive a dashboard session in this option either.

Contract, identical for both:

**Transport and authentication.** JSON over HTTP on a Hub-internal network reachable only by the runner container, the poller and the Hub's own components. The API is not published on Caddy, on the Tailnet or on any public listener. `Authorization: Bearer <token>` only; tokens are never accepted in a query string. Whether TLS is required inside that network is an S1 decision; the fail-closed default is no publication outside the Hub. Three mutually distinct credentials, each independently revocable and each scoped server-side:

| Credential | Held by | May do |
|---|---|---|
| agent token | the runner container | read defects, take and release leases, comment, hand off, request closure |
| poller token (operator channel) | `poller` | read the defect list, record operator input, pause and resume |
| writer token | the factory plugin inside the Hub `hermes` container | read queued Kanban intents and acknowledge them |

The API stores only SHA-256 digests of the tokens (≥256-bit random values, constant-time comparison). A token of one scope is rejected on every route of another scope; the agent token cannot reach operator input, control or writer routes, and the poller token cannot lease, comment, hand off or close.

**State and single writer.** Lease, fencing, idempotency, caps, pause state, deferrals and closure requests live in a durable store owned by the API alone (its own volume, single writer, transactional — for example SQLite with `BEGIN IMMEDIATE` and WAL). The API never writes the Kanban database. Kanban mutations (comments, the closure transition) are queued as **intents** and applied by the factory plugin inside the Hermes container, the existing single writer, through `boards._HermesKanbanAdapter`; the API reports a defect as `pending_apply` until the intent is acknowledged. Reads come from a read-only view of the Kanban data published by that plugin or from a mount scoped to the Kanban subtree — never from a read-write mount of `hermes-home` (S0 finding 8).

**Transactional lease with fencing.** `POST /v1/defects/{id}/lease` acquires the lease in one transaction and returns `{run_id, version, expires_at}`, where `version` is a monotonically increasing fencing token per defect and `expires_at` comes from the server clock. Every mutating request carries `run_id` and `lease_version`; a request whose version is not the current one is rejected with `409`, so a run whose lease expired and was taken over cannot write. A `checkpoint` comment renews the lease only for the current version. Card comments are audit replication written after the transaction commits; they are never read back as state, and any divergence is reconciled by rewriting the marker. A lease is never derived from a comment list.

**Idempotency.** Every mutating request carries `idempotency_key`. The API stores `(idempotency_key, route, defect_id)` with a digest of the request and the response; a replay returns the stored response, and the same key with a different payload returns `409`. Operator input is additionally idempotent per Telegram `update_id`.

**Human authorization, proven independently of the agent.** An untrusted caller can claim any Telegram user id, so a user id supplied in a request body is never proof of anything. Operator actions from Telegram reach the API only through the poller, which is deterministic, holds no LLM, never executes agent-supplied text, and reads updates from Telegram itself (§5). The API requires the poller token, takes the identity from the poller's own record of the update it fetched — chat id, user id, `update_id` — checks that identity against an operator allowlist held in its own secret, and records `update_id`, the user id and the action. The poller exposes no interface that accepts caller-supplied updates. Operator input that a closure depends on — an `applied` for a change that required a human — must arrive through that path (or the workstation source below) and be recorded on the defect before the closure request that relies on it.

**Workstation source.** The operator can also act from their own workstation (`aitown housekeeper …`, §5). Those calls carry `source: workstation`, use the poller-scope token and are still checked against the same allowlist; the API stores the source with the operator input, and the card comment gets a `[source=workstation]` line. Two rules keep the sources apart: a workstation `update_id` must be at least 2^40 and a Telegram one must not use that range, so the two cannot collide in the shared dedupe table. The trade-off is explicit: here the identity is asserted by a client that holds the poller token, not observed by the poller, so the proof is possession of that token (decryptable only with the operator's age key) plus knowing an allowlisted user id. The agent token still cannot reach these routes.

**Card identity is unchanged.** The housekeeper creates no cards and never edits a defect card's title, assignee, fingerprint, body, generation or affected links; `is_factory_defect_card` stays true and the assignee stays `architect-lead`. It only adds comments and, once the closure conditions hold, applies the existing operator transition through the plugin.

| Method and path | agent | poller | writer | Semantics |
|---|---|---|---|---|
| `GET /v1/defects` | yes | yes | no | `{paused, defects: [Defect]}` with open `DF — …` cards, newest first |
| `GET /v1/defects/{id}` | yes | no | no | `Defect` plus `body`, redacted `comments[]` and `affected[].blocked_reason` |
| `POST /v1/defects/{id}/lease` `{run_id, ttl_s, idempotency_key}` | yes | no | no | `200 {lease}`; `409` when another run holds a live lease; `423` when the factory is paused, the card is handed off or a cap is reached; `ttl_s` ≤ the scheduler's TTL ceiling |
| `DELETE /v1/defects/{id}/lease` `{run_id, lease_version, idempotency_key}` | yes | no | no | releases a lease held by `run_id` at `lease_version` |
| `POST /v1/defects/{id}/comments` `{run_id, lease_version, idempotency_key, kind, text, next_check_after?}` | yes | no | no | `kind` is `progress` or `checkpoint`; `text` ≤ the configured size cap, treated as untrusted and redacted server-side; requires the current lease; a `checkpoint` renews it |
| `POST /v1/defects/{id}/handoff` `{run_id, lease_version, idempotency_key, reason}` | yes | no | no | returns the card to the operator flow and drops the lease |
| `POST /v1/defects/{id}/close` `{run_id, lease_version, idempotency_key, evidence}` | yes | no | no | records a **closure request**; never transitions the card by itself (see below) |
| `POST /v1/defects/{id}/operator-input` `{update_id, telegram_user_id, action, text?, source?}` | no | yes | no | `action` ∈ `retry`, `handoff`, `applied`, `note`; `handoff` and `retry` revoke a live lease; `source` ∈ `telegram` (default), `workstation`; for `telegram` the identity is the one the poller observed, not one the caller asserts |
| `POST /v1/control` `{update_id, telegram_user_id, action, source?}` | no | yes | no | `action` ∈ `pause`, `resume`; persisted in the API store |
| `GET /v1/intents` / `POST /v1/intents/{id}/ack` | no | no | yes | the plugin drains queued Kanban intents and acknowledges each one |

`Defect` = `{id, title, status, fingerprint, generation, category, cause, owner, source_board, affected: [{board, id}], lease: {run_id, version, expires_at} | null, handoff: bool, attempts: int, attempt_cap: int, next_check_after: int | null, deferred: {reason, at} | null, closure_request: {request_id, state, evidence_digest, created_at} | null, operator_inputs: [{update_id, action, telegram_user_id, source, at}], apply_state: "synced" | "pending_apply"}`.

**Closure is a request, not an assertion.** `POST …/close` records the request and validates it server-side; the card is transitioned only when every condition below holds, and otherwise the request is rejected and the defect is handed off.

- evidence matches the defect category. A repository change is evidenced by `pr_url` and `merge_sha` (40 hex) plus `reverification`; a credential, policy or operational fix has **no** pull request and no merge SHA — requiring one would make those defects unclosable — and is evidenced by `reverification`, plus the operator `applied` when the fix required a human action. An evidence type that does not belong to the category is `422`;
- **a run never claims verification it does not have.** Evidence that asserts passing checks is accepted only when the API confirms the required checks out of band. If the required checks did not run, or CI was unavailable, or a focused check was refused by the scheduler, the run reports the fix as unverified and the closure request is rejected — the defect is handed off with the evidence attached, not closed;
- the merge, where claimed, is verified **out of band** by the API with a read-only forge credential it holds itself. If that credential is not provisioned, the request is not closable by the agent and the operator closes the card through the existing flow;
- a change that requires deployment is closed only after an operator `applied` recorded through the trusted handler **and** an out-of-band check that the change is live. If the API cannot perform that check, it fails closed: no closure, handoff;
- the transition is applied by the plugin as the existing operator transition, with the requesting run recorded as the actor and, when the closure relied on an operator input, that input recorded with it. The API never touches product cards; `recover_blocked_cards` resumes them under its own gates.

Server-side rules, applied whatever the client asks:

- **Attempt cap:** at most `HOUSEKEEPER_MAX_LEASES_PER_FINGERPRINT` leases per fingerprint, counted across generations in the durable store, so the housekeeper never retries its own regression. No router change is required and none is made. The value is configuration calibrated in §8.
- **Daily cap:** at most `HOUSEKEEPER_MAX_LEASES_PER_DAY` leases per day. Configuration, calibrated in §8.
- **Redaction and untrusted text:** every comment, notification and task payload passes through the same redaction as defect evidence; control characters are stripped and sizes capped by configuration.
- **Pause:** while paused, no lease is granted.
- **Deferral:** a defect the scheduler refused for headroom or priority is recorded as deferred with a reason and a `next_check_after`; a deferred defect is never reported as worked on.

Card markers (comments on the defect card, written after commit, audit only):

| Marker | Written by |
|---|---|
| `[housekeeper-lease=<run_id>@<unix_expiry>#<version>]` | `lease` |
| `[housekeeper-checkpoint=<run_id>]` (optionally `next_check_after=<unix>`) | `comments` with `kind=checkpoint` |
| `[housekeeper-input=<update_id>:<action>]` | `operator-input` (workstation input adds a `[source=workstation]` line) |
| `[housekeeper-handoff=<run_id>]` | `handoff` |
| `[housekeeper-close-request=<request_id>]` / `[housekeeper-closed=<request_id>@<merge_sha>]` | `close` request / applied closure |

### 3. Runner: an ephemeral isolated omp container on the Hub

**Trusted scheduler.** A component outside the agent decides whether a run happens, creates the container and reaps it. It holds no LLM, is not reachable by the agent for anything except the documented start request, and never takes limits from agent-supplied parameters. The existing `sandbox-broker` is extended with a separately served housekeeper profile, and admission lives in a dedicated non-docker scheduler (`cmd/housekeeper-scheduler`); with no configured image no container is created.

**Admission, fail closed.** Before every run the scheduler checks, from trusted sources only:

- Hub resource headroom — CPU, memory and disk measured on the host against configured floors, not against an assumed idle Hub; unreadable input defers the run;
- worker priority — the housekeeper yields to product worker sandboxes; when product work is active at or above the priority threshold, the run is deferred;
- concurrency — at most `HOUSEKEEPER_MAX_CONCURRENT` housekeeper containers, and never above the Hub's overall sandbox ceiling;
- pause state and caps from the API.

If any check fails, no container is created, the defect is recorded as deferred with its reason, and nothing is claimed. Deferral is a normal outcome, not an error to retry in a loop.

**Isolation.** The container is created under a fixed policy: `runsc` (gVisor), `cap_drop: ALL`, `no-new-privileges`, read-only rootfs with tmpfs scratch, non-root user, no `docker.sock`, no host bind mounts, no `hermes-home`, no age key, no Komodo access, and a network with no route to `internal-net` or `hermes-net` — only the defect API, the forge and the two LLM endpoints (MiniMax and Z.ai) through the credential gateway, plus the package registries the existing allowlist already permits. The egress allowlist and the gateway route table are extended by reviewed change only, host by host, with a justification each (S0 finding 2 and 5). A blanket "TCP 443 to public addresses" rule is not acceptable.

**One task per run.** The scheduler selects at most one candidate defect — open, no live lease, not handed off, under the caps, `next_check_after` elapsed, factory not paused — renders the task file from the redacted payload and starts the container. The run takes the lease, fetches the defect, works the task, and releases the lease unless a closure was applied or the card was handed off. The outcome is read from the API and card state, never from the process exit code.

**Budgets.** Wall-clock, tokens, cost and tool iterations are bounded by configuration and enforced outside the agent wherever omp cannot enforce them itself: the scheduler's TTL and exec ceiling, the container's memory/CPU/PID limits, and dedicated LLM credentials, one per provider, each with a hard budget at its provider. Spend is accounted from the provider's usage API or from the gateway's own records; the agent's self-reported usage is never trusted. Every cap is reported with the run and recalibrated from §8.

**Verification policy.** Heavyweight tests and builds are deferred to Spoke CI when it is available; the run pushes the branch and lets CI decide. A run may execute focused checks inside its own container only when the scheduler admits them as safe: bounded wall-clock and memory, no network beyond the allowlist, no privileged operation, no write outside the task workspace. When the required checks are unavailable, the run reports the fix as unverified and hands off; it never states that a fix is verified.

**Teardown.** The container is removed at exit and at TTL; reaping is the scheduler's responsibility and must be observable. A leaked container is a defect in the scheduler, not a runtime condition to work around.

**Existing Hub limits, unchanged.** The housekeeper runs inside the Hub's existing sandbox ceilings; it does not raise `BROKER_MAX_CONCURRENT`, memory, CPU or PID limits for product workers. If the Hub cannot host a run within those ceilings, the run is deferred.

### 4. Housekeeper runtime (`factory/housekeeper/`)

- **Task rendering:** the task file is built from the redacted defect payload, the playbook for its category and the repository quality gate from `AGENTS.md`. Nothing else enters the context by default; no long-term memory (ADR-0009), no transcript carried between runs. Context size is measured per run.
- **Playbooks:** one per defect category, kept short and specific. They describe the fix path and the evidence the API will require; they do not grant capabilities.
- **Tools:** the defect tools over the API with the agent token, plus the repository and shell tools omp is restricted to. It may reuse the deterministic checks of `factory/plugin/guards.py` where they apply to a standalone run; capability limits and API validation remain the primary controls.
- **Not installed on the Hub's Hermes:** no Hermes profile or plugin is added for the housekeeper; `factory/config/profiles.yaml` and `factory/config/plugins.yaml` — the two registries `factory/scripts/install_profiles.py` reads — stay unchanged for every Hub profile.
- **Branch naming:** `housekeeper/<defect-id>`. Everything written to a branch or pull request is redacted first.
- **Image:** `hub/images/housekeeper/Dockerfile` builds a lightweight runner — omp plus `git` and the minimum toolchain the task needs — and must not be layered on the Hermes image (about 2.7 GB per ADR-0010). It follows the existing Hub delivery path: built in `.github/workflows/hub-images.yml`, scanned, signed, digest-pinned in `hub/compose.yaml` and recorded in `security/images.lock.yaml`. Its size is measured and reported; no size target is committed before measurement.
- **LLM spend:** dedicated provider credentials, one MiniMax key and one Z.ai key, each with a hard budget set at its provider, held by the second credential gateway and not by the container. Access follows the gateway's existing rules — fixed upstream, credential injected server-side, caller-side credential headers dropped, private ranges refused — on exactly two routes (`hub/housekeeper/gateway-routes.yaml`). A model chain is a primary on one provider and a fallback on the other, so both keys are required.
- **omp profile:** the runner's omp settings, the tool list and the read-only `explorer` subagent come from one profile (see Resolved decisions), also rendered for the operator's own omp on a workstation.
- **Workstation use:** `aitown housekeeper work <defect-id>` runs the same task on the operator's machine (see Resolved decisions); the runner's guarantees (isolation, budget, gateway) do not apply to that session, which is bounded only by the operator and their provider plans.

### 5. AITown Housekeeper Telegram bot

The operator creates a dedicated bot, **AITown Housekeeper**, through BotFather; this is a manual step in `docs/en/runbooks/secrets.md`. Only the `poller` holds its token.

The bot is independent of the agent:

- the poller is a separate deterministic component with no LLM; it never executes agent-supplied text and never renders agent text as a command, a link target or a callback payload;
- it reads updates from Telegram itself (long polling; no inbound port, no webhook by default) and confirms an update offset only after the API acknowledged it;
- it runs on a network the agent container cannot reach, and the bot token is never in the agent's environment or mounts — the broker's environment policy already refuses `TELEGRAM*` names (S0 finding 3);
- no webhook is used; if one is ever added, it must be verified against a Telegram secret token and that capability verified first, not assumed.

Commands: `/status`, `/defects`, `/pause`, `/resume`, `/retry <id>`, `/handoff <id>`, `/applied <id>`. Notifications use fixed templates and fixed action buttons. The same actions exist without the bot as `aitown housekeeper status|defects|pause|resume|handoff|retry|applied` on the operator's workstation, over an SSH port-forward to the unpublished API (§2, Workstation source).

Input is processed at the next admitted run, so the delay is the schedule interval, the admission outcome and the duration of the current run; it is not a fixed bound. Telegram keeps pending updates only for a finite window (to be confirmed in S0), so input sent during a long outage can be lost and the operator re-sends it.

The Hub factory bot keeps its role for product boards. A defect card with a live housekeeper lease is shown as **"Being handled by the Housekeeper"**, without approval buttons, in `telegram_ui.py`, the attention queue in `decisions.py` and the desktop Control Tower; the lease state is read from the API, not from comments. A handed-off card, a deferred card, or one whose lease expired, returns to the normal operator flow. The operator's `/factory approve` remains an override and invalidates the lease.

### 6. Secrets (SOPS profiles)

| Profile | Destination | Keys |
|---|---|---|
| `hub-housekeeper-api` | the defect API's env file | `HOUSEKEEPER_AGENT_TOKEN_SHA256`, `HOUSEKEEPER_POLLER_TOKEN_SHA256`, `HOUSEKEEPER_WRITER_TOKEN_SHA256`, `HOUSEKEEPER_OPERATOR_USER_IDS`, the cap and budget configuration, and the read-only forge credential when out-of-band merge verification is enabled |
| `hub-housekeeper-writer` | the Hub `hermes` container | `HOUSEKEEPER_WRITER_TOKEN` |
| `hub-housekeeper-poller` | the poller container | `TELEGRAM_BOT_TOKEN`, `TELEGRAM_OPERATOR_CHAT_ID`, `TELEGRAM_OPERATOR_USER_IDS`, `HOUSEKEEPER_POLLER_TOKEN` |
| `hub-housekeeper-agent` | the runner container | `HOUSEKEEPER_AGENT_TOKEN` and the forge credential scoped to branch push and pull-request creation. No LLM key, no Telegram token, no age key, no dashboard session |
| `hub-housekeeper-gateway` | the housekeeper gateway's env file | `HOUSEKEEPER_MINIMAX_API_KEY` and/or `HOUSEKEEPER_ZAI_API_KEY`: the dedicated, budgeted provider keys, one per provider. Held by nothing else |

Each profile has an example under `secrets/examples/` and is delivered through the existing `aitown configure secrets apply` path. The operator allowlist exists both in the poller and, independently, in the API profile. The scheduler holds no secret of its own unless S0 chooses a separate socket, in which case that socket is a new, reviewed trust boundary.

### 7. Audit

New static checks in `aitown security audit --static`, each with a mutation test:

- the housekeeper container policy is `runsc`, `cap_drop: ALL`, read-only, non-root, with no `docker.sock`, no host bind mount, no `hermes-home` and no age key;
- the runner image is digest-pinned, listed in `security/images.lock.yaml` and built by the Hub image workflow;
- the Telegram secret is mounted only by the poller, the forge credential only by the runner, and no housekeeper profile other than `hub-housekeeper-gateway` contains an LLM key, and none contains a dashboard session secret or an age key;
- the housekeeper network reaches only the defect API, the forge and the gateway's two LLM routes (the gateway exposes exactly `minimax` and `zai`), and its egress allowlist contains no private, CGNAT, link-local or metadata range;
- the defect API is not published on Caddy, the Tailnet or any public listener;
- the defect API holds no read-write mount of `hermes-home` and no `docker.sock`, runs read-only with `cap_drop: ALL`;
- the scheduler's admission decision does not read any agent-supplied limit, and a deferred run creates no container;
- no Hermes profile or plugin for the housekeeper exists in `factory/config/profiles.yaml` or `factory/config/plugins.yaml`.

The audit is evidence, not the control: every check above must also hold because the scheduler policy, the API, the network policy and branch protection enforce it.

### 8. Observability and benchmark

Every run is measured by trusted components — the scheduler and the API, plus the provider's usage records — never by the agent's self-report:

- admission outcome (started, deferred with reason), queue-to-start latency, wall-clock, and teardown confirmation;
- tokens in/out, cached tokens, tool calls, retries, and cost from the provider;
- container peak memory and CPU, image size, and context size of the task file;
- outcome: closure request accepted or rejected, handoff, unverified fix, or failure, with the reason.

The benchmark compares omp against Hermes on an equivalent task: the same defect fixture, the same model, the same tool surface, the same budget, repeated enough times to report a median and a spread. It reports time to first diagnosis, total wall-clock, tokens, cost, tool calls and success rate for both. **No speed, cost or quality claim is made in this ADR or in any document derived from it until that measurement exists**; until then the agility and efficiency objectives are objectives, not results. The same holds for the choice of models: `minimax-code/MiniMax-M4` and `zai/glm-5.4` are defaults that nothing has measured, and the benchmark is also the way to choose a primary and a fallback.

## Implementation slices

| Slice | Content | Depends on |
|---|---|---|
| S0 | Verification of the preconditions: non-interactive omp and its packaging and control surface, Hub headroom measurement, scheduler feasibility, forge and protected-merge demonstration, required checks and their read-only status path, Kanban concurrency, Telegram channel, network path. **Acceptance: every precondition either holds with evidence or has an explicit fail-closed default; if the omp preconditions do not hold, this ADR is not implemented.** | — |
| S1 | Defect API contract, durable state store, intents and single-writer plugin path; hosting decision (A or B); internal-only transport; `hub-housekeeper-api` and `hub-housekeeper-writer` profiles. Acceptance (`aitown configure housekeeper protect`, with `--live` for the push and merge probe): a push and a merge to the default branch with the runner's credential fail; the agent token is rejected on every operator, control and writer route; the API is unreachable from outside the Hub; fencing and idempotency behave under a concurrent second run | S0 |
| S2 | Lease-aware Hub bot, attention queue and Control Tower, including lease invalidation on operator transitions and the deferred state | S1 state |
| S3 | Runner image, task renderer, playbooks, scheduler admission, lifecycle and reaping, budgets, focused-check policy, deferral of heavyweight checks to Spoke CI, run metrics. Acceptance: a run cannot widen its own limits; a refused admission creates no container; a run with unavailable checks reports an unverified fix | S0, S1 |
| S4 | AITown Housekeeper bot: poller independent of the agent, authorization proof, fixed templates and buttons, notifications | S1, S3 |
| S5 | Benchmark of omp against Hermes on an equivalent task, audit checks with mutation tests, `software-factory.md`, `security-model.md`, `runbooks/secrets.md` and `runbooks/housekeeper.md` in both languages | all |

All slices are implemented as an opt-in profile; the S0 and S1 acceptance items that need a live Hub, and the S5 benchmark, are listed under "Still unverified on a live Hub".

## Consequences

- **Positive:**
  - factory defects get diagnosed, fixed and reverified without the operator in the loop whenever the API can verify the evidence; the operator's part is limited to the gates that need a human — the protected merge, credentials, destructive actions and deployment — and no permanent human closure gate is added;
  - the Hub boundary (ADR-0010) is unchanged for Hermes, and the housekeeper reaches the factory only through the protected paths;
  - the factory board, its deduplication and its recovery stay the single source of truth, and the housekeeper never changes a card's identity;
  - the gates hold even if the agent misbehaves, because they are enforced by capabilities, server-side scopes, scheduler policy, independent evidence verification and the human gates of §1 rather than by instructions;
  - no runner exists on the Spoke, and no Orca or workstation dependency exists.

- **Residual risks:**
  - **Single-owner merge gate.** With the owner's own token as the runner credential, nothing in GitHub stops the runner's account from merging its own pull request once the required checks pass; the gate is the operator merging manually and the runner code never calling a merge endpoint. A compromised runner token or runner code could therefore merge a change that passes the checks, including one to the protected paths, because no approval is required (an author cannot approve their own pull request). This risk is accepted for a single-owner repository and removed by a separate machine account or a GitHub App identity.
  - **The Hub is a single point.** The runner shares the Hub with Hermes, Komodo and the broker. A Hub outage stops the factory and the housekeeper together; a defect that breaks the Hub also breaks the housekeeper, and those stay with the operator.
  - **Resource contention on one host.** A run competes with product workers, Hermes and the gateway for CPU, memory and disk. The mitigation is admission by headroom and worker priority with fail-closed deferral; a housekeeper that degrades product work is a defect in the scheduler, not an acceptable trade.
  - **The runner is inside the Hub's network boundary.** Isolation therefore has to be real: gVisor, no `docker.sock`, no host mounts, no `hermes-home`, no route to `internal-net` or `hermes-net`, and an explicit egress allowlist. Container separation alone is not a security boundary.
  - **Prompt injection.** Defect evidence, product logs, repository content and anything the agent fetches are untrusted input that reaches an LLM with a shell. The controls are capability limits (no merge, no deploy, no credentials, no bot token, no LLM key in the container), server-side validation of everything the agent submits, fixed notification templates, independent server-side verification of every closure request, and a fail-closed handoff whenever the API cannot verify the evidence.
  - **Credential exposure.** The runner holds a forge credential outside the credential gateway, and the defect API holds its own tokens. Mitigations: one secret per container, the broker's refusal of credential-shaped environment names, a minimal forge permission set, an explicit egress allowlist, redaction of everything written to a branch, and independent rotation. A container escape or a mistake in mounts would expose what that container holds; the design assumes that can happen and does not rely on it not happening.
  - **Public evidence.** Whatever the forge's visibility, branch and pull-request evidence is readable by whoever can read that repository, so redacted defect evidence still leaves the Hub's own access rules.
  - **Unverified fixes.** When CI or a required check is unavailable, a run can produce a plausible but unverified change. The API rejects closure that claims verification it cannot confirm out of band, and the defect is handed off with the evidence attached.
  - **Operator latency.** Input waits for the next admitted run and can be lost after a long outage.

- **Cost:** one small always-on Hub service for the defect API, one for the poller, a scheduler path, and one short-lived container per admitted run. The always-on services consume CPU and memory continuously and the container consumes its limits while it runs; the actual footprint is measured on a live Hub and reported per run, not assumed here. The Hub's existing sandbox ceilings are not raised for the housekeeper.

