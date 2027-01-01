# Installing and operating the agent CLIs

How to turn the agent CLIs and their runtime on, sign in, check, renew, sign out and turn them off on **Bright**.
What each part is and what it may reach is in [agent-runtime.md](agent-runtime.md); the programs, their interfaces
and the measured numbers are in [agent-clis.md](agent-clis.md). All containers are declared in
`nodes/bright/compose.agents.yaml`, used on top of `compose.yaml` and `compose.factory.yaml`.

## What runs

| Container | What it is | Network |
| --- | --- | --- |
| `aitown-agent-runtime` | `agent-runtime`: the run API for the dispatcher | none (`network_mode: none`) |
| `aitown-agent-claude` | Claude Code and `agent-host`, its login in `agent-claude-home` | `agent-claude-net` (internal) |
| `aitown-agent-codex` | Codex and `agent-host`, its login in `agent-codex-home` | `agent-codex-net` (internal) |
| `aitown-agent-agy` | agy and `agent-host`, its login in `agent-agy-home` | `agent-agy-net` (internal) |
| `aitown-agent-omp` | omp and `agent-host`, no login and no home volume | `agent-omp-net` (internal) |
| `aitown-agent-<cli>-egress` | one signed egress proxy instance per CLI, its own allowlist | `<cli>-net` + `<cli>-uplink` |
| `aitown-agent-omp-gateway` | one credential gateway instance for omp: routes `zai`, `minimax`, `kilocode` | `agent-omp-net` + `agent-omp-uplink` |

- Each CLI reaches only its own provider through its own proxy (or, for `omp`, only its own gateway). No container
  reaches another agent, the dispatcher API, the main credential gateway, the factory networks or the host.
- Only the sandbox broker holds `docker.sock`. The runtime reaches the broker socket, never Docker.
- `omp` has no login. Its keys are `ZAI_API_KEY`, `MINIMAX_API_KEY` and `KILOCODE_API_KEY` from the existing
  `bright_gateway_env` secrets; only its own gateway instance receives them, and it holds no key of its own.
- The Lead decides how many agents a task has. The server only says what fits: the playbook calculates `max_runs`
  of each CLI and the container memory limits from the server memory and the two settings below.

## Turn the agents on

1. **Images.** The five agent images (`agent-runtime`, `agent-claude`, `agent-codex`, `agent-omp`, `agent-agy`) are
   built, scanned, signed and attested by the same **Bright Images** workflow run as the factory images. Make their
   `ghcr.io/<owner>/aitown-agent-*` packages public like the others. With `bright_agents_enabled: true`,
   `aitown node install bright` resolves and verifies all eleven digests of the chosen revision; an installation
   with `bright_agents_enabled: false` never needs the five agent digests.
2. **Inventory.** In the private `inventory.yml` set:

   ```yaml
   bright_agents_enabled: true
   # Optional: the memory all sandboxes of all runs may use together (BROKER_MAX_TOTAL_MEMORY_MB), MiB.
   # bright_sandbox_memory_mb: 5120
   # Optional: the memory of one run of each CLI, MiB. Measured: about 140 / 60 / 160 MiB; agy was not measured.
   # bright_agent_run_memory_mb:
   #   claude: 512
   #   codex: 256
   #   omp: 384
   #   agy: 384
   ```

   Nothing else is a number of agents. The playbook gives every CLI an equal share of the memory that remains after
   the reserve (768 MiB), the other services (3600 MiB), the sandbox pool and the fixed agent caps
   (agent-runtime 256, three proxies 64 each, omp gateway 64) and derives from it `max_runs` and the container
   limit of each CLI (`max_runs x run memory + 64 MiB`). With the defaults on a 4 vCPU / 16 GiB node (15000 MiB)
   that is claude 2 runs (1088 MiB), codex 4 (1088 MiB), omp 3 (1216 MiB) and agy 3 (1216 MiB), 12 runs in total.
   A plan that does not fit is refused before anything starts, and the message says by how many MiB and which
   setting to lower.
