[English](bootstrap.md) | [Português](../../pt-BR/runbooks/bootstrap.md)

# Runbook: Dual-VPS Bootstrap (Hub & Spoke)

This runbook covers the end-to-end bring-up of the two-node **AI Town** topology—one **Hub** node (Docker Engine + gVisor + Headscale + Caddy + Komodo + Hermes with local Holographic SQLite memory) and one **Spoke** node (K3s + Argo CD + Forgejo + Woodpecker CI + Envoy Gateway + cert-manager + VictoriaMetrics/Grafana)—without storing plaintext credentials in Git or exposing internal admin UIs on public interfaces.

## 1. Prerequisites on the Workstation

1. Install pinned toolchains via `mise` and build both Go binaries:

```bash
mise install
make cli-build broker-build
```

2. Generate an `age` keypair on your workstation (`~/.config/sops/age/keys.txt`). The private key **must never** be copied to either VPS:

```bash
mkdir -p ~/.config/sops/age
chmod 0700 ~/.config/sops/age
age-keygen -o ~/.config/sops/age/keys.txt
chmod 0600 ~/.config/sops/age/keys.txt
```

3. Validate the repository statically before touching infrastructure:

```bash
make validate
./bin/aitown security audit --static --repo .
```

## 2. Configure Operator Workspace (`aitown init` / `preflight`)

Initialize your local operator configuration (`aitown.yaml`), pointing `hub` to the 2 vCPU / 8 GB VPS domain and `spoke` to the 4 vCPU / 16 GB VPS domain:

```bash
./bin/aitown init
./bin/aitown preflight
```

Ensure `headscale.<domain>` (`A`/`AAAA`, `proxied=false`) is active in Cloudflare DNS (node records `hub.*` and `spoke.*` stay private in Headscale Split-DNS unless `expose_node_dns_records = true` is explicitly set for bootstrap).

## 3. Host Identity Pinning & Initial Host Hardening

Never rely on Trust On First Use (TOFU). Obtain each server's SSH host key fingerprint out-of-band from your VPS provider console, then pin it into local `known_hosts`:

```bash
./bin/aitown host-key trust --host <hub-host> --fingerprint SHA256:<hub-fp>
./bin/aitown host-key trust --host <spoke-host> --fingerprint SHA256:<spoke-fp>
```

Provision baseline infrastructure (Terraform backendless state as appropriate), run host initialization (`aitown host init`, creating the unified `ops` sudo user), and validate the SSH boundary before running Ansible convergence. For public-repository deployments, render a private GitOps overlay keeping your live domain out of Git:

```bash
./bin/aitown gitops render --domain <your-domain> --repo-url <private-gitops-repo-url> --out <overlay-dir>
```

## 4. Hub & Spoke Provisioning

1. On each VPS as `root` (or orchestrated cleanly through `aitown provision`), bootstrap the pinned host tools (`install-vps-tools.sh` / `make bootstrap-vps-tools`):

```bash
make bootstrap-vps-tools
```

2. Generate and inspect deterministic plans prior to applying convergence:

```bash
make setup-hub-plan
make setup-spoke-plan
```

3. Apply Hub and Spoke convergence (with the generated plan hash or `aitown provision`, passing `--gitops-repo <private-gitops-repo-url>` when using a private Spoke GitOps overlay):

```bash
make provision
```

