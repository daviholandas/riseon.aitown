# Bootstrap the Bright

Install, update or restore the Bright from the workstation with one command:

```sh
export SOPS_AGE_KEY_FILE=/path/to/operator/keys.txt
aitown node secrets bright
aitown node install bright           # NEW on an empty host, update on an existing host
aitown node install bright --restore # Restore latest daily restic backup (empty host only)
```

The [installation runbook](../../v2/bright-install.md) gives the full flow, secrets, measured VM lab times and rollback.

1. **Preflight before touching the host:** validates `inventory.yml` (`projects: []` and empty `handover_tailnet_ip` are
   valid for a new install), decrypts `secrets.enc.yml` in memory (listing missing key names only), checks Headscale DNS,
   SSH reachability, host key confirmation against the console, OS, architecture and server size.
2. **Image digests:** reuses `provision.SyncBrightImages` (the verifier behind `aitown setup bright-images-sync`) in
   check-only mode. Empty `bright_image_revision` resolves the latest successful **Bright Images** build on `main` and
   saves only the revision and digest lines into `inventory.yml` (mode `0600`, backup saved). Later runs without `--rev`
   stay pinned so reruns report `changed=0`.
3. **Phase 1a, workstation enrollment and lockdown:** on a new empty Headscale (`headscale_allow_empty=true`), Bright
   takes `100.64.0.1` first with public SSH still open. The CLI enrolls (or re-enrolls from an old network with the same
   server URL) the workstation using a single-use short-lived `tag:workstation` key, pins `100.64.0.1`, and only then
   runs `ssh_lockdown` (which proves tailnet SSH twice with a 3-minute auto-revert).
4. **Phase 2 and verification:** runs Hermes, credential gateway, broker, egress proxies, dispatcher, dashboard and
   watchdog over the tailnet, then runs the verification checks automatically and lists the remaining human-only steps
   (agent CLI logins and adding phones/devices).
5. **Handover:** `aitown node install handover` creates a single-use `tag:handover` key on Bright, joins with whichever
   address Headscale assigns (order with phones/workstations does not matter), updates `handover_tailnet_ip` in Bright's
   inventory, and converges Bright's Headscale records.
