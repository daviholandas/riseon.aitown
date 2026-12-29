# Bootstrap the Bright

The Bright is installed from the workstation with one Ansible run, `nodes/bright/ansible/playbook.yml`. The
[installation runbook](../../v2/bright-install.md) gives the order, the secrets, the downtime and the way back.

1. Phase 1 (network and metrics): Headscale, Caddy, VictoriaMetrics behind vmauth and the backup. It restores the
   previous Headscale state, so enrolled nodes reconnect with the addresses they had.
2. The same run ends by closing public SSH. It proves a new SSH session over the tailnet first and reverts by itself if
   the second proof fails.
3. Phase 2 (agent factory) is not installed by this playbook yet: `nodes/bright/compose.factory.yaml` adds Hermes, the
   broker, the egress proxies and the credential gateway on top of `compose.yaml`. It is exercised by `make e2e-bright`.