Before the Hub converges, set `AITOWN_IMAGE_PREFIX` and the four `AITOWN_*_DIGEST` values in the Hub `.env` (digests come from the `hub-images.yml` run summary) and run `make hub-images-verify AITOWN_REPOSITORY=<owner>/<repo>`; the Hub never builds its own images (see [Hub Stack](../hub-stack.md#hub-image-supply-chain-build-in-ci-deploy-by-digest)).

During convergence:
- `hub/headscale/config.yaml` is rendered automatically from `config.yaml.tmpl` and `hub/.env` (bind Headscale to `HUB_PUBLIC_IP` so Caddy owns `HUB_TAILNET_IP:443` without port `:443` collision), and Hermes starts via `aitown-hermes-entrypoint` to apply managed Factory profiles + plugins.
- Both hosts enforce dual-stack fail-closed `nftables` (`drop` default policy; Hub exposes bootstrap `22/tcp`, `443/tcp`, `3478/udp`; Spoke keeps zero HTTP/HTTPS public ports in default `tunnel` mode, exposing only bootstrap `22/tcp`).
- Hub starts Docker Engine with `runsc` (gVisor) configured for up to 3 concurrent agent sandboxes, `sandbox-broker` + `sandbox-egress-proxy` without exposing `docker.sock` to Hermes, Headscale coordination, Caddy internal Tailnet TLS, Komodo Core/Periphery (v2, with `komodo-mongo`), `credential-gateway` + `hermes-egress-proxy` (Hermes holds placeholders and has no direct route out, ADR-0010), and Hermes + the absorbed `factory/` engine using offline Holographic SQLite memory.
- Spoke brings up single-node K3s + checksum-verified Argo CD (`insecure` backend behind Envoy TLS), namespace Pod Security Admission (`restricted` for `ci`, `renovate`, `products`; `baseline` for `argocd`, `forge`, `monitoring`), default-deny NetworkPolicies, and Argo CD App-of-Apps syncing Forgejo, Woodpecker CI (GitSecOps rootless Buildah + `gitleaks`/`trivy`), Envoy Gateway, `cloudflared`, cert-manager, VictoriaMetrics, and Grafana.

## 5. Secrets Streaming (Workstation-Only SOPS)

Decrypt SOPS/age secrets locally on the workstation and stream them over SSH into the target hosts without persisting unencrypted secrets on disk in Git (including `spoke-cloudflared` when publishing `app-<name>.<domain>` over Cloudflare Tunnel):

```bash
make secrets-apply
```

## 6. Post-Bootstrap Tailnet-Only SSH Lockdown & Verification

Once both nodes report active `100.x` Tailnet IPv4 addresses, switch `hub.host` / `spoke.host` in `config.yaml` to `hub.internal.<domain>` / `spoke.internal.<domain>`, pin Tailnet SSH host keys, and lock down public port `22/tcp`:

```bash
./bin/aitown security lockdown-ssh --target all --dry-run
make lockdown-ssh
make smoke
./bin/aitown doctor
./bin/aitown status
```

To inspect private dashboards (`9119`, `9120`, `8080`, `3000`, `8000`, `3001`) without opening public firewall ports, use Tailnet DNS or SSH tunnels via `aitown tunnel`.

Optionally pair the Hermes Mobile iOS/Android companion app (`hermes-mobile-app-connector` on `architect-lead`) directly against the Tailscale-bound dashboard URL `https://hermes.internal.<domain>`.

Before trusting a new Hub or Spoke revision (and nightly in CI), prove the sandbox and CI paths end to end on a workstation or runner that is **not** the production Hub. These run the real broker, egress proxy and gVisor (Hub) and a throwaway kind cluster (Spoke), not fakes:

```bash
make e2e-hub     # needs Docker with the gVisor `runsc` runtime registered; exits 3 otherwise
make e2e-spoke   # needs docker, kind and kubectl
```

`make e2e-hub` uses its own `aitown-e2e` containers, network and volumes and never touches a running `aitown-hub` stack or the Docker daemon configuration. See `CONTRIBUTING.md` ("End-to-end tests") and `.github/workflows/e2e.yml`.

## 7. Optional Post-Bootstrap Cloudflare Hardening & Public Ingress

These Cloudflare steps can safely be deferred until the first public product is ready to publish; the entire Hub/Spoke control plane operates privately over the Headscale Tailnet in the meantime:

1. **DNSSEC & Edge Hardening:** Enable DNSSEC in Cloudflare (`DS` record at registrar), Browser Integrity Check, WAF/Rate Limiting rules, and optional Cloudflare Access for staging apps.
2. **Cloudflare Tunnel (`cloudflared`):** Create the tunnel in Zero Trust pointing 1st-level `app-<name>.<domain>` hostnames (covered by Cloudflare Free Universal SSL) to Envoy `public-gateway`, encrypt the tunnel token in the `spoke-cloudflared` SOPS profile, stream it via `aitown secrets apply --target spoke`, and list each exposed label in `public_app_subdomains` (`terraform.tfvars`).

## Verify a Release

Every release asset is covered by `SHA256SUMS.txt`, which is signed (keyless cosign, GitHub OIDC) and attested (SLSA build provenance and SBOM). Replace `<owner>/<repo>` with the repository that published the release and `<tag>` with the release tag.

```bash
# 1. Download the binary you need plus the checksums, signature bundle and SBOM
gh release download <tag> -R <owner>/<repo> -p 'aitown-linux-amd64' -p 'SHA256SUMS.txt' \
  -p 'SHA256SUMS.txt.sigstore.json' -p 'sbom.cdx.json' -p 'sbom.cdx.json.sigstore.json'

# 2. Verify the checksum manifest signature (identity = the release workflow at that tag)
cosign verify-blob SHA256SUMS.txt --bundle SHA256SUMS.txt.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity "https://github.com/<owner>/<repo>/.github/workflows/release.yml@refs/tags/<tag>"

# 3. Verify the binary against the signed manifest
sha256sum --ignore-missing -c SHA256SUMS.txt

# 4. Verify SLSA build provenance (and the SBOM attestation) from the GitHub attestation store
gh attestation verify aitown-linux-amd64 -R <owner>/<repo> \
  --signer-workflow <owner>/<repo>/.github/workflows/release.yml
gh attestation verify aitown-linux-amd64 -R <owner>/<repo> \
  --signer-workflow <owner>/<repo>/.github/workflows/release.yml \
  --predicate-type https://cyclonedx.org/bom
```

The same applies to `sandbox-broker-linux-*` and `sandbox-egress-proxy-linux-*`. Hub container images are verified with `make hub-images-verify` (see [Hub Stack](../hub-stack.md#hub-image-supply-chain-build-in-ci-deploy-by-digest)).

## Related Documentation

- [Quickstart](../quickstart.md)
- [DNS and TLS Runbook](dns-and-tls.md)
- [Secrets Runbook](secrets.md)
- [Recovery Runbook](recovery.md)
