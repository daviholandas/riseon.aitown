# Installing the bright node (VPS 1)

VPS 1 is reinstalled as `bright`. Only the Headscale state is carried over: nothing from Hermes v1 (home, workspaces,
kanban, memory, sessions) is migrated. This runbook installs phase 1: Headscale, Caddy, VictoriaMetrics behind vmauth,
vmagent, node-exporter and the daily backup. Phase 2 (`compose.factory.yaml`) comes later.

**Owner**: provider panel and console, secret values, anything that decrypts them.
**Agent**: everything else, from the workstation (tailnet node tagged `tag:workstation`, with `ansible-core`, `sops` and
`age`), each step with the owner's go-ahead.

## Secrets

Keep every value outside this repository.

| Secret | Minimum scope | Where it lives | If it leaks or is lost |
| --- | --- | --- | --- |
| Operator age key | Recipient of the operator's SOPS files | Workstation only | Re-encrypt everything with a new key |
| Operator SSH key | `root` on the fresh install, then `ops` | Workstation; public half on the node | Replace `authorized_keys` through the console |
| Headscale state archive | Holds the control plane's private keys: whoever has it can impersonate Headscale | Workstation, mode 0600, **and an encrypted offline copy**; never in git | New Headscale keys and every node enrolls again |
| Cloudflare token (`bright_cloudflare_dns_token`) | **Zone: Read** and **DNS: Edit**, limited to the one zone of the private sites | Secrets file, node | Revoke |
| Metrics token (`metrics_token`) | Only writes metrics; the value already on the handover (`handover_metrics_token`) | Secrets file, both nodes | New value on both ends |
| Restic password (in `bright_restic_env`) | A repository of its own for the bright | Secrets file, node, **and an offline copy** | Lost means no restore |
| S3 access key (in `bright_restic_env`) | One bucket or prefix, not the handover's: list, get, put, delete | Secrets file, node | Revoke. It can delete backups: turn on bucket versioning |

The Headscale pre-auth key of the node itself is created and consumed by the playbook (single use, 10 minutes,
`tag:bright`). Phase 1 needs no LLM, Telegram or Firecrawl credential and none of our images.

## What the network does while the bright is down

- The handover's public sites keep answering.
- Tailnet connections that already exist between nodes keep working; nothing new can enroll or renegotiate.
- If the handover reboots while Headscale is away, it has **no remote access at all** (tailnet down, public SSH closed)
  until Headscale is back: only the provider console. It then reconnects by itself. It reboots by itself at 04:30 when
  an update asks for it, so do not let the window cross 04:30, or hold it for the day:
  `sudo systemctl mask --now apt-daily-upgrade.timer` on the handover, and `unmask` + `start` it afterwards.
- Metrics queue in the handover's vmagent (bounded; the oldest samples are dropped).

Outage: from step 4 until Headscale answers again, that is the provider's reinstall (not measured) plus
about 2.5 minutes of playbook in the VM rehearsal (150 s until Headscale answered, 3 minutes for the whole run).

## Steps

### 1. Prepare inventory and secrets (agent; owner types the secrets)

```sh
dir=~/.config/aitown/bright; install -d -m 0700 "$dir"
cp nodes/bright/ansible/inventory.example.yml "$dir/inventory.yml"
umask 077; cp nodes/bright/ansible/secrets.example.yml "$dir/secrets.yml"
# owner fills the secrets, then:
sops --encrypt --age <operator-public-key> "$dir/secrets.yml" >"$dir/secrets.enc.yml" && rm "$dir/secrets.yml"
```

Back: delete the directory.

### 2. Compare the running V1 with this repository (agent, read only)

```sh
ssh <vps1> 'sudo docker exec aitown-headscale headscale nodes list'
ssh <vps1> 'sudo docker exec aitown-headscale cat /etc/headscale/config.yaml /etc/headscale/acl.hujson'
```

- **ACL**: the repository's [acl.hujson](../../nodes/bright/headscale/acl.hujson) *replaces* the live one. It only lets
  `tag:workstation` reach the bright (22, 443) and the handover (22, 443), and `tag:handover` reach the bright on 8428.
  A rule added by hand on VPS 1 (a phone, another server) must be added to the file first, and an untagged device has
  no access to anything.
- **DNS records**: copy `dns.extra_records` into the inventory: keep them in `headscale_extra_records` or name the dead
  ones (`spoke`, `komodo`) in `headscale_dropped_records`. The playbook refuses to lose a record silently.
- **Nodes**: the playbook deletes `hub` (`headscale_retired_nodes`) so that the new node takes `100.64.0.1`, the
  address the handover sends metrics to. It stops if it gets another address, or if a node still carries `tag:hub` or
  `tag:spoke`: add that node to the list or re-tag it.

Back: nothing changed.

### 3. Export the Headscale state (agent) and snapshot the VPS (owner)

On VPS 1. Headscale stops for a few seconds, for a consistent copy:

