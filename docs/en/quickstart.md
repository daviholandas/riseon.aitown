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

## Step-by-Step Bring-Up

1. **Build the CLI and run offline checks:**
   ```bash
   make cli-build broker-build
   make validate
   ```
2. **Initialize CLI config (`~/.config/aitown/config.yaml`):**
   ```bash
   ./bin/aitown init
   # Set hub.host/spoke.host to initial bootstrap IPs/hostnames (later switch to hub.internal.* / spoke.internal.*)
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
   ./bin/aitown host-key trust --host <hub-ip-or-host> --fingerprint SHA256:...
   ./bin/aitown host-key trust --host <spoke-ip-or-host> --fingerprint SHA256:...
   ./bin/aitown host init --target hub
   ./bin/aitown host init --target spoke
   ```
5. **Provision Hub first, then Spoke (SHA-256 plan-gated):**
   ```bash
   ./bin/aitown provision --dry-run
   ./bin/aitown provision --target all --approve-plan <16-char-sha256-hash>
   ```
6. **Populate Hub toolchains & stream encrypted secrets (without putting `age` keys on the servers):**
   ```bash
   # On Hub (or via SSH): populate /toolchains volume from hub/sandbox/mise.toml
   make hub-toolchains-sync
   cp .sops.yaml.example .sops.yaml   # add your age public key
   ./bin/aitown secrets apply --target all
   ```
7. **Lock down SSH to Tailnet-only (`tailscale0`) after Headscale enrollment, then verify:**
   ```bash
   # Switch hub.host / spoke.host to hub.internal.<domain> / spoke.internal.<domain> in config.yaml and trust Tailnet host keys
   ./bin/aitown security lockdown-ssh --target all --dry-run
   ./bin/aitown security lockdown-ssh --target all
   ./bin/aitown security audit --json
   ./bin/aitown smoke
   ./bin/aitown tunnel
   ```

See [Runbook: Bootstrap](runbooks/bootstrap.md) for detailed troubleshooting.
