# Installing the handover node (VPS 2)

The order of the real installation, what the operator does at each step and how to undo it. Details are in
[handover-node.md](handover-node.md). VPS 1 still runs V1 while this happens: its Headscale uses `tag:hub` and
`tag:spoke` and it has no metrics ingest.

## One-command install and update (issue #149)

Once `bright` is installed and running, install or update `handover` with one command:

```sh
export SOPS_AGE_KEY_FILE=/path/to/operator/keys.txt
# 1. Prepare only the two private files in ~/.config/aitown/handover/:
install -d -m 0700 ~/.config/aitown/handover
cp nodes/handover/ansible/inventory.example.yml ~/.config/aitown/handover/inventory.yml
aitown node secrets handover

# 2. Install or update (same command; creates a single-use tag:handover key on bright automatically):
aitown node install handover
```

What `aitown node install handover` does automatically:
- **Preflight (before touching the host):** checks local tools, `inventory.yml` (including explicit
  `handover_public_ip`), decrypts `secrets.enc.yml` in memory (no `tailscale_authkey` needed), checks DNS of the
  Headscale hostname, checks that `bright` at `bright_tailnet_ip` holds `bright_public_ip` with healthy Headscale,
  accepts a handover tailnet candidate only when it holds `handover_public_ip`, confirms the SSH host key against the
  console, and checks Ubuntu **26.04**, architecture, vCPU and RAM minimums (defaults from #138; overridable with
  `expected_cpus` / `expected_memory_mb`).
- **Secrets (`aitown node secrets handover`):** generates the node-only `handover_sops_age_key` (printing only its
  public key for the `deploy` repository), reuses `metrics_token` from `~/.config/aitown/bright/secrets.enc.yml` when
  present, generates `RESTIC_PASSWORD` and `handover_watchdog_send_key` (when watchdog enabled), prompts without echo for
  missing human-only values, and encrypts directly from stdin into `secrets.enc.yml` (mode `0600`). Plaintext never
  reaches the disk.
- **No fixed handover address and automatic key creation:** when `handover` is not yet joined to the tailnet, the
  command retires any old `handover-node` entry on `bright` (restarting Headscale once so reinstalls are clean), creates
  a single-use short-lived `tag:handover` key on `bright` (never printed, logged or stored in secrets; JSON parsed in
  Go without requiring `jq` on `bright`), runs the handover playbook, reads the tailnet IPv4 the handover actually
  received (regardless of enrollment order with phones or workstations), writes `handover_tailnet_ip` into
  `~/.config/aitown/bright/inventory.yml` (line-preserving, mode `0600`, backup saved), checks the **live** Headscale
  records on `bright`, and converges `bright` (`--tags platform`) whenever the live record does not match (failing if
  `bright` secrets cannot be decrypted).
- **Verification:** checks tailnet SSH, public port 22 closed and 443 open, 3 running compose services, `aitown-deployer`,
  MagicDNS resolution of `handover.<internal_domain>`, metrics arriving in `bright`'s VictoriaMetrics, and backup. When
  the watchdog is enabled, manual steps remind the operator that both `bright_watchdog_send_key` and
  `handover_watchdog_send_key` must be set in the watchdog Worker (`docs/v2/external-resources.md`).

### Measured VM lab times (`nodes/bright/tests/vm-new-test.sh`, 2 vCPU / 4 GiB guest)

| Operation | Command duration | Step total (incl. VM boot) | Result |
| --- | --- | --- | --- |
| `aitown node install handover` (interrupted after lockdown, resumed via live node list + auto-pin, extra device at `100.64.0.3`, handover got `100.64.0.4`) | 190 s (resume) | 321 s (incl. boot + interrupt) | PASS |
| `aitown node install handover` (second run, over tailnet) | 53 s | 53 s | `ok=84 changed=0` |

### Measured times on the real servers (first installation, January 2027)

| Operation | Duration | Result |
| --- | --- | --- |
| `aitown node install bright` (new, 4 vCPU / 16 GB, run that finished) | 9 min 18 s | `ok=164`, 8 checks passed |
| `aitown node install handover` (new, 2 vCPU / 8 GB) | 4 min 31 s up to the end of the playbook | `ok=121 changed=72` |
| `aitown node install handover` (second run, with the first deploy of 4 apps and a backup) | 7 min 23 s | `ok=103 changed=0`, 8 checks passed |
| Return after a reboot | bright 32 s, handover 42 s | every container healthy |

