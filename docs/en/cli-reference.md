# CLI reference

| Command | Purpose |
| --- | --- |
| `aitown ssh --target hub\|products` | Open a trusted SSH session or run a remote command. |
| `aitown secrets list\|import-file\|apply` | Manage workstation-encrypted Hub profiles. |
| `aitown status --target all\|hub\|products` | Check services over SSH. `--watch` refreshes the table and `--strict` reports a failed critical check as an error. |
| `aitown provision` | Preview and apply a hash-approved Hub plan. |
| `aitown provision init\|sync\|preflight\|config\|host-key\|tailnet` | Bootstrap SSH, ship committed files, check tools, edit workstation settings and enroll hosts. |
| `aitown setup` | Converge the local Hub or verify and sync signed image digests with `hub-images-sync`. |

The CLI accepts `--config` and `--repo`. Provisioning, status and secret operations provide `--json` output.
