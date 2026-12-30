[English](ADR-0008-gitops-least-privilege-and-image-admission.md) | [Português](../../pt-BR/adr/ADR-0008-gitops-least-privilege-and-image-admission.md)

# ADR-0008: GitOps Least Privilege, Reconciled Security Policies, Control-Plane Default-Deny & Signed-Image Admission

> **Note (V2):** the nodes are now named `bright` (VPS 1, formerly "Hub") and `handover` (VPS 2, formerly "Spoke" or "products node"). This record keeps the names of its time.

- **Status:** Accepted
- **Scope:** Spoke Argo CD (`spoke/clusters/main/**`), `spoke/policies/**`, `spoke/admission/**`, control-plane NetworkPolicies, Kyverno, `aitown setup` bootstrap order

## Context

A review of the Spoke after the delivery path ([ADR-0007](ADR-0007-ci-pod-security-and-registry-path.md)) was in place found four structural gaps:

1. **The security policies were not reconciled.** `spoke/policies/*` (Namespaces/PSA, default-deny `NetworkPolicy`s, RBAC, quotas, CI pod hardening) was applied once, imperatively, by `aitown setup` and Ansible. Argo CD did not own it, so a deleted or edited security object never self-healed.
2. **Argo CD was over-privileged.** The root app ran in the `default` project; every `AppProject` had `sourceRepos: "*"`; `platform` allowed `*/*` cluster-scoped resources; nothing verified commit signatures. Whoever could merge a manifest (or add a chart source) could create any cluster-scoped object.
3. **Three namespaces had no NetworkPolicy at all** — `argocd`, `gateway-system` and `cert-manager` — explicitly exempted in the static audit.
4. **Nothing verified images in product namespaces** (registry, digest, signature), although the pipeline now signs them.

Each design below was exercised on throw-away kind clusters running Kubernetes `v1.36.4` (the minor K3s runs), with the real Helm charts and manifests of this repository (`spoke/tests/netpol-kind.sh`, `spoke/tests/admission-kind.sh`; evidence under *Consequences*).

## Decision

### 1. Argo CD reconciles `spoke/policies`

- Application **`platform-policies`** (project `platform-policies`, sync wave `-10`, `automated` + `prune` + `selfHeal`) syncs `spoke/policies/*.yaml` non-recursively (`seccomp/*.json` are node files, not manifests). It has **no `resources-finalizer`**: deleting the Application must not cascade into the policies it deployed.
- `gateway-policy.yaml` (GatewayClass, `ClientTrafficPolicy`, rate limit, Lua headers) needs the Envoy Gateway CRDs, which the `envoy-gateway` Application installs later. A policies Application that included it would fail in wave `-10` and block the app-of-apps waves behind it (a deadlock). It is excluded there and synced by **`platform-gateway-policy`** in wave `1`. A Go test (`TestPolicyManifestsHaveExactlyOneApplication`) requires every file in `spoke/policies` to belong to exactly one of the two.
- **Pruning protection.** Every platform `Namespace`, and the onboarding `Namespace` template, carries `argocd.argoproj.io/sync-options: Prune=false,Delete=false`; removing a manifest or the Application never deletes a namespace (and the PVCs/workloads inside it). The static audit enforces the annotation. Product PVCs get the same advice in the workload template.
- **First-boot hand-off.** `aitown setup --role spoke` still applies the policies imperatively, but only as the **seed**: namespaces, PSA labels and default-deny must exist before Argo CD can sync anything. The seed now applies the explicit list of `spoke/policies/*.yaml` minus `gateway-policy.yaml` (previously `kubectl apply -f spoke/policies` failed on the missing Envoy CRDs and aborted before the root app was applied), then `root-application.yaml`. From the first sync the Application adopts the same objects. Bootstrap ordering is otherwise unchanged (the Ansible `k3s` role still applies `namespaces.yaml` before installing Argo CD).
- **The root app no longer syncs raw platform manifests.** Its `include` is now `{projects/*.yaml,platform/*.yaml,forge/*.yaml,products/*.yaml}` (Applications, ApplicationSets, AppProjects only). The raw routing/issuer/tunnel/CoreDNS/backup/monitoring manifests under `platform/<dir>/` are synced by **`platform-config`** (wave `1`, project `platform-config`). A Go test requires every file under `platform/` to be owned by exactly one of them.

