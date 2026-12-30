# Quickstart

1. Install the pinned workstation tools with `mise install` and build the CLI with `make cli-build`.
2. Run `aitown provision config set --derive domain=<domain> bright.host=<bright> handover.host=<handover>` and set the SSH paths as needed.
3. Verify each host key against its console fingerprint with `aitown provision host-key trust`.
4. Install the Bright with the [bootstrap runbook](runbooks/bootstrap.md) and check `aitown status --target bright`.
