---
name: aitown-bootstrap
description: Bootstrap dual-VPS Hub and Spoke infrastructure safely from workstation.
---

# AI Town Bootstrap

1. Create the local configuration without an editor: `aitown configure config set --derive domain=<d> hub.host=<h> spoke.host=<h> hub.ssh_user=root spoke.ssh_user=root` (it creates `config.yaml` when missing; never hand-edit it, use `aitown configure config set key=value` for later changes), then run `aitown preflight --json`. The guided TUI is `aitown configure` (operator terminal). With a Hostinger account, the operator exports `HOSTINGER_API_TOKEN` in their own shell for that one command, then `aitown configure provider sync` reads the VPS ids and public IPs from the account. aitown never stores the token: never ask for it in chat, never pass it as an argument, never write it to a file. If discovery reports two look-alike VPS, ask the operator which is the Hub and pass `--hub-vps-id`/`--spoke-vps-id`; do not guess.
2. Provision infrastructure in `terraform/` with minimal public DNS (`headscale.<domain>` `proxied = false`; optional 1st-level `app-<name>.<domain>` Cloudflare-proxied tunnel CNAMEs for Free Universal SSL; node DNS private in Headscale Split-DNS).
3. Verify SSH host key fingerprints out-of-band with `aitown configure host-key trust --host <ip-or-dns> --fingerprint SHA256:...`.
4. Bootstrap non-root operator access on both VPS nodes (`aitown provision init --target hub|spoke`, which also switches `ssh_user` to `ops` in the config), ship the committed tree to `/opt/aitown` (`aitown provision sync --target all`) and run `bootstrap/install-vps-tools.sh` there as root.
5. Converge Hub (`aitown provision --target hub --dry-run` -> `--approve-plan <hash>`) before Spoke (`--target spoke`). The first Hub run ends `awaiting-tailnet` with only Headscale up: enroll the nodes (`aitown configure tailnet join --target hub|spoke|workstation`, which records each tailnet IP in the config), put the reported IPs in `HUB_TAILNET_IP`/`SPOKE_TAILNET_IP` of the `hub-core` profile, apply it and re-run the Hub provision.
6. Stream encrypted SOPS+age secrets (`aitown configure secrets apply --target all`, including `spoke-cloudflared` and `spoke-argocd-repo` for a private GitOps overlay). Never upload age private keys or root SSH keys.
7. Once all three nodes are on the tailnet, pin the Headscale names with `aitown configure host-key trust --host hub.internal.<domain> ...` and then run `aitown configure tailnet switch` (moves `hub.host`/`spoke.host` to those names after checking they resolve to the recorded IPs). Lock down public SSH post-bootstrap (`aitown security lockdown-ssh --target all`) after confirming `100.x` Tailscale connectivity, then run `aitown security audit --json` and `aitown smoke --json`.