```sh
ssh <vps1> 'sudo sh -es' <<'SH'
umask 077
src() { docker inspect aitown-headscale -f "{{range .Mounts}}{{if eq .Destination \"$1\"}}{{.Source}}{{end}}{{end}}"; }
d=$(mktemp -d)
docker stop aitown-headscale >/dev/null
cp -a "$(src /var/lib/headscale)" "$d/headscale-data"
docker start aitown-headscale >/dev/null
mkdir "$d/config"
cp "$(src /etc/headscale/config.yaml)" "$(src /etc/headscale/acl.hujson)" "$d/config/"
tar -C "$d" -czf /root/headscale-state.tar.gz headscale-data config
rm -rf "$d"
sha256sum /root/headscale-state.tar.gz
SH
umask 077; ssh <vps1> 'sudo cat /root/headscale-state.tar.gz' >"$dir/headscale-state.tar.gz"
sha256sum "$dir/headscale-state.tar.gz"      # must equal the line printed on VPS 1
tar -tzf "$dir/headscale-state.tar.gz"       # db.sqlite, noise_private.key, derp_server_private.key, cache, config.yaml
```

Put the path and the checksum into `headscale_state_archive` and `headscale_state_sha256`. Then the owner takes a
provider snapshot and confirms that the provider console opens.

Back: nothing changed. Delete the archive if the reinstall is called off.

### 4. Reinstall the VPS (owner). The outage starts here

Fresh Ubuntu 26.04 with the operator's SSH **public** key for `root`, same public IP, DNS untouched. Read the host key
fingerprint on the console, compare it with what `ssh root@<public-ip>` shows, then accept it. The panel may not install
the key: add it to `/root/.ssh/authorized_keys` from the console.

Back: restore the snapshot. V1 returns with the same keys and addresses.

### 5. Run the playbook (agent; owner unlocks the secrets)

```sh
cd nodes/bright/ansible
sops exec-file "$dir/secrets.enc.yml" "ansible-playbook -i $dir/inventory.yml playbook.yml -e @{}"
```

In one run: it checks the archive (checksum, keys, database integrity, settings the nodes depend on) **before touching
the host**, removes the Monarx agent the provider ships, hardens the host, restores Headscale, joins the node, starts
the platform, proves SSH over the tailnet and only then closes public SSH (the firewall change reverts by itself after
3 minutes if the tailnet path fails). Public SSH is open until then. It never starts a Headscale without state.

If it stops half way, fix the cause and run it again (add `-e ansible_user=ops` if it had passed the `base` role).

Back: restore the snapshot. Before the lockdown, root SSH or `ops` on the public address still works.

### 6. Verify (agent)

| Check | Command | Expected |
| --- | --- | --- |
| Nodes | `ssh ops@100.64.0.1 'sudo docker exec aitown-headscale headscale nodes list'` | same ids and addresses; `bright` is `100.64.0.1`, `tag:bright` |
| Reconnection | `tailscale status` on workstation and phone; `ssh ops@<handover-tailnet-ip> true` | online, no new key |
| Public ports | from outside the tailnet: `nc -vz -w3 <public-ip> 22` and `443` | 22 closed, 443 open |
| Metrics | `ssh ops@100.64.0.1` then `curl -s 'http://127.0.0.1:8428/api/v1/query?query=up{node_role="handover"}'` | a sample (may take a few minutes) |
| Backup | `sudo systemctl start aitown-bright-backup && sudo /usr/local/sbin/aitown-bright-restore-drill` | `RESTORE DRILL OK` |
| Reboot | `sudo systemctl reboot`, then the rows above | same results |
| Idempotence | step 5 again with `-e ansible_host=100.64.0.1 -e ansible_user=ops` | `changed=0` |

Before a later run over the tailnet, add `100.64.0.1` to `known_hosts` with the **same** host key. The archive is no
longer needed by the playbook once the node has state: keep only the encrypted offline copy.

Back: public SSH, on the console, `cp /etc/nftables.conf.pre-lockdown /etc/nftables.conf && nft -f /etc/nftables.conf`
(the next run closes it again). Everything else: restore the snapshot. Nodes reconnect to V1 with the same keys.

## Losing the VPS later

Without an export, rebuild from the daily backup. With the restic settings on the workstation:

```sh
restic restore latest --tag bright --host aitown-bright --target "$dir/restore"
tar -C "$dir/restore/staging" -czf "$dir/headscale-state.tar.gz" --transform 's,^volumes/,,' volumes/headscale-data config
```

Then do steps 4 to 6 with that archive and its checksum, and `headscale_retired_nodes: [bright]`: the lost node holds
`100.64.0.1`. Nodes enrolled after the snapshot must enroll again.

## Phase 2

Not installed here. It adds `compose.factory.yaml` with image digests, the credential gateway secrets and Hermes, which
starts empty. The playbook owns `nodes/bright/.env`: `aitown secrets apply` of the `bright-core` profile would replace
it, and the next playbook run would replace it back. Settle one owner for that file before turning phase 2 on.


