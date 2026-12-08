# Hub Stack (`docs/en/hub-stack.md`)

> **[English](hub-stack.md) | [Português (BR)](../pt-BR/hub-stack.md)**

The Hub VPS (`2 vCPU / 8 GB / 100 GB`) runs every control-plane service in containers managed by Docker Engine + Compose (`hub/compose.yaml`) and reconciled by Komodo.

## Container Inventory (`hub/compose.yaml`)

| Service | Purpose | Network / Ports | Privileges & Isolation |
|---|---|---|---|
| `headscale` | Tailscale coordination server + DERP relay | Public `:443/tcp` (TLS-ALPN-01), `:3478/udp` (DERP); internal ACL `hub/headscale/acl.hujson` | Non-root container, digest-pinned |
| `caddy` | Reverse proxy issuing wildcard Tailnet certs via Cloudflare DNS-01 | Bound only to `${HUB_TAILNET_IP}:443/tcp` | Custom `caddy-cloudflare` digest-pinned |
| `komodo-core` / `komodo-periphery` | GitOps container dashboard & Compose reconciler | Loopback/Tailnet `:9120` via Caddy or `aitown tunnel` | Isolated control net; zero public ports |
| `sandbox-broker` | Go daemon (`cmd/sandbox-broker`) managing gVisor `runsc` containers | Loopback/Unix socket `broker-sock` only | Holds `docker.sock`; rejects privileged requests & binds |
| `hermes` | AI Agent gateway (`architect-lead` + Kanban dispatcher + `factory/`) | Loopback `:9119` | **Zero `docker.sock`**, mounts `/run/sandbox-broker/broker.sock` + read-only `factory/` |
| `hindsight-api` / `hindsight-ui` + `pgvector` | Vector + episodic AI memory (`aitown_factory` bank) | Loopback `:8888`, private DB net | Non-public Docker bridge |

## gVisor Sandbox Execution & Multi-Stack Toolchains

When `hermes` dispatches an `engineer` or `reviewer` worker on Hub (`docker-gvisor` mode):
1. Worker provider `DockerGVisorEnvironment` (`factory/sandbox/__init__.py`) calls `POST /v1/sandboxes` over `/run/sandbox-broker/broker.sock`.
2. `internal/sandboxbroker` validates `task_id`, allowlisted image (`aitown/sandbox-base:1.0.0`), CPU (`1.5` vCPU), memory (`2048 MiB` cap), PIDs (`512` limit), and spawns the container under Docker runtime **`runsc`** (`--systemd-cgroup`).
3. `hub/sandbox/mise.toml` (installed into the shared `/toolchains` volume via `make hub-toolchains-sync`) provisions **Go, Node.js/pnpm/Bun, Python/uv, Rust, .NET SDK, and Java (Temurin JDK)** with gVisor-safe runtime defaults (`DOTNET_EnableWriteXorExecute=0`, `JAVA_TOOL_OPTIONS=-XX:MaxRAMPercentage=65.0`, `CARGO_BUILD_JOBS=2`, `GOTMPDIR=/home/agent`, and shared `/toolchains/cache/*` stores).
4. On completion or timeout (`ttl_seconds`), `cleanup()` calls `DELETE /v1/sandboxes/{id}` so ephemeral containers never accumulate on disk.
