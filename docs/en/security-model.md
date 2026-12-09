# Security Model (`docs/en/security-model.md`)

> **[English](security-model.md) | [Português (BR)](../pt-BR/security-model.md)**

Security is enforced structurally across five GitSecOps defensive rings and audited continuously via `./bin/aitown security audit --static --json` (**29 automated checks**).

## 1. Host & Perimeter Firewall

- Both VPS nodes apply `ansible/roles/nftables/templates/nftables.conf.j2` with **fail-closed `policy drop`** on both `input` and `forward` hooks.
- **Hub public ports:** `22/tcp` during initial bootstrap (closed post-bootstrap via `aitown security lockdown-ssh` after verifying `100.x` `tailscale0` IP), `443/tcp` (Headscale TLS-ALPN-01), and `3478/udp` (Headscale DERP). Admin HTTP/HTTPS ports are accepted **only** on `tailscale0`.
- **Spoke public ports (Zero-Port Default):** `spoke_public_ingress_mode: "tunnel"` keeps **zero public HTTP/HTTPS ports open** on the Spoke (`cloudflared` dials outbound to Cloudflare Edge and routes strictly to Envoy `public-gateway`). Port `22/tcp` is closed post-bootstrap via `lockdown-ssh`; port `80` stays permanently closed; K3s API (`6443`), kubelet, etcd, and node ports are dropped on non-Tailnet interfaces. Opt-in `spoke_public_ingress_mode: "direct"` opens only `443/tcp`.
- **Minimal public DNS:** By default Terraform publishes only `headscale.<domain>` unproxied (`A`/`AAAA`) plus optional Cloudflare-proxied Tunnel CNAMEs (`app-<name>.<domain>` listed in `public_app_subdomains` for Free Universal SSL compatibility), keeping `hub.*` and `spoke.*` private inside Headscale Split-DNS (`expose_node_dns_records = false`).
- **Hub Docker Guard:** `ansible/roles/docker_gvisor` configures `DOCKER-USER` iptables chains to block unexpected public Docker container bindings.

## 2. Container & Kernel Isolation (Zero `docker.sock` in Agents)

- The `hermes` container mounts **no Docker socket**. It delegates ephemeral container creation to `sandbox-broker` over `/run/sandbox-broker/broker.sock`.
- `internal/sandboxbroker/policy.go` enforces:
  - Runtime: gVisor **`runsc`** (`DefaultPolicy.Runtime == "runsc"`).
  - Allowlisted base images only.
  - Strict CPU (`1.5` vCPU), RAM (`2048 MiB` cap), concurrency (`3` max Hub workers), PID limit (`512`), and TTL (`3600s`) ceilings.
  - Rejected `docker.sock` binds, proxy env overrides (`HTTP_PROXY`/`HTTPS_PROXY`), or host path escapes.
  - **Managed-only exec/delete:** `exec`/`DELETE` require label `aitown.io/managed-by=sandbox-broker` and `HostConfig.Runtime == "runsc"` (otherwise `404`), with `workdir` confined to the task workspace.
  - **Isolation:** per-task workspace via volume `Subpath`, `/toolchains` read-only, private per-sandbox cache tmpfs, exec timeouts enforced in-container, serialized concurrency check, broker runs non-root with `network_mode: none` and a `0660` socket group shared only with Hermes (see `hub-stack.md`).
- **Bounded sandbox package-registry egress:** 100% of worker sandboxes run on the Hub over `aitown-sandbox-net` (`internal: true`) and access package registries strictly through `sandbox-egress-proxy` (`hub/sandbox/egress-allowlist.yaml`), which enforces non-wildcard domain allowlists, `443`/`80`-only port limits, and anti-DNS-rebinding checks blocking loopback, RFC1918, cloud metadata, and Tailnet ranges unless explicitly allowlisted in `allowed_tailnet_hosts`.
- **Tailnet-only Hermes Mobile & strictly read-only Spoke RBAC:** `hermes-mobile-app-connector` is enabled only on `architect-lead` + dashboard home and pairs strictly through the Tailnet-bound `https://hermes.internal.<domain>` proxy (`hermes-observer` on Spoke holds zero Pod-create or Pod-exec permissions).

