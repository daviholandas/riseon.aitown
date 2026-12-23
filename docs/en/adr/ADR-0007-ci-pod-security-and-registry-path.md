[English](ADR-0007-ci-pod-security-and-registry-path.md) | [Português](../../pt-BR/adr/ADR-0007-ci-pod-security-and-registry-path.md)

# ADR-0007: CI Pod Security, Build Pool & In-Cluster Delivery Path

- **Status:** Accepted
- **Scope:** Spoke CI (`ci`, `ci-build`), Forgejo → Woodpecker webhooks, OCI registry path, product onboarding

## Context

A review of the Spoke delivery loop (Forgejo → Woodpecker → Buildah → Forgejo registry → Argo CD) found that it could not work end to end. Each point below was reproduced on a throw-away kind cluster running the same Kubernetes minor as K3s (`v1.36`), with the real Helm charts and the manifests of this repository:

1. **Webhooks were blocked three times:** `forge` egress and `ci` ingress NetworkPolicies had no `forge → ci` rule, Forgejo's default `webhook.ALLOWED_HOST_LIST = external` rejects cluster hosts, and `WOODPECKER_HOST` is a Tailnet name CoreDNS cannot resolve.
2. **Woodpecker 3.5.2 step Pods can never satisfy Pod Security `restricted`.** Its Kubernetes backend sets no container-level `securityContext` for non-privileged steps (no `allowPrivilegeEscalation: false`, no `capabilities.drop: [ALL]`); `WOODPECKER_BACKEND_K8S_SECCTX_NONROOT` and per-step `backend_options.kubernetes.securityContext` (`runAsUser`, `runAsGroup`, `fsGroup`, `runAsNonRoot`, `seccompProfile`) only reach the *Pod* security context. The backend has no `hostUsers` option.
3. **Buildah cannot run under `RuntimeDefault` seccomp.** Even as uid 0 without `CAP_SYS_ADMIN` it treats itself as rootless and calls `unshare(CLONE_NEWUSER)`, which the runtime default profile blocks (`Error during unshare(CLONE_NEWUSER): Operation not permitted`). `seccompProfile: Unconfined` works but is forbidden by `baseline`.
4. **Pods could not reach Forgejo by its advertised names.** Forgejo advertises `https://forge.internal.<domain>/…` as clone URL and as the OCI token realm (`Bearer realm="https://forge.internal.<domain>/v2/token"`, derived from `ROOT_URL`; `PUBLIC_URL_DETECTION=auto` has no effect on Forgejo 10). Those are Tailnet split-DNS names: unresolvable in-cluster, and `100.64.0.0/10` is excluded from CI egress.
5. **Product onboarding could not sync:** `products/_template/app.yaml` mixed a `Namespace` and `NetworkPolicy`s (both forbidden by the `products` AppProject) with the workload, `products/` was not in the root app `include`, and the image was a tag on an unrelated registry.
6. Several smaller defects surfaced while running the stack and are fixed here (see Consequences).

## Decision

### 1. Two CI pools, one Woodpecker server

| | `steps` pool | `build` pool |
|---|---|---|
| Agent | `woodpecker-agent` (chart release `woodpecker`, with the server) | `woodpecker-build-agent` (release `woodpecker-build`, `server.enabled: false`) |
| Agent Pod runs in | `ci` | `ci` (restricted) |
| Step Pods run in | `ci` — PSA **restricted** | `ci-build` — PSA **baseline** enforce, `restricted` audit/warn |
| Workflow selector | `labels: {pool: steps}` (agent label `pool=steps`) | `labels: {pool: build}` (agent label `pool=build`) |
| NetworkPolicy label | `aitown.io/ci-role: step` (agent-wide `WOODPECKER_BACKEND_K8S_POD_LABELS`) | `aitown.io/ci-role: build` |

A workflow only runs on an agent that carries every label the workflow declares, so a `pool: build` workflow can never land in `ci`, and a `pool: steps` workflow can never land in `ci-build`. The server, both agents and all step Pods are therefore separated from each other by namespace; step and build Pods have no route to the Woodpecker server.

### 2. Platform-owned Pod hardening with MutatingAdmissionPolicy

`spoke/policies/ci-pod-hardening.yaml` defines two `MutatingAdmissionPolicy` + binding pairs (GA in Kubernetes 1.36; they run *before* Pod Security Admission, which validates the mutated Pod). They select only Pods that carry the `woodpecker-ci.org/step` label (set by the agent on every step Pod):

