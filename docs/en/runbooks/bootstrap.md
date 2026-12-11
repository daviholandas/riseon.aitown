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

Write your local operator configuration (`~/.config/aitown/config.yaml`) from flags. Name the domain once: the internal domain, the Headscale and Forgejo URLs and the node names follow from it. `--hub-host` and `--spoke-host` are the addresses for the first SSH connection (the public IPs of the 2 vCPU / 8 GB Hub and the 4 vCPU / 16 GB Spoke; section 6 moves them to the tailnet names), and `--ssh-user` is the user the provider created on the fresh VPS (usually `root`; `host init` creates `ops` and switches the config to it). On a terminal, `aitown init` without flags asks for these values.

With a Hostinger account you do not have to type the addresses or the VPS ids. Register the API token once, in your own terminal, and let `init` read the two VPS from the account:

```bash
./bin/aitown provider login hostinger          # hidden prompt; verified against the API, then stored 0600 in credentials.env
./bin/aitown init --domain <domain> --discover --ssh-user root
./bin/aitown config set dns.zone_id=<zone> forge.org=<org>   # the ones you use
./bin/aitown preflight
```

Without a Hostinger token (or another VPS provider), give the addresses yourself:

```bash
./bin/aitown init --domain <domain> --hub-host <hub-ip> --spoke-host <spoke-ip> --ssh-user root
./bin/aitown config set provider.hub_vps_id=<id> provider.spoke_vps_id=<id> dns.zone_id=<zone> forge.org=<org>   # the ones you use
```

How discovery decides which VPS is the Hub and which is the Spoke: ids already given (`--hub-vps-id`, `--spoke-vps-id` or the config) win; otherwise a host name containing `hub` or `spoke`; otherwise the single VPS left once one role is known. When it still cannot tell (two look-alike VPS), it asks on a terminal and fails without one: it never guesses, because a swapped Hub and Spoke is expensive to undo. Destroyed VPS are ignored and a VPS without an IPv4 is refused. `aitown provider vps` shows what the account has, and `aitown provider sync [--dry-run]` refreshes the ids and public IPs later; a node that already has a recorded tailnet IP keeps its host, because `tailnet switch` moved it on.

The token is never a command-line argument, is never printed and never goes into `config.yaml`. It is stored in `credentials.env` next to the config (mode `0600`, plain text at rest: protect the workstation account and disk encryption accordingly, and revoke the token in the Hostinger panel if the workstation is lost). A `HOSTINGER_API_TOKEN` already in the environment wins over the file. `aitown preflight` reports where the token was found (never its value). Run `provider login` yourself rather than through an assistant: an AI agent can then call `aitown init --discover` or `aitown provider sync` and use the stored token without ever seeing it. Terraform reads `HOSTINGER_API_TOKEN` from its own environment; export it yourself for that step (`credentials.env` is not meant to be `source`d).

`aitown init` never overwrites an existing file unless you pass `--force`. `aitown config show` prints the file and `aitown config set key=value ...` changes single values by dotted key (`hub.host`, `ssh.key_path`, ...), writing only when the result validates. No step of this runbook needs a text editor on `config.yaml`.

Ensure `headscale.<domain>` (`A`/`AAAA`, `proxied=false`) is active in Cloudflare DNS (node records `hub.*` and `spoke.*` stay private in Headscale Split-DNS unless `expose_node_dns_records = true` is explicitly set for bootstrap).

## 3. Host Identity Pinning & Initial Host Hardening

Never rely on Trust On First Use (TOFU). Obtain each server's SSH host key fingerprint out-of-band from your VPS provider console, then pin it into local `known_hosts`:

```bash
./bin/aitown host-key trust --host <hub-host> --fingerprint SHA256:<hub-fp>
./bin/aitown host-key trust --host <spoke-host> --fingerprint SHA256:<spoke-fp>
```

Provision baseline infrastructure (Terraform backendless state as appropriate), run host initialization (`aitown host init`, creating the unified `ops` sudo user and then setting `hub.ssh_user` / `spoke.ssh_user` to it in `config.yaml`), and validate the SSH boundary before running Ansible convergence. For public-repository deployments, render a private GitOps overlay keeping your live domain out of Git:

```bash
./bin/aitown gitops render --domain <your-domain> --repo-url <private-gitops-repo-url> --out <overlay-dir>
```

## 4. Hub & Spoke Provisioning

1. Ship the committed tree to `/opt/aitown` on both nodes and bootstrap the pinned host tools there as `root` (`mise`, Go, `ansible-core`, and the `aitown` CLI in `/usr/local/bin`). `host sync` streams `git archive` over SSH, so untracked and gitignored files (`hub/.env`, `terraform.tfvars`) never leave the workstation; a fresh VPS has no `make` yet, so call the script directly:

```bash
./bin/aitown host sync --target all
./bin/aitown ssh --target hub 'sudo bash /opt/aitown/bootstrap/install-vps-tools.sh'
./bin/aitown ssh --target spoke 'sudo bash /opt/aitown/bootstrap/install-vps-tools.sh'
```

   `/opt/aitown` is the default `--remote-repo` of `provision` and `security lockdown-ssh`: its `hub/` is `/opt/aitown/hub`, where `aitown secrets apply` writes the Hub `.env` files. Re-run `host sync` after every merge you deploy; files deleted upstream are not removed on the VPS.

