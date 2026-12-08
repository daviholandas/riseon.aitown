---
name: aitown-bootstrap
description: Bootstrap dual-VPS Hub and Spoke infrastructure safely from workstation.
---

# AI Town Bootstrap

1. Initialize local configuration (`aitown init`) and run `aitown preflight --json`.
2. Provision infrastructure in `terraform/` and point Cloudflare DNS records (`proxied = false`) at Hub and Spoke IPs.
3. Verify SSH host key fingerprints out-of-band with `aitown host-key trust --host <dns> --fingerprint SHA256:...`.
4. Bootstrap non-root operator access on both VPS nodes (`aitown host init --target hub|spoke`).
5. Converge Hub (`aitown setup --role hub --dry-run --json` -> `--approve-plan <hash>`) before Spoke (`--role spoke`).
6. Stream encrypted SOPS+age secrets (`aitown secrets apply --target all`). Never upload age private keys or root SSH keys.
7. Run `aitown security audit --json` and `aitown smoke --json` as the release acceptance gate.
