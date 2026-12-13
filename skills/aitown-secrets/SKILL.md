---
name: aitown-secrets
description: Encrypt and stream SOPS+age secrets to Hub and Spoke without placing age keys on servers.
---

# Workstation-Only Secrets

- Generate your `age` key on the workstation only (`age-keygen -o ~/.config/sops/age/keys.txt`, mode `0600`).
- Import secrets using `aitown configure secrets import-file <profile> --source <file> --age <recipient>`.
- Apply encrypted profiles via `aitown configure secrets apply --target hub|spoke|all`; decryption runs locally in memory and streams over hardened SSH.
- Verify with grep that no `AGE-SECRET-KEY-` or unencrypted secret file exists in Git.
