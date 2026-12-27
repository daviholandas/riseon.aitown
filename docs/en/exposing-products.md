# Exposing Products & Managing TLS Certificates (`docs/en/exposing-products.md`)

> **[English](exposing-products.md) | [Português (BR)](../pt-BR/exposing-products.md)**

AI Town keeps control planes completely dark on the public internet while allowing clean, HTTPS-only public exposure for opted-in product apps on 1st-level `<app>.<domain>` hostnames (convention: `app-<name>.<domain>`, compatible with Cloudflare Free Universal SSL).

## Domain & DNS Topology (Minimal Public Exposure + Cloudflare Tunnel)

By default (`public_ingress_mode = "tunnel"`, `expose_node_dns_records = false`), only **`headscale.<domain>`** is exposed unproxied in public DNS; node FQDNs (`hub.internal.<domain>`, `spoke.internal.<domain>`) and admin UIs resolve privately inside Headscale Split-DNS:

| Hostname | Target / DNS Record | Visibility | Certificate Issuer |
|---|---|---|---|
| `headscale.<domain>` | Hub Public IP (`A`/`AAAA`, `proxied = false`) | Public `:443/tcp` & `:3478/udp` | Headscale built-in ACME TLS-ALPN-01 |
| `*.internal.<domain>` (`hub`, `spoke`, `hermes`, `komodo`, `forge`, `registry`, `ci`, `argocd`, `grafana`) | Hub/Spoke Tailnet IPs (`100.64.x.x`) | **Tailnet only** (Headscale `extra_records`) | Caddy (Hub) & cert-manager (Spoke) via **Cloudflare DNS-01** |
| `app-<name>.<domain>` (`tunnel` mode default) | Proxied `CNAME` `<tunnel-id>.cfargotunnel.com` (`proxied = true`) | Cloudflare Edge WAF/DDoS -> outbound `cloudflared` (**0 public Spoke ports**) | Cloudflare Free Universal SSL + internal `cert-manager` DNS-01 to Envoy `public-gateway` |
| `app-<name>.<domain>` (`direct` mode opt-in) | Spoke Public IP (`A`/`AAAA`, `proxied = false`) | **Not supported** by the shipped manifests (see below) | cert-manager ClusterIssuer via **Cloudflare DNS-01** |

To enable `cloudflared` in the default `tunnel` mode:
1. Create a Cloudflare Tunnel in Zero Trust pointing each published `app-<name>.<domain>` -> `https://envoy-public-gateway.gateway-system.svc.cluster.local:443` (never to `internal-gateway`), with the app hostname as **Origin Server Name** (the listener is `*.<domain>`).
2. Import the tunnel token via SOPS profile `spoke-cloudflared` (`secrets/examples/cloudflared-tunnel.example.yaml`), set `cloudflare_tunnel_id`, and add exposed labels (e.g., `["app-demo"]`) to `public_app_subdomains` in `terraform.tfvars` (only if not already created via Zero Trust UI).
3. `spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml` runs rootless `cloudflared` inside `gateway-system`, confined by `constrain-cloudflared` `NetworkPolicy`.
4. Republish the GitOps overlay with `./bin/aitown gitops publish --repo-url "$GITOPS_URL" --cloudflared --json`. Without the flag on a new overlay, `cloudflared` stays at zero replicas.

**`direct` mode is not supported by the shipped manifests.** `public-gateway` is a `ClusterIP` Service, because single-node K3s can give node port 443 to only one `LoadBalancer` Service and `internal-gateway` holds it. Opening `443/tcp` on the Spoke would not publish products, and it would reach the private gateway.

## Exposing a Product Application Safely

1. Copy `spoke/clusters/main/products/_template/` to `spoke/clusters/main/products/<app>/`. The directory name becomes the namespace `product-<app>`; the `ApplicationSet`s in `products/applicationsets.yaml` sync `onboarding/` (namespace, quotas, NetworkPolicies; platform-owned) and `workload/` (your Deployment/Service/HTTPRoute) with separate AppProjects. Reference images by digest, e.g. `registry.internal.<domain>/<org>/<app>@sha256:<digest>` (the `container-delivery` pipeline prints it). Keep staging internal-only; production opts in as below.
2. Explicitly opt the namespace into public routing only if public internet access is intentional:
   ```yaml
   apiVersion: v1
   kind: Namespace
   metadata:
     name: product-myapp
     labels:
       aitown.io/public-ingress: "allowed"
       aitown.io/image-admission: enforced
       pod-security.kubernetes.io/enforce: restricted
   ```
