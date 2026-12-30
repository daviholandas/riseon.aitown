# CLI reference

| Command | Purpose |
| --- | --- |
| `aitown ssh --target bright\|handover` | Open a trusted SSH session or run a remote command. |
| `aitown secrets list\|import-file\|apply` | Manage workstation-encrypted Bright profiles. |
| `aitown status --target all\|bright\|handover` | Check services over SSH. `--watch` refreshes the table and `--strict` reports a failed critical check as an error. |
| `aitown provision config\|host-key\|tailnet` | Edit workstation settings, trust host keys and switch between public and tailnet addresses. |
| `aitown setup bright-images-sync` | Verify and sync signed image digests on the Bright. |

The CLI accepts `--config` and `--repo`. Status and secret operations provide `--json` output. It installs nothing: the nodes are installed by their Ansible playbooks.
