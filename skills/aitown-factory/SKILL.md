---
name: aitown-factory
description: Manage the absorbed Software Factory (Forgejo/GitHub adapter, Hermes profiles, gVisor/K8s toggle).
---

# Software Factory Operations

- Absorbed factory governance lives under `factory/` (`config/`, `profiles/`, `plugin/`, `sandbox/`, `scripts/`).
- Switch worker isolation declaratively via `aitown factory mode <docker-gvisor|k8s|risk>`.
- Default forge adapter is on-prem `Forgejo + Woodpecker CI`; configure `AITOWN_FORGE_PROVIDER=github` only when targeting external GitHub repos.
- Verify unit tests via `make factory-test` and converge runtime profiles with `aitown factory sync`.
