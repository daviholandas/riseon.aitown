# Bootstrap the Hub

1. Fill the workstation config and pin the Hub SSH host key. Use `aitown provision init --target hub` for the non-root operator account.
2. Install the VPS tools with `bootstrap/install-vps-tools.sh`. Ship a committed repository revision with `aitown provision sync --target hub`. Install the CLI on the Hub.
3. Apply the Hub secret profiles. Run the approved provision plan. Headscale starts first if Caddy's Tailnet bind address is not yet present.
4. Enroll Hub, products VPS and workstation with `aitown provision tailnet join`, update the Hub and products Tailnet addresses in the core profile and apply again. Re-run provision and verify Hub health.
5. From a workstation on the tailnet, close public SSH with `ansible-playbook -i <inventory> ansible/hub.yml --tags lockdown -e ssh_lockdown=true`. It proves a new SSH session over the tailnet first and reverts by itself if the second proof fails.
