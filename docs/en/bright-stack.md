# Bright stack

`nodes/bright/compose.yaml` defines Headscale, Caddy, Hermes, the sandbox broker and proxies, the credential gateway, VictoriaMetrics and the restic backup profile. Caddy serves the Hermes webapp over the Tailnet. Container health and the broker and gateway endpoints are checked by `aitown status --target bright`.

GitHub Actions signs and attests the project images. `make bright-images-verify` checks both before bootstrap. The Compose build override is for local testing. After a Hermes release bump, run `make hermes-lock` to update its immutable revision and dependency hashes.

The Hermes entrypoint sets the Telegram Bot API base paths to the credential gateway and enables the internal webapp. The profiles and policies in `factory/` are retained as V1 reference material for the rewrite.
