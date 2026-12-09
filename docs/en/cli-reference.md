# CLI Reference (`docs/en/cli-reference.md`)

> **[English](cli-reference.md) | [Português (BR)](../pt-BR/cli-reference.md)**

Every command accepts global flags `--config <path>`, `--repo <dir>`, and `--json` for structured machine output.

## Lifecycle & Bootstrap Commands

| Command | Description |
|---|---|
| `aitown init` | Write clean Schema v3 config at `~/.config/aitown/config.yaml` (`0600`). |
| `aitown capabilities --json` | Print JSON catalog of commands and embedded skills. |
| `aitown preflight` | Validate required tools (`ssh`, `git`, `sops`, `age`), SSH key mode `0600`, and config schema. |
| `aitown host-key trust --host <h> --fingerprint SHA256:...` | Verify remote SSH key out-of-band and append to `known_hosts` (`0600`). |
| `aitown host init --target hub\|spoke` | Bootstrap non-root `ops` sudo user and hardened SSH directory on clean Ubuntu 26.04 LTS VPS. |
| `aitown setup --role hub\|spoke [--admin-user <user>] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Converge local VPS node cleanly via SHA-256 plan verification (renders Headscale config on Hub; applies Spoke policies + root Argo CD app). |
| `aitown provision --target hub\|spoke\|all [--remote-repo <path>] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Orchestrate Hub and Spoke convergence from workstation over SSH. |
| `aitown gitops render --domain <d> --out <dir> [--internal-domain <id>] [--repo-url <url>] [--branch main]` | Render `spoke/policies` and `spoke/clusters/main` with real domains/URLs into an isolated directory outside this repo. |
| `aitown gitops render-headscale [--repo <dir>]` | Materialize `hub/headscale/config.yaml` from `config.yaml.tmpl` and `hub/.env`. |

## Secrets, Security & Verification

| Command | Description |
|---|---|
| `aitown secrets list` | List SOPS+age Hub & Spoke secret profiles. |
| `aitown secrets import-file <profile> --source <file> [--age <recipient>]` | Encrypt a local secret into `secrets/<profile>.sops.yaml`. |
| `aitown secrets apply --target hub\|spoke\|all [--dry-run]` | Decrypt locally with workstation `age` key and stream over SSH. |
| `aitown security audit [--static]` | Run 26 GitSecOps repository static checks (`--static`) or add live Hub & Spoke SSH runtime probes. |
| `aitown security lockdown-ssh [--target hub\|spoke\|all] [--dry-run]` | Verify active `tailscale0` `100.x` IPv4 and disable public port `22/tcp` via `nftables`. |
| `aitown doctor [--target hub\|spoke\|all]` | Check Hub Docker/gVisor/Compose and Spoke K3s/Argo CD readiness. |
| `aitown smoke [--target hub\|spoke\|all]` | End-to-end runtime verification gate (nonzero exit on critical failures). |
| `aitown status [--watch] [--interval 5s]` | Render clean stdlib tabular health status across Hub and Spoke. |

## Access, Governance & Factory

| Command | Description |
|---|---|
| `aitown ssh --target hub\|spoke [cmd...]` | Open interactive shell or run a command using `StrictHostKeyChecking=yes`. |
| `aitown kctl [args...]` | Execute `kubectl` against Spoke K3s over hardened SSH. |
| `aitown kubeconfig` | Fetch Spoke kubeconfig rewritten to its Tailnet IP (`0600`). |
| `aitown tunnel [--target hub\|spoke\|all]` | Open authenticated SSH forwards (`127.0.0.1` ports `9119`, `9120`, `8080`, `3000`, `8000`, `3001`). |
| `aitown repo harden <owner/repo> --provider forgejo\|github` | Enforce branch protection, approvals, and required status checks. |
| `aitown factory status\|mode\|sync\|verify` | Inspect Factory state, enforce `docker-gvisor` sandbox mode, sync or verify profiles. |
| `aitown credentials` | Display non-reversible SHA-256 fingerprints of stored local credentials. |
| `aitown skills install [dest]` | Export embedded operational agent skills (`skills/aitown-*`). |
