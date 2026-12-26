[English](bootstrap.md) | [Português](../../pt-BR/runbooks/bootstrap.md)

# Bootstrap two existing VPS instances

The workstation owns the deployment plan, Terraform, SSH and SOPS. Both clean Ubuntu 26.04 LTS servers run Ansible locally over verified SSH. Allow the operator to inspect each plan before an agent runs it. Keep the initial login and out-of-band provider console available until verification succeeds.

## Prepare identities and DNS

Start from a clean checkout of the reviewed commit with Git, mise, OpenSSH, Docker Compose and a working Tailscale client on the workstation.

```bash
mise install
make cli-build broker-build egress-proxy-build credential-gateway-build
make validate
./bin/aitown configure
```

Use the TUI to create or reuse SSH and age keys, enter the domain, select Hub and Spoke, and review the generated `.sops.yaml` and `terraform/terraform.tfvars`. Keep the private age key on the workstation. When automating, use `configure config set --derive`, `configure render` and then `configure render --write` after reviewing the files.

For optional read-only Hostinger discovery, supply `HOSTINGER_API_TOKEN` to `configure provider vps` or `configure provider sync --dry-run` through the environment. Check both assignments before saving them. The initial account must be root or support noninteractive sudo. Verify each server's SSH fingerprint against the provider console. In a script, set the host variables to the exact configured addresses and the fingerprint variables to the corresponding `SHA256:...` values.

```bash
./bin/aitown configure host-key trust --host "$HUB_HOST" --fingerprint "$HUB_FINGERPRINT"
./bin/aitown configure host-key trust --host "$SPOKE_HOST" --fingerprint "$SPOKE_FINGERPRINT"
./bin/aitown preflight
```

- **Managed DNS.** Export `CLOUDFLARE_API_TOKEN` in the shell that runs plan, apply and resume (or before starting the TUI); it is read from the environment and never stored. `HOSTINGER_API_TOKEN` is not needed while `enable_hostinger=false`. The saved Terraform plan may only create, update or preserve the unproxied Headscale A record pointing to the Hub. Hostinger provisioning stays off. Treat the local plan and state as sensitive.
- **Manual DNS.** Set `dns.provider=manual` and verify that `headscale.<domain>` resolves to the Hub's public IPv4 with proxying disabled.

## Prepare access and the provider firewall

Do this before host init or the first `configure apply`.

- **SSH public key.** Install `~/.ssh/aitown_ed25519.pub` (or the public half of your configured `ssh.key_path`) for the initial account (`hub.ssh_user` / `spoke.ssh_user`, `root` by default) on **both** servers, through the provider panel or console, or with `ssh-copy-id`. Every command connects with `BatchMode=yes` and only that key, so SSH never asks for a password. If the key has a passphrase, load it into `ssh-agent` first. Host init then installs the same key for `ops`.
- **Spoke provider firewall.** Allow only `22/tcp` inbound until SSH lockdown, then close it too. **Never expose `443/tcp` publicly on the Spoke.** K3s ServiceLB publishes the private `internal-gateway` on node port 443 by DNAT. That traffic crosses the nftables `forward` chain, which accepts traffic to the cluster network, so the host `input` rules do not block it. This follows from the shipped firewall template and manifests; it was not reproduced on a live node.
- **Hub provider firewall.** Allow `22/tcp` until lockdown, plus `443/tcp` and `3478/udp`.

## Prepare GitOps and encrypted profiles

The private GitOps repository must be reachable before the Spoke can reconcile. To render and push the private overlay without touching this source tree, run `./bin/aitown gitops publish --create-private --repo-url "$GITOPS_URL" --json` (or render manually with `gitops render --out "$OVERLAY_DIR"`). It renders `spoke/policies`, `spoke/admission` and `spoke/clusters/main` with real domains, verifies no `example.com`/secret leaks, pushes to `main` and stores the credential-free URL in `setup-state.yaml`. Use HTTPS on port 443 with a read-only credential in `spoke-argocd-repo`. Never embed a token in the URL.

**Tailnet-only or Cloudflare Tunnel.** Tailnet-only deployments pass no extra flag: `cloudflared` stays at zero replicas. For a tunnel, publish with `gitops publish --cloudflared` and pass `--cloudflared` to `release next` and `configure secrets init` (profile `spoke-cloudflared`). A later publish without the flag keeps the published choice; `--cloudflared=false` turns the tunnel off. `gitops render` has no such flag and always renders zero replicas.

