# Spoke Cluster (`docs/en/spoke-cluster.md`)

> **[English](spoke-cluster.md) | [Português (BR)](../pt-BR/spoke-cluster.md)**

The Spoke VPS (`4 vCPU / 16 GB / 200 GB`) runs a hardened single-node **K3s** cluster converged by `ansible/spoke.yml` and managed declaratively through **Argo CD** (`spoke/clusters/main/root-application.yaml`).

## Namespaces & Pod Security Admission (`spoke/policies/namespaces.yaml`)

| Namespace | PSA Enforce | PSA Audit/Warn | Ingress Label | Purpose |
|---|---|---|---|---|
| `argocd` | `baseline` | `restricted` | `aitown.io/internal-ingress: "allowed"` | GitOps controller |
| `forge` | `baseline` | `restricted` | `aitown.io/internal-ingress: "allowed"` | Forgejo Git + OCI registry |
| `ci` | `restricted` | `restricted` | `aitown.io/internal-ingress: "allowed"` | Woodpecker server, agents and ordinary (`pool: steps`) step Pods |
| `ci-build` | `baseline` (documented exception, [ADR-0007](adr/ADR-0007-ci-pod-security-and-registry-path.md)) | `restricted` | — | Rootless Buildah image-build Pods (`pool: build`) |
| `monitoring` | `baseline` | `restricted` | `aitown.io/internal-ingress: "allowed"` | VictoriaMetrics + Grafana |
| `renovate` | `restricted` | `restricted` | — | Automated dependency update cronjob |
| `products` | `restricted` | `restricted` | Opt-in only (`aitown.io/public-ingress`) | Shared product namespace |
| `product-<app>` | `restricted` | `restricted` | Opt-in only (`aitown.io/public-ingress`) | One namespace per onboarded product (`products/<app>/onboarding/`) |

Every managed namespace enforces `default-deny-all` NetworkPolicies (`spoke/policies/network-policies.yaml`) and strict `ResourceQuota` + `LimitRange` bounds (`spoke/policies/resource-quotas.yaml`).

## On-Premises Forge & CI (`spoke/clusters/main/forge/`)

- **Forgejo (`forgejo.yaml`):** Self-hosted Git + OCI Container Registry accessible inside Tailnet at `https://forge.internal.<domain>` and `registry.internal.<domain>`.
- **Woodpecker CI (`woodpecker.yaml`):** Connects to Forgejo OAuth (`WOODPECKER_EXPERT_FORGE_OAUTH_HOST` = public forge URL; `WOODPECKER_FORGEJO_URL` = in-cluster URL) and schedules pipeline steps as K3s Pods (`WOODPECKER_BACKEND: kubernetes`), using **GitSecOps** gates (`gitleaks`, `trivy` FS/CycloneDX SBOM/CVE scan, rootless Buildah `--digestfile`) — **zero Docker daemon, zero DinD**.
  - **Two agent pools:** `woodpecker-agent` (`pool=steps`, step Pods in `ci`, PSA `restricted`) and `woodpecker-build-agent` (`pool=build`, step Pods in `ci-build`). A workflow selects a pool with `labels: {pool: steps|build}`; templates under `templates/pipelines/woodpecker/` already do.
  - **Admission hardening:** Woodpecker 3.5.2 cannot set container security contexts, so `spoke/policies/ci-pod-hardening.yaml` (`MutatingAdmissionPolicy`, runs before PSA) adds them: `ci` Pods get non-root, no privilege escalation, `drop: ALL`, `RuntimeDefault` seccomp; `ci-build` Pods get a minimal capability set and the node-local `Localhost` seccomp profile `aitown-buildah.json` (installed by the `k3s` Ansible role). `spoke/policies/ci-build-rbac.yaml` grants the agent only what it needs in `ci-build`.
  - **Webhooks:** Forgejo reaches Woodpecker at `http://woodpecker-server.ci.svc.cluster.local` (`WOODPECKER_EXPERT_WEBHOOK_HOST`); Forgejo `webhook.ALLOWED_HOST_LIST` allows exactly that host, and NetworkPolicies open only `forge → ci server:8000`.
  - **Registry & clone path:** Pods resolve `forge.internal.<domain>` and `registry.internal.<domain>` to the in-cluster `internal-gateway` Envoy Service through `coredns-custom` (`platform/coredns-custom/`), so the Forgejo token realm and clone URLs work with full TLS verification. Nodes pull images by digest through the Tailnet name. Details and rejected alternatives: [ADR-0007](adr/ADR-0007-ci-pod-security-and-registry-path.md).

## Product Onboarding (`spoke/clusters/main/products/`)

`applicationsets.yaml` generates two Argo CD Applications per `products/<app>/` directory (the `_template/` directory is excluded):

| Directory | AppProject | Owner | Content |
|---|---|---|---|
| `onboarding/` | `product-onboarding` (least privilege: `Namespace` + guardrail kinds in `product-*`) | Platform | `product-<app>` Namespace with PSA/ingress labels, default-deny + gateway-ingress `NetworkPolicy`s, `ResourceQuota`, `LimitRange` |
| `workload/` | `products` (no cluster-scoped kinds; no `NetworkPolicy`/`ResourceQuota`/`LimitRange`) | Product | Deployment, Service, HTTPRoute, … referencing `registry.internal.<domain>/<org>/<app>@sha256:<digest>` |

## Read-Only Hermes Access

`spoke/policies/rbac-hermes.yaml` places the `hermes-observer` ServiceAccount in `monitoring` and grants strict read-only `get`/`list`/`watch` access to `applications.argoproj.io`, deployments, pods, jobs, and events — Hermes holds zero Pod-create or Pod-exec permissions and can never mutate cluster workloads directly.
