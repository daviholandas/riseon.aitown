# Hub Stack (`docs/en/hub-stack.md`)

> **[English](hub-stack.md) | [Português (BR)](../pt-BR/hub-stack.md)**

The Hub VPS (`2 vCPU / 8 GB / 100 GB`) runs every control-plane service in containers managed by Docker Engine + Compose (`hub/compose.yaml`) and reconciled by Komodo.

## Container Inventory (`hub/compose.yaml`)

| Service | Purpose | Network / Ports | Privileges & Isolation |
|---|---|---|---|
| `headscale` | Tailscale coordination server + DERP relay | Public `:443/tcp` (TLS-ALPN-01), `:3478/udp` (DERP); internal ACL `hub/headscale/acl.hujson` | Non-root container, digest-pinned |
| `caddy` | Reverse proxy issuing wildcard Tailnet certs via Cloudflare DNS-01 | Bound only to `${HUB_TAILNET_IP}:443/tcp` | Custom `caddy-cloudflare` digest-pinned |
| `komodo-core` / `komodo-periphery` | GitOps container dashboard & Compose reconciler | Loopback/Tailnet `:9120` via Caddy or `aitown tunnel` | Isolated control net; zero public ports |
| `sandbox-egress-proxy` | L7 domain-allowlisted proxy (`cmd/sandbox-egress-proxy`) blocking SSRF/private IPs (`64m`) | `sandbox-net` + `edge-net` (`:3128`) | Read-only rootfs, non-root `65532`, `CapDrop: ALL`, `hub/sandbox/egress-allowlist.yaml` |
| `sandbox-broker` | Go daemon (`cmd/sandbox-broker`) managing up to 3 concurrent gVisor `runsc` containers | Loopback/Unix socket `broker-sock` only | Holds `docker.sock`; injects `HTTP_PROXY`/`HTTPS_PROXY` & rejects overrides |
| `hermes` | AI Agent gateway (`architect-lead` + Kanban dispatcher + `factory/`) with pre-installed `cryptography` (Hermes Mobile) & offline **Holographic** SQLite+FTS5+HRR memory (`numpy`+`snowballstemmer`) | Loopback `:9119` (via Caddy `https://hermes.internal.<domain>`) | **Zero `docker.sock`**, zero external agent CLIs, mounts `broker.sock` + read-only `factory/` |

### Day-2 services (metrics and backups)

| Service | Purpose | Isolation |
|---|---|---|
| `node-exporter` | Hub host metrics + textfile metrics (container health, backup timestamps) on `127.0.0.1:9100` | host network namespace, loopback only, non-root `65534`, read-only, `cap_drop: ALL`, digest-pinned; its only mount is the world-readable textfile directory (**no `docker.sock`, no `/` bind**) |
| `vmagent` | scrapes node-exporter and `remote_write`s to the Spoke ingest over the Tailnet (`SPOKE_TAILNET_IP:8428`, bearer token from `monitoring/.env`) with `node_role="hub"` | host network (reaches `tailscale0`), non-root, read-only, bounded tmpfs queue, digest-pinned |
| `backup` (profile `backup`, never started by `up`) | digest-pinned restic client used by `aitown-hub-backup` / `aitown-hub-restore-drill` | staging mounted read-only; root with only `DAC_READ_SEARCH`, `CHOWN`, `FOWNER` so snapshots keep file owners; read-only rootfs; no `docker.sock` |

