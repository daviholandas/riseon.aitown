---
name: aitown-hub-ops
description: Operate the containerized Hub VPS (Docker, gVisor, Headscale, Komodo, Hermes, sandbox-broker).
---

# Hub Operations

- Control plane runtime runs 100% in Docker Compose (`hub/compose.yaml`) over Ubuntu 24.04 + `nftables` (`:443/tcp` + `:3478/udp` public only).
- Hermes Agent containers never receive `/var/run/docker.sock`; ephemeral sandboxes spawn exclusively through `sandbox-broker` using gVisor (`runsc`).
- Access Hermes Dashboard (`:9119`), Komodo (`:9120`), and Hindsight (`:8888`) via Tailnet HTTPS or `aitown tunnel --target hub`.
- Verify health with `aitown doctor --target hub --json`.
