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
   valid for a new install; `handover_public_ip` is explicit), decrypts `secrets.enc.yml` in memory (listing missing key
   names only, including `bright_watchdog_send_key`), checks Headscale DNS, SSH reachability (accepting a tailnet
   candidate only when the remote host itself holds the configured public IP), host key confirmation against the
   console, Ubuntu **26.04**, architecture and server size.
2. **Image digests:** reuses `provision.SyncBrightImages` (the verifier behind `aitown setup bright-images-sync`) in
   check-only mode. Empty `bright_image_revision` resolves the latest successful **Bright Images** build on `main`,
   refuses checkout `HEAD` mismatch on a new install unless `--allow-checkout-mismatch` is passed (warning on updates),
   and saves only the revision and digest lines into `inventory.yml` (mode `0600`, backup saved). Later runs without
   `--rev` stay pinned so reruns report `changed=0`.
3. **Phase 1a, resumable state, workstation profile and full playbook:** records the chosen mode in root-only
   `/var/lib/aitown/install-mode` before phase 1a and removes it only after all checks pass (so interrupted installs
   resume cleanly and a conflicting mode is refused). On a new empty Headscale (`headscale_allow_empty=true`), Bright
   takes `100.64.0.1` first with public SSH still open. The CLI adds a **new** Tailscale profile via `tailscale login`
   carrying over current preferences (`--accept-dns`, `--operator`, etc.; rolling back on failure), pins `100.64.0.1`,
   and then runs the same full playbook over `ops@100.64.0.1` that updates use.
4. **Phase 2 and verification:** runs Hermes, credential gateway, broker, egress proxies, dispatcher, dashboard and
   watchdog over the tailnet, then runs the verification checks automatically and lists the remaining human-only steps
   (agent CLI logins and adding phones/devices).
5. **Handover:** `aitown node install handover` creates a single-use `tag:handover` key on Bright, joins with whichever
   address Headscale assigns (order with phones/workstations does not matter), updates `handover_tailnet_ip` in Bright's
   inventory, and converges Bright's Headscale records.
