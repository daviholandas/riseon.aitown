---
name: aitown-bootstrap
description: Install the Bright from the workstation with its Ansible playbook, restoring Headscale.
---

# Bright bootstrap

- Follow the [installation runbook](../../docs/v2/bright-install.md). Verify the Bright host key from its console with `aitown provision host-key trust`.
- Keep the inventory and the SOPS secrets outside the repository, and check the checksum of the Headscale state archive before installing.
- Run `ansible-playbook nodes/bright/ansible/playbook.yml` from a reviewed revision. It refuses to start an empty Headscale.
- The run closes public SSH after proving Tailnet SSH: keep the provider console at hand.