### 2. Argo CD least privilege

| Project | Purpose | Source repositories | Cluster-scoped kinds |
|---|---|---|---|
| `bootstrap` | the root app only | the GitOps repository | none; namespaced kinds `Application`, `ApplicationSet`, `AppProject` in `argocd` |
| `default` | locked | none | none (no sources, no destinations) |
| `platform-policies` | policies and the admission policy | the GitOps repository | `Namespace`, `ClusterRole`, `MutatingAdmissionPolicy`/`Binding`, `GatewayClass`, `ClusterPolicy` |
| `platform-config` | routing, issuers, tunnel, CoreDNS, day-2 config | the GitOps repository | `ClusterIssuer` |
| `platform` | cert-manager, Envoy Gateway, VictoriaMetrics, Renovate, Kyverno charts | `https://charts.jetstack.io`, `docker.io/envoyproxy`, `https://docs.renovatebot.com/helm-charts`, `https://victoriametrics.github.io/helm-charts`, `https://kyverno.github.io/kyverno/` | see below (was `*/*`) |
| `forge` | Forgejo, Woodpecker charts | `code.forgejo.org/forgejo-helm`, `ghcr.io/woodpecker-ci/helm` | none (was `ClusterRole`/`ClusterRoleBinding`, unused) |
| `product-onboarding`, `products` | unchanged design from ADR-0007 | the GitOps repository | `Namespace` only / none |

**Enumeration of `platform` cluster-scoped kinds**, from `helm template --include-crds` of every chart/version in the manifests (cert-manager `v1.18.1`, `gateway-helm` `v1.4.0`, `victoria-metrics-k8s-stack` `0.55.0` with the repo values, `renovate` `43.0.0`, `kyverno` `3.9.2` with the repo values; Woodpecker `3.7.8` and Forgejo `11.0.2` create no cluster-scoped objects — for Woodpecker `3.7.8` re-verified on the chart templates: the agent subchart renders `ClusterRole`/`ClusterRoleBinding` only when `WOODPECKER_BACKEND_K8S_NAMESPACE_PER_ORGANIZATION` is `true`, which no manifest sets):

| Kind | Charts |
|---|---|
| `CustomResourceDefinition` | cert-manager, Envoy Gateway, VictoriaMetrics operator, Kyverno |
| `ClusterRole`, `ClusterRoleBinding` | cert-manager, Envoy Gateway, VictoriaMetrics, Kyverno |
| `MutatingWebhookConfiguration` | cert-manager, Envoy Gateway |
| `ValidatingWebhookConfiguration` | cert-manager |
| `Namespace` | `CreateNamespace=true` |

Renovate creates only namespaced kinds. Kyverno creates its own webhook configurations at runtime, not through Argo CD. The Argo CD install manifest is applied imperatively, not synced by Argo CD, so it does not appear in any project; any chart upgrade that adds a kind makes Argo CD report a project violation instead of silently creating it, which is the intended review point.

Every project lists the exact `sourceRepos`; wildcards are gone. The static audit (`sec-spoke-gitops-admission`) fails on a wildcard `sourceRepos`/destination/kind, a root app or Application in `default`, a non-locked `default`, an `bootstrap` project with cluster kinds, or an Application whose `repoURL` is not in its project's list. `aitown gitops render --repo-url` rewrites the URL consistently in the root app, the projects and the Git-sourced Applications.

