# Hub Stack (`docs/en/hub-stack.md`)

> **[English](hub-stack.md) | [Português (BR)](../pt-BR/hub-stack.md)**

The Hub VPS (`2 vCPU / 8 GB / 100 GB`) runs every control-plane service in containers managed by Docker Engine + Compose (`hub/compose.yaml`) and reconciled by Komodo.

## Container Inventory (`hub/compose.yaml`)

| Service | Purpose | Network / Ports | Privileges & Isolation |
|---|---|---|---|
| `headscale` | Tailscale coordination server + DERP relay | Public `:443/tcp` (TLS-ALPN-01), `:3478/udp` (DERP); internal ACL `hub/headscale/acl.hujson` | Non-root container, digest-pinned |
| `caddy` | Reverse proxy issuing wildcard Tailnet certs via Cloudflare DNS-01 | Bound only to `${HUB_TAILNET_IP}:443/tcp` | Custom `caddy-cloudflare` digest-pinned |
| `komodo-core` / `komodo-periphery` | Komodo v2 GitOps container dashboard & Compose reconciler; Periphery connects **out** to Core and both authenticate with generated key pairs (`komodo-keys` volume, no passkey) | `internal-net`; UI via Caddy or `aitown tunnel` | Zero public ports, `cap_drop: ALL`, terminals disabled in Periphery |
| `komodo-mongo` | MongoDB for Komodo Core (required since Komodo v2) | `internal-net` only | Runs as the image's `mongodb` user (`999`), `cap_drop: ALL`, `512m`, never stopped by Komodo (`komodo.skip`) |
| `sandbox-egress-proxy` | L7 domain-allowlisted proxy (`cmd/sandbox-egress-proxy`) blocking SSRF/private IPs (`64m`) | `sandbox-net` + `edge-net` (`:3128`) | Read-only rootfs, non-root `65532`, `CapDrop: ALL`, `hub/sandbox/egress-allowlist.yaml` |
| `sandbox-broker` | Go daemon (`cmd/sandbox-broker`) managing up to 3 concurrent gVisor `runsc` containers | Loopback/Unix socket `broker-sock` only | Holds `docker.sock`; injects `HTTP_PROXY`/`HTTPS_PROXY` & rejects overrides |
| `hermes` | AI Agent gateway (`architect-lead` + Kanban dispatcher + `factory/`) with pre-installed `cryptography` (Hermes Mobile), offline **Holographic** SQLite+FTS5+HRR memory (`numpy`+`snowballstemmer`), and checksum-pinned `/usr/local/bin/claude` strictly as stateless model client (`CLAUDE_CONFIG_DIR=/var/lib/aitown/hermes-home/claude`, `1280m`) | `internal-net` + `hermes-net` only (both `internal: true`): no internet, host or Tailnet route; dashboard `:9119` via Caddy `https://hermes.internal.<domain>` | **Zero `docker.sock`**, mounts `broker.sock` + read-only `factory/`; holds **placeholders** instead of API keys ([ADR-0010](adr/ADR-0010-credential-gateway-hermes-egress.md)) |
| `credential-gateway` | Injects the LLM API keys, Telegram bot token and Woodpecker token on fixed routes (`cmd/credential-gateway`, `hub/credential-gateway/routes.yaml`) | `hermes-net` (`:8080`, no published port) + `edge-net` | Read-only rootfs, non-root `65532`, `cap_drop: ALL`, `64m`; the only holder of those credentials |
| `hermes-egress-proxy` | Second instance of `sandbox-egress-proxy` for Hermes's own non-gateway traffic (`hub/hermes/egress-allowlist.yaml`) | `hermes-net` + `edge-net` (`:3128`) | Read-only rootfs, non-root, `cap_drop: ALL`, `64m` |
| `hermes-bootstrap` | One-shot run of the factory installer (profiles, plugins from GitHub, plugin dependencies from PyPI) before Hermes starts | `edge-net` only | **No secrets, no env file**; same image as `hermes`; exits before Hermes starts |

### Day-2 services (metrics and backups)