3. Attach an `HTTPRoute` to `public-gateway` (`namespace: gateway-system`) for `app-<name>.<domain>`.
4. The ingress `NetworkPolicy` from `gateway-system` pods to your container port lives in `onboarding/` (platform-owned); adjust the port there — product workloads cannot ship `NetworkPolicy` objects.
5. `public-tls-policy` (TLS 1.3 minimum and HSTS, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy` via `ClientTrafficPolicy` `headers.lateResponseHeaders`) and `public-ratelimit-policy` (120 req/min default) in `spoke/policies/gateway-policy.yaml` automatically protect every public route.
6. **Admin UIs (`argocd`, `forgejo`, `woodpecker`, `grafana`, `hermes`, `komodo`) MUST NEVER carry `aitown.io/public-ingress: "allowed"`.**

## Delivering a Product Image: Mandatory Gates, Signing and Promotion

Product repositories get their CI from `templates/pipelines/woodpecker/` (default: Forgejo + Woodpecker; optional GitHub in `templates/pipelines/github/`). Install the files for your ecosystem (`go-cli`, `node-app`, `python-app`, `dotnet-app`) under these names so the status contexts are stable:

| Template | Install as | Pool | Status context (PR / push) |
|---|---|---|---|
| `<kind>.security.woodpecker.yaml` | `.woodpecker/security.yaml` | `steps` (`ci`, restricted) | `ci/woodpecker/pr/security`, `ci/woodpecker/push/security` |
| `<kind>.woodpecker.yaml` | `.woodpecker/ci.yaml` | `steps` | `ci/woodpecker/pr/ci`, `ci/woodpecker/push/ci` |
| `container-delivery.woodpecker.yaml` | `.woodpecker/container-delivery.yaml` | `build` (`ci-build`, [ADR-0007](adr/ADR-0007-ci-pod-security-and-registry-path.md)) | `ci/woodpecker/pr/container-delivery`, `ci/woodpecker/push/container-delivery` |

Factory workers and reviewers read these approved Woodpecker templates read-only via `factory_pipeline_template`, and `repo-onboarding` cards embed the template catalog directly.

### Multi-stack composition, CI services and integration tests

`templates/pipelines/woodpecker/catalog.yaml`, read with `factory_pipeline_template(ecosystem="catalog")`, is the set of approved digest-pinned building blocks for repositories that need more than one ecosystem template. Compose `.woodpecker/ci.yaml` from the ecosystem templates plus the catalog (for example a second stack, Node 22 next to Node 24, docs and coverage checks, or `services:`), and add each language's SAST ruleset to `.woodpecker/security.yaml`. Keep `labels: {pool: steps}`, the non-root `securityContext`, the pinned `clone.git` and all four security gates, and use only images pinned by digest in those templates.

`services:` run in the same PSA-`restricted` namespace as the steps, so they are non-root:

| Service | Image | UID | Note |
|---|---|---|---|
| `postgres-17` | `postgres:17-alpine` | 70 | `PGDATA=/tmp/pgdata` |
| `redis-7` | `redis:7-alpine` | 999 | |

There is no Docker-in-Docker, so `Testcontainers` cannot start containers in CI. Use the **dual-mode pattern**: the test fixture reads an optional connection string from the environment (e.g. `TEST_POSTGRES_CONNECTION_STRING`) and uses the Woodpecker service; without it, the fixture falls back to `Testcontainers` on a workstation with Docker.

Woodpecker 3.x names a commit status `{{ .context }}/{{ .event }}/{{ .workflow }}` (`WOODPECKER_STATUS_CONTEXT_FORMAT`, default prefix `ci/woodpecker`, event `pr` for pull requests, workflow = file name without extension; verified against Woodpecker v3.21.0). Keep the file name `security.yaml`, or the required check stops matching.

**Security gates** (`security` workflow; every pull request, every push to `main`, every tag; none may be filtered or swallowed, enforced by the static audit):

1. `gitleaks git` over the full history of the checkout.
2. `trivy fs --scanners vuln,secret,misconfig --severity HIGH,CRITICAL --exit-code 1` (dependencies, secrets and IaC: Dockerfile, Kubernetes, Terraform).
3. SAST with the semgrep OSS engine (pinned by digest) and the [opengrep-rules](https://github.com/opengrep/opengrep-rules) ruleset pinned by commit (`SAST_RULES_SHA`); `ERROR` findings fail. Chosen over `semgrep --config p/...` because it needs no account or login, sends no telemetry and the rules are an immutable commit; the opengrep engine image is not anonymously pullable from `ghcr.io`.
4. SCA with `/osv-scanner scan source --recursive` (the official image installs the binary at `/` outside `$PATH`; any known vulnerability in a lockfile fails; suppress with a reasoned `osv-scanner.toml` entry).

The `fs-scan`, `sast` and `sca` steps carry `when: {status: [success, failure]}`: a failing gate does not skip the next ones, so all four report findings, and the workflow still fails. This is a status condition only; `event`, `branch` or `path` filters on steps and `failure: ignore` stay forbidden.

**Legacy repositories (`baseline-red`)** follow a two-stage quarantine: `repo-onboarding` (`goal_mode: false`) records the baseline, `baseline-remediation` ratchet slices then reduce it one failure class at a time (human merge, nothing suppressed), and `aitown repo harden` graduates the repository once `main` is green. One-tap **Enviar p/ Review** sends the card to review; when onboarding records `baseline-red`, **Iniciar próximo card** automatically selects `baseline-remediation`. See [Software Factory](software-factory.md).

Egress at scan time (the `steps` pool allows public HTTPS only): `github.com` (rules), `ghcr.io`/`mirror.gcr.io` (Trivy DB), `api.osv.dev`. Air-gapped: vendor the rules in the repo (`SAST_RULES_DIR`) and mirror the Trivy DB (`TRIVY_DB_REPOSITORY`).

Every image in every template is pinned as `<name>:<tag>@sha256:<digest>` (Renovate updates both); digests were resolved with `docker buildx imagetools inspect`.

**Delivery** (`container-delivery`, runs only after `security` succeeded: `depends_on: [security]`):

| Event | What runs |
|---|---|
| `pull_request` | Buildah build to an OCI archive, Trivy image gate (`HIGH,CRITICAL`) and CycloneDX SBOM. **Nothing is pushed, signed or promoted, and no secret is exposed.** |
| push to `main` | The above, then push by digest (`--digestfile`), cosign sign, `cosign attest --type cyclonedx` with the SBOM, in-pipeline `cosign verify` and `verify-attestation`, then a **staging** promotion PR. |
| tag | The same, then a **production** promotion PR. |

The digest is printed as `Published immutable digest <registry>/<org>/<app>@sha256:<digest> (signed, CycloneDX attested, verified)` and is also in the promotion PR; Woodpecker has no cross-workflow artifact store.

**Signing convention (shared with cluster admission).** Keyless signing needs an OIDC issuer, which on-prem does not exist, so Woodpecker uses a cosign key pair kept in the org-level secrets `cosign_private_key` and `cosign_password` (restrict them to events `push`, `tag` and to the images used by the signing steps). Signatures and attestations are pushed next to the image in the Forgejo registry (cosign tag scheme `sha256-<digest>.sig` / `.att`). Signing uses cosign v3 (`v3.1.7`) without a transparency log (sign and attest with `--use-signing-config=false --new-bundle-format=false --tlog-upload=false`; verify and verify-attestation with `--insecure-ignore-tlog=true --new-bundle-format=false`): nothing leaves the cluster and the trust anchor is the public key. The cluster holds that public key in Secret `cosign-public-key` (data key `cosign.pub`, `secrets/examples/cosign-public-key.example.yaml`); in `product-*` namespaces admission requires images from `registry.internal.<domain>`, by digest, with a valid signature for it. The in-pipeline `verify` uses the key derived from the signing key, so it proves the artefacts are well formed and signed; the cluster key stays the authority. The `cosign` binary is downloaded at a pinned version and checked against a pinned SHA-256 (its official image has no shell).

**Promotion.** The `promote` step opens a pull request against the GitOps repository that rewrites the `image:` of one manifest (`spoke/clusters/main/products/<app>-<stage>/workload/app.yaml`, see `products/_template/`) to the pushed digest. It never pushes to the GitOps base branch. Push to `main` targets `GITOPS_STAGING_PATH` (the risk policy may merge it once checks pass), a tag targets `GITOPS_PROD_PATH` (human merge, as production opts into public ingress). The first deployment of an app, whose manifest still has the `<org>/<app>@sha256:<digest>` placeholder, is edited by hand. Configure through the `environment` of the step: `GITOPS_FORGE` (`forgejo` default, or `github`), `GITOPS_API_URL` (`https://forge.internal.<domain>/api/v1` or `https://api.github.com`), `GITOPS_REPO`, `GITOPS_BASE_BRANCH`, `GITOPS_STAGING_PATH`, `GITOPS_PROD_PATH`. The ApplicationSets in this repository read a GitHub repository, so for the platform repository itself use `GITOPS_FORGE=github`.

Secret `gitops_bot_token` (Woodpecker secret, events `push` and `tag`, restricted to the `python` promotion image): a **dedicated bot account**, scoped to the single GitOps repository, no admin, no organisation or user scopes. Forgejo: a token with `write:repository` only (branch + contents + pull request), bot added as collaborator with *write* on that repository. GitHub: fine-grained token for that one repository with `Contents: write` and `Pull requests: write`. Branch protection on the GitOps base branch (`aitown repo harden`) stops the bot from merging its own PR. Rotate it like the other forge tokens ([secrets runbook](runbooks/secrets.md)).

**GitHub variant** (`templates/pipelines/github/{ci,security,container-delivery}.yml`): actions pinned by commit SHA, workflow `permissions: contents: read`, `persist-credentials: false`, scanners as digest-pinned containers, required check `security`; delivery pushes to GHCR and signs **keylessly** (`cosign sign`, `cosign attest --type cyclonedx`, verified against the workflow identity and `https://token.actions.githubusercontent.com`); promotion uses `GITOPS_BOT_TOKEN` with the same scopes and repository variables `GITOPS_REPO`, `GITOPS_STAGING_PATH`, `GITOPS_PROD_PATH`.

Make the gates mandatory with `aitown repo harden` (defaults to requiring the `security` status context) and see [Security Model §5](security-model.md#5-gitsecops-pipeline--automated-audit-gate-30-static-checks) for why a PR branch cannot simply delete them.

## Image Admission: What Your Image Must Satisfy

Kyverno rejects Pods (and Deployments, StatefulSets, Jobs, … that create them) in `product-*` and `products` unless every container, init container and ephemeral container image:

1. comes from **`registry.internal.<domain>/`** (the Forgejo OCI registry; images from `docker.io`, `ghcr.io` or any other registry are rejected),
2. is referenced **by digest** — `registry.internal.<domain>/<org>/<app>@sha256:<64 hex>`; a tag (even of a signed image) is rejected, never silently resolved, and
3. carries a **cosign signature** (`sha256-<digest>.sig` next to the image) that verifies with the cluster key `kyverno/cosign-public-key`.

The `container-delivery` pipeline signs with the Woodpecker org secrets `cosign_private_key` / `cosign_password` (`cosign sign --use-signing-config=false --new-bundle-format=false --tlog-upload=false`, plus a CycloneDX attestation) and prints the digest reference to paste into `workload/`. Third-party base images are therefore never deployed directly: build or mirror them through the pipeline. The webhook is scoped to namespaces labelled `aitown.io/image-admission: enforced`, which the template `onboarding/namespace.yaml` already sets — **keep that label** on every product namespace (the static audit fails otherwise). The policy fails closed: while Kyverno is down, new product Pods are rejected until it returns. Key import, rotation and debugging: [Spoke Cluster](spoke-cluster.md#image-admission-for-product-namespaces-adr-0008); design: [ADR-0008](adr/ADR-0008-gitops-least-privilege-and-image-admission.md).