**Why a host systemd timer for backups** (rather than a compose service on its own schedule): a consistent copy needs the SQLite online-backup API on the volume files and the container-health exporter needs `docker inspect`, so the orchestration belongs to the one component that legitimately talks to Docker — the host. The restic container itself stays unprivileged and network-only. The scripts, units and directories are installed by the Ansible role `hub_ops` (`aitown-hub-backup`, `aitown-hub-restore-drill`, `aitown-hub-container-metrics`). See the [observability](runbooks/observability.md) and [recovery](runbooks/recovery.md#5-backups) runbooks.

`DOCKER_GID` / `BROKER_SOCKET_GID` are discovered automatically: `aitown setup --role hub` reads the host `docker` group and upserts both into `hub/.env` (`make hub-env-sync` does the same by hand; `aitown secrets apply` replaces `.env`, so re-run it afterwards). The same command now runs `make hub-images-pull` (cosign + SLSA verification of every digest, requires `AITOWN_REPOSITORY` in `hub/.env`) and starts the stack with `docker compose up -d --no-build --pull never`.

## Hub Image Supply Chain (build in CI, deploy by digest)

The four self-built images (`hermes`, `sandbox-base`, `sandbox-broker`, `sandbox-egress-proxy`) are **not built on the Hub host**. `.github/workflows/hub-images.yml` builds them with buildx and:

- **Pull requests:** build, Trivy gate (fixable `HIGH`/`CRITICAL` vulnerabilities and secrets fail the job, exceptions only via the time-bounded `.trivyignore.yaml`) and SPDX SBOM artifact. Nothing is pushed.
- **`main` and `v*` tags:** push to `ghcr.io/<owner>/aitown-<name>`, run the same Trivy gate on the pushed digest, then sign with keyless cosign (GitHub OIDC) and attach SLSA build provenance and an SBOM attestation. An image that fails the gate is never signed.

`hub/compose.yaml` consumes them as `${AITOWN_IMAGE_PREFIX}/aitown-<name>@${AITOWN_<NAME>_DIGEST}` (set both in the Hub `.env`; see `hub/.env.example`, whose all-zero digests are placeholders that can never be pulled). Copy the digests from the `publish` job summary of the workflow run, then verify before starting anything:

```bash
make hub-images-verify AITOWN_REPOSITORY=<owner>/<repo>   # cosign verify + gh attestation verify for all four digests
make hub-images-pull   AITOWN_REPOSITORY=<owner>/<repo>   # verify, pull, and tag the sandbox base as $SANDBOX_BASE_IMAGE
docker compose -f hub/compose.yaml up -d
```

The verification identity is `https://github.com/<owner>/<repo>/.github/workflows/hub-images.yml@refs/heads/main` (or `refs/tags/v*`) with issuer `https://token.actions.githubusercontent.com`. The broker allowlist and factory keep requesting the local alias `aitown/sandbox-base:1.0.0`; `make hub-images-pull` tags the **verified** digest under that name.

**Local development:** `hub/compose.build.yaml` is an override that builds the images from source (`make hub-images-build`, or `docker compose --env-file hub/.env.example -f hub/compose.yaml -f hub/compose.build.yaml build`). Never use it on the production host. `make hub-toolchains-sync` runs the `sandbox-toolchains-init` profile with the verified, digest-pinned `aitown-sandbox-base` image.

### Reproducible image contents

- Every `FROM` is pinned by `sha256` digest (tag kept for Renovate), mirrored in `security/images.lock.yaml`. Debian/Alpine layers additionally run `apt-get upgrade` / `apk upgrade` so fixes published after the base digest are included; the Trivy gate guards the result.
- Hermes is installed from `hub/images/hermes/requirements.txt` with `pip install --require-hashes` (exact versions, every artifact hash-checked), and `hermes-agent` itself is fetched at an immutable commit SHA (`HERMES_AGENT_COMMIT`, verified with `git rev-parse` after checkout). Upstream blocks wheel/sdist builds outside Nix and resolves bundled assets from the source layout, so it is installed **editable** from the verified checkout at `/opt/hermes-agent` (without `.git`).
- To bump Hermes: set the new commit in the Dockerfile, regenerate the lock with `uv pip compile <hermes pyproject at that commit> hub/images/hermes/requirements.in --generate-hashes --python-platform x86_64-unknown-linux-gnu --python-version 3.14 --no-header -o hub/images/hermes/requirements.txt`, and review the diff. Renovate intentionally does not touch these files.
- **Python version:** the Hermes image runs Python `3.14` (Hermes supports `>=3.11,<3.15` and gates its core dependencies on 3.14), `.mise.toml` pins the same `3.14.x`, and the factory CI matrix tests `3.14` (image runtime) and `3.15` (newest supported) from the committed `factory/uv.lock`.

## gVisor Sandbox Execution & Multi-Stack Toolchains

When `hermes` dispatches an `engineer` or `reviewer` worker on Hub (`docker-gvisor` mode):
1. Worker provider `DockerGVisorEnvironment` (`factory/sandbox/__init__.py`) calls `POST /v1/sandboxes` over `/run/sandbox-broker/broker.sock`.
2. `internal/sandboxbroker` validates `task_id`, allowlisted image (`aitown/sandbox-base:1.0.0`), concurrency (`3` max Hub workers, enabled by removing heavy DB memory containers), CPU (`1.5` vCPU), memory (`2048 MiB` cap), PIDs (`512` limit), and spawns the container under Docker runtime **`runsc`** (`--systemd-cgroup`).
3. `aitown-sandbox-net` is configured as `internal: true` (zero direct internet, raw sockets, or Tailnet access). `sandbox-broker` automatically injects `HTTP_PROXY`/`HTTPS_PROXY` pointing to `sandbox-egress-proxy:3128` (and rejects user overrides), allowing package managers (`go`, `npm`/`pnpm`/`bun`, `pip`/`uv`, `cargo`, `nuget`, `maven`/`gradle`) to reach only allowlisted domains in `hub/sandbox/egress-allowlist.yaml` with anti-DNS-rebinding SSRF IP filtering.
4. `hub/sandbox/mise.toml` (installed into the shared `/toolchains` volume via `make hub-toolchains-sync`) provisions **Go, Node.js/pnpm/Bun, Python/uv, Rust, .NET SDK, and Java (Temurin JDK)** with gVisor-safe runtime defaults (`DOTNET_EnableWriteXorExecute=0`, `JAVA_TOOL_OPTIONS=-XX:MaxRAMPercentage=65.0`, `CARGO_BUILD_JOBS=2`, `GOTMPDIR=/home/agent`, and shared `/toolchains/cache/*` stores).
5. On completion or timeout (`ttl_seconds`), `cleanup()` calls `DELETE /v1/sandboxes/{id}` so ephemeral containers never accumulate on disk.

### Broker hardening: isolation, exec scope, timeouts, socket access

- **Managed-only exec/delete.** Before `exec` or `DELETE`, the broker inspects the target and requires the label `aitown.io/managed-by=sandbox-broker` **and** `HostConfig.Runtime == "runsc"`; anything else (`aitown-caddy`, `aitown-komodo-core`, a labelled `runc` container, unknown names) gets `404 sandbox not found`, so the API never confirms other containers exist. The broker operates on the full container ID returned by inspect, and exec `workdir` is confined to `/workspaces/<task-id>` (task id from the `aitown.io/task-id` label).
- **Per-task workspace, read-only toolchains.** Each sandbox mounts only its own subdirectory of the workspaces volume (`VolumeOptions.Subpath`, Engine API 1.45) at `/workspaces/<task-id>`; the broker mounts the volume itself and creates `<task-id>` (uid/gid 1000, mode `0750`) beforehand because Docker requires the subpath to exist. `/toolchains` is mounted **read-only**; only the `sandbox-toolchains-init` profile writes it. Writable build caches (`GOCACHE`, `GOPATH`, `CARGO_HOME`, npm/pnpm/uv/bun/nuget/gradle, `MISE_CACHE_DIR`) are redirected to a private, size-limited tmpfs at `/cache` (`BROKER_CACHE_TMPFS_MB`, default `1024`) that disappears with the sandbox.
  - **Trade-off:** caches are no longer shared between tasks, so every sandbox re-downloads what it needs (through the egress proxy) and cache memory counts against the sandbox memory limit; in exchange, one task can no longer read or modify another task's workspace (including planting `.git/hooks`) or poison `/toolchains/shims` for every future sandbox. Toolchain *installs* (mise, rustup, shims) remain shared but immutable from inside sandboxes.
- **Exec timeouts.** The Docker client has no overall timeout (control calls use 30 s, create/start 90 s); exec is bounded by `timeout_seconds` (default `BROKER_DEFAULT_EXEC_SECONDS=600`, ceiling `BROKER_MAX_EXEC_SECONDS=1800`, never above the sandbox TTL; larger requests get `400`). Because Docker has no exec-kill API, the command is wrapped with coreutils `timeout --kill-after=10s <n>s --`, which TERMs then KILLs the process group inside the sandbox (exit `124`/`137`, `timed_out: true` in the response). The Python client waits `timeout + 10 s kill + 15 s drain + 10 s margin`.
- **Concurrency.** Limit check and creation are serialized by a broker mutex, and `created`/`running`/`restarting`/`paused` containers all count against `BROKER_MAX_CONCURRENT`.
- **Socket access without root.** The broker runs as uid `1000` with `group_add` for the host Docker socket GID (`DOCKER_GID`, `getent group docker | cut -d: -f3`) and for `BROKER_SOCKET_GID`; it creates `broker.sock` with mode `0660` and group `BROKER_SOCKET_GID` (chgrp to a group it belongs to needs no `CAP_CHOWN`). Hermes joins the same group via `group_add`. Set both variables in the Hub `.env` (see `hub/.env.example`). The broker also runs with `network_mode: none` and a read-only root filesystem; it needs only `broker.sock` and `docker.sock`.
