# Bright recovery

The Bright restic timer snapshots Headscale, Caddy, Hermes home and dispatcher state (`factory.db`, `dispatcher.json`,
`before-database/` and `factory-before-update.db`). SQLite databases are copied with the online backup API
(`sqlite3 .backup`, excluding `-wal`, `-shm` and `-journal`) and checked for integrity. Encrypted secrets and inventory
remain on the workstation.

Run `make backup-restore-drill` on the Bright to restore into scratch storage and verify the database copies. Use
`KEEP=1` to retain the drill output. Both the drill and node restore fail closed when `dispatcher-state/dispatcher.json`
is the moved notice (`{"moved_to":"factory.db"}`) unless `factory.db` is present, passes `PRAGMA integrity_check;`, and
contains the `meta.imported` row. Pre-database JSON snapshots remain accepted. Stale `-wal`, `-shm` and `-journal` files
are removed beside restored databases.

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

## Factory database recovery and rollback

- **Damaged or missing `factory.db`:** Stop the dispatcher, keep a copy of the broken file, remove stale
  `factory.db-wal`/`factory.db-shm`, and restore `factory.db` from the latest verified backup (or from
  `factory-before-update.db` if the failure happened during a schema migration).
- **Newer `factory.db`:** Run the newer dispatcher image that wrote it, or restore a backup taken before the upgrade.
- **Returning to a pre-database version:** Bright has no automatic image or state rollback. An older dispatcher refuses
  `dispatcher.json` containing `{"moved_to":"factory.db"}` with `invalid dispatcher state`. If an upgrade failed right
  after the first import and no work happened afterwards, stop the dispatcher, save `factory.db` aside, copy the files
  from `before-database/` back into `/var/lib/docker/volumes/aitown-bright_dispatcher-state/_data/`, remove
  `factory.db*`, set owner `1000:1000` and mode `0600`, then rerun `aitown node install bright --rev <old-sha> --allow-downgrade`.
  Any change made after the import lives only in `factory.db`.

Measured in the VM lab (`nodes/bright/tests/vm-new-test.sh`): `140 s` to resume an interrupted restore (`322 s` total
including VM boot, mid-copy interruption and refusal without `--restore`), with all four volumes restored, all enrolled
nodes keeping their names and addresses and `handover` reconnecting automatically.