3. **Secrets.** No new credential is needed for `omp` beyond the `bright_gateway_env` keys already used by the
   gateway. Claude Code, Codex and agy sign in with their own accounts (step below), not with API keys.
4. **Apply.** Run the playbook over the tailnet as `ops` (step 5 of [bright-install.md](bright-install.md)) or
   `aitown node install bright`. It verifies the signatures and provenance of the five images, pulls them by
   digest, writes `compose.agents.yaml`, the allowlists and the omp routes to `/opt/aitown/nodes/bright`, starts the
   containers and gives the dispatcher the runtime socket. A second run without changes reports `changed=0` and
   restarts nothing.
5. **First check.** `aitown agent status` shows each CLI as `not installed or not running` until the containers run
   and `not signed in` until the owner signs in.

## Sign in

Run these in the owner's own terminal on the workstation. The sign-in is the vendor's own URL or device-code flow
inside the CLI container, with the network of that CLI only. Nothing of the credential passes through the
workstation: the program stores it in the login volume of its container, and the command only reports the result.

```sh
aitown agent login claude
aitown agent login codex
aitown agent login agy
```

| CLI | What appears | Before you start |
| --- | --- | --- |
| `claude` | a URL to open in a browser and a code to paste back | the owner's Claude subscription |
| `codex` | a URL and a device code | device-code login enabled in the ChatGPT account security settings |
| `agy` | a URL from Google and a code to paste back | an Antigravity account |

- The commands use the same SSH connection as `aitown ssh` (`~/.config/aitown/`), run `sudo docker exec -it` on
  Bright and need a terminal.
- `omp` has no login: `aitown agent login omp` says so and changes nothing.
- Codex with a ChatGPT login must not run on public repositories ([agent-clis.md](agent-clis.md), terms).
- `agy` is not approved yet: ADR-0016 requires its own check with a real login on the server before it receives work.

## Check

```sh
aitown agent status
aitown agent status claude omp
aitown agent status --json
```

- `claude: signed in` / `codex: signed in` / `agy: signed in` means the program's own status command succeeded
  inside its container.
- `omp: keys present (gateway model routes: kilocode, minimax, zai)` means its gateway has a model key configured;
  `omp: its gateway has no model key` means none of the three is in `bright_gateway_env`.
- `not installed or not running` means the container is not up: the agents are disabled, or the playbook has not
  been applied yet.
- The status never prints a credential. The vendor's status output is discarded on Bright; only a one-word marker
  (or the gateway's route names) comes back.

## Renew

Logins are renewed by the program itself while it runs. When a CLI reports a login or quota failure and the owner
wants to renew it, sign in again with the same command (`aitown agent login <cli>`): it replaces the login in the
volume in place. Nothing else needs to be restarted. The memory settings can be changed in `inventory.yml` at any
time; run the playbook again and it recomputes the limits and restarts only what changed.

## Sign out

```sh
aitown agent logout claude
```

The command shows what it will remove and waits for `REMOVE`. It then stops and removes the container of that CLI
on Bright, removes its login volume (`aitown-bright_agent-<cli>-home`) and starts the container again signed out.
The other CLIs, their logins and the sandbox volumes are untouched. `aitown agent logout omp` says omp has no login:
its keys are the operator's secrets and are removed by emptying those keys in `bright_gateway_env`.

## Turn the agents off

Set `bright_agents_enabled: false` in `inventory.yml` and run the playbook again. It removes the agent containers,
`compose.agents.yaml`, the copied allowlists and routes and the omp gateway keys file, and gives the dispatcher
back its container without the runtime mount. The login volumes (`aitown-bright_agent-<cli>-home`), the runtime
state and the host socket volumes remain for reactivation. Setting `bright_factory_enabled: false` removes the rest
of the factory as well (containers, overlay, derivation files), keeps every named volume and returns the node to
phase 1.

## Watchdog and monitoring

When `compose.agents.yaml` is not installed, the watchdog ignores the agent containers; once it is, the runtime,
the four CLIs, the three proxies and the omp gateway are watched like the other factory services, and
`aitown-bright-container-metrics` reports them with the other long-running containers of the compose project.
