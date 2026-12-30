# Bright secrets

Create a local SOPS configuration from `.sops.yaml.example` and keep the age private key on the workstation. Use `aitown secrets list` to find profiles. Import using `aitown secrets import-file <profile> --source <file>` and stream with `aitown secrets apply --target bright`.

Use the templates in `secrets/examples/`. Put LLM API, Telegram and Firecrawl credentials in `bright-credential-gateway`; its derived Hermes env contains placeholders and endpoints. Use `bright-hermes-env` for dashboard settings and `bright-backup` for restic credentials. Rebuild preexisting V1 profiles from the current templates and refresh the Bright env files before starting V2.
