---
name: aitown-secrets
description: Encrypt Hub secret profiles on the workstation and stream them over verified SSH.
---

# Hub secrets

- Keep the private age key on the workstation. Use the current profiles in `secrets/examples/` and list them with `aitown secrets list`.
- Encrypt a local source with `aitown secrets import-file <profile> --source <file>`. Remove temporary plaintext once imported.
- Check local decryption with `aitown secrets apply --target hub --dry-run`. Stream the profiles with `aitown secrets apply --target hub` over SSH with a verified host key.
- Put LLM, Telegram and Firecrawl credentials in the credential gateway profile. Hermes receives only derived placeholders and gateway endpoint values.
- Keep secrets out of Git, chat and command output. See [Hub secrets](../../docs/en/runbooks/secrets.md).
