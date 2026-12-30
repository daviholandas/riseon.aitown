[English](ADR-0001-dual-vps-hub-spoke.md) | [Português](../../pt-BR/adr/ADR-0001-dual-vps-hub-spoke.md)

# ADR-0001: Dual-VPS Hub & Spoke Separation

> **Note (V2):** the nodes are now named `bright` (VPS 1, formerly "Hub") and `handover` (VPS 2, formerly "Spoke" or "products node"). This record keeps the names of its time.

- **Status:** Accepted
- **Scope:** Overall infrastructure topology

## Context

Running autonomous AI agents, semantic memory databases, a container sandbox runtime, Git hosting, CI runners, GitOps controllers, and product workloads on a single VPS mixes untrusted build/execution blast radius with coordination secrets and memory state, while overloading memory on modest instances. With two VPS nodes available (`2 vCPU / 8 GB / 100 GB` and `4 vCPU / 16 GB / 200 GB`), we can cleanly isolate control and build planes.

## Decision

Split the platform into two physically separate nodes linked over an encrypted Headscale/WireGuard mesh:

1. **Hub (`2 vCPU / 8 GB / 100 GB`)** — Dedicated to the **control plane and AI brain**:
   - Headscale coordination server + DERP relay
   - Caddy internal Tailnet reverse proxy
   - Komodo container management
   - `sandbox-broker` + Docker/gVisor (`runsc`) fast agent sandboxes
   - Hermes Agent + absorbed Software Factory (`factory/`)
   - Offline SQLite+FTS5+HRR factory memory (`holographic` plugin inside `hermes-home`; Architect Lead only since [ADR-0009](ADR-0009-lead-only-memory.md))
2. **Spoke (`4 vCPU / 16 GB / 200 GB`)** — Dedicated to **CI/CD, cluster GitOps, and workload hosting**:
   - Single-node K3s cluster managed via Argo CD (`spoke/clusters/main/`)
   - Forgejo (Git + OCI container registry)
   - Woodpecker CI (Kubernetes backend with rootless Buildah)
   - Envoy Gateway (`internal-gateway` vs opt-in `public-gateway`) + cert-manager
   - VictoriaMetrics + Grafana + Renovate + isolated `products` namespace

## Consequences

- **Strong blast-radius isolation:** Untrusted product builds, Kubernetes CI Pods, and optional public HTTPS apps live on the Spoke and cannot read Hub agent memory or orchestration state directly.
- **Right-sized compute:** Heavy CI builds, Kubernetes control plane overhead, and product pods run on the `4 vCPU / 16 GB` Spoke, leaving the `2 vCPU / 8 GB` Hub deterministic and responsive.
- **Explicit network boundary:** Hub-to-Spoke traffic is strictly governed by Headscale ACLs and read-only Kubernetes RBAC (`hermes-observer`) or Forge API tokens.
