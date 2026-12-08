---
name: aitown-bootstrap
description: Bootstrap dual-VPS Hub and Spoke infrastructure safely from workstation.
---

# AI Town Bootstrap

1. Initialize local configuration (`aitown init`) and run `aitown preflight --json`.
2. Provision infrastructure in `terraform/` with minimal public DNS (`headscale.<domain>` `proxied = false`; optional 1st-level `app-<name>.<domain>` Cloudflare-proxied tunnel CNAMEs for Free Universal SSL; node DNS private in Headscale Split-DNS).
3. Verify SSH host key fingerprints out-of-band with `aitown host-key trust --host <ip-or-dns> --fingerprint SHA256:...`.
4. Bootstrap non-root operator access on both VPS nodes (`aitown host init --target hub|spoke`).
5. Converge Hub (`aitown setup --role hub --dry-run --json` -> `--approve-plan <hash>`) before Spoke (`--role spoke`).
6. Stream encrypted SOPS+age secrets (`aitown secrets apply --target all`, including `spoke-cloudflared`). Never upload age private keys or root SSH keys.
7. Lock down public SSH post-bootstrap (`aitown security lockdown-ssh --target all`) after confirming `100.x` Tailscale connectivity, then run `aitown security audit --json` and `aitown smoke --json`.
