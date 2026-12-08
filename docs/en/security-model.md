# Security Model (`docs/en/security-model.md`)

> **[English](security-model.md) | [Português (BR)](../pt-BR/security-model.md)**

Security is enforced structurally across five defensive rings and audited continuously via `./bin/aitown security audit --static --json`.

## 1. Host & Perimeter Firewall

- Both VPS nodes apply `ansible/roles/nftables/templates/nftables.conf.j2` with **fail-closed `policy drop`** on both `input` and `forward` hooks.
- **Hub public ports:** `22/tcp` (SSH), `443/tcp` (Headscale TLS-ALPN-01), `3478/udp` (Headscale DERP). Admin HTTP/HTTPS ports are accepted **only** on `tailscale0`.
- **Spoke public ports:** `22/tcp` (SSH) and `443/tcp` (`public-gateway`). Port `80` is permanently closed; K3s API (`6443`) and node ports are dropped on non-Tailnet interfaces.
- **Hub Docker Guard:** `ansible/roles/docker_gvisor` configures `DOCKER-USER` iptables chains to block unexpected public Docker container bindings.

## 2. Container & Kernel Isolation (Zero `docker.sock` in Agents)

- The `hermes` container mounts **no Docker socket**. It delegates ephemeral container creation to `sandbox-broker` over `/run/sandbox-broker/broker.sock`.
- `internal/sandboxbroker/policy.go` enforces:
  - Runtime: gVisor **`runsc`** (`DefaultPolicy.Runtime == "runsc"`).
  - Allowlisted base images only.
  - Strict CPU (`1.5` vCPU), RAM (`1.5 GiB`), PID limit (`256`), and TTL (`3600s`) ceilings.
  - Rejected `docker.sock` binds or host path escapes.
- Sensitive/infrastructure coding tasks route automatically (`factory/config/execution.yaml` -> `risk`) to ephemeral Spoke Pods in namespace `sandbox` under `pod-security.kubernetes.io/enforce: restricted`.

## 3. Zero-Trust Tailnet & Ingress Isolation

- `hub/headscale/acl.hujson` forbids wildcard `*:*` rules and restricts Spoke workloads from calling Hub admin control ports.
- `spoke/policies/namespaces.yaml` enforces Pod Security Admission (`restricted` for `ci`, `sandbox`, `products`).
- `spoke/policies/network-policies.yaml` seeds `default-deny-all` across every managed namespace.
- `spoke/policies/gateway-policy.yaml` + `spoke/clusters/main/platform/envoy-routes/internal-routes.yaml` bind `ClientTrafficPolicy` (`TLS >= 1.3`), rate limiting, security headers (`HSTS`, `X-Frame-Options: DENY`, `nosniff`), and separate `internal-gateway` from opt-in `public-gateway`.

## 4. Secrets, Supply Chain & SSH Verification

- **Workstation-only age keys:** `.sops.yaml.example` encrypts `^(data|stringData)$` only. Plaintext `age` keys never touch Git or either VPS; `aitown secrets apply` streams decrypted manifests over SSH.
- **Supply-chain locks:** `security/images.lock.yaml` pins 20 container images with 64-hex SHA-256 digests (`@sha256:...` in `hub/compose.yaml`), alongside `security/artifacts.lock.yaml` for VPS binaries.
- **SSH Host Key Trust:** `aitown` enforces `StrictHostKeyChecking=yes` (`internal/sshx`) and requires out-of-band SHA-256 fingerprint verification via `aitown host-key trust`.

## 5. Automated Audit Gate

Run `./bin/aitown security audit --static --json` locally (and in CI `.github/workflows/cli.yml`) to verify all 22 static invariants before every push.
