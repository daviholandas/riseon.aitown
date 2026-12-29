---
name: aitown-bootstrap
description: Bootstrap the Bright through verified SSH and a plan-approved provision.
---

# Bright bootstrap

- Follow the [bootstrap runbook](../../docs/en/runbooks/bootstrap.md). Run `aitown provision preflight` and verify the Bright host key from its console with `aitown provision host-key trust`.
- Initialize the operator account with `aitown provision init --target bright`. Prepare the VPS tools and sync a reviewed Git revision with `aitown provision sync --target bright`.
- Apply the encrypted Bright profiles, then use `aitown provision --dry-run --json` and approve the displayed hash to converge the Bright.
- Complete Tailnet enrollment and verify an independent Tailnet SSH session before closing public SSH from the Bright console.
