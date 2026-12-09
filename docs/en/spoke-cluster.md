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
| `monitoring` | `baseline` | `restricted` | `aitown.io/internal-ingress: "allowed"` | VictoriaMetrics, vmalert, Alertmanager, vmauth ingest, Grafana |
| `monitoring-node` | `privileged` (documented exception, [below](#node-exporter-psa-exception)) | `baseline` | — | node-exporter DaemonSet only |
| `renovate` | `restricted` | `restricted` | — | Automated dependency update cronjob |
| `products` | `restricted` | `restricted` | Opt-in only (`aitown.io/public-ingress`) | Shared product namespace |
| `product-<app>` | `restricted` | `restricted` | Opt-in only (`aitown.io/public-ingress`) | One namespace per onboarded product (`products/<app>/onboarding/`) |

Every managed namespace enforces `default-deny-all` NetworkPolicies (`spoke/policies/network-policies.yaml`) and strict `ResourceQuota` + `LimitRange` bounds (`spoke/policies/resource-quotas.yaml`).

### Node-exporter PSA exception

Host metrics (disk, memory, load) need node-exporter to read the host root filesystem, `/proc`, `/sys` and the textfile directory through `hostPath` volumes. `hostPath` is forbidden by Pod Security `baseline` and `restricted`, so `monitoring` cannot host it and the chart's own node-exporter stays disabled. The exception is confined to the dedicated namespace `monitoring-node` (declared in `spoke/policies/network-policies-monitoring.yaml` so that `aitown setup` creates it before Argo CD, `spoke/clusters/main/platform/monitoring/node-exporter/node-exporter.yaml` holds the workload):

- it may only contain the `node-exporter` DaemonSet: `aitown security audit --static` (`sec-spoke-psa`) fails on any other workload kind, any Argo CD Application targeting the namespace, a missing `aitown.io/privileged-exception: node-exporter` label or `baseline` audit/warn labels, and no other namespace may enforce `privileged`;
- the DaemonSet runs as `65534`, `allowPrivilegeEscalation: false`, `capabilities.drop: [ALL]`, read-only root filesystem, no `privileged`, no `hostNetwork`/`hostPID`/`hostIPC`, every `hostPath` mounted `readOnly` (the audit verifies each of these and rejects container-runtime sockets);
- `default-deny-all` plus one ingress rule: only the `vmagent` in `monitoring` may reach `:9100`; the pod has no egress.

## Alerting, host metrics and backups

Day-2 operations live under `spoke/clusters/main/platform/monitoring/` and `.../backup/` (applied by the root Application) and `spoke/policies/network-policies-monitoring.yaml` (additive NetworkPolicies):

| Path | Purpose |
|---|---|
| `platform/victoria-metrics.yaml` | vmalert, Alertmanager (`configSecret`), curated default rules, resource limits |
| `monitoring/rules/aitown-alerts.yaml` | AI Town alert rules |
| `monitoring/node-exporter/`, `monitoring/scrapes/` | host metrics, Argo CD / cert-manager / Woodpecker scrapes |
| `monitoring/ingest/vmauth-ingest.yaml` | authenticated, write-only Tailnet ingest for the Hub vmagent |
| `backup/forgejo-backup.yaml`, `backup/woodpecker-backup.yaml` | daily CronJobs (`forge`, `ci`): SQLite online backup + restic, Pod Security `restricted` |

The backup CronJobs run **within `restricted`** (non-root with the volume owner's uid, no privilege escalation, all capabilities dropped, `RuntimeDefault` seccomp, read-only root filesystem, no hostPath); their only egress is DNS and public HTTPS to the offsite repository (private, Tailnet and link-local ranges excluded). The K3s datastore is backed up from the host (it is not a Kubernetes object) by the `spoke_ops` Ansible role. Details: [observability](runbooks/observability.md), [recovery](runbooks/recovery.md#5-backups).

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
