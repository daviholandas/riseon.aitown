---
name: aitown-hub-ops
description: Inspect the Hub services and operate its image, metrics and backup paths.
---

# Hub operations

- Run `aitown status --target hub --strict --json` to check the Hub containers, broker and credential gateway. Inspect individual logs through Compose on the Hub.
- Reach the Hermes webapp through Caddy on the Tailnet. Keep Hermes on internal networks and send worker execution through the gVisor broker.
- Validate Compose before convergence and verify project image signatures and provenance with `make hub-images-verify`.
- Query VictoriaMetrics on the Hub loopback. Run `make backup-restore-drill` on the Hub to check the latest restic snapshot.
- Use the [Hub stack](../../docs/en/hub-stack.md) and [recovery runbook](../../docs/en/runbooks/recovery.md) for operator procedures.
