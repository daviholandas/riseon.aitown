# Bright upgrades

Run the Bright playbook from the reviewed revision. For phase 2, use the six signed digests published for that revision and the operator's Cosign public key. Verify the platform with `aitown status --target bright`. See the [Bright installation runbook](../../v2/bright-install.md) for inventory, activation and rollback.

There is no automatic image or state rollback on Bright. Before a schema migration runs on an existing `factory.db`, the dispatcher saves `factory-before-update.db`; a pre-database dispatcher refuses `dispatcher.json` containing `{"moved_to":"factory.db"}`. See [Bright recovery](recovery.md) for manual rollback steps.