| Service | Purpose | Isolation |
|---|---|---|
| `node-exporter` | Hub host metrics + textfile metrics (container health, backup timestamps) on `127.0.0.1:9100` | host network namespace, loopback only, non-root `65534`, read-only, `cap_drop: ALL`, digest-pinned; its only mount is the world-readable textfile directory (**no `docker.sock`, no `/` bind**) |
| `vmagent` | scrapes node-exporter and `remote_write`s to the Spoke ingest over the Tailnet (`SPOKE_TAILNET_IP:8428`, bearer token from `monitoring/.env`) with `node_role="hub"` | host network (reaches `tailscale0`), non-root, read-only, bounded tmpfs queue, digest-pinned |
| `backup` (profile `backup`, never started by `up`) | digest-pinned restic client used by `aitown-hub-backup` / `aitown-hub-restore-drill` | staging mounted read-only; root with only `DAC_READ_SEARCH`, `CHOWN`, `FOWNER` so snapshots keep file owners; read-only rootfs; no `docker.sock` |

**Why a host systemd timer for backups** (rather than a compose service on its own schedule): a consistent copy needs the SQLite online-backup API on the volume files and the container-health exporter needs `docker inspect`, so the orchestration belongs to the one component that legitimately talks to Docker — the host. The restic container itself stays unprivileged and network-only. The scripts, units and directories are installed by the Ansible role `hub_ops` (`aitown-hub-backup`, `aitown-hub-restore-drill`, `aitown-hub-container-metrics`). See the [observability](runbooks/observability.md) and [recovery](runbooks/recovery.md#5-backups) runbooks.

`DOCKER_GID` / `BROKER_SOCKET_GID` are discovered automatically: `aitown setup --role hub` reads the host `docker` group and upserts both into `hub/.env` (`make hub-env-sync` does the same by hand; `aitown configure secrets apply` replaces `.env`, so re-run it afterwards). The same command now runs `make hub-images-pull` (cosign + SLSA verification of every digest, requires `AITOWN_REPOSITORY` in `hub/.env`) and starts the stack with `docker compose up -d --no-build --pull never`. While `HUB_TAILNET_IP` is not assigned on the host (first boot, before `aitown configure tailnet join`), it starts `headscale` alone and reports status `awaiting-tailnet`, because Caddy cannot bind an address the tailnet has not handed out yet. `make hub-images-pull` also pulls the third-party images by the `sha256` digest pinned in `hub/compose.yaml` (those are not signature-verified). Setup force-recreates `headscale` when the rendered `hub/headscale/config.yaml` changed (tracked in `config.yaml.applied`); after editing that file by hand, run `docker compose -f hub/compose.yaml up -d --force-recreate headscale`.

### Factory Housekeeper services (opt-in, profile `housekeeper`, [ADR-0013](adr/ADR-0013-factory-housekeeper.md))

Nothing below starts unless `COMPOSE_PROFILES=housekeeper` is set in `hub/.env`; a Hub without it starts exactly as before. None of these services mounts `docker.sock`, `hermes-home` or the age key. Enable, operate and roll back with the [Housekeeper runbook](runbooks/housekeeper.md).

| Service | Purpose | Network / Ports | Privileges & Isolation |
|---|---|---|---|
| `housekeeper-runner-image` | Pulls the runner image by digest (the broker creates containers from it but never pulls); never runs a workload | `network_mode: none` | Read-only rootfs, `cap_drop: ALL`, `32m` |
| `housekeeper-api` | Defect API (stdlib Python, SQLite volume `housekeeper-data`): leases, caps, intents, closure requests | `housekeeper-net` + `housekeeper-ops-net` + `internal-net` (`:8080`, no published port, not on Caddy or the Tailnet) | Read-only rootfs, `cap_drop: ALL`, `128m`; env file `housekeeper/api.env` (token digests only) |
| `housekeeper-poller` | AITown Housekeeper Telegram bot (no LLM, long polling) | `housekeeper-ops-net` + `edge-net` | Read-only rootfs, `cap_drop: ALL`, `64m`; the only holder of the bot token (`housekeeper/poller.env`) |
| `housekeeper-gateway` | Second `credential-gateway` instance with exactly two LLM routes, `minimax` and `zai` (`hub/housekeeper/gateway-routes.yaml`), and one dedicated budgeted key per provider | `housekeeper-net` + `edge-net` (`:8080`) | Read-only rootfs, `cap_drop: ALL`, `64m`; env file `housekeeper/gateway.env` |
| `housekeeper-egress-proxy` | Second `sandbox-egress-proxy` instance with its own allowlist (`hub/housekeeper/egress-allowlist.yaml`: GitHub, Go and Python registries) | `housekeeper-net` + `edge-net` (`:3128`) | Read-only rootfs, `cap_drop: ALL`, `96m` |
| `housekeeper-scheduler` | Admission loop (`cmd/housekeeper-scheduler`, shipped in the `sandbox-broker` image, config `hub/housekeeper/scheduler.yaml`); writes run metrics to the node-exporter textfile directory | `housekeeper-ops-net` only; speaks to the broker's housekeeper socket (`housekeeper-broker-sock`) | **No `docker.sock`**, read-only rootfs, `cap_drop: ALL`, `64m`; holds only the runner's agent token and forge token (`housekeeper/agent.env`) |
| runner (created by `sandbox-broker`, not by compose) | One ephemeral run per defect, from `aitown-housekeeper` | `housekeeper-net` only (`internal: true`): no route to `internal-net`, `hermes-net`, `edge-net` or the host | `runsc`, `cap_drop: ALL`, `no-new-privileges`, read-only rootfs, non-root, no mounts; initial ceilings 2 GiB, 1 CPU, 256 PIDs, 1200 s TTL (`BROKER_HOUSEKEEPER_*`) |

## Hub Image Supply Chain (build in CI, deploy by digest)

The self-built images (`hermes`, `sandbox-base`, `sandbox-broker`, `sandbox-egress-proxy`, `credential-gateway` and, for the opt-in Factory Housekeeper, `housekeeper` and `housekeeper-hub`) are **not built on the Hub host**. `.github/workflows/hub-images.yml` builds them with buildx and:

- **Pull requests:** build, Trivy gate (fixable `HIGH`/`CRITICAL` vulnerabilities and secrets fail the job, exceptions only via the time-bounded `.trivyignore.yaml`) and SPDX SBOM artifact. Nothing is pushed.
- **`main` and `v*` tags:** push to `ghcr.io/<owner>/aitown-<name>`, run the same Trivy gate on the pushed digest, then sign with keyless cosign (GitHub OIDC) and attach SLSA build provenance and an SBOM attestation. An image that fails the gate is never signed.

`hub/compose.yaml` consumes them as `${AITOWN_IMAGE_PREFIX}/aitown-<name>@${AITOWN_<NAME>_DIGEST}`. Set both in the `hub-core` profile (`secrets/examples/hub-core.example.yaml`; `aitown configure secrets apply` replaces the Hub `.env` with it), whose all-zero digests are placeholders that can never be pulled. Copy the digests from the `publish` job summary of the workflow run, then verify before starting anything:

```bash
make hub-images-verify AITOWN_REPOSITORY=<owner>/<repo>   # cosign verify + cosign verify-attestation (SLSA) for every configured digest
make hub-images-pull   AITOWN_REPOSITORY=<owner>/<repo>   # verify, pull (plus third-party images by digest), tag the sandbox base as $SANDBOX_BASE_IMAGE
docker compose -f hub/compose.yaml up -d
```

The verification identity is `https://github.com/<owner>/<repo>/.github/workflows/hub-images.yml@refs/heads/main` (or `refs/tags/v*`) with issuer `https://token.actions.githubusercontent.com`. Only `cosign` is required, and the `hub_ops` Ansible role installs it on the Hub from `security/artifacts.lock.yaml`: the provenance bundle `hub-images.yml` pushes to the registry is read by `cosign verify-attestation --type slsaprovenance1`, which needs no GitHub login. Where `gh` is installed and logged in (a workstation), the target also runs `gh attestation verify` against GitHub's attestation API; `gh` refuses that command without a login, so the Hub does not use it. The broker allowlist and factory keep requesting the local alias `aitown/sandbox-base:1.0.0`; `make hub-images-pull` tags the **verified** digest under that name.

**Local development:** `hub/compose.build.yaml` is an override that builds the images from source (`make hub-images-build`, or `docker compose --env-file hub/.env.example -f hub/compose.yaml -f hub/compose.build.yaml build`). Never use it on the production host. `make hub-toolchains-sync` runs the `sandbox-toolchains-init` profile with the verified, digest-pinned `aitown-sandbox-base` image.

### Reproducible image contents

- Every `FROM` is pinned by `sha256` digest (tag kept for Renovate), mirrored in `security/images.lock.yaml`. Debian/Alpine layers additionally run `apt-get upgrade` / `apk upgrade` so fixes published after the base digest are included; the Trivy gate guards the result.
- Hermes is installed from `hub/images/hermes/requirements.txt` with `pip install --require-hashes` (exact versions, every artifact hash-checked), and `hermes-agent` itself is fetched at the immutable commit its release tag points to (`HERMES_AGENT_VERSION` + `HERMES_AGENT_COMMIT`, currently `v1.0.0`; verified with `git rev-parse` after checkout and recorded as image labels `io.aitown.hermes-agent.{version,commit}`). Upstream blocks wheel/sdist builds outside Nix and resolves bundled assets from the source layout, so it is installed **editable** from the verified checkout at `/opt/hermes-agent` (without `.git`). Because there is no `.git`, the build writes Hermes's `install-stamp.json` with upstream's `write_install_stamp.py` (version, commit, `distribution: docker`, `updateMechanism: external`) and the `/etc/hermes/image-provenance.json` marker: without the stamp Hermes ≥ 1.0 reports version `unknown` and `hermes profile install` refuses the factory profiles (their `hermes_requires`), and the marker tells Hermes the filesystem is an immutable image it must never update in place.
- The lock is Hermes's own vetted dependency set: `make hermes-lock` (`hub/images/hermes/lock.sh`) checks that the tag resolves to the pinned commit, exports upstream's `uv.lock` at that commit as constraints, applies its `[tool.uv] override-dependencies` (for example the Pillow security floor), adds `requirements.in` and hash-locks the result for linux/amd64 CPython 3.14. Packages outside upstream's lock must be at least 3 days old on PyPI, the same quarantine upstream applies. Nothing from the Hermes checkout is executed.
- **Staying on the latest Hermes:** Renovate tracks the `NousResearch/hermes-agent` release tags with the `git-tags` datasource (no GitHub token needed; only `vX.Y.Z`, canary, rc and date tags are ignored) and opens a reviewed PR that bumps `HERMES_AGENT_VERSION`. Run `make hermes-lock` on that branch: it pins `HERMES_AGENT_COMMIT` to the commit the tag points to (`git-tags` reports annotated-tag objects, so Renovate never writes the commit) and regenerates `requirements.txt`; `factory/tests/test_upstream_pins.py` keeps the PR red until both record the same release. Read the release notes for breaking changes before merging, then follow the [upgrades runbook](runbooks/upgrades.md#5-hermes-agent-and-hermes-plugins).
- **Hermes package manager (PM):** Hermes ≥ 1.0 publishes every plugin through its own PM, and a Docker install must ship PM's runtime sealed in the image. The build stages, as upstream's image does, the tools pinned in PM's own lock (sha256-verified at download) into the read-only store `/opt/hermes-runtime/tools` (`HERMES_RUNTIME_DIR`) and PM's runtime into `/opt/hermes-runtime/pm-runtime`, and names both in the install stamp. PM expects uv, node, ffmpeg and ripgrep, so they are staged. The runtime stage installs `libatomic1`, which PM's node links against, and the `build + scan (hermes)` CI job fails if a staged tool cannot load its shared libraries or does not run. The optional Chromium is left out, because Hermes runs no browser. npm and pnpm are left out too, along with node's bundled npm/npx and the pip of PM's Python:
  - Every npm release bundles tar 7, and most tar 7 advisories are fixed only in tar 8, a new API that npm cannot load. The image scan gate therefore cannot pass with npm in the image.
  - This Hub never runs npm or pnpm: Hermes reaches no npm registry, npx MCP servers are disabled by policy, and pnpm is a build-only tool upstream.
  - PM reports `install out of sync (npm: not installed or outdated; pnpm: …)` at startup. In this image that notice is expected and changes nothing else.
  - The changed trees get fresh PM digests. The cost is image size: about 2.7 GB.
- **Optional extras baked in:** Hermes ≥ 1.0 ships providers, platforms and tool backends as extras that PM installs from PyPI on first use. Runtime Hermes has no PyPI route and runs with `HERMES_DISABLE_LAZY_INSTALLS=1`, so `lock.sh` locks the extras the factory uses into `requirements.txt`: `anthropic` (provider), `telegram` (gateway platform), `firecrawl` (web search and page reading for every profile, through the credential gateway) and `mcp` (the Lead's remote MCP server). Add an extra there before enabling a provider, platform or tool that needs one.
- **Browser-hosted Hermes Webapp (`dist-webapp`):** The `webapp_builder` stage runs `node apps/desktop/scripts/build-webapp.mjs` with PM's verified `pnpm` inside a throwaway stage, copying only the compiled static SPA (`/opt/hermes-agent/apps/desktop/dist-webapp`) into the runtime image so neither `npm`/`pnpm` nor `node_modules` enters runtime. `factory/config/home.yaml` enables the gateway's Webapp listener (`webapp.enabled: true`, `0.0.0.0:9119`, `dashboard.trusted_proxies` bounded to Docker's internal CIDRs) and `hub/images/hermes/entrypoint.sh` bridges `HERMES_DASHBOARD_PASSWORD` to Hermes's `BasicAuthProvider` (default username `admin`, signing key persisted in `${HERMES_HOME}/dashboard_auth/basic-signing-secret`), served over `aitown tunnel` (`http://127.0.0.1:9119`) and Caddy (`https://hermes.internal.<domain>`).
- **SQLite:** Debian's `libsqlite3` (3.40.1 in bookworm, 3.46.1 in trixie) has the [WAL-reset corruption bug](https://sqlite.org/wal.html#walresetbug) fixed in 3.51.3; on an affected library Hermes Agent ≥ 1.0 falls back to `journal_mode=DELETE`, where Kanban and session readers block on every write. The image builds SQLite from the checksum-pinned autoconf tarball (`sqlite` in `security/artifacts.lock.yaml`) on the same base digest, puts it first in the loader path for every process (Python's `sqlite3`, Hermes, plugins, the Holographic memory) and fails the build unless the linked library is ≥ 3.51.3 and passes an FTS5 trigram self-test, as upstream's own image does.
- **Debian trixie:** the Hermes and sandbox-base images use the Debian 13 (`trixie`) slim bases; the Go images use Alpine `3.25`.
- **Python version:** the Hermes image runs Python `3.14` (Hermes supports `>=3.11,<3.15` and gates its core dependencies on 3.14), `.mise.toml` pins the same `3.14.x`, and the factory CI matrix tests `3.14` (image runtime) and `3.15` (newest supported) from the committed `factory/uv.lock`.

The bootstrap and Hermes share `TOKENECONOMIZER_HOME=/var/lib/aitown/hermes-home/.tokeneconomizer` on the persistent home volume. A checkout under `/home/aitown` belongs to the disposable bootstrap container and disappears when it exits.

## Hermes Credential Boundary ([ADR-0010](adr/ADR-0010-credential-gateway-hermes-egress.md))

```
                 aitown-hermes-net (internal: true)
 hermes ──────────┬──────────────────────────────┐
 (placeholders)   │ http://aitown-credential-    │ HTTPS_PROXY=http://aitown-hermes-egress-proxy:3128
                  │ gateway:8080/<route>,        │
                  │ http://aitown-firecrawl:8080 │
                  ▼                              ▼
          credential-gateway             hermes-egress-proxy
          (injects the key)              (hub/hermes/egress-allowlist.yaml)
                  │ edge-net                     │ edge-net
                  ▼                              ▼
    api.anthropic.com, api.openai.com,     OAuth providers, MCP host,
    api.kilo.ai, generativelanguage...,    models.dev, Forgejo
    api.telegram.org, api.firecrawl.dev,
    Woodpecker (Tailnet)
```

- **Placeholders, not keys.** `aitown configure secrets apply` derives `hermes/credential-gateway.env` from the `hub-credential-gateway` profile: for each configured key, Hermes gets `aitown-credential-gateway` (Telegram: `0:aitown-credential-gateway`) and the base URL of its gateway route (`ANTHROPIC_BASE_URL=…/anthropic`, `OPENAI_BASE_URL=…/openai/v1`, `KILOCODE_BASE_URL=…/kilocode`, `GEMINI_BASE_URL=…/google`). The factory installer points the Telegram platform at `…/telegram/bot` and the Woodpecker plugin uses `…/woodpecker`. The gateway strips whatever credential the caller sends and injects the real one.
- **What the gateway refuses:** unknown routes (`404`), routes without a configured credential (`503`), methods outside a route's list (`405`), `CONNECT`/absolute-form/`Upgrade` requests (`400`), bodies over `max_request_body_mb` (`413`) and any upstream that resolves to a loopback, private, link-local/metadata or CGNAT address (only the `woodpecker` route may reach the Tailnet), plus paths outside a route's `paths` list (`404`) and Firecrawl requests that fail provenance (`400`/`403`). Each request is logged as one JSON line without the credential.
- **Web research ([ADR-0011](adr/ADR-0011-web-research-provenance.md)):** every profile's `web_search` and `web_extract` use Firecrawl. `firecrawl-py` drops the path of its base URL, so Hermes reaches the gateway's `firecrawl` route through the network alias `aitown-firecrawl` with `FIRECRAWL_API_URL=http://aitown-firecrawl:8080`. The route allows only `/v2/search` and `/v2/scrape` with listed JSON fields (no `actions`, `headers` or `webhook`). It scrapes a URL only when a search on the route returned it, or when it is a query-less page on a trusted documentation host. Anything else answers `403` without reaching Firecrawl, and the gateway logs `provenance denied: <host>`.
- **What still goes through the egress proxy:** the OAuth subscription providers (`openai-codex`, `claude-subscription-directsdk` via `api.anthropic.com`/`platform.claude.com`/`claude.ai`/`claude.com`, `google-ai-ultra` via `oauth2.googleapis.com`/`generativelanguage.googleapis.com`, and `nous`), whose tokens Hermes refreshes itself and keeps in `hermes-home`, the `models.dev` metadata catalog, the Lead's MCP server and Forgejo. Every host is listed with a justification; GitHub and wildcards fail the audit. The proxy logs every denial as a JSON line (`docker logs aitown-hermes-egress-proxy`), which is where a missing host shows up.
- **Installs happen before, not during, runtime.** `hermes-bootstrap` runs `install_profiles.py apply` on `edge-net` with no secret, then exits; Hermes starts only after it succeeds (`service_completed_successfully`). `docker compose up -d` re-runs it, so a change to `factory/` is applied by redeploying the stack.
- **Audited:** `sec-hub-hermes-credential-boundary` (see [Security Model](security-model.md)).

## gVisor Sandbox Execution & Multi-Stack Toolchains

When `hermes` dispatches an `engineer` or `reviewer` worker on Hub (`docker-gvisor` mode):
1. Worker provider `DockerGVisorEnvironment` (`factory/sandbox/__init__.py`) calls `POST /v1/sandboxes` over `/run/sandbox-broker/broker.sock`.
2. `internal/sandboxbroker` validates `task_id`, allowlisted image (`aitown/sandbox-base:1.0.0`), concurrency (`3` max Hub workers, enabled by removing heavy DB memory containers), CPU (`1.5` vCPU), memory (`2048 MiB` cap), PIDs (`512` limit), and spawns the container under Docker runtime **`runsc`** (`--systemd-cgroup`).
3. `aitown-sandbox-net` is configured as `internal: true` (zero direct internet, raw sockets, or Tailnet access). `sandbox-broker` automatically injects `HTTP_PROXY`/`HTTPS_PROXY` pointing to `sandbox-egress-proxy:3128` (and rejects user overrides), allowing package managers (`go`, `npm`/`pnpm`/`bun`, `pip`/`uv`, `cargo`, `nuget`, `maven`/`gradle`) to reach only allowlisted domains in `hub/sandbox/egress-allowlist.yaml` with anti-DNS-rebinding SSRF IP filtering. gVisor sandboxes cannot use Docker's embedded DNS on a user-defined network, so the broker writes the proxy's `aitown-sandbox-net` address into each sandbox's `/etc/hosts` (`ExtraHosts`) when it creates it.
4. `hub/sandbox/mise.toml` (installed into the shared `/toolchains` volume via `make hub-toolchains-sync`) provisions **Go, Node.js/pnpm/Bun, Python/uv, Rust, .NET SDK, and Java (Temurin JDK)** with gVisor-safe runtime defaults (`DOTNET_EnableWriteXorExecute=0`, `JAVA_TOOL_OPTIONS=-XX:MaxRAMPercentage=65.0`, `CARGO_BUILD_JOBS=2`, `GOTMPDIR=/home/agent`, and per-task writable cache stores).
5. On completion or timeout (`ttl_seconds`), `cleanup()` calls `DELETE /v1/sandboxes/{id}` so ephemeral containers never accumulate on disk.

### Broker hardening: isolation, exec scope, timeouts, socket access

- **Managed-only exec/delete.** Before `exec` or `DELETE`, the broker inspects the target and requires the label `aitown.io/managed-by=sandbox-broker` **and** `HostConfig.Runtime == "runsc"`; anything else (`aitown-caddy`, `aitown-komodo-core`, a labelled `runc` container, unknown names) gets `404 sandbox not found`, so the API never confirms other containers exist. The broker operates on the full container ID returned by inspect, and exec `workdir` is confined to `/workspaces/<task-id>` (task id from the `aitown.io/task-id` label).
- **Per-task workspace, read-only toolchains.** Each sandbox mounts only its own subdirectory of the workspaces volume (`VolumeOptions.Subpath`, Engine API 1.45) at `/workspaces/<task-id>`; the broker mounts the volume itself and creates `<task-id>` (uid/gid 1000, mode `0750`) beforehand because Docker requires the subpath to exist. `/toolchains` is mounted **read-only**; only the `sandbox-toolchains-init` profile writes it. Writable build caches (`GOCACHE`, `GOPATH`, `CARGO_HOME`, npm/pnpm/uv/bun/nuget/gradle, `MISE_CACHE_DIR`) use `/cache`, a disk-backed mount of only `<task-id>/.aitown-cache` (mode `0700`) from that task's workspace. This avoids filling a 1 GiB tmpfs and charging package payloads against the worker's memory limit. Caches persist with the task workspace; they have no separate disk quota, so monitor Hub disk capacity and remove only caches belonging to completed tasks. `/tmp`, `/var/tmp` and the home directory remain bounded tmpfs mounts. Toolchain initialization installs serially within its existing memory limit. .NET SDK 11.0.101 is the default; SDK 10.0.405 remains provisioned for explicitly selected legacy builds.
  - **Trade-off:** caches are no longer shared between tasks, so a task downloads what it needs through the egress proxy and can reuse its disk cache on a retry; in exchange, one task can no longer read or modify another task's workspace (including planting `.git/hooks`) or poison `/toolchains/shims` for every future sandbox. Toolchain *installs* (mise, rustup, shims) remain shared but immutable from inside sandboxes.
- **Exec timeouts.** The Docker client has no overall timeout (control calls use 30 s, create/start 90 s); exec is bounded by `timeout_seconds` (default `BROKER_DEFAULT_EXEC_SECONDS=600`, ceiling `BROKER_MAX_EXEC_SECONDS=1800`, never above the sandbox TTL; larger requests get `400`). Because Docker has no exec-kill API, the command is wrapped with coreutils `timeout --kill-after=10s <n>s --`, which TERMs then KILLs the process group inside the sandbox (exit `124`/`137`, `timed_out: true` in the response). The Python client waits `timeout + 10 s kill + 15 s drain + 10 s margin`.
- **Concurrency.** Limit check and creation are serialized by a broker mutex, and `created`/`running`/`restarting`/`paused` containers all count against `BROKER_MAX_CONCURRENT`.
- **Socket access without root.** The broker runs as uid `1000` with `group_add` for the host Docker socket GID (`DOCKER_GID`, `getent group docker | cut -d: -f3`) and for `BROKER_SOCKET_GID`; it creates `broker.sock` with mode `0660` and group `BROKER_SOCKET_GID` (chgrp to a group it belongs to needs no `CAP_CHOWN`). Hermes joins the same group via `group_add`. Set both variables in the Hub `.env` (see `hub/.env.example`). The broker also runs with `network_mode: none` and a read-only root filesystem; it needs only `broker.sock` and `docker.sock`.


## Private Administrative Access

No Hub administrative panel listens on a public interface:

- Via **Headscale MagicDNS**: open the internal domains (`*.internal.example.com`) routed by Caddy with valid TLS directly.
- Via **`aitown tunnel`**: forward ports locally over key-authenticated SSH (Hermes `:9119`, Komodo `:9120`, plus the Spoke ports).

## Next Steps

- [Spoke Cluster](spoke-cluster.md)
- [Software Factory](software-factory.md)
- [ADR-0002: Containerized Hub with Docker + gVisor and Komodo](adr/ADR-0002-containerized-hub-gvisor-komodo.md)
