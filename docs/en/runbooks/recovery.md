# Bright recovery

The Bright restic timer snapshots Headscale and Hermes state. SQLite databases are copied with the online backup API and checked for integrity. Encrypted configuration profiles remain on the workstation.

Run `make backup-restore-drill` on the Bright to restore into scratch storage and verify the database copies. Use `KEEP=1` to retain the drill output. For a V1 migration, recover needed state from backups and give V2 a clean Hermes home before bringing up its stack.
