[English](quickstart.md) | [Português](../pt-BR/quickstart.md)

# Quickstart for two existing VPS instances

Start on the workstation with a clean, reviewed Git checkout. The workstation controls SSH, DNS and SOPS. Each VPS runs Ansible locally under CLI supervision. Guided setup leaves VPS creation, replacement and deletion disabled.

## Prepare the workstation

- Use two clean Ubuntu 26.04 LTS servers. Allocate 2 vCPU, 8 GB RAM and 100 GB disk to the Hub and 4 vCPU, 16 GB RAM and 200 GB disk to the Spoke.
- Install Git, mise, OpenSSH, Tailscale and Docker with Compose. Use an initial SSH login with root or passwordless sudo and have access to both provider consoles.
- Prepare an accessible private GitOps repository with the rendered overlay and read-only HTTPS access for Argo CD.

```bash
mise install
make cli-build
./bin/aitown security audit --static --json
./bin/aitown configure
```

In the guided interface, confirm each server's role and verify its SSH fingerprint against the provider console. Keep the private age key on the workstation. For managed DNS, supply `CLOUDFLARE_API_TOKEN` in the workstation environment before starting the TUI or running the commands below. For manual DNS, point the unproxied `headscale.<domain>` record at the Hub.

Use `./bin/aitown configure secrets list` and prepare every encrypted profile except `spoke-cloudflared`, which is needed only for a Cloudflare Tunnel. Use [the bootstrap runbook](runbooks/bootstrap.md) for image digests, credentials and recovery.

Once `hub-core` is ready, preview the remaining inputs with `./bin/aitown configure secrets prepare --json`. Pipe a private JSON object mapping profile names to their key/value pairs into `./bin/aitown configure secrets prepare --stdin --json`. Keep values out of command arguments, logs and chat.

**First installation without Forgejo credentials.** Add `--bootstrap` to the stdin command to defer `hub-hermes-env`, `spoke-woodpecker` and `spoke-renovate`. When these profiles are missing, the first approved infrastructure run stops with credentials pending. After Forgejo is available, supply the remaining values without `--bootstrap`, generate a fresh plan and obtain approval before resuming. Complete verification before SSH lockdown or release.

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

Each node has a 120-second rollback timer while the CLI confirms fresh administrative access over the Tailnet. The release check covers runtime and lockdown. Also require passing CI, Hub and Spoke end-to-end tests, and verified backup restores before release.
