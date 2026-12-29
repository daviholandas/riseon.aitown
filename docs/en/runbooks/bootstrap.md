# Bootstrap the Bright

1. Fill the workstation config and pin the Bright SSH host key. Use `aitown provision init --target bright` for the non-root operator account.
2. Install the VPS tools with `bootstrap/install-vps-tools.sh`. Ship a committed repository revision with `aitown provision sync --target bright`. Install the CLI on the Bright.
3. Apply the Bright secret profiles. Run the approved provision plan. Headscale starts first if Caddy's Tailnet bind address is not yet present.
4. Enroll Bright, handover VPS and workstation with `aitown provision tailnet join`, update the Bright and handover Tailnet addresses in the core profile and apply again. Re-run provision and verify Bright health.
5. From a workstation on the tailnet, close public SSH with `ansible-playbook -i <inventory> ansible/bright.yml --tags lockdown -e ssh_lockdown=true`. It proves a new SSH session over the tailnet first and reverts by itself if the second proof fails.
