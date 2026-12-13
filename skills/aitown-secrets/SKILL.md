---
name: aitown-secrets
description: Encrypt and stream SOPS+age secrets to Hub and Spoke without placing age keys or plaintext secrets in Git or AI chat.
---

# Workstation-Only Secrets

- Generate your `age` key on the workstation only (`age-keygen -o ~/.config/sops/age/keys.txt`, mode `0600`) and keep an offline backup.
- For initial workstation setup, run the masked local TTY wizard (never through an AI agent pipe):
  - `./bin/aitown configure secrets init --bootstrap` — auto-fetches the 5 signed `Hub Images` digests, prompts masked for minimal external credentials, derives S3 Restic paths for Hub/Spoke from one bucket, encrypts `hub-core` + wave-1 profiles in memory, and verifies decryption with `--dry-run`.
- After initial infrastructure bring-up brings Forgejo online, run:
  - `./bin/aitown configure secrets bootstrap-forgejo` — authenticates to Forgejo using in-memory `sops -d` admin credentials, creates the 4 role-segregated bots + Woodpecker OAuth2 app via API, prompts masked once for `RENOVATE_GITHUB_COM_TOKEN`, and encrypts wave-2 profiles (`hub-hermes-env`, `spoke-woodpecker`, `spoke-renovate`).
- For scripted/non-interactive batch preparation or single-profile rotation:
  - `./bin/aitown configure secrets prepare --stdin [--bootstrap] --json`
  - `./bin/aitown configure secrets import-file <profile> --source <file> --age <recipient>` (delete plaintext source immediately).
- Stream encrypted profiles over pinned SSH via `./bin/aitown configure secrets apply --target hub|spoke|all`; decryption runs strictly in workstation memory.
- Verify with `git status --short` and `./bin/aitown security audit --static --json` that no `AGE-SECRET-KEY-` or unencrypted secret file exists in Git.
