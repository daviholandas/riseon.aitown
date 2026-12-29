# Bright upgrades

Sync the reviewed repository revision and use `aitown setup bright-images-sync --rev <sha>` on the Bright to verify the published image digests. Preview the provisioning plan, approve its hash and check `aitown status --target bright --strict` after it applies.

The V1 transition requires a maintenance window to retire old containers and host units. Preserve volumes and backups until their data is accounted for. The repository cleanup performs no remote migration.
