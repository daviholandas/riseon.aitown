# Quickstart Guide (`docs/en/quickstart.md`)

> **[English](quickstart.md) | [Português (BR)](../pt-BR/quickstart.md)**

## Prerequisites (Workstation)

- **Go 1.27+**, **Terraform 1.16+**, **Ansible Core 2.21+**, **SOPS**, **age**, **OpenSSH (`ssh`, `ssh-keyscan`)** (managed via `.mise.toml`).
- **Docker** (for local Compose checks) and **`uv`** / Python 3.14 (for absorbed Software Factory tests).
- Two clean Ubuntu 26.04 LTS VPS instances:
  - **Hub:** `2 vCPU / 8 GB RAM / 100 GB disk`
  - **Spoke:** `4 vCPU / 16 GB RAM / 200 GB disk`
- A Cloudflare DNS zone (`headscale.<domain>` unproxied `proxied = false`; optional 1st-level `app-<name>.<domain>` proxied tunnel CNAMEs for Cloudflare Free Universal SSL) and an `age` keypair generated strictly on your workstation:

```bash
mkdir -p ~/.config/sops/age && chmod 700 ~/.config/sops/age
age-keygen -o ~/.config/sops/age/keys.txt
chmod 600 ~/.config/sops/age/keys.txt
```

## Guided Setup (recommended)

Run one command and follow the screen; it resumes where you stopped and never asks for something it can derive:

```bash
make cli-build
./bin/aitown configure
```

The assistant shows one step at a time (Workstation → Provider → DNS → Hub → Tailnet → Spoke → Security), the actions you can take in it, and why a blocked action is blocked. It creates your SSH and age keys, writes `config.yaml`, detects both VPS from the provider, generates `terraform/terraform.tfvars` and `.sops.yaml` (never edit them by hand), creates the Hub secrets with generated passwords, confirms SSH fingerprints, brings the Hub up in a single pass (tailnet hand-off included) and locks SSH down at the end.

- **Secrets stay in memory.** API tokens are typed into masked fields, handed to the one sub-command that needs them through its environment (never its arguments) and discarded. The age private key is never read.
- **You stay in control.** SSH fingerprints are confirmed by typing the value from your provider's console; provisioning and the SSH lockdown show their plan and hash and wait for your approval.
- **No terminal?** `aitown configure --non-interactive` (or `configure status --json`) prints the progress, and `configure render [--write]` previews or writes the generated files, so CI and agents are never forced through the TUI.

The step-by-step commands below are what the assistant runs for you. They are listed under `aitown configure --help` and kept for automation and recovery.

## Step-by-Step Bring-Up

1. **Build the CLI and run offline checks:**
   ```bash
   make cli-build broker-build
   make validate
   ```
2. **Initialize CLI config (`~/.config/aitown/config.yaml`):**
   ```bash
   # Optional, this shell only: a Hostinger token lets the assistant read both VPS (ids + public IPs) from the account.
   # aitown never stores it: it is kept in memory and is never an argument.
   export HOSTINGER_API_TOKEN=...
   # Guided and resumable: asks the domain once and derives the rest.
   ./bin/aitown configure
   # Without a terminal (CI): the same values, no editor needed. `config set` creates config.yaml when it is missing.
   ./bin/aitown configure config set --derive domain=<domain> hub.host=<hub-ip> spoke.host=<spoke-ip> hub.ssh_user=root spoke.ssh_user=root
   # Later: `aitown configure provider vps` lists the account, `aitown configure provider sync` refreshes ids/IPs,
   # `aitown configure config set dns.zone_id=<zone>` changes single values.
   ./bin/aitown preflight
   ```
3. **Provision DNS & Infrastructure (`terraform/`):**
   ```bash
   cd terraform
   cp terraform.tfvars.example terraform.tfvars   # public_ingress_mode = "tunnel", expose_node_dns_records = false
   terraform init -backend=false
   terraform plan -out=tfplan
   terraform apply tfplan
   ```
4. **Verify SSH host keys out-of-band & bootstrap non-root `ops` user:**
   ```bash
   ./bin/aitown configure host-key trust --host <hub-ip-or-host> --fingerprint SHA256:...
   ./bin/aitown configure host-key trust --host <spoke-ip-or-host> --fingerprint SHA256:...
   ./bin/aitown provision init --target hub
   ./bin/aitown provision init --target spoke          # also sets hub/spoke ssh_user to ops in config.yaml
   ```
5. **Ship the code, install host tools and provision the Hub (SHA-256 plan-gated):**
   ```bash
   ./bin/aitown provision sync --target all            # git archive of HEAD to /opt/aitown, nothing untracked
   ./bin/aitown ssh --target hub 'sudo bash /opt/aitown/bootstrap/install-vps-tools.sh'
   ./bin/aitown ssh --target spoke 'sudo bash /opt/aitown/bootstrap/install-vps-tools.sh'
   cp .sops.yaml.example .sops.yaml               # add your age public key
   ./bin/aitown configure secrets apply --target hub        # hub-core carries the five Hub image digests
   ./bin/aitown provision --target hub --dry-run
   ./bin/aitown provision --target hub --approve-plan <16-char-sha256-hash>   # first run: awaiting-tailnet
   ```
6. **Join the tailnet, finish the Hub, then provision the Spoke:**
   ```bash
   ./bin/aitown configure tailnet join --target hub         # then --target spoke and --target workstation; each join records the node's tailnet IP in config.yaml
   # Put the reported IPs in HUB_TAILNET_IP / SPOKE_TAILNET_IP of hub-core, re-import it, then:
   ./bin/aitown configure secrets apply --target hub
   ./bin/aitown provision --target hub --approve-plan <same-hash>
   ./bin/aitown ssh --target hub 'cd /opt/aitown && sudo make hub-toolchains-sync'
   ./bin/aitown provision --target spoke --dry-run
   ./bin/aitown provision --target spoke --approve-plan <hash> --gitops-repo <private-overlay-url>
   ./bin/aitown configure secrets apply --target spoke      # includes spoke-argocd-repo for the private overlay
   ```
7. **Lock down SSH to Tailnet-only (`tailscale0`) after Headscale enrollment, then verify:**
   ```bash
   ./bin/aitown configure host-key trust --host hub.internal.<domain> --fingerprint SHA256:...    # and the same for spoke.internal.<domain>
   ./bin/aitown configure tailnet switch                    # hub.host / spoke.host -> hub.internal.<domain> / spoke.internal.<domain> (checks both resolve to their tailnet IPs)
   ./bin/aitown security lockdown-ssh --target all --dry-run
   ./bin/aitown security lockdown-ssh --target all
   ./bin/aitown security audit --json
   ./bin/aitown smoke
   ./bin/aitown tunnel
   ```

See [Runbook: Bootstrap](runbooks/bootstrap.md) for detailed troubleshooting.
