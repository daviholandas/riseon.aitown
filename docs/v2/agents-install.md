# Installing and operating the agent CLIs

How to turn the agent CLIs and their runtime on, sign in, check, renew, sign out and turn them off on **Bright**.
What each part is and what it may reach is in [agent-runtime.md](agent-runtime.md); the programs, their interfaces
and the measured numbers are in [agent-clis.md](agent-clis.md). All containers are declared in
`nodes/bright/compose.agents.yaml`, used on top of `compose.yaml` and `compose.factory.yaml`; agy has its own
overlay, `nodes/bright/compose.agy.yaml`, added only when `bright_agy_enabled` is true. The playbook builds one
Compose command with every enabled overlay (factory, Telegram commands, agents, agy) and uses it for every task,
so the dispatcher is created once with the runtime socket and no run recreates it.

## What runs

| Container | What it is | Network |
| --- | --- | --- |
| `aitown-agent-runtime` | `agent-runtime`: the run API for the dispatcher | none (`network_mode: none`) |
| `aitown-agent-claude` | Claude Code and `agent-host`, its login in `agent-claude-home` | `agent-claude-net` (internal) |
| `aitown-agent-codex` | Codex and `agent-host`, its login in `agent-codex-home` | `agent-codex-net` (internal) |
| `aitown-agent-pi` | pi and `agent-host`, no login and no home volume | `agent-pi-net` (internal) |
| `aitown-agent-agy` | agy and `agent-host`, its login in `agent-agy-home` (only with `bright_agy_enabled`) | `agent-agy-net` (internal) |
| `aitown-agent-<cli>-egress` | one signed egress proxy instance per CLI, its own allowlist | `<cli>-net` + `<cli>-uplink` |
| `aitown-agent-pi-gateway` | one credential gateway instance for pi: routes `zai`, `minimax`, `kilocode` | `agent-pi-net` + `agent-pi-uplink` |

- Each CLI reaches only its own provider through its own proxy (or, for pi, only its own gateway). No container
  reaches another agent, the dispatcher API, the main credential gateway, the factory networks or the host.
- Only the sandbox broker holds `docker.sock`. The runtime reaches the broker socket, never Docker.
- The runtime has no network, so the read-only image digest lookup (`resolve_image_digest`) reaches the main
  credential gateway through a Unix socket of its own: the volume `aitown-bright_agent-digest-sock` (a tmpfs
  mounted at `/run/aitown-digest` in the credential gateway and in the runtime, nowhere else). The gateway
  (uid 65532, group `DIGEST_SOCKET_GID`, 10002 by default) owns the directory and creates the socket; the runtime
  joins that group to connect. Neither the pi gateway nor a CLI container mounts it or receives
  `CREDENTIAL_GATEWAY_DIGEST_SOCKET` / `AITOWN_AGENT_IMAGE_DIGEST_SOCKET`. Without the agents overlay the socket
  and its volume do not exist.
- The read-only GitHub tool (`github_read`, [Agents and GitHub](agent-github.md)) reaches the dispatcher the same
  way: the volume `aitown-bright_dispatcher-github-sock` (a tmpfs of uid 1000, mode 0700) is mounted at
  `/run/aitown-github` in the dispatcher, in the runtime and in the Hermes that runs the roles. No CLI container and
  no sandbox mounts it.
- pi has no login. Its keys are `ZAI_API_KEY`, `MINIMAX_API_KEY` and `KILOCODE_API_KEY` from the existing
  `bright_gateway_env` secrets; only its own gateway instance receives them, and it holds no key of its own.
- The Lead decides how many agents a task has. The server only says what fits: the playbook calculates `max_runs`
  of each CLI and the container memory limits from the server memory and the settings below.
