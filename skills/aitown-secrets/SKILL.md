---
name: aitown-secrets
description: Encrypt Bright secret profiles on the workstation and stream them over verified SSH.
---

# Bright secrets

- Keep the private age key on the workstation. Use the current profiles in `secrets/examples/` and list them with `aitown secrets list`.
- Encrypt a local source with `aitown secrets import-file <profile> --source <file>`. Remove temporary plaintext once imported.
- Check local decryption with `aitown secrets apply --target bright --dry-run`. Stream the profiles with `aitown secrets apply --target bright` over SSH with a verified host key.
- Put LLM, Telegram and Firecrawl credentials in the credential gateway profile. Hermes receives only derived placeholders and gateway endpoint values.
- Keep secrets out of Git, chat and command output. See [Bright secrets](../../docs/en/runbooks/secrets.md).