Renaming a server in the provider panel restarts it at once. Do it before the installation or after it, not during it.
Do not scan many public ports to check a server: the provider may block your address for about an hour. The installer
already checks the ports that matter.

## Secrets

Keep every value outside this repository. "Workstation" never means "copy to a server".

| Secret | Minimum scope | Where it lives | If it leaks or is lost |
| --- | --- | --- | --- |
| Operator age key | Recipient of the operator's SOPS files | Workstation only | Re-encrypt everything with a new key |
| Node age key (`handover_sops_age_key`) | New key for this node; recipient of the `deploy` `.env` files only | Secrets file, node | New key, re-encrypt, rotate the app secrets |
| Operator SSH key | This node's `ops` account | Workstation; public half on the node | Replace `authorized_keys` through the console |
| Headscale pre-auth key (`tailscale_authkey`) | Single use, `tag:handover` only, expires in 1 h | Secrets file, first run only | `headscale preauthkeys expire` |
| `deploy` token (`handover_git_access_token`) | GitHub fine-grained token: only the `deploy` repository, **Contents: read** (Metadata is implied) | Secrets file, node | Revoke and issue another |
| Registry token (`handover_registry_token`, with its user) | Classic token with only `read:packages`, from an account that reads only product packages. Empty if all images are public | Secrets file, node | Revoke |
| Metrics token (`handover_metrics_token`) | Random, at least 32 bytes; only writes metrics. Equal to `METRICS_INGEST_TOKEN` on VPS 1 V2 | Secrets file, node, later VPS 1 | New value on both ends |
| Cloudflare token (`handover_cloudflare_dns_token`) | **Zone: Read** and **DNS: Edit**, limited to the one zone of the private sites | Secrets file, node | Revoke |
| Restic password (in `handover_restic_env`) | Encrypts the backups | Secrets file, node, **and an offline copy** | Lost means no restore |
| S3 access key (in `handover_restic_env`) | One bucket (or prefix) only: list, get, put, delete | Secrets file, node | Revoke. It can delete backups: turn on bucket versioning |
| Cosign private key and password | Signs delivery digests | Factory CI environment `image-signing` (`FACTORY_COSIGN_KEY`, `FACTORY_COSIGN_PASSWORD`); offline copy | Rotate ([Signatures](handover-node.md#signatures)) |
| `FACTORY_SOURCE_READ_TOKEN` | Fine-grained: only the allowed source repositories, **Actions, Contents, Pull requests: read** | Factory CI secret | Revoke |

The cosign **public** key goes into the inventory and is not a secret. The last two rows are needed only for our own
signed images.

## Steps

### 0. Decide that VPS 2 can be erased

Operator: list what runs there (V1 forge, CI, cluster, databases, volumes), copy what must survive off the server and
open one copy to check it. Confirm the provider console works and take a provider snapshot if the plan has one.

Undo: nothing has changed yet. **After the reinstall, only the snapshot or those copies bring the data back.**

### 1. Prepare inventory and secrets outside the repository

Operator, on the workstation (which has Go, `ansible-core`, `sops`, `age` and Tailscale with `tag:workstation`):

```sh
dir=~/.config/aitown/handover; install -d -m 0700 "$dir"
cp nodes/handover/ansible/inventory.example.yml "$dir/inventory.yml"
age-keygen -o "$dir/node-age.key"            # the public line is a recipient in the deploy repository
umask 077; cp nodes/handover/ansible/secrets.example.yml "$dir/secrets.yml"
# fill both files, then encrypt and delete the clear copy
sops --encrypt --age <operator-public-key> "$dir/secrets.yml" >"$dir/secrets.enc.yml" && rm "$dir/secrets.yml"
```

Paste the node age secret key into `handover_sops_age_key` and delete `node-age.key` once encrypted. Create the
`deploy` repository from `deploy-example/` with `main` protected, the tokens above and, for our images, the cosign key.

Undo: delete the directory and revoke the tokens.

### 2. Point DNS at the node

Public sites: `A` record to the public address. Private sites: a name that resolves to the tailnet address (known after
step 5): an `extra_records` entry in Headscale keeps it out of public DNS; a public `A` record also works.

Undo: restore the previous records (write them down first).

### 3. Allow `tag:handover` in the ACL of the running V1 Headscale

Operator, on VPS 1. Only **add** these entries; keep every `tag:hub` and `tag:spoke` entry:

```jsonc
// in "tagOwners"
"tag:handover": ["aitown@"]
// in "acls"
{ "action": "accept", "src": ["tag:workstation"], "dst": ["tag:handover:22,443"] },
{ "action": "accept", "src": ["tag:handover"], "dst": ["tag:hub:8428"] }
```

Copy the ACL file mounted into the Headscale container to `acl.hujson.bak`, edit it, check it and restart (a restart,
not only a reload, so an editor that replaced the file is picked up):

```sh
docker exec aitown-headscale headscale policy check --file /etc/headscale/acl.hujson
docker restart aitown-headscale
docker exec aitown-headscale headscale nodes list     # every existing node still online
```

The second rule has no effect until VPS 1 is reinstalled: V1 has nothing on port 8428.

Undo: put `acl.hujson.bak` back and restart the container.

### 4. Reinstall the VPS

Operator, in the provider panel: fresh Ubuntu 26.04 with the operator's SSH **public** key for `root`. Read the host key
fingerprint on the console, compare it with what `ssh root@<public-ip>` shows and only then accept it. If the panel did
not install the key, add it to `/root/.ssh/authorized_keys` from the console. In Headscale,
remove the old VPS 2 node (`headscale nodes delete`).

Undo: restore the snapshot (and re-add the node to Headscale). Without one there is no way back.

### 5. Create the pre-auth key and run the playbook

```sh
# on VPS 1: <id> comes from `users list`. Single use is the default.
docker exec aitown-headscale headscale users list
docker exec aitown-headscale headscale preauthkeys create --user <id> --tags tag:handover --expiration 1h
# on the workstation: put the key into the encrypted file
sops "$dir/secrets.enc.yml"
cd nodes/handover/ansible
sops exec-file "$dir/secrets.enc.yml" "ansible-playbook -i $dir/inventory.yml playbook.yml -e @{}"
```

The playbook hardens SSH (root login ends), joins the tailnet, proves SSH over it and only then closes public SSH. A
firewall change that cuts the tailnet path reverts itself after 3 minutes. Set `bright_tailnet_ip` to VPS 1's tailnet
address. To keep host keys in a separate file, set `ansible_ssh_common_args: -o UserKnownHostsFile=<file>` in the inventory.

If it stops half way: fix the cause and run it again, adding `-e ansible_user=ops` if the run had passed the `base`
role. A used or expired key only matters if the node has not joined yet.

Later runs go over the tailnet: add the node's tailnet address to `known_hosts` with the **same** host key, then add
`-e ansible_host=<tailnet-ip> -e ansible_user=ops`.

Undo, in increasing order:

- public SSH back: on the console, `cp /etc/nftables.conf.pre-lockdown /etc/nftables.conf && nft -f /etc/nftables.conf`
  (the next run closes it again);
- leave the tailnet: `tailscale logout` on the node, or `headscale nodes delete` on VPS 1;
- anything else: reinstall the VPS (step 4). There is no uninstall playbook, and the node holds no data yet.

### 6. Verify

| Check | Command | Expected |
| --- | --- | --- |
| Public ports | from a network outside the tailnet: `nc -vz -w3 <public-ip> 22` and `443` | 22 closed, 443 open |
| Services | `ssh ops@<tailnet-ip> 'sudo docker compose --project-directory /opt/aitown/handover ps'` | 3 running |
| Deployer | `sudo systemctl start aitown-deployer && journalctl -u aitown-deployer -n 30` | no error |
| Release | `curl -fsS https://<public-site>/` and the private site from the workstation | the app answers |
| Backup | `sudo systemctl start aitown-handover-backup`, then the restore in [Backup](handover-node.md#backup) | restored files open |
| Reboot | `sudo systemctl reboot`, then repeat the rows above | same results |

Metrics arrive only after VPS 1 runs V2 with the same token; until then vmagent keeps a bounded queue and drops the
oldest samples.

Undo of a bad release: revert the commit in `deploy`. To stop all deploys:
`sudo systemctl disable --now aitown-deployer.timer` (running apps stay up).

## Swap

The playbook creates a 2 GiB `/swapfile` (reusing `ansible/roles/base/tasks/swap.yml`, shared with `bright`), enables it,
persists it in `/etc/fstab`, and sets `vm.swappiness = 10` in `/etc/sysctl.d/99-aitown-handover.conf` so swap is used
only as a last resort during memory spikes and stays active after reboot. Re-running the playbook reports `changed=0`.
