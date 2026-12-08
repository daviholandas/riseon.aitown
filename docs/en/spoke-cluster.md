# Spoke Cluster (`docs/en/spoke-cluster.md`)

> **[English](spoke-cluster.md) | [Português (BR)](../pt-BR/spoke-cluster.md)**

The Spoke VPS (`4 vCPU / 16 GB / 200 GB`) runs a hardened single-node **K3s** cluster converged by `ansible/spoke.yml` and managed declaratively through **Argo CD** (`spoke/clusters/main/root-application.yaml`).

## Namespaces & Pod Security Admission (`spoke/policies/namespaces.yaml`)

| Namespace | PSA Enforce | PSA Audit/Warn | Ingress Label | Purpose |
|---|---|---|---|---|
| `argocd` | `baseline` | `restricted` | `aitown.io/internal-ingress: "allowed"` | GitOps controller |
| `forge` | `baseline` | `restricted` | `aitown.io/internal-ingress: "allowed"` | Forgejo Git + OCI registry |
| `ci` | `restricted` | `restricted` | `aitown.io/internal-ingress: "allowed"` | Woodpecker CI server + ephemeral build Pods |
| `monitoring` | `baseline` | `restricted` | `aitown.io/internal-ingress: "allowed"` | VictoriaMetrics + Grafana |
| `renovate` | `restricted` | `restricted` | — | Automated dependency update cronjob |
| `sandbox` | `restricted` | `restricted` | — | Ephemeral K3s coding Pods (`aitown-k8s-sandbox`) |
| `products` | `restricted` | `restricted` | Opt-in only (`aitown.io/public-ingress`) | Deployed product workloads (`staging` / `production`) |

Every managed namespace enforces `default-deny-all` NetworkPolicies (`spoke/policies/network-policies.yaml`) and strict `ResourceQuota` + `LimitRange` bounds (`spoke/policies/resource-quotas.yaml`).

## On-Premises Forge & CI (`spoke/clusters/main/forge/`)

- **Forgejo (`forgejo.yaml`):** Self-hosted Git + OCI Container Registry accessible inside Tailnet at `https://forge.internal.<domain>` and `registry.internal.<domain>`.
- **Woodpecker CI (`woodpecker.yaml`):** Connects to Forgejo OAuth and schedules pipeline steps directly as K3s Pods (`WOODPECKER_BACKEND: kubernetes`, `WOODPECKER_BACKEND_K8S_SECCTX_NONROOT: "true"`), using **GitSecOps** gates (`gitleaks`, `trivy` FS/CycloneDX SBOM/CVE scan, rootless Buildah `--digestfile`) — **zero Docker daemon, zero DinD**.

## Read-Only Hermes Access

`spoke/policies/rbac-hermes.yaml` grants the `hermes-observer` ServiceAccount strict read-only `get`/`list`/`watch` access to `applications.argoproj.io`, deployments, pods, jobs, and events — Hermes can never mutate cluster workloads directly.
