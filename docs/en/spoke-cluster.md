# Spoke Cluster (`docs/en/spoke-cluster.md`)

> **[English](spoke-cluster.md) | [Português (BR)](../pt-BR/spoke-cluster.md)**

The Spoke VPS (`4 vCPU / 16 GB / 200 GB`) runs a hardened single-node **K3s** cluster converged by `ansible/spoke.yml` and managed declaratively through **Argo CD** (`spoke/clusters/main/root-application.yaml`, an app-of-apps in the dedicated `bootstrap` project). Decisions and their evidence: [ADR-0008](adr/ADR-0008-gitops-least-privilege-and-image-admission.md).

## Namespaces & Pod Security Admission (`spoke/policies/namespaces.yaml`)

| Namespace | PSA Enforce | PSA Audit/Warn | Ingress Label | Purpose |
|---|---|---|---|---|
| `argocd` | `baseline` | `restricted` | `aitown.io/internal-ingress: "allowed"` | GitOps controller |
| `gateway-system` | `baseline` | `restricted` | — | Envoy Gateway controller, Envoy proxies (`internal-gateway`, `public-gateway`), `cloudflared` |
| `cert-manager` | `baseline` | `restricted` | — | cert-manager (Cloudflare DNS-01) |
| `kyverno` | `restricted` | `restricted` | — | Admission controller verifying signed product images ([ADR-0008](adr/ADR-0008-gitops-least-privilege-and-image-admission.md)) |
| `forge` | `restricted` | `restricted` | `aitown.io/internal-ingress: "allowed"` | Forgejo Git + OCI registry |
| `ci` | `restricted` | `restricted` | `aitown.io/internal-ingress: "allowed"` | Woodpecker server, agents and ordinary (`pool: steps`) step Pods |
| `ci-build` | `baseline` (documented exception, [ADR-0007](adr/ADR-0007-ci-pod-security-and-registry-path.md)) | `restricted` | — | Rootless Buildah image-build Pods (`pool: build`) |
| `monitoring` | `baseline` | `restricted` | `aitown.io/internal-ingress: "allowed"` | VictoriaMetrics, vmalert, Alertmanager, vmauth ingest, Grafana |
| `monitoring-node` | `privileged` (documented exception, [below](#node-exporter-psa-exception)) | `baseline` | — | node-exporter DaemonSet only |
| `renovate` | `restricted` | `restricted` | — | Automated dependency update cronjob |
| `products` | `restricted` | `restricted` | Opt-in only (`aitown.io/public-ingress`) | Shared product namespace (image admission enforced) |
| `product-<app>` | `restricted` | `restricted` | Opt-in only (`aitown.io/public-ingress`) | One namespace per onboarded product (`products/<app>/onboarding/`); carries `aitown.io/image-admission: enforced` |

Every managed namespace — **including the control-plane namespaces `argocd`, `gateway-system`, `cert-manager` and `kyverno`** — enforces `default-deny-all` NetworkPolicies (`spoke/policies/network-policies.yaml`; there is no exemption any more) and strict `ResourceQuota` + `LimitRange` bounds (`spoke/policies/resource-quotas.yaml`).

## GitOps Control Plane & Least Privilege ([ADR-0008](adr/ADR-0008-gitops-least-privilege-and-image-admission.md))

The root app (`aitown-spoke-root`) runs in the `bootstrap` AppProject, which may create only `Application`, `ApplicationSet` and `AppProject` objects in `argocd`. Everything else is owned by a narrower project:

| Application (project) | Source | Owns |
|---|---|---|
| `platform-policies` (`platform-policies`, wave `-10`) | `spoke/policies/*.yaml` | Namespaces/PSA, default-deny and allow `NetworkPolicy`s, RBAC, quotas, CI pod-hardening `MutatingAdmissionPolicy`s. `selfHeal` + `prune`, **no finalizer** |
| `cert-manager` (`-2`), `envoy-gateway` (`-1`), `kyverno` (`-1`), `victoria-metrics`, `renovate` (`platform`) | Helm charts | Cluster kinds limited to exactly what the pinned charts create |
| `admission-policy` (`platform-policies`, wave `0`) | `spoke/admission/` | Kyverno `ImageValidatingPolicy` that verifies product images |
| `platform-config` (`platform-config`, wave `1`) | `spoke/clusters/main/platform/{cert-manager-config,cloudflare-tunnel,coredns-custom,envoy-routes}/` | Issuers, Gateways, HTTPRoutes, tunnel Deployment, CoreDNS override |
| `platform-gateway-policy` (`platform-policies`, wave `1`) | `spoke/policies/gateway-policy.yaml` | Envoy `GatewayClass`/TLS/rate-limit/header policies (need the Envoy CRDs, hence the later wave) |
| `forge` project | Forgejo and Woodpecker charts | No cluster-scoped kinds |
| `product-onboarding` / `products` projects | ApplicationSets | As described in [Product Onboarding](#product-onboarding-spokeclustersmainproducts) |

- The `default` AppProject is **locked** (no source repositories, no destinations, no resources). Every project lists its exact `sourceRepos`: the GitOps repository and, per project, the Helm/OCI repositories it consumes. Adding a chart source is a reviewed change to `projects/projects.yaml`; the static audit also fails when an Application's source is not in its project's list.
- **First boot and hand-off.** `aitown setup --role spoke` (and the Ansible `k3s` role for `namespaces.yaml`) applies `spoke/policies/*.yaml` once, imperatively, so namespaces, PSA labels and default-deny exist before Argo CD can sync anything; `gateway-policy.yaml` is excluded from that seed because it needs CRDs Argo CD installs later. It then applies `root-application.yaml` (the `bootstrap` project and the root app). From the first sync on, the `platform-policies` Application adopts the same objects and self-heals them: delete or edit a NetworkPolicy, quota or namespace label and Argo CD restores it. Do not re-run the seed to "repair" the cluster; fix Git.
- **Pruning protection.** Every platform `Namespace` (and every product-onboarding `Namespace`) carries `argocd.argoproj.io/sync-options: Prune=false,Delete=false`, and the policies Application has no `resources-finalizer`, so removing a manifest or deleting the Application never deletes a namespace and the PVCs in it. Add the same annotation to product `PersistentVolumeClaim`s (see `products/_template/workload/app.yaml`).
- **Opt-in commit-signature verification.** Add `signatureKeys: [{keyID: <GPG key id>}]` to every project in `projects/projects.yaml` and import the maintainers' public keys (`argocd gpg add --from <key.asc>`, or the `argocd-gpg-keys-cm` ConfigMap); Argo CD then refuses to sync a revision whose commit is not signed by one of them. It is **off by default on purpose**: commits merged in the GitHub web UI are signed by GitHub's key, not the maintainer's, and a mirror to Forgejo rewrites commits, so enabling it blindly would stop all reconciliation. Enable it when you merge locally with signed commits (or import GitHub's web-flow key) and your mirror preserves signatures. Verify with a deliberately unsigned commit on a test branch before relying on it.
- A private overlay (`aitown gitops render --repo-url ...`) rewrites the repository URL in the root app, the AppProjects and the Git-sourced Applications consistently. Argo CD reads that private repository with the `spoke-argocd-repo` profile (`secrets/examples/spoke-argocd-repo.example.yaml`): a repository Secret in `argocd` labelled `argocd.argoproj.io/secret-type: repository`, holding a read-only HTTPS token, because repo-server egress allows Git hosts on `443` only.

## Control-Plane NetworkPolicies

Each control-plane namespace has `default-deny-all` plus narrow allows (all in `spoke/policies/network-policies.yaml`; ports are container ports):

| Namespace | Allowed |
|---|---|
| `argocd` | DNS; internal traffic (redis `6379`, repo-server `8081`, dex, server `8080`); controllers/server → kube-apiserver `6443`; **repo-server only** → public HTTPS `443` (private, Tailnet and link-local ranges excluded) and the Envoy internal gateway `10443` (Forgejo-hosted GitOps mirror); `argocd-server` ← Envoy internal gateway `8080`. Argo CD's own install manifest adds ingress-only policies that stay in force (additive; its server policy accepts any source — patching the install manifest to narrow it is a follow-up). |
| `gateway-system` | DNS; Envoy Gateway controller → kube-apiserver, ← proxies on xDS `18000-18002`, ← kube-apiserver webhook `9443`; certgen hook → kube-apiserver; `internal-gateway` proxies ← anyone on `10443`, → only namespaces labelled `aitown.io/internal-ingress: allowed`; `public-gateway` proxies ← `cloudflared` only, → only namespaces labelled `aitown.io/public-ingress: allowed`; `cloudflared` keeps `constrain-cloudflared` |
| `cert-manager` | DNS; every component → kube-apiserver `6443`; **controller only** → public `443` (Cloudflare API, ACME) and public `53` (DNS-01 self-check); webhook ← kube-apiserver `10250` |
| `kyverno` | DNS; → kube-apiserver `6443`; → Envoy internal gateway `10443` (registry, to read signatures); webhook `9443` ← kube-apiserver |

The kube-apiserver is allowed by port (`6443`) because the `kubernetes` ClusterIP is DNAT-ed to the node address (not known in Git) before policy evaluation. `spoke/tests/netpol-kind.sh` proves on kind that Argo CD still renders and syncs, cert-manager still installs and issues, Envoy still routes, and that removing an allow rule breaks the corresponding flow.

## Image Admission for Product Namespaces ([ADR-0008](adr/ADR-0008-gitops-least-privilege-and-image-admission.md))

Kyverno (admission controller only) enforces the `verify-product-images` `ImageValidatingPolicy` (`policies.kyverno.io/v1`, `spoke/admission/image-policy.yaml`) in `product-*` and `products`: every container, init container and ephemeral container image must (1) come from `registry.internal.<domain>/`, (2) be pinned by digest (`@sha256:<64 hex>`; tags are rejected, not resolved) and (3) carry a cosign signature that verifies with the public key in the Secret `kyverno/cosign-public-key` (data key `cosign.pub`). Signatures live next to the image in the Forgejo registry (`sha256-<digest>.sig`); verification needs no Rekor, Fulcio or Sigstore TUF access.

- **Fail closed.** `failurePolicy: Fail`: while Kyverno is unavailable, new Pods in product namespaces are rejected (running Pods keep running). This holds for a crash, eviction or partition; **scaling Kyverno to zero is not an outage**: on graceful shutdown Kyverno deletes its own webhook configurations and admission fails open until it is back, so do not use it as a maintenance action. The webhooks are scoped by the platform-owned namespace label `aitown.io/image-admission: enforced` (set in `onboarding/namespace.yaml` and on `products`), so a Kyverno outage cannot block system or platform namespaces; the policy also matches `product-*`/`products` by name and the audit requires the label on every product namespace.
- **Import the public key.** `cosign generate-key-pair` on the workstation; put the private key and password in Woodpecker org-level secrets `cosign_private_key` / `cosign_password`; copy `secrets/examples/cosign-public-key.example.yaml`, paste `cosign.pub`, encrypt with SOPS and `aitown configure secrets apply`. Name, data key and namespace are fixed by the signing convention. Rotating means replacing both and re-running the delivery pipelines; images signed with the old key stop being admitted for new Pods.
- **Private registry.** Kyverno reads signatures anonymously unless the registry requires credentials; if `registry.internal.<domain>` packages are private, give Kyverno a pull secret (chart value `imagePullSecrets`) and reference it in the policy (`spec.credentials.secrets`).
- **Debugging.** A rejected Pod/Deployment returns the failing validation message in the API error. `kubectl -n kyverno logs deploy/kyverno-admission-controller` shows signature lookups; `kubectl get imagevalidatingpolicy verify-product-images` must be `Ready`. Prove the behaviour with `spoke/tests/admission-kind.sh`.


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
- **Woodpecker CI (`woodpecker.yaml`):** Connects to Forgejo OAuth (`WOODPECKER_EXPERT_FORGE_OAUTH_HOST` = public forge URL; `WOODPECKER_FORGEJO_URL` = in-cluster URL) and schedules pipeline steps as K3s Pods (`WOODPECKER_BACKEND: kubernetes`), using **GitSecOps** gates (`gitleaks`, `trivy` FS/CycloneDX SBOM/CVE scan, rootless Buildah `--digestfile`) — **zero Docker daemon, zero DinD**. Woodpecker 3.x also exchanges the OAuth code at the public host, so `allow-ci-server` opens egress to the Envoy `internal-gateway` proxy Pods on `10443`.
  - **Two agent pools:** `woodpecker-agent` (`pool=steps`, step Pods in `ci`, PSA `restricted`) and `woodpecker-build-agent` (`pool=build`, step Pods in `ci-build`). A workflow selects a pool with `labels: {pool: steps|build}`; templates under `templates/pipelines/woodpecker/` already do.
  - **Admission hardening:** Woodpecker v3.21.0 step Pods do not carry a complete container security context on their own, so `spoke/policies/ci-pod-hardening.yaml` (`MutatingAdmissionPolicy`, runs before PSA) adds the platform-owned fields: `ci` Pods get non-root, no privilege escalation, `drop: ALL`, `RuntimeDefault` seccomp; `ci-build` Pods get a minimal capability set and the node-local `Localhost` seccomp profile `aitown-buildah.json` (installed by the `k3s` Ansible role). Both policies also match the workspace-permission init container Woodpecker adds since v3.14.0 and pin its security context. `spoke/policies/ci-build-rbac.yaml` grants the agent only what it needs in `ci-build`.
  - **Webhooks:** Forgejo reaches Woodpecker at `http://woodpecker-server.ci.svc.cluster.local` (`WOODPECKER_EXPERT_WEBHOOK_HOST`); Forgejo `webhook.ALLOWED_HOST_LIST` allows exactly that host, and NetworkPolicies open only `forge → ci server:8000`.
  - **Registry & clone path:** Pods resolve `forge.internal.<domain>` and `registry.internal.<domain>` to the in-cluster `internal-gateway` Envoy Service through `coredns-custom` (`platform/coredns-custom/`), so the Forgejo token realm and clone URLs work with full TLS verification. Nodes pull images by digest through the Tailnet name. Details and rejected alternatives: [ADR-0007](adr/ADR-0007-ci-pod-security-and-registry-path.md).

## Product Onboarding (`spoke/clusters/main/products/`)

`applicationsets.yaml` generates two Argo CD Applications per `products/<app>/` directory (the `_template/` directory is excluded):

| Directory | AppProject | Owner | Content |
|---|---|---|---|
| `onboarding/` | `product-onboarding` (least privilege: `Namespace` + guardrail kinds in `product-*`) | Platform | `product-<app>` Namespace with PSA/ingress/`image-admission` labels, default-deny + gateway-ingress `NetworkPolicy`s, `ResourceQuota`, `LimitRange` |
| `workload/` | `products` (no cluster-scoped kinds; no `NetworkPolicy`/`ResourceQuota`/`LimitRange`) | Product | Deployment, Service, HTTPRoute, … referencing `registry.internal.<domain>/<org>/<app>@sha256:<digest>` |

## Read-Only Hermes Access

`spoke/policies/rbac-hermes.yaml` places the `hermes-observer` ServiceAccount in `monitoring` and grants strict read-only `get`/`list`/`watch` access to `applications.argoproj.io`, deployments, pods, jobs, and events — Hermes holds zero Pod-create or Pod-exec permissions and can never mutate cluster workloads directly.

## Housekeeper Fixed Actions (`housekeeper-ops`)

`spoke/policies/rbac-housekeeper-ops.yaml` defines a second ServiceAccount, `monitoring/housekeeper-ops`, used only by the root-owned `aitown-hk-ops` script on the Hub. It has per-namespace `Role`s (no `ClusterRole` or `ClusterRoleBinding`), audited by `sec-hub-housekeeper-isolation`:

| Namespace | Grants |
|---|---|
| `forge`, `ci`, `products` | `pods` get/list/delete; `deployments`/`statefulsets` get/list/patch |
| `ci-build` | `pods` get/list/delete |
| `renovate` | `pods` get/list/delete; `cronjobs` get/list; `jobs` get/list/create |
| `monitoring` | `deployments`/`statefulsets` get/list/patch |
| `argocd` | `applications.argoproj.io` get/list/patch |

It has no direct access to Secrets, ConfigMaps, RBAC, nodes or pod exec/attach/port-forward/logs. **Residual risk:** RBAC cannot restrict which fields a `patch` or `create` changes, so whoever holds the raw token could edit a pod template or create a Job that mounts a Secret of that namespace, or repoint an Argo CD Application within its AppProject. The boundary against that is the root-only token (`0600 root:root` on the Hub) and the fixed request bodies of the script. Provision it with `aitown configure secrets bootstrap-housekeeper-ops` ([secrets runbook](runbooks/secrets.md)).