**Commit-signature verification is opt-in.** Argo CD supports it per project (`signatureKeys`) with GPG keys imported through `argocd gpg add` or `argocd-gpg-keys-cm`. It stays off by default because (a) commits merged in the GitHub web UI are signed by GitHub's key, not the maintainer's, so enforcing a maintainer key blocks every web merge and importing GitHub's key makes the control weaker than it looks, and (b) a mirror to Forgejo (the documented air-gap path) rewrites commits and drops signatures. Enabling it blindly would stop all reconciliation. The key import and the per-project field are documented in [Spoke Cluster](../spoke-cluster.md#gitops-control-plane--least-privilege-adr-0008) with the recommended flow (signed local merges, mirror that preserves signatures, test with an unsigned commit first). The audit does not require it.

### 3. Full default-deny for `argocd`, `gateway-system`, `cert-manager` (and `kyverno`)

The audit exemption (`netpolExemptNamespaces`) is removed; `sec-spoke-netpol-deny` has mutation tests proving each of the four namespaces fails without `default-deny-all`. Allows are written for container ports:

- **`argocd`:** DNS; internal redis/repo-server/dex/server ports; controllers, applicationset controller, server and notifications → kube-apiserver `6443`; **repo-server only** → public `443` (RFC1918, CGNAT/Tailnet and link-local excluded) and the Envoy internal gateway `10443` (Forgejo-hosted GitOps mirror); `argocd-server` ← Envoy internal gateway on `8080`. Argo CD's install manifest ships ingress-only NetworkPolicies (the server one accepts any source); they are additive and remain. Narrowing them requires patching the vendored install manifest and is a follow-up.
- **`gateway-system`:** DNS; the Envoy Gateway controller → kube-apiserver, ← proxies on `18000-18002`, ← kube-apiserver webhook on `9443`; certgen hook → kube-apiserver; `internal-gateway` proxies ← any source on `10443` (Tailnet/host path, CoreDNS-rewritten CI/Kyverno/Argo CD traffic), → only namespaces labelled `aitown.io/internal-ingress: allowed`; `public-gateway` proxies ← `cloudflared` only, → only namespaces labelled `aitown.io/public-ingress: allowed`. This also fixes the `constrain-cloudflared` egress, which allowed the Service port `443` where NetworkPolicy matches the Pod port `10443`.
- **`cert-manager`:** DNS; all components → kube-apiserver; **controller only** → public `443` (Cloudflare API, ACME) and public `53` (the DNS-01 self-check queries the zone's authoritative servers directly); webhook ← kube-apiserver `10250`; hook Job and controller → webhook.
- **`kyverno`:** DNS; → kube-apiserver; → Envoy internal gateway `10443` (registry signatures); webhook `9443` ← kube-apiserver.

The kube-apiserver is allowed by **port** (`6443`, any address) because the `kubernetes` ClusterIP is DNAT-ed to the node address, unknown in Git, before policy evaluation (same reasoning as the Woodpecker agent policy in ADR-0007).

### 4. Signed-image admission: Kyverno

**Choice: Kyverno 1.19 (chart 3.9.2), admission controller only.** Candidates were Kyverno and the Sigstore `policy-controller`.

| Criterion | Kyverno | Sigstore policy-controller |
|---|---|---|
| Rules needed | registry allowlist, digest required and signature, in one policy | signature only; it *resolves* tags to digests (a mutation) and has no digest-required rule; registry restriction only through `ClusterImagePolicy` globs plus the namespace default |
| Footprint | one Deployment, `requests 100m/128Mi`, `limits 500m/384Mi`; background, cleanup and reports controllers disabled (default install is four Deployments) | one small Deployment plus webhook; lighter at idle |
| Kubernetes 1.36 | `client-go v0.36.3`; exercised in kind `v1.36.4` (this ADR) | not exercised here |
| Fail-closed | `failurePolicy: Fail` per policy, webhook scoped by namespace label | `failurePolicy` on the webhook configuration |
| Offline / on-prem key signing | `rekor.ignoreTlog` + `ctlog.ignoreSCT`; key from a Secret; no TUF fetch for key-based verification | supports key refs and `--insecure-ignore-tlog` |
| Maturity and operability | CNCF graduated, large community, status and reports | CNCF Sigstore project, narrower scope |

Kyverno wins on expressing all three requirements in one auditable object and on the digest-required behaviour; the cost is a larger controller, which the admission-only install keeps small on the 16 GB node. **Known drawback:** Kyverno 1.19 reports `ClusterPolicy` (`kyverno.io/v1`) as deprecated in favour of the CEL `ImageValidatingPolicy`; the policy is a single file to migrate, and the migration is a follow-up that should be done before the API is removed.

**Policy (`spoke/admission/image-policy.yaml`, `verify-product-images`).** In `product-*` and `products`, for every container, init container and ephemeral container:

1. rule `registry-and-digest` (validate, deny): the image must start with `registry.internal.<domain>/` and end with `@sha256:<64 hex>`;
2. rule `signed-by-platform-key` (`verifyImages`, type Cosign): references under `registry.internal.<domain>/*` must verify against the public key in Secret `kyverno/cosign-public-key` (`cosign.pub`), `required: true`, `verifyDigest: true`, `mutateDigest: false`, `rekor.ignoreTlog: true`, `ctlog.ignoreSCT: true`.

`failurePolicy: Fail`, `validationFailureAction: Enforce`. The Kyverno webhooks are scoped by `config.webhooks.namespaceSelector` to namespaces labelled `aitown.io/image-admission: enforced` (platform-owned: set in the onboarding template and on `products`), and the policy independently matches `product-*`/`products` by name. System and platform namespaces — including `kube-system`, `kyverno` and the documented privileged `monitoring-node` node-exporter exception — are therefore never evaluated, and a Kyverno outage cannot block them. The audit requires the label on every product namespace and the digest-pinned Kyverno images (`@sha256` in the chart values, recorded in `security/images.lock.yaml` with `indirect: true`).

**Signing convention (shared with the pipeline).** Woodpecker signs with the org-level secrets `cosign_private_key`/`cosign_password` (cosign v2.5.3, `--tlog-upload=false`); signatures and CycloneDX attestations use the legacy tag scheme (`sha256-<digest>.sig`/`.att`) in the Forgejo registry; the public key reaches the cluster as `kyverno/cosign-public-key` with data key `cosign.pub` (SOPS example `secrets/examples/cosign-public-key.example.yaml`). Verification therefore needs no Rekor entry and no Sigstore TUF root, so it works offline. **Outage semantics (found by the kind test).** Scaling the Kyverno Deployment to zero is *not* an outage as far as admission is concerned: on graceful shutdown Kyverno deletes its own webhook configurations, so admission fails **open** until it is back. A crash, eviction or partition leaves the webhooks registered with `failurePolicy: Fail` and fails **closed** (tested by emptying the webhook Service endpoints). Operators must not treat "scale to 0" as a safe maintenance action for the product namespaces. SBOM attestations are not verified at admission (attestation checks can be added as a second `verifyImages` rule).

### 5. Follow-ups from ADR-0007

- **`hostUsers: false` for `ci-build`.** Shipped as a **ready-but-disabled toggle**, not enabled. `aitown-ci-build-hardening` (`spoke/policies/ci-pod-hardening.yaml`) gained a third mutation that adds `/spec/hostUsers: false` only when the `ci-build` namespace carries the label `aitown.io/ci-build-userns: enabled` (read from `namespaceObject`); no manifest sets that label, so the patch is empty after install. It is kept inside the existing policy (not a separate one) so the `sec-spoke-psa` compensation check keeps seeing a single policy for the pool. Enabling needs idmapped-mount support (Linux >= 6.3, containerd >= 2.0) and a real Buildah build to confirm nested user namespaces still work under a user-namespaced Pod; that was **not** verified here (kind cannot run Buildah, and K3s was not available), so the toggle stays off until an operator runs one build with it on (`kubectl label namespace ci-build aitown.io/ci-build-userns=enabled`; remove the label to roll back).
- **`servicelb`/`hostPort` vs `gateway-system` (`baseline`).** Checked by reasoning against `psa-config.yaml.j2` and the manifests, not on a live K3s: ServiceLB creates its `svclb-*` DaemonSet Pods (which use `hostPort`) in `kube-system`, which is PSA-exempt, and the Envoy proxy Pods in `gateway-system` declare no `hostPort`, so `baseline` on `gateway-system` is unaffected. If ServiceLB is ever replaced by a controller that schedules host-port Pods into `gateway-system`, `baseline` would reject them; that would be the signal to revisit.
- The Portuguese `security-model.md` now documents the `ci-build` exception (and the English one no longer lists it among the `restricted` namespaces).

## Consequences

- **Positive:** policy drift is reconciled; Argo CD can no longer create arbitrary cluster-scoped objects or pull from arbitrary sources; every namespace is default-deny; unsigned, tag-only or foreign-registry images cannot run in product namespaces, fail-closed and with a bounded blast radius.
- **Cost:** more Applications/projects to understand (documented in one table), a Kyverno admission controller (~0.1–0.4 GiB), signing becomes a hard dependency of delivery (an unsigned image is a failed deploy, by design), and a chart upgrade that adds a cluster-scoped kind needs a deliberate project change.
- **Evidence (kind `v1.36.4`):** `spoke/tests/netpol-kind.sh` (13 cases, all pass): default-deny enforced by the CNI (control); Argo CD repo-server renders a Helm chart from a public host and clones Git, and the controller syncs through the kube-apiserver, while deleting only the repo-server egress rule makes the render fail; cert-manager installs (webhook `10250`, hook Job), issues a Certificate, its controller (only) reaches the Cloudflare API, ACME and public DNS `53` while another Pod in the namespace cannot; Envoy Gateway installs, a `ci` step Pod routes through the internal gateway (container port `10443`) to a Forgejo-shaped backend and to `argocd-server` (`8080`), deleting `allow-envoy-internal-gateway` blocks it and re-applying restores it, and the public-gateway proxy accepts only a `cloudflared`-labelled Pod. `spoke/tests/admission-kind.sh` (11 cases, all pass; Kyverno `1.19.2` with the chart values of this repository, throw-away `registry:3` and cosign `v2.5.3` key pair, `--tlog-upload=false`, legacy tags): a signed digest is admitted; an unsigned digest, a tag-only reference to a signed image, a digest and a tag on another registry, an unsigned Deployment (autogen) and an unsigned init container next to a signed one are rejected; an unlabelled namespace is not evaluated; with the webhook Service unreachable (Pod crash) a signed digest is rejected (fail closed) and is admitted again on recovery. Kyverno measured `~51 MiB` RSS idle (`crictl stats`). The `hostUsers` toggle was checked at the admission level on a kind cluster: with the namespace label absent the mutated Pod has no `hostUsers`, with `aitown.io/ci-build-userns=enabled` it has `hostUsers: false` (the Localhost seccomp mutation is kept). Kind clusters on a host with `fs.inotify.max_user_instances=128` crash-looped kube-proxy when several ran at once, and kindnet leaves a ~1 s window at Pod start before a new Pod's policy is programmed, so the negative probes wait 6 s first; both workarounds are in the scripts.
- **Limits of the proof:** Argo CD sync waves with Application health (the app-of-apps ordering) and the full first-boot sequence (`aitown setup` → Argo CD → policies) were reasoned and unit-tested (ownership and ordering tests, seed list test), not run end to end against a real Argo CD syncing this repository from GitHub (the branch is not on `main`). K3s itself (kube-router NetworkPolicy, ServiceLB) was not run; kind uses kindnet. Kyverno was not tested against a private Forgejo registry (anonymous read of the signature tags was assumed; the pull-secret path is documented). Commit-signature verification was not enabled or tested.
- **Follow-ups:** migrate `verify-product-images` to the CEL `ImageValidatingPolicy`; patch Argo CD's own ingress NetworkPolicies; verify the CycloneDX attestation at admission; consider Argo CD `resource.exclusions`/`orphanedResources` to flag out-of-band objects.
