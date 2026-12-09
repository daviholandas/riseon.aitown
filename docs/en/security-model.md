# Security Model (`docs/en/security-model.md`)

> **[English](security-model.md) | [Português (BR)](../pt-BR/security-model.md)**

Security is enforced structurally across five GitSecOps defensive rings and audited continuously via `./bin/aitown security audit --static --json` (**26 automated checks**).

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
- **Supply-chain locks:** `security/images.lock.yaml` pins 18 container images with 64-hex SHA-256 digests (`@sha256:...` in `hub/compose.yaml` and `spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml`), alongside `security/artifacts.lock.yaml` for VPS binaries.
- **SSH Host Key Trust:** `aitown` enforces `StrictHostKeyChecking=yes` (`internal/sshx`) and requires out-of-band SHA-256 fingerprint verification via `aitown host-key trust`.

## 5. GitSecOps Pipeline & Automated Audit Gate (`26` Static Checks)

- `templates/pipelines/woodpecker/container-delivery.woodpecker.yaml` enforces rootless GitSecOps gates before pushing to Forgejo Registry: `gitleaks` secret detection, `trivy fs` filesystem/IaC scan, `buildah` rootless OCI archive build, `trivy image` CycloneDX SBOM generation & `HIGH,CRITICAL` CVE gate, and immutable `--digestfile` push.
- Run `./bin/aitown security audit --static --json` locally (and in CI `.github/workflows/cli.yml`) to verify all **26 static invariants**—including `sec-ssh-tailnet-lockdown`, `sec-spoke-zero-port-tunnel`, `sec-gitsecops-pipeline`, and `sec-hub-sandbox-egress`—before every push.