## 3. Zero-Trust Tailnet & Ingress Isolation

- `hub/headscale/acl.hujson` forbids wildcard `*:*` rules and restricts Spoke workloads from calling Hub admin control ports.
- `spoke/policies/namespaces.yaml` enforces Pod Security Admission (`restricted` for `ci`, `renovate`, `products`).
- `spoke/policies/network-policies.yaml` seeds `default-deny-all` across every managed namespace.
- `spoke/policies/gateway-policy.yaml` + `spoke/clusters/main/platform/envoy-routes/internal-routes.yaml` bind `ClientTrafficPolicy` (`TLS >= 1.3`), rate limiting, security headers (`HSTS`, `X-Frame-Options: DENY`, `nosniff`), and separate `internal-gateway` from opt-in `public-gateway`.

## 4. Secrets, Supply Chain & SSH Verification

- **Workstation-only age keys:** `.sops.yaml.example` encrypts `^(data|stringData)$` only. Plaintext `age` keys never touch Git or either VPS; `aitown secrets apply` streams decrypted manifests over SSH.
- **Offline Shared Memory (`holographic`):** Keeps agent memory 100% local in SQLite (`embeddings: "off"`, `rerank: "off"`), eliminating DB network services and ensuring worker profiles hold strictly read-only permissions via `factory/plugin/guards.py`.
- **Supply-chain locks:** `security/images.lock.yaml` pins 21 container images (including the Hub image build bases) with 64-hex SHA-256 digests (`@sha256:...` in `hub/compose.yaml` and `spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml`), alongside `security/artifacts.lock.yaml` for VPS binaries. The audit cross-checks both lockfiles against the files that use them (see section 5).
- **Own CI/CD is held to the same standard (GitSecOps on itself):** every GitHub Action is pinned by full commit SHA (Renovate keeps SHAs current), workflows default to `permissions: contents: read` and escalate per job only where required, checkouts use `persist-credentials: false`, PR workflows use `concurrency` groups, and `workflow-lint` (pinned `actionlint` + `zizmor`) fails on findings. `scripts/validate.sh scan` (called by `.github/workflows/validate.yml` with `REQUIRE_ALL_TOOLS=1`) runs `gitleaks` over the full git history, `govulncheck`, `trivy fs` (`vuln,secret,misconfig`, `.trivyignore.yaml`), `kubeconform` over `spoke/` and `osv-scanner` over `factory/uv.lock`. CI scanner binaries are pinned by version and SHA-256 in `.github/actions/setup-scanners`.
- **Signed, attested releases:** `release.yml` builds `aitown`, `sandbox-broker` and `sandbox-egress-proxy` reproducibly (`-trimpath`, `CGO_ENABLED=0`, `-buildvcs`), publishes `SHA256SUMS.txt`, a CycloneDX SBOM, keyless cosign bundles and GitHub SLSA provenance/SBOM attestations (verification steps: [bootstrap runbook](runbooks/bootstrap.md#verify-a-release)). Hub images are built, scanned, signed and attested by `hub-images.yml` and deployed by digest after `make hub-images-verify` (see [Hub Stack](hub-stack.md#hub-image-supply-chain-build-in-ci-deploy-by-digest)).
- **SSH Host Key Trust:** `aitown` enforces `StrictHostKeyChecking=yes` (`internal/sshx`) and requires out-of-band SHA-256 fingerprint verification via `aitown host-key trust`.

## 5. GitSecOps Pipeline & Automated Audit Gate (`29` Static Checks)

- `templates/pipelines/woodpecker/container-delivery.woodpecker.yaml` enforces rootless GitSecOps gates before pushing to Forgejo Registry: `gitleaks` secret detection, `trivy fs` filesystem/IaC scan, `buildah` rootless OCI archive build, `trivy image` CycloneDX SBOM generation & `HIGH,CRITICAL` CVE gate, and immutable `--digestfile` push.
- Run `./bin/aitown security audit --static --json` locally (and in CI `.github/workflows/cli.yml`) to verify all **29 static invariants**—including `sec-ssh-tailnet-lockdown`, `sec-spoke-zero-port-tunnel`, `sec-gitsecops-pipeline`, and `sec-hub-sandbox-egress`—before every push.

The audit parses its inputs (multi-document YAML, HuJSON, Compose, Go source) and asserts semantic properties, so comments or look-alike strings cannot satisfy a check. Spoke checks are data-driven: every `Namespace` manifest under `spoke/` must carry a `pod-security.kubernetes.io/enforce` label (`restricted` for `ci`, `ci-build`, `renovate`, `products` and `product-*`; `baseline` is the documented exception for platform namespaces) and a default-deny NetworkPolicy (empty `podSelector`, `Ingress` + `Egress`, no rules) except the documented control-plane exemptions `argocd`, `gateway-system` and `cert-manager`.

| Category | Check IDs |
|---|---|
| Supply chain | `sec-artifacts-lock`, `sec-images-lock`, `sec-images-lock-unblocked`, `sec-images-lock-crossref`, `sec-images-lock-used`, `sec-artifacts-lock-crossref` |
| Hub Docker, Broker & Egress | `sec-hub-compose-exists`, `sec-hub-compose-digests`, `sec-hub-hermes-no-docker-sock`, `sec-hub-broker-runsc`, `sec-hub-headscale-ports`, `sec-docker-gvisor`, `sec-broker-policy`, `sec-hub-sandbox-egress` |
| Network & Host | `sec-headscale-acl`, `sec-nftables-drop`, `sec-k3s-hardening`, `sec-ssh-tailnet-lockdown` |
| Spoke GitSecOps & Ingress | `sec-spoke-psa`, `sec-spoke-netpol-deny`, `sec-spoke-gateway-isolation`, `sec-spoke-certmanager-dns01`, `sec-spoke-woodpecker-k8s`, `sec-spoke-zero-port-tunnel`, `sec-gitsecops-pipeline` |
| Secrets, Leaks & Factory | `sec-sops-rules`, `sec-no-plaintext-keys`, `sec-no-personal-data`, `sec-factory-sandbox` |

Lockfile cross-checks:

- `sec-hub-compose-digests`: third-party Hub images must carry a literal `@sha256` digest. Self-built Hub images are built, signed and attested in CI and are never built on the host: no service may have a `build:` key, and a self-built image is either a literal digest reference or `<prefix>/aitown-<name>@${AITOWN_<NAME>_DIGEST:?...}` (mandatory `:?` variable, no tag, matching variable name), whose value in `hub/.env.example` must match `^sha256:[0-9a-f]{64}$`.
- `sec-images-lock-crossref`: every digest-pinned third-party image in `hub/compose.yaml`, `hub/images/**/Dockerfile` `FROM` lines and `spoke/**` manifests must appear in `security/images.lock.yaml` with the same digest. Self-built Hub images (a `build:` section, or an image named `aitown/*`, `*/aitown-*` or `*/aitown/*` pinned by digest, e.g. from GHCR) are not third-party and are exempt from lock membership; without `build:` they must still carry a digest. Every `FROM` in `hub/images/**/Dockerfile` (except `scratch` and earlier stage names) must carry a `@sha256` digest.
- `sec-images-lock-used`: every lock entry must be referenced or carry `indirect: true` (optional `via: "<reason>"`), the marker for images pulled by a Helm chart or by K3s itself.
- `sec-artifacts-lock-crossref`: every `ARG <NAME>_VERSION` / `ARG <NAME>_SHA256` pair in `hub/images/**/Dockerfile` must match the `<name>` entry of `security/artifacts.lock.yaml`. When a Dockerfile downloads a different release asset than the host installer, the entry carries `dockerfile_sha256` and the `ARG` is compared against that instead of `sha256`.
- `internal/security/audit_mutation_test.go` runs every check against a minimal valid fixture (`internal/security/testdata/valid/`) and proves each one fails when exactly one targeted mutation is applied.

## 6. Agent Credential Isolation & Sandbox Egress

- **Separation of duties at the credential level.** Each factory role has its own forge bot account and token: `architect-lead` (read, issues/labels, CI status), `engineer` (push non-protected branches, open PRs; no merge, no admin) and `reviewer` (read and review comments). Only the acting role's token is forwarded into its sandbox, per exec, through the broker `ExecRequest.Env`; the reviewer sandbox can never receive a write token, and no sandbox receives LLM keys, the Telegram token, the dashboard password or the Woodpecker token (`factory/tests/test_role_credentials.py`). The residual risk is that the single Hermes container still holds all role tokens in its environment (see the follow-ups in the secrets runbook).
- **Branch protection enforces what prompts cannot.** `aitown repo harden` (run from the workstation with an admin token, never a role token) supports `--approvals-whitelist-users|teams` (`enable_approvals_whitelist`, only listed approvals count), `--merge-whitelist-users|teams` (`enable_merge_whitelist`), `--agent-bots` (harden refuses to whitelist any listed bot), opt-in `--require-signed-commits` (Forgejo `require_signed_commits`; GitHub `required_signatures` endpoint) and, for GitHub, `--require-code-owner-reviews` and `--require-linear-history`. Without whitelists the command prints a warning that approvals and merges are not restricted to humans.
- **The architect-lead has no host terminal.** `terminal.backend: local` is forbidden for every profile and for the Lead's config policy; `sec-factory-sandbox` asserts it, and `sec-hub-sandbox-egress` also fails when the default egress allowlist contains a GitHub domain (mutation-tested in `audit_mutation_test.go`).
- **Egress is package registries only.** Toolchains are pre-synced read-only by `sandbox-toolchains-init` (on `edge-net`, not through the proxy), so SDK/toolchain hosts, `crates.io` (web/API), `api.github.com` and every `github.com`/`*.githubusercontent.com` host were removed from `hub/sandbox/egress-allowlist.yaml`; each remaining domain carries a justification comment. One general-purpose host remains **on purpose**: `storage.googleapis.com`, because `proxy.golang.org` answers `302` to it for most Go module zips (verified against the live proxy), so `go mod download` fails without it. It is a residual exfiltration channel; remove it once Go modules come from a Hub/Spoke-local `GOPROXY` or are vendored. Go works from registry domains with `GOPROXY=proxy.golang.org`, `GOSUMDB=sum.golang.org` and `GOTOOLCHAIN=local` (the Go toolchain itself is pre-synced); cargo, npm/pnpm/yarn/bun, pip/uv, NuGet and Maven/Gradle-plugin traffic needs only the listed registry hosts. Not verifiable offline: whether `globalcdn.nuget.org` is still redirected to by NuGet in your region (kept), and any project that relies on a Gradle wrapper, cargo git dependencies or direct VCS fallbacks, which need the opt-in below.
- **GitHub egress is an explicit opt-in.** The proxy has a single deployment-wide allowlist (there is no per-project allowlist). To enable GitHub for projects that provably need it (cargo/npm/pip git dependencies, release-asset downloads, Gradle wrapper, which redirects to `github.com/gradle/gradle-distributions`), add the groups documented in the commented block at the bottom of `hub/sandbox/egress-allowlist.yaml` to `allowed_domains` and redeploy `sandbox-egress-proxy`; `sec-hub-sandbox-egress` will then report the deviation in the audit, which is the intended reminder to revert it. Forgejo itself is reached through `allowed_tailnet_hosts`, not this list.
