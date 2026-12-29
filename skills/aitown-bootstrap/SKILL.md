---
name: aitown-bootstrap
description: Bootstrap the Hub through verified SSH and a plan-approved provision.
---

# Hub bootstrap

- Follow the [bootstrap runbook](../../docs/en/runbooks/bootstrap.md). Run `aitown provision preflight` and verify the Hub host key from its console with `aitown provision host-key trust`.
- Initialize the operator account with `aitown provision init --target hub`. Prepare the VPS tools and sync a reviewed Git revision with `aitown provision sync --target hub`.
- Apply the encrypted Hub profiles, then use `aitown provision --dry-run --json` and approve the displayed hash to converge the Hub.
- Complete Tailnet enrollment and verify an independent Tailnet SSH session before closing public SSH from the Hub console.
