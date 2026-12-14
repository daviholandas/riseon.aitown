[English](quickstart.md) | [Português](../pt-BR/quickstart.md)

# Quickstart for two existing VPS instances

Start on the workstation with a clean, reviewed Git checkout. The workstation controls SSH, DNS and SOPS. Each VPS runs Ansible locally under CLI supervision. Guided setup leaves VPS creation, replacement and deletion disabled.

## Prepare the workstation

- Use two clean Ubuntu 26.04 LTS servers. Allocate 2 vCPU, 8 GB RAM and 100 GB disk to the Hub and 4 vCPU, 16 GB RAM and 200 GB disk to the Spoke.
- Install Git, mise, OpenSSH, Tailscale and Docker with Compose. Use an initial SSH login with root or passwordless sudo and have access to both provider consoles.
- Prepare an accessible private GitOps repository with the rendered overlay and read-only HTTPS access for Argo CD.
- Install the workstation's public key (`~/.ssh/aitown_ed25519.pub`) for the initial account on both servers before host init or the first deployment. SSH runs in `BatchMode` and never asks for a password.
- In the provider firewall, allow only `22/tcp` on the Spoke until lockdown and never expose `443/tcp` publicly there. The Hub also needs `443/tcp` and `3478/udp`. See [the bootstrap runbook](runbooks/bootstrap.md#prepare-access-and-the-provider-firewall).

```bash
mise install
make cli-build
./bin/aitown security audit --static --json
./bin/aitown release next --json
./bin/aitown configure
```

Any AI agent or operator can run `./bin/aitown release next --json` at each step to see the exact deterministic action (`agent`, `operator_terminal`, or `human_approval`).

In the guided interface, confirm each server's role and verify its SSH fingerprint against the provider console. Keep the private age key on the workstation. For managed DNS, export `CLOUDFLARE_API_TOKEN` in the workstation shell before starting the TUI or running `configure plan`, `apply` or `resume`. For manual DNS, point the unproxied `headscale.<domain>` record at the Hub.

Publish the private GitOps overlay outside the repo (`./bin/aitown gitops publish --create-private --repo-url "$GITOPS_URL" --json`), then encrypt `hub-core` and all wave-1 profiles directly inside the guided TUI (`./bin/aitown configure` -> Hub -> **Configure Wave-1 secrets (guided wizard)**, which includes per-field instructions and native **Cloudflare R2** bucket support) or via the CLI TTY equivalent without hand-writing JSON/YAML:

```bash
./bin/aitown configure secrets init --bootstrap --gitops-repo "$GITOPS_URL"
```

Use [the bootstrap runbook](runbooks/bootstrap.md) for manual `configure secrets prepare --stdin`, image digests, credentials and recovery.

Tailnet-only is the default and needs no flag (in the TUI Wave-1 wizard, keep `Enable Cloudflare Tunnel` set to No; in the CLI, omit `--cloudflared`). With a Cloudflare Tunnel, pass `--cloudflared` to `release next`, `gitops publish` and `configure secrets init` (or choose Yes inside the TUI Wave-1 wizard). `--bootstrap` exists only on `configure secrets init` and `prepare`, not on `configure plan`, `apply` or `resume`.

**First installation without Forgejo credentials.** `--bootstrap` defers `hub-hermes-env`, `spoke-woodpecker` and `spoke-renovate`, so the first approved infrastructure run stops with `awaiting-forge-credentials`. Once Forgejo is up, open `./bin/aitown configure` -> Spoke -> **Provision Forgejo bots & Wave-2 secrets** (or run `./bin/aitown configure secrets bootstrap-forgejo` on your TTY — both create the 4 role-segregated bots and Woodpecker OAuth2 app via API and encrypt wave-2 profiles), generate a fresh plan and approve resuming. Complete verification before SSH lockdown or release.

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
./bin/aitown release drill --target all --json
./bin/aitown release check --json
```

Each node has a 120-second rollback timer while the CLI confirms fresh administrative access over the Tailnet. `release drill` triggers initial backups and verifies SQLite restore integrity in scratch storage, while the release check covers runtime and lockdown. Also require passing CI, Hub and Spoke end-to-end tests before release.
A passing `release check` also records the lockdown, so `release next` can advance.

After deployment, log in the factory's subscription providers (`openai-codex`, `claude auth login`, `google-ai-ultra`, and `nous`) and allow your Telegram account: see [Model logins and Telegram](runbooks/bootstrap.md#model-logins-and-telegram-after-deployment).
