# Hub upgrades

Sync the reviewed repository revision and use `aitown setup hub-images-sync --rev <sha>` on the Hub to verify the published image digests. Preview the provisioning plan, approve its hash and check `aitown status --target hub --strict` after it applies.

The V1 transition requires a maintenance window to retire old containers and host units. Preserve volumes and backups until their data is accounted for. The repository cleanup performs no remote migration.
