# Bright stack

`nodes/bright/compose.yaml` defines phase 1 with Headscale, Caddy, VictoriaMetrics and the restic backup profile. Phase 2 adds Hermes, the credential gateway, gVisor sandboxes, egress proxies and the factory dispatcher through `nodes/bright/compose.factory.yaml`. Caddy serves the private sites on Bright's tailnet address.

GitHub Actions signs and attests the project images with the Bright Cosign key. Ansible verifies both before deploying the factory. See the [Bright installation runbook](../v2/bright-install.md) for the inventory, credentials and lab tests. Run `aitown status --target bright` to check the node. After a Hermes release bump, run `make hermes-lock` to update its immutable revision and dependency hashes.