2. Put the Hub image pins in the `hub-core` profile (`secrets/examples/hub-core.example.yaml`): `AITOWN_IMAGE_PREFIX`, `AITOWN_REPOSITORY` and the five `AITOWN_*_DIGEST` values from the summary of a `hub-images.yml` run on `main` or a `v*` tag. `secrets apply` replaces the whole Hub `.env`, so variables kept elsewhere are lost. Then stream the Hub secrets:

```bash
./bin/aitown secrets apply --target hub
```

   The Hub never builds its own images (see [Hub Stack](../hub-stack.md#hub-image-supply-chain-build-in-ci-deploy-by-digest)): `aitown setup --role hub` runs `make hub-images-pull`, which verifies every digest's cosign signature and SLSA provenance with `cosign` (installed on the Hub by the `hub_ops` role) before pulling.

3. Provision the Hub from the plan you inspected:

```bash
./bin/aitown provision --target hub --dry-run
./bin/aitown provision --target hub --approve-plan <hash>
```

   The first run ends with status `awaiting-tailnet`: Caddy binds `HUB_TAILNET_IP:443`, and that address only exists after the nodes join the tailnet that Headscale serves, so setup starts Headscale alone.

4. Enroll the nodes. Each join creates a single-use pre-auth key tagged `tag:hub`, `tag:spoke` or `tag:workstation` (the tags `hub/headscale/acl.hujson` allows; an untagged node gets no traffic) and hands it to `tailscale up` on stdin:

```bash
./bin/aitown tailnet join --target hub
./bin/aitown tailnet join --target spoke
./bin/aitown tailnet join --target workstation
```

   Put the reported addresses in `HUB_TAILNET_IP` and `SPOKE_TAILNET_IP` of `hub-core`, re-import it, run `./bin/aitown secrets apply --target hub` and re-run the same `provision --target hub --approve-plan <hash>`: the stack now comes up whole.

5. Provision the Spoke. With a private GitOps overlay (section 3), pass its URL and give Argo CD a read-only HTTPS credential for it in the `spoke-argocd-repo` profile (`secrets/examples/spoke-argocd-repo.example.yaml`; the `argocd` NetworkPolicy allows Git over 443 only, so SSH deploy keys do not work). Spoke profiles are applied after provisioning, once their namespaces exist:

```bash
./bin/aitown provision --target spoke --dry-run
./bin/aitown provision --target spoke --approve-plan <hash> --gitops-repo <private-gitops-repo-url> --gitops-branch main
./bin/aitown secrets apply --target spoke
```

During convergence:
- `hub/headscale/config.yaml` is rendered automatically from `config.yaml.tmpl` and `hub/.env` (bind Headscale to `HUB_PUBLIC_IP` so Caddy owns `HUB_TAILNET_IP:443` without port `:443` collision), and Hermes starts via `aitown-hermes-entrypoint` to apply managed Factory profiles + plugins.
- Both hosts enforce dual-stack fail-closed `nftables` (`drop` default policy; Hub exposes bootstrap `22/tcp`, `443/tcp`, `3478/udp`; Spoke keeps zero HTTP/HTTPS public ports in default `tunnel` mode, exposing only bootstrap `22/tcp`).
- Hub starts Docker Engine with `runsc` (gVisor) configured for up to 3 concurrent agent sandboxes, `sandbox-broker` + `sandbox-egress-proxy` without exposing `docker.sock` to Hermes, Headscale coordination, Caddy internal Tailnet TLS, Komodo Core/Periphery (v2, with `komodo-mongo`), `credential-gateway` + `hermes-egress-proxy` (Hermes holds placeholders and has no direct route out, ADR-0010), and Hermes + the absorbed `factory/` engine using offline Holographic SQLite memory.
- Spoke brings up single-node K3s + checksum-verified Argo CD (`insecure` backend behind Envoy TLS), namespace Pod Security Admission (`restricted` for `ci`, `renovate`, `products`; `baseline` for `argocd`, `forge`, `monitoring`), default-deny NetworkPolicies, and Argo CD App-of-Apps syncing Forgejo, Woodpecker CI (GitSecOps rootless Buildah + `gitleaks`/`trivy`), Envoy Gateway, `cloudflared`, cert-manager, VictoriaMetrics, and Grafana.

## 5. Secrets Streaming (Workstation-Only SOPS)

Decrypt SOPS/age secrets locally on the workstation and stream them over SSH into the target hosts without persisting unencrypted secrets on disk in Git (including `spoke-cloudflared` when publishing `app-<name>.<domain>` over Cloudflare Tunnel). Section 4 already applied the Hub profiles before the Hub provision and the Spoke profiles after the Spoke provision; once both nodes are up, re-stream every profile after any change:

```bash
make secrets-apply
```

## 6. Post-Bootstrap Tailnet-Only SSH Lockdown & Verification

Once both nodes report active `100.x` Tailnet IPv4 addresses (`aitown tailnet join` records each as `hub.tailscale_ip` / `spoke.tailscale_ip`), run `aitown tailnet switch`. It moves `hub.host` / `spoke.host` to `hub.internal.<domain>` / `spoke.internal.<domain>` only when both nodes have a recorded address and each name resolves from the workstation to exactly that address (`--skip-dns-check` waives the lookup). It trusts no key: pin the Tailnet SSH host keys yourself first (the nodes keep the host keys you already verified, so the fingerprints are the ones from the provider console), then switch and lock down public port `22/tcp`:

```bash
./bin/aitown host-key trust --host hub.internal.<domain> --fingerprint SHA256:<hub-fp>
./bin/aitown host-key trust --host spoke.internal.<domain> --fingerprint SHA256:<spoke-fp>
./bin/aitown tailnet switch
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
