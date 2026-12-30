[English](ADR-0003-on-prem-forgejo-woodpecker.md) | [Português](../../pt-BR/adr/ADR-0003-on-prem-forgejo-woodpecker.md)

# ADR-0003: On-Premise Forgejo & Woodpecker CI (Kubernetes Backend)

> **Note (V2):** the nodes are now named `bright` (VPS 1, formerly "Hub") and `handover` (VPS 2, formerly "Spoke" or "products node"). This record keeps the names of its time.

- **Status:** Accepted
- **Scope:** Spoke source forge, OCI registry, and continuous integration

## Context

Previously, all product repositories, CI runners, and OCI registries depended exclusively on external hosted platforms (GitHub + GHCR). Running a dedicated `4 vCPU / 16 GB` Spoke makes self-hosted Git, OCI image storage, and private CI pipelines feasible without external runner queues or public exposure of internal product repositories—while external GitHub integration remains useful for open-source mirrors or hybrid projects.

## Decision

1. **Forgejo (`forge` namespace):** Deployed on the Spoke via Argo CD (`spoke/clusters/main/`) to serve both private Git repositories and an integrated OCI container registry.
2. **Woodpecker CI (`ci` namespace):** Configured with the **Kubernetes backend**, eliminating Docker-in-Docker (`DinD`) privileged containers. Image builds execute via **rootless Buildah** inside Pod Security Admission `restricted` pods with default-deny NetworkPolicies.
3. **Pluggable Factory Forge Layer (`factory/plugin/forge/`):** Replaced hardwired GitHub-only assumptions in the absorbed governance plugin with a clean interface (`ForgejoClient` alongside `GitHubClient`) so the Factory operates natively against on-premise Forgejo or GitHub depending on project board configuration.

## Consequences

- **Zero privileged DinD:** Removing Docker-in-Docker prevents container breakout vectors across CI jobs and adheres strictly to K3s `restricted` PSA.
- **Full private delivery loop:** Agents can branch, open PRs, trigger Buildah builds, publish OCI artifacts to Forgejo Registry, and promote Argo CD deployments entirely inside the private Tailnet.
- **Open-source portability:** External contributors or hybrid workflows can still opt into GitHub through the unified `forge/` adapter interface.