In the TUI (`./bin/aitown configure` -> Hub -> **Configure Wave-1 secrets (guided wizard)**), or on a local interactive terminal (TTY) with `./bin/aitown configure secrets init --bootstrap --gitops-repo "$GITOPS_URL"`, AI Town fetches the five signed `Hub Images` digests automatically, generates `hub-core` in memory, explains where to obtain each credential, lets you pick **Cloudflare R2** (deriving the `https://<account-id>.r2.cloudflarestorage.com/<bucket>/{hub,spoke-forgejo,spoke-k3s,spoke-woodpecker}` Restic paths and `AWS_DEFAULT_REGION=auto`) or generic S3, and encrypts wave-1 profiles in SOPS+age. Any agent or script can run `./bin/aitown release next --json` at each step to obtain the next required action (`agent`, `operator_terminal`, or `human_approval`).

For manual/batch use, follow the [secrets runbook](secrets.md) and the templates under `secrets/examples/` (`secrets list`, `import-file`, `prepare --stdin [--bootstrap]`), always verifying afterwards with dry-run:

```bash
./bin/aitown configure secrets list
./bin/aitown configure secrets init --bootstrap --gitops-repo "$GITOPS_URL"
./bin/aitown configure secrets apply --target all --dry-run --json
```

- Put `AITOWN_IMAGE_PREFIX`, `AITOWN_REPOSITORY` and the five signed image digests from the reviewed Hub Images workflow in `hub-core`. The Hub verifies image signatures and provenance before pulling.
- Keep role-specific forge tokens and the dashboard password in `hub-hermes-env`. Put LLM API keys, Telegram, Woodpecker and Firecrawl credentials only in `hub-credential-gateway`. See [ADR-0010](../adr/ADR-0010-credential-gateway-hermes-egress.md).
- Use separate backup credentials and confirm that the backup destinations are accessible. Never send decrypted files to agents.

**First installation without Forgejo credentials.** `--bootstrap` defers `hub-hermes-env`, `spoke-woodpecker` and `spoke-renovate`, so the first approved infrastructure run stops at `awaiting-forge-credentials`. After Forgejo is reachable, run `./bin/aitown configure` -> Spoke -> **Provision Forgejo bots & Wave-2 secrets** (or `./bin/aitown configure secrets bootstrap-forgejo` on your TTY, with `--via-ssh-port-forward` if needed — it creates the 4 role-segregated bots and Woodpecker OAuth2 app via API and encrypts wave-2 profiles), generate a fresh plan and obtain approval before resuming. Complete verification before SSH lockdown or release.

`--bootstrap` belongs only to `configure secrets init` and `configure secrets prepare`. `configure plan`, `apply` and `resume` have no such flag: they detect the deferred profiles themselves.

## What the deployment approval covers

1. Check both hosts and apply the approved DNS plan when managed. Establish the administrative login and sync the approved commit to `/opt/aitown`.
2. Install tools, baseline hardening, nftables and Tailscale on **both** nodes before enrollment.
3. Stream the Hub profiles and start Headscale. An initial `awaiting-tailnet` result is expected. Join Hub, Spoke and workstation, pin each private SSH identity and update the encrypted Hub addresses.
4. Finish the Hub and prepare sandbox tools. A Hub still waiting for Tailnet blocks the Spoke stack.
5. Install K3s, namespaces and Argo CD, stream the Spoke profiles and wait for GitOps and services to become healthy. Keep public SSH available until the second approval.

## Approve the deployment

Run these commands from the workstation at the repository root. In the TUI, choose **Deploy both existing servers** to review the same plan. For automation, set `GITOPS_URL` to the private HTTPS URL without credentials. Have the operator review the commit, nodes, fingerprints, DNS change, private repository and actions. Supply the complete 64-character SHA-256 from `Approval.Hash` as `DEPLOY_HASH` only after approval.

```bash
./bin/aitown configure plan --gitops-repo "$GITOPS_URL" --json
```

```bash
./bin/aitown configure apply --gitops-repo "$GITOPS_URL" --approve-plan "$DEPLOY_HASH" --json
./bin/aitown configure verify --json
./bin/aitown security audit --full --json
```

If interrupted, inspect `./bin/aitown configure status --json`, correct the cause and run `configure plan` again. Review the new plan before using its full hash. Keep the same private repository URL.

```bash
./bin/aitown configure resume --gitops-repo "$GITOPS_URL" --approve-plan "$DEPLOY_HASH" --json
```

## Approve SSH lockdown separately

Keep the provider console available. The preview connects over the Tailnet to inspect both staged policies. Review the administrative users, pinned fingerprints, Tailnet IPs and policy hashes before authorizing the second operation.

```bash
./bin/aitown security lockdown-ssh --target all --dry-run --json
```

Set `SSH_HASH` to the preview's full top-level `hash`. Use this separate approval only after both nodes pass the checks.

```bash
./bin/aitown security lockdown-ssh --target all --approve-plan "$SSH_HASH" --json
./bin/aitown release check --json
```

