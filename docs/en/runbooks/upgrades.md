# Bright upgrades

Put the reviewed repository revision on the Bright and use `aitown setup bright-images-sync --rev <sha>` on the Bright to verify the published image digests. For phase 1, run `nodes/bright/ansible/playbook.yml` again from the reviewed revision and check `aitown status --target bright`.

The V1 transition requires a maintenance window to retire old containers and host units. Preserve volumes and backups until their data is accounted for. The repository cleanup performs no remote migration.