- **`ci` (`aitown.io/ci-pool: steps`)**: adds `allowPrivilegeEscalation: false`, `privileged: false`, `capabilities.drop: [ALL]`, `automountServiceAccountToken: false`, `seccompProfile: RuntimeDefault`, `runAsNonRoot: true` and defaults `runAsUser/runAsGroup/fsGroup` to `10001` plus `HOME` and `PLUGIN_HOME` to `/tmp` (the clone plugin's netrc directory) when a step did not set them. A step that asks for `privileged: true` is neutralised (`CapEff: 0` in the proof) instead of being a way around the policy. Pipeline templates still declare the same non-root `backend_options` explicitly.
- **`ci-build` (`aitown.io/ci-pool: build`)**: pins `privileged: false`, `allowPrivilegeEscalation: false`, `capabilities.drop: [ALL]` plus the minimal add-list Buildah's chroot isolation needs and that `baseline` allows (`CHOWN DAC_OVERRIDE FOWNER FSETID KILL SETFCAP SETGID SETPCAP SETUID SYS_CHROOT`), uid/gid `0` inside the container (no `hostPath`, no host namespaces, no `SYS_ADMIN`) and the node-local **`Localhost` seccomp profile `aitown-buildah.json`**.

The seccomp profile (`spoke/policies/seccomp/aitown-buildah.json`) is the Moby default profile plus an unconditional allow for `unshare`, `setns`, `clone/clone3`, `mount*`, `umount*`, `pivot_root`, `fsopen/fsconfig/fsmount/fspick`, `open_tree`, `move_mount`, `sethostname`, `setdomainname`. `Localhost` profiles are accepted by `baseline`; `Unconfined` is not. The k3s Ansible role installs it into `/var/lib/kubelet/seccomp/`.

`ci-build` is therefore the **only namespace allowed to enforce `baseline`** among the namespaces that otherwise must be `restricted` (`internal/security/spoke.go`, `psaBaselineExceptions`): the static audit requires `audit` and `warn` to stay `restricted`, the pool label, the binding and a policy that pins `allowPrivilegeEscalation: false`, `privileged: false`, `drop: ["ALL"]` and a `Localhost` seccomp type. Every other namespace in the required set (`ci`, `renovate`, `products`, `product-*`) must still enforce `restricted`, covered by mutation tests.

User namespaces (`hostUsers: false`) would be the preferable isolation, but Woodpecker 3.5.2 cannot set them and Pods with `hostUsers: false` could not start inside kind (`error mounting "sysfs"`), so it is not adopted. It is the recommended follow-up: add `hostUsers: false` to the `ci-build` policy once verified on a real K3s node, which should also allow dropping the custom seccomp profile.

### 3. Webhooks and OAuth

- `WOODPECKER_EXPERT_WEBHOOK_HOST=http://woodpecker-server.ci.svc.cluster.local` (chart Service `woodpecker-server`: port `80` → container port `8000`, gRPC `9000`). The variable is named `WOODPECKER_EXPERT_WEBHOOK_HOST` in 3.5.2, not `WOODPECKER_WEBHOOK_HOST`.
- Forgejo `webhook.ALLOWED_HOST_LIST: woodpecker-server.ci.svc.cluster.local` — exactly that one host; any other in-cluster host is still rejected.
- NetworkPolicies: `forge` egress → `ci` pods `app.kubernetes.io/name=server` on `8000`, `ci` server ingress ← `forge` pods `app.kubernetes.io/name=forgejo` on `8000` (NetworkPolicy matches the destination Pod port, not the Service port).
- Browser login: `WOODPECKER_EXPERT_FORGE_OAUTH_HOST=https://forge.internal.<domain>` while `WOODPECKER_FORGEJO_URL` keeps the in-cluster URL for API and user-info calls. Woodpecker 3.x builds **both** the authorize and the access-token URL from the OAuth host (`server/forge/forgejo/forgejo.go`), so the server also exchanges the authorization code at `forge.internal.<domain>`, which `coredns-custom` maps to the Envoy `internal-gateway` Service; the server therefore needs egress to those proxy Pods on `10443`. Without it every login fails with `cannot authenticate user` and a refused connection to `:443`.
- Other flows now allowed explicitly and narrowly: server → Forgejo API (`3000`), server → Envoy `internal-gateway` (`10443`, OAuth code exchange), agents → server gRPC (`9000`), agents → kube-apiserver (`6443`, agents only), step/build Pods → DNS, Envoy and public `443`. Step and build Pods have **no** direct route to Forgejo's `3000` or to the Woodpecker server.
- The Envoy HTTPRoute backend for Woodpecker pointed at Service port `8000`, which does not exist; it is `80`.

### 4. Registry and clone path: real names, valid TLS, in-cluster

CI Pods use the same names as everyone else — `https://forge.internal.<domain>` (clone, token realm) and `registry.internal.<domain>` (push) — with full certificate verification:

- A `coredns-custom` ConfigMap (`spoke/clusters/main/platform/coredns-custom/`, picked up by K3s' bundled CoreDNS via `*.override`) rewrites exactly those two names to the Envoy `internal-gateway` Service for in-cluster clients. The Gateway gets a fixed Service name (`envoy-internal-gateway`) through an `EnvoyProxy` (`infrastructure.parametersRef`; field available in Envoy Gateway v1.4.0), so the rewrite target is stable.
- `ci`/`ci-build` egress allows only Envoy `internal-gateway` Pods on `10443` (the container port behind Service port `443`) and public `443`. Envoy forwards to Forgejo through the existing `gateway-system → forge:3000` ingress rule.
- Pipelines clone with Forgejo's unmodified clone URL; the netrc host Woodpecker injects matches. The `container-delivery` workflow pushes to `registry.internal.<domain>` and prints `registry.internal.<domain>/<org>/<app>@sha256:<digest>`, which is exactly what product manifests reference.
- **Node side:** the K3s node resolves `registry.internal.<domain>` through the Spoke's Tailnet split-DNS, connects to the same `internal-gateway` with the same cert-manager certificate and pulls by digest. No `registries.yaml` mirror is needed; if the Tailnet name were ever unreachable from the node, a `registries.yaml` mirror to the Envoy Service would be the fallback (out of scope here).

Rejected alternatives: pushing over plain HTTP to `forgejo-http.forge.svc:3000` (login fails: the token realm is the unreachable `https://forge.internal.<domain>/v2/token`, reproduced); making `100.64.0.0/10` reachable from CI (widens egress to the whole Tailnet); `PUBLIC_URL_DETECTION=auto` (no effect on Forgejo 10); overriding the clone host per pipeline (Woodpecker overwrites `CI_NETRC_MACHINE` for trusted clone plugins, so credentials would not match).

### 5. Product onboarding split

- `products/applicationsets.yaml` (in the root app `include`) defines two ApplicationSets with a git directory generator over `spoke/clusters/main/products/*`, excluding `_template` (which is therefore never synced; the root `include` does not match it either). The directory name decides the namespace `product-<dir>`.
- `onboarding/` (platform-owned: `Namespace` with PSA and `aitown.io/public-ingress` labels, default-deny, gateway-ingress and egress `NetworkPolicy`s, `ResourceQuota`, `LimitRange`) is synced by the new least-privilege AppProject `product-onboarding` (cluster scope: `Namespace` only; namespaced: those guardrail kinds only; destinations `product-*`). The generator is fed by directories that product authors can add, so this deliberately is *not* the all-powerful `platform` project.
- `workload/` (product-owned) is synced by the `products` project, which now has no cluster-scoped resources and a whitelist of namespaced workload kinds (it already blacklisted `NetworkPolicy`, `ResourceQuota`, `LimitRange`).
- The static audit rejects a Namespace manifest whose name is not `product-<its directory>` or that sits outside `onboarding/`.
- Staging (internal only) vs production (`aitown.io/public-ingress: "allowed"`, `HTTPRoute` to `public-gateway`) keeps its convention. Template image: `registry.internal.<domain>/<org>/<app>@sha256:<digest>`.

## Consequences

- **Positive:** the loop is provable piece by piece (`spoke/tests/ci-psa-kind.sh`, webhook delivery, clone, build + push + manifest-by-digest on kind); step Pods in `ci` are real `restricted`; the only relaxed namespace is small, labelled, egress-limited and guarded by an audit exception that requires compensating controls; no Docker socket, no privileged Pods, no weakened registry TLS.
- **Cost:** one extra agent release and namespace, a custom seccomp profile that must be present on the node before the first build, a dependency on a GA admission feature, and a CoreDNS rewrite whose target is the internal gateway Service. Repositories must use the provided templates (`labels.pool`, `clone:` block) to be routed and to clone as non-root.
- **Limits of the proof (not verifiable locally):** `hostUsers: false` (see above); the node path `/var/lib/kubelet/seccomp` is the K3s default kubelet root and was not exercised on a real K3s node; kind used a self-signed gateway certificate (trusted through a mounted CA, verification stayed on) instead of cert-manager/Let's Encrypt; the Argo CD pieces (OCI Helm sources, ApplicationSets, projects) were validated by schema (`kubeconform` with the CRD catalog), by tests of the include pattern and project boundaries, and against Argo CD v3.5.3 source for the scheme-less OCI `repoURL` rule — not by a live Argo CD sync.
- **Other defects fixed on the way** (each found by running the stack): Woodpecker and Forgejo Helm charts are OCI-only (`repoURL` was an HTTP Helm URL that returns 404; same for Envoy Gateway's `oci://` form); Forgejo's admin e-mail value `email` is invalid so `configure-gitea` crashed; `forge` had a ResourceQuota but no LimitRange so the Forgejo Pod was never admitted; chart 11 still deployed a 6-pod Redis cluster (disabled; memory cache/session, LevelDB queue); `RollingUpdate` on a single RWO volume with a LevelDB lock never completes (`Recreate`); `WOODPECKER_BACKEND_K8S_STORAGE_RWX` defaults to `true` but local-path is RWO-only; the `ci` quota (3 CPU limit) was exhausted by the control plane plus one step Pod; the `container-delivery` push step passed an `oci-archive:` reference to `buildah push` (now `buildah pull` first); Renovate had no ingress rule to Forgejo; `public-security-headers` used a field that does not exist in Envoy Gateway's `SecurityPolicy` (now an `EnvoyExtensionPolicy` Lua filter on `public-gateway`).
