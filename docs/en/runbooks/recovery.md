# Bright recovery

The Bright restic timer snapshots Headscale, Caddy, Hermes home and dispatcher state. SQLite databases are copied with
the online backup API and checked for integrity. Encrypted secrets and inventory remain on the workstation.

Run `make backup-restore-drill` on the Bright to restore into scratch storage and verify the database copies. Use
`KEEP=1` to retain the drill output.

To rebuild a lost Bright VPS from zero using the latest daily backup:

```sh
export SOPS_AGE_KEY_FILE=/path/to/operator/keys.txt
aitown node install bright --restore
```

The command refuses to run on a server that already has Headscale state. It displays the snapshot ID, date and host and
asks for confirmation that the old server is powered off (two copies of the same Headscale state must never run together).
It restores `headscale-data`, `caddy-data`, `hermes-home` and `dispatcher-state` directly on the host using the
digest-pinned restic container and root-only `backup/.env` (never in process arguments), verifies required keys and
every SQLite database before starting services, renames `headscale-data/db.sqlite` into place last so an interrupted
restore retries cleanly, and retires the lost `bright` node entry so the new server takes `100.64.0.1`.

Measured in the VM lab (`nodes/bright/tests/vm-new-test.sh`): `140 s` to resume an interrupted restore (`322 s` total
including VM boot, mid-copy interruption and refusal without `--restore`), with all four volumes restored, all enrolled
nodes keeping their names and addresses and `handover` reconnecting automatically.
