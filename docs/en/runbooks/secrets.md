# Bright and handover secrets

Keep the operator age private key on the workstation and export `SOPS_AGE_KEY_FILE`. Per server, only two private files
live in `~/.config/aitown/<server>/`: `inventory.yml` and `secrets.enc.yml`.

Prepare or update encrypted secrets without plaintext touching the disk:

```sh
export SOPS_AGE_KEY_FILE=/path/to/operator/keys.txt
aitown node secrets bright
aitown node secrets handover
```

The command asks without echo for missing human-only values, generates random keys (`metrics_token`,
`RESTIC_PASSWORD`, `DISPATCHER_METRICS_TOKEN`, `bright_watchdog_send_key`, `handover_watchdog_send_key`,
`handover_sops_age_key` printing only its public key), reuses the shared metrics token from the sibling server when
present, preserves existing values, and encrypts directly from stdin into `secrets.enc.yml` (mode `0600`). During
`aitown node install`, decrypted secrets pass into `ansible-playbook` through a FIFO (named pipe) and never touch disk
or process arguments.

Secret scopes and rotation procedures are in the [Bright installation runbook](../../v2/bright-install.md) and the
[Handover installation runbook](../../v2/handover-install.md).
