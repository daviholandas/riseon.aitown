[English](ADR-0002-containerized-hub-gvisor-komodo.md) | [Português](../../pt-BR/adr/ADR-0002-containerized-hub-gvisor-komodo.md)

# ADR-0002: 100% Containerized Hub with Docker + gVisor & Komodo

> **Note (V2):** the nodes are now named `bright` (VPS 1, formerly "Hub") and `handover` (VPS 2, formerly "Spoke" or "products node"). This record keeps the names of its time.

- **Status:** Accepted
- **Scope:** Hub runtime, container orchestration, and AI agent sandboxing

## Context

Historically, host-level `bubblewrap` sandboxes shared host toolchain state and required delicate host-side filesystem/tool lifecycle management. Furthermore, running orchestration components directly as mixed systemd units complicated upgrades, rollback, and isolation. However, mounting `docker.sock` directly into the Hermes agent container would effectively grant root-equivalent host takeover if an agent prompt or tool were compromised.

## Decision

1. **100% Containerized Hub Stack:** Every Hub application (`headscale`, `caddy`, `komodo-core`, `komodo-periphery`, `sandbox-broker`, `sandbox-egress-proxy`, `hermes`) runs as a digest-pinned container (`security/images.lock.yaml`) managed declaratively via Docker Compose and monitored/operated via **Komodo**, with offline factory memory via the `holographic` SQLite+FTS5+HRR plugin inside `hermes-home` (Architect Lead only since [ADR-0009](ADR-0009-lead-only-memory.md)).
2. **Brokered gVisor (`runsc`) Sandboxes:** Agent execution containers run under the **`runsc` (gVisor)** OCI user-space kernel runtime, NOT standard `runc`.
3. **Zero `docker.sock` in Hermes:** The `hermes` container never mounts `/var/run/docker.sock`. Instead, all sandbox lifecycle calls go over an internal authenticated socket/API to **`sandbox-broker`** (`cmd/sandbox-broker` + `internal/sandboxbroker`), which validates allowed images (from `images.lock.yaml`), enforces `Runtime: runsc`, drops capabilities, caps CPU/memory/PIDs, enforces workspace bind policies, and enforces container TTLs.

## Consequences

- **Kernel attack surface reduction:** gVisor intercepts application syscalls in user space, drastically reducing container-escape exposure from untrusted AI-generated code compared to `runc` or host `bubblewrap`.
- **Least privilege for agents:** Even full code execution inside `hermes` cannot inspect sibling containers, modify host firewall rules, or escape `sandbox-broker` allowlists.
- **Uniform container-only sandboxing:** 100% of coding and review worker execution (`engineer`, `reviewer`) runs exclusively in Hub `docker-gvisor` (`runsc`) containers over `aitown-sandbox-net` + `sandbox-egress-proxy`, eliminating Spoke Pod-creation RBAC and Kubernetes Pod startup latency.
