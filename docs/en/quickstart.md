# Quickstart Guide (`docs/en/quickstart.md`)

> **[English](quickstart.md) | [Português (BR)](../pt-BR/quickstart.md)**

## Prerequisites (Workstation)

- **Go 1.27+**, **Terraform 1.16+**, **Ansible Core 2.21+**, **SOPS**, **age**, **OpenSSH (`ssh`, `ssh-keyscan`)** (managed via `.mise.toml`).
- **Docker** (for local Compose checks) and **`uv`** / Python 3.14 (for absorbed Software Factory tests).
- Two Ubuntu 24.04 LTS VPS instances:
  - **Hub:** `2 vCPU / 8 GB RAM / 100 GB disk`
  - **Spoke:** `4 vCPU / 16 GB RAM / 200 GB disk`
- A Cloudflare DNS zone (`proxied = false` / DNS-only) and an `age` keypair generated strictly on your workstation:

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
   # Edit domain, hub.host, spoke.host, and ssh.key_path
   ./bin/aitown preflight
   ```
3. **Provision DNS & Infrastructure (`terraform/`):**
   ```bash
   cd terraform
   cp terraform.tfvars.example terraform.tfvars
   terraform init -backend=false
   terraform plan -out=tfplan
   terraform apply tfplan
   ```
4. **Verify SSH host keys out-of-band & bootstrap non-root `ops` user:**
   ```bash
   ./bin/aitown host-key trust --host hub.example.com --fingerprint SHA256:...
   ./bin/aitown host-key trust --host spoke.example.com --fingerprint SHA256:...
   ./bin/aitown host init --target hub
   ./bin/aitown host init --target spoke
   ```
5. **Provision Hub first, then Spoke (SHA-256 plan-gated):**
   ```bash
   ./bin/aitown provision --dry-run
   ./bin/aitown provision --target all --approve-plan <16-char-sha256-hash>
   ```
6. **Stream encrypted secrets without putting `age` keys on the servers:**
   ```bash
   cp .sops.yaml.example .sops.yaml   # add your age public key
   ./bin/aitown secrets apply --target all
   ```
7. **Verify runtime health & open local tunnels:**
   ```bash
   ./bin/aitown security audit --json
   ./bin/aitown smoke
   ./bin/aitown tunnel
   ```

See [Runbook: Bootstrap](runbooks/bootstrap.md) for detailed troubleshooting.