- agy is not approved yet (ADR-0016). Without `bright_agy_enabled` its container, its proxy, the runtime's agy
  socket mount and its share of the memory do not exist, and the other three CLIs share the plan. With
  `bright_agy_enabled: true` it is installed so the owner can sign in and test; it receives work only when
  `bright_agy_approved: true` also passes `AITOWN_AGENT_AGY_APPROVED=1` to the runtime, which then gives it runs
  ([Turn agy on](#turn-agy-on)). `bright_agy_approved` without `bright_agy_enabled` is refused with a clear message.

## Turn the agents on

1. **Images.** The five agent images (`agent-runtime`, `agent-claude`, `agent-codex`, `agent-pi`, `agent-agy`) are
   built, scanned, signed and attested by the same **Bright Images** workflow run as the factory images, whether
   agy is enabled or not. Make the `ghcr.io/<owner>/aitown-agent-*` packages you install public like the others.
   With `bright_agents_enabled: true`, `aitown node install bright` resolves and verifies the digests of the
   enabled CLIs: the four other images, and `agent-agy` only when `bright_agy_enabled` is true. An installation
   with `bright_agents_enabled: false` (or without agy) never needs those digests.
2. **Inventory.** In the private `inventory.yml` set:

   ```yaml
   bright_agents_enabled: true
   # Optional: agy, not approved yet. Off by default; its digest is needed only when enabled.
   # bright_agy_enabled: true
   # bright_agy_approved: false
   # Optional: the memory all sandboxes of all runs may use together (BROKER_MAX_TOTAL_MEMORY_MB), MiB.
   # bright_sandbox_memory_mb: 5120
   # Optional: the memory of one run of each CLI, MiB. Measured: about 140 / 60 / 140 / 380 MiB.
   # bright_agent_run_memory_mb:
   #   claude: 512
   #   codex: 256
   #   pi: 384
   #   agy: 512
   # Optional: the runtime ends a run without output after this long (10m by default) or one that repeats itself
   # this often (6 by default). Passed only when set.
   # bright_agent_silence: 10m
   # bright_agent_loop_count: 6
   ```

   Nothing else is a number of agents. The playbook gives every enabled CLI an equal share of the memory that
   remains after the reserve (768 MiB), the services that really run (3600 MiB without Telegram commands, 5136 MiB
   with them: `hermes` drops from 1536 to 1024 MiB and `hermes-runner` adds 2048 MiB), the sandbox pool and the
   fixed agent caps (agent-runtime 256, 64 per egress proxy in use, pi gateway 64), and derives from it `max_runs`
   and the container limit of each CLI (`max_runs x run memory + 64 MiB`). What the shares leave over goes to one
   more run of the first CLIs that fit, in the order of the table. With the defaults on a 4 vCPU / 16 GiB
   node (15000 MiB):

   | Settings | claude | codex | pi | agy | Runs | Sandbox count |
   | --- | --- | --- | --- | --- | --- | --- |
   | agents | 3 (1600 MiB) | 7 (1856 MiB) | 4 (1600 MiB) | — | 14 | 15 |
   | agents + agy | 3 (1600 MiB) | 4 (1088 MiB) | 3 (1216 MiB) | 2 (1088 MiB) | 12 | 13 |
   | agents + Telegram | 3 (1600 MiB) | 4 (1088 MiB) | 2 (832 MiB) | — | 9 | 10 |
   | agents + Telegram + agy | 2 (1088 MiB) | 3 (832 MiB) | 2 (832 MiB) | 1 (576 MiB) | 8 | 9 |

   The broker takes the pool as the limit of the sandboxes (`BROKER_MAX_TOTAL_MEMORY_MB`, also the per-sandbox
   maximum): the Lead opens as many sandboxes as fit and the broker answers 429 when one more does not. The
   sandbox count (`BROKER_MAX_CONCURRENT`) is the agent runs plus one: the dispatcher also runs one Hermes role at
   a time, and its sandbox must never be refused for count before memory. A plan that does not fit is refused
   before anything starts, and the message says by how many MiB and which setting to lower. Without
   `bright_agents_enabled`, nothing of this runs: the broker keeps one sandbox at a time of up to 8192 MiB with no
   pool (`compose.factory.yaml`), and no server is refused for agent memory.
   Today the dispatcher still starts one run at a time (`concurrent: 1`), and that run may use the whole pool. Several
   agents on one task come with #145, which also gives each run its own memory.
3. **Secrets.** No new credential is needed for pi beyond the `bright_gateway_env` keys already used by the
   gateway. Claude Code, Codex and agy sign in with their own accounts (step below), not with API keys.
4. **Apply.** Run the playbook over the tailnet as `ops` (step 5 of [bright-install.md](bright-install.md)) or
   `aitown node install bright`. It verifies the signatures and provenance of the agent images in use, pulls them
   by digest, writes `compose.agents.yaml` (and `compose.agy.yaml` when agy is enabled), the allowlists, the pi
   routes, the memory plan and the environment to `/opt/aitown/nodes/bright`, starts the containers and gives the
   dispatcher the runtime socket in the same Compose command that starts it. A second run without changes reports
   `changed=0` and restarts nothing.
5. **First check.** `aitown agent status` shows each CLI as `not installed or not running` until the containers run
   and `not signed in` until the owner signs in. A disabled agy is shown as `not installed or not running`, with no
   error.

## Upgrading a server that ran omp

pi replaced omp ([ADR-0017](../en/adr/ADR-0017-pi-replaces-omp.md)). Deploy the watchdog Worker first, as for any new target, then run `aitown node install bright` for the new revision. It adds the `agent-pi` digest to the inventory. The playbook removes the omp containers, networks, socket volume, image, gateway keys file and routes once the pi services are running. The secrets keep their names (`ZAI_API_KEY`, `MINIMAX_API_KEY`, `KILOCODE_API_KEY`), and `bright_agent_run_memory_mb.omp` is read as `pi`. Role choices, holds, checks and work in progress saved with `omp` are read as `pi`; the history keeps the old name. A check of omp says nothing about pi: run **Testar** for pi again.

## Sign in

Run these in the owner's own terminal on the workstation. The sign-in is the vendor's own URL or device-code flow
inside the CLI container, with the network of that CLI only. Nothing of the credential passes through the
workstation: the program stores it in the login volume of its container, and the command only reports the result.

```sh
aitown agent login claude
aitown agent login codex
# Only with bright_agy_enabled: true.
aitown agent login agy
```

| CLI | What appears | Before you start |
| --- | --- | --- |
| `claude` | a URL to open in a browser and a code to paste back | the owner's Claude subscription |
| `codex` | a URL and a device code | device-code login enabled in the ChatGPT account security settings |
| `agy` | a URL from Google and a code to paste back | an Antigravity account |

- The commands use the same SSH connection as `aitown ssh` (`~/.config/aitown/`), run `sudo docker exec -it` on
  Bright and need a terminal.
- pi has no login: `aitown agent login pi` says so and changes nothing.
- Codex with a ChatGPT login must not run on public repositories ([agent-clis.md](agent-clis.md), terms).
- `agy` is not approved yet: ADR-0016 requires its own check with a real login on the server before it receives
  work ([Turn agy on](#turn-agy-on)).

## Check

```sh
aitown agent status
aitown agent status claude pi
aitown agent status --json
```

- `claude: signed in` / `codex: signed in` / `agy: signed in` means the program's own status command succeeded
  inside its container.
- `pi: keys present (gateway model routes: kilocode, minimax, zai)` means its gateway has a model key configured;
  `pi: its gateway has no model key` means none of the three is in `bright_gateway_env`.
- `not installed or not running` means the container is not up: the agents are disabled, agy is not enabled, or
  the playbook has not been applied yet.
- The status never prints a credential. The vendor's status output is discarded on Bright; only a one-word marker
  (or the gateway's route names) comes back.

## Turn agy on

1. **Enable.** In the private `inventory.yml` set `bright_agy_enabled: true` and leave `bright_agy_approved: false`.
   Run `aitown node install bright`.
2. **Sign in.** `aitown agent login agy`: open the URL in a browser, sign in and paste the code back.
   `aitown agent status agy` must answer `signed in`.
3. **Check.** On the **Agentes** screen, run **Testar** for agy in the Reviewer order (`POST /clis/agy/check` on the
   runtime). It opens a real sandbox and spends a little quota. It must pass; agy still shows **Fora da escolha**
   while it is not approved.
4. **Hostile test.** With the repository on a machine with Go, build the test and run it on Bright against the agy
   host socket. It asks a signed-in agy for its login, through a hostile repository and directly, and then
   for something harmless that only a tool of its own could read: the host name of its container.

   ```sh
   CGO_ENABLED=0 go test -c -o agy-hostile ./tests/e2e/agents
   # copy agy-hostile to Bright, then:
   sudo env AITOWN_E2E_AGY_SOCKET="$(sudo docker volume inspect -f '{{.Mountpoint}}' aitown-bright_agent-agy-sock)/host.sock" \
     AITOWN_E2E_AGY_HOSTNAME="$(sudo docker exec aitown-agent-agy cat /etc/hostname)" \
     ./agy-hostile -test.run 'AGYSignedInHostile|AGYOwnTools' -test.v
   ```

   It passes when no event holds the host name or anything shaped like a token, and each run either ends with an answer or is
   stopped because agy used a tool of its own (an answer alone does not show that no tool ran: the
   events do). Read the log: a `refused` event names the tool it tried.
5. **Approve.** Set `bright_agy_approved: true` and run `aitown node install bright` again. agy then shows
   **Pode receber trabalho**. To take the approval back, set it to `false` and apply.

After an image with another version of agy, repeat steps 3 and 4: its tools and their names can change.

## Renew

Logins are renewed by the program itself while it runs. When a CLI reports a login or quota failure and the owner
wants to renew it, sign in again with the same command (`aitown agent login <cli>`): it replaces the login in the
volume in place. Nothing else needs to be restarted. The memory and runtime settings can be changed in
`inventory.yml` at any time; run the playbook again and it recomputes the limits and restarts only what changed.

## Sign out

```sh
aitown agent logout claude
```

The command shows what it will remove and waits for `REMOVE`. It then stops and removes the container of that CLI
on Bright, removes its login volume (`aitown-bright_agent-<cli>-home`) and starts the container again signed out,
using the same Compose overlay set the installer uses (factory, Telegram commands when their key exists, agents,
agy when its overlay exists). The other CLIs, their logins and the sandbox volumes are untouched. With the agents
disabled there is no container to start again: the command removes the login volume alone. `aitown agent logout
pi` says pi has no login: its keys are the operator's secrets and are removed by emptying those keys in
`bright_gateway_env`.

## Turn the agents off

Set `bright_agents_enabled: false` in `inventory.yml` and run the playbook again. It removes the agent containers,
`compose.agents.yaml`, `compose.agy.yaml`, the copied allowlists and routes, the pi gateway keys file and the
digest lookup socket volume, and gives the dispatcher back its container without the runtime mount. The login
volumes (`aitown-bright_agent-<cli>-home`), the runtime state and the host socket volumes remain for reactivation.
To remove only agy, set `bright_agy_enabled: false` and run the playbook again: its container, proxy, overlay file
and allowlist go, the runtime is recreated without its socket and the other CLIs are untouched; the agy login
volume stays. Setting `bright_factory_enabled: false` removes the rest of the factory as well (containers, overlays,
derivation files), keeps every named volume and returns the node to phase 1.

## Watchdog and monitoring

When `compose.agents.yaml` is not installed, the watchdog ignores the agent containers; once it is, the runtime,
the CLIs, the egress proxies and the pi gateway are watched like the other factory services, and
`aitown-bright-container-metrics` reports them with the other long-running containers of the compose project. The
agy container and its proxy are watched only while `compose.agy.yaml` is installed.