The preview reads `/etc/aitown-nftables-tailnet.conf` over Tailnet SSH and checks passwordless sudo. The executor stages the firewall on one host at a time, arms a **120-second rollback** and requires a fresh private administrative session before committing. The CLI records the Tailnet route for each locked node.

Run `release check` after locking both nodes. When it passes, it records the lockdown in `setup-state.yaml`, so `release next` moves on to the backup drills. The lockdown command alone does not record it. The check needs a gVisor worker proof less than 24 hours old; if it is older, `release next` asks for a `configure resume` first.

If a connection fails, stop and verify each node independently. Allow 120 seconds for recovery on the affected host if automatic recovery could not be confirmed. Check the provider console before retrying. A previously confirmed node can remain locked. Recreate the preview and obtain a fresh approval after resolving the cause.

## Model logins and Telegram after deployment

The factory's active Hub setup uses 4 providers: `openai-codex` (ChatGPT OAuth) plus `MINIMAX_API_KEY`, `ZAI_API_KEY` (Z.AI Coding Plan `/api/coding/paas/v4`), and `KILOCODE_API_KEY` injected by `hub-credential-gateway`. `architect-lead` uses `openai-codex` → `minimax` → `zai` → `kilocode`; `engineer` uses `openai-codex` → `minimax`; and `reviewer` uses `zai` → `kilocode` (`xiaomi/mimo-v2.6-pro` / `qwen/qwen3.8-flash`), keeping model families strictly disjoint. The `google` and `claude-subscription-directsdk-experimental` connectors stay installed for optional use later. Open a shell on the Hub with `./bin/aitown ssh --target hub` and sign in to `openai-codex` (and optionally Claude/Google/Nous if re-enabling them later), then re-run the factory installer so the role profiles receive the sessions:

```bash
sudo docker exec -it aitown-hermes hermes auth add openai-codex
# Optional connectors (kept installed, not in active fallback chains):
# sudo docker exec -it aitown-hermes claude auth login
# sudo docker exec -it aitown-hermes hermes auth add google-ai-ultra
# sudo docker exec -it aitown-hermes hermes auth add nous
cd /opt/aitown && sudo docker compose -f hub/compose.yaml run --rm hermes-bootstrap
sudo docker restart aitown-hermes
```

Configure `MINIMAX_API_KEY`, `ZAI_API_KEY`, and `KILOCODE_API_KEY` in `hub-credential-gateway` (`./bin/aitown configure secrets apply --target hub`); leave `ANTHROPIC_API_KEY` and `GOOGLE_API_KEY` unset if using direct Claude Pro/Max or Google AI Ultra subscriptions later. Note that if `secrets/hub-core.sops.yaml` was generated before `aitown-hermes` included `/usr/local/bin/claude`, commit and push so `Hub Images` builds and signs the updated image, then refresh `AITOWN_HERMES_DIGEST` in `hub-core` before deploying. These interactive OAuth steps were not exercised against a live Hub: confirm that each role answers a task.

**Telegram.** Allow your account before expecting replies. Add `TELEGRAM_ALLOWED_USERS` (comma-separated numeric user ids) under `stringData` with `sops secrets/hub-hermes.sops.yaml` (created by `bootstrap-forgejo`) and run `./bin/aitown configure secrets apply --target hub`. Then, on the Hub, restore the generated variables and recreate Hermes:

```bash
cd /opt/aitown && sudo make hub-env-sync && sudo docker compose -f hub/compose.yaml up -d --no-build --pull never hermes
```

The alternative is pairing: message the bot and approve the code with `sudo docker exec -it aitown-hermes hermes pairing approve telegram <code>`. Both behaviours belong to upstream Hermes Agent and were not verified here. Kanban notifications from the factory plugin read `TELEGRAM_ALLOWED_USERS` and `TELEGRAM_HOME_CHANNEL` from the `.env` files inside `hermes-home`, so they may need the values there too.

## Collect release evidence

Require `verified: true` from `release check`. It covers static audit, runtime verification, smoke checks and active and persisted SSH lockdown. Keep CI results and run the following on isolated runners with the requisite tools. The Hub test needs Docker with gVisor registered. The Spoke test needs Docker, kind and kubectl.

```bash
make security-scan
make factory-test factory-eval
make e2e-hub
make e2e-spoke
```

Complete the [backup restore drills](recovery.md) for both roles in scratch locations via `./bin/aitown release drill --target all --json` (which records verified timestamps in `setup-state.yaml`). Check private SSH and firewall persistence after a controlled reboot and reconvergence. Use `./bin/aitown tunnel` for private dashboards. Public product ingress is a separate change covered in [Exposing Products](../exposing-products.md).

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
