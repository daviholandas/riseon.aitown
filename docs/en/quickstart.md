# Quickstart

1. Install the pinned workstation tools with `mise install` and build the CLI with `make cli-build`.
2. Run `aitown provision config set --derive domain=<domain> hub.host=<hub> products.host=<products>` and set the SSH paths as needed.
3. Verify each host key against its console fingerprint with `aitown provision host-key trust`. Follow the [bootstrap runbook](runbooks/bootstrap.md) to initialize the Hub.
4. Apply the [Hub secret profiles](runbooks/secrets.md), then run `aitown provision --dry-run --json` to get the approval hash. Apply with `--approve-plan <hash>` and check `aitown status --target hub --strict`.
