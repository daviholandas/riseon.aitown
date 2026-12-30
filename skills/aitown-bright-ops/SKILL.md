---
name: aitown-bright-ops
description: Inspect the Bright services and operate its image, metrics and backup paths.
---

# Bright operations

- Run `aitown status --target bright --strict --json` to check the Bright containers, broker and credential gateway. Inspect individual logs through Compose on the Bright.
- Reach the Hermes webapp through Caddy on the Tailnet. Keep Hermes on internal networks and send worker execution through the gVisor broker.
- Validate Compose before convergence and verify project image signatures and provenance with `make bright-images-verify`.
- Query VictoriaMetrics on the Bright loopback. Run `make backup-restore-drill` on the Bright to check the latest restic snapshot.
- Use the [Bright stack](../../docs/en/bright-stack.md) and [recovery runbook](../../docs/en/runbooks/recovery.md) for operator procedures.
