---
name: aitown-hub-ops
description: Operate the containerized Hub VPS (Docker, gVisor, Headscale, Komodo, Hermes, sandbox-broker).
---

# Hub Operations

- Control plane runtime runs 100% in Docker Compose (`hub/compose.yaml`) over Ubuntu 26.04 LTS + `nftables` (`:443/tcp` + `:3478/udp` public only).
- Hermes Agent containers never receive `/var/run/docker.sock`; ephemeral sandboxes spawn exclusively through `sandbox-broker` using gVisor (`runsc`).
- Access Hermes Dashboard (`:9119`) and Komodo (`:9120`) via Tailnet HTTPS or `aitown tunnel --target hub`. The Architect Lead's Holographic SQLite memory (Lead-only; workers have none, ADR-0009) lives locally inside Hermes at `/var/lib/aitown/hermes-home/memory/factory_memory.db`; export it with `factory/scripts/memory_export.py`.
- Verify health with `aitown status --strict --target hub --json`.
