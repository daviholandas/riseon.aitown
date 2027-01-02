[English](README.md) | [Português](../../pt-BR/adr/README.md)

# Architecture Decision Records (ADRs)

This directory documents the core architectural decisions behind **AI Town** (`riseon.aitown`), explaining why each boundary, runtime, and security tradeoff was chosen for a self-hosted dual-VPS autonomous software factory.

| ADR | Title | Status |
|---|---|---|
| [ADR-0001](ADR-0001-dual-vps-hub-spoke.md) | Dual-VPS Hub & Spoke Separation | Accepted |
| [ADR-0002](ADR-0002-containerized-hub-gvisor-komodo.md) | 100% Containerized Hub with Docker + gVisor & Komodo | Accepted |
| [ADR-0003](ADR-0003-on-prem-forgejo-woodpecker.md) | On-Premise Forgejo & Woodpecker CI (Kubernetes Backend) | Accepted |
| [ADR-0004](ADR-0004-envoy-gateway-cert-manager-dns01.md) | Envoy Gateway Isolation & cert-manager DNS-01 TLS | Accepted |
| [ADR-0005](ADR-0005-absorbed-factory-governance.md) | Absorbing Governance Factory into `riseon.aitown` & Dropping TUI | Accepted |
| [ADR-0006](ADR-0006-zero-trust-headscale-sops.md) | Zero-Trust Private Mesh via Headscale & Workstation-Only SOPS/age | Accepted |
| [ADR-0007](ADR-0007-ci-pod-security-and-registry-path.md) | CI Pod Security, Build Pool & In-Cluster Delivery Path | Accepted |
| [ADR-0008](ADR-0008-gitops-least-privilege-and-image-admission.md) | GitOps Least Privilege, Reconciled Policies, Control-Plane Default-Deny & Signed-Image Admission | Accepted |
| [ADR-0009](ADR-0009-lead-only-memory.md) | Lead-only Long-Term Memory (Holographic) and Memory-less Workers | Accepted |
| [ADR-0010](ADR-0010-credential-gateway-hermes-egress.md) | Credential Gateway and Hermes Egress Lockdown | Accepted |
| [ADR-0011](ADR-0011-web-research-provenance.md) | Web Research through Firecrawl with URL Provenance | Accepted |
| [ADR-0012](ADR-0012-guided-setup-tui.md) | Guided Setup TUI (`aitown configure`) and Generated Derived Config | Accepted |
| [ADR-0013](ADR-0013-factory-housekeeper.md) | Factory Housekeeper — Agile Orca + `omp` Operator Agent (Zero Hub Containers) | Accepted |
| [ADR-0014](ADR-0014-scoped-instruction-file-write-guard.md) | Deterministic Scoped Instruction-File Write Guard for Headless Workers | Accepted |
| [ADR-0015](ADR-0015-factory-v2.md) | Factory V2 | Accepted |
| [ADR-0016](ADR-0016-agent-clis-and-coordinator.md) | Agent CLIs coordinated by Hermes | Accepted |
| [ADR-0017](ADR-0017-pi-replaces-omp.md) | pi replaces omp | Accepted |
| [ADR-0018](ADR-0018-react-dashboard.md) | React and TypeScript for the dashboard | Accepted |
| [ADR-0019](ADR-0019-factory-database.md) | SQLite database for the factory state | Accepted |

## Naming & Convention

All ADRs are maintained in parallel across [English](../adr/README.md) and [Português](../../pt-BR/adr/README.md) with identical identifiers and decision records.
