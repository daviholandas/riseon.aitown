[English](ADR-0005-absorbed-factory-governance.md) | [Português](../../pt-BR/adr/ADR-0005-absorbed-factory-governance.md)

# ADR-0005: Absorbing Governance Factory into `riseon.aitown` & Dropping TUI

> **Note (V2):** the nodes are now named `bright` (VPS 1, formerly "Hub") and `handover` (VPS 2, formerly "Spoke" or "products node"). This record keeps the names of its time.

- **Status:** Accepted
- **Scope:** Software Factory lifecycle, CLI ergonomics, and open-source packaging

## Context

Previously, the Hermes governance plugin lived in a separate repository alongside the infrastructure repository, even though both shared hard runtime dependencies: sandbox backends, K3s RBAC (`hermes-observer`), forge credentials, and workspace automation. Meanwhile, the Go CLI embedded a heavy Bubble Tea/Lipgloss interactive TUI that duplicated status logic, added third-party dependencies, and was awkward in agent/SSH/CI automation workflows. Additionally, personal names, hardcoded server IPs, and legacy references blocked clean open-source release.

## Decision

1. **Absorb the Software Factory (`factory/`) into `riseon.aitown`:** Co-locate the Hermes governance plugin (`factory/plugin/`), role profiles (`architect-lead`, `engineer`, `reviewer`), Kanban/meso-loop state machine, `ForgejoClient`/`GitHubClient`, `ContainerSandboxProvider` (`docker-gvisor`), and its `pytest` suite (`make factory-test`), orchestrated via `aitown factory` (`internal/factorycli`).
2. **Replace Bubble Tea TUI with `text/tabwriter` + `--json`:** Remove Bubble Tea/Bubbles/Lipgloss completely from `go.mod`, reducing third-party Go dependencies strictly to `cobra`, `yaml.v3`, `x/crypto`, and `x/term`. Deliver clean tabular terminal output (`aitown status`, `--watch`) plus deterministic `--json` output for scripts and AI agents.
3. **Clean-Slate De-personalization & Bilingual Docs:** Establish `github.com/daviholandas/riseon.aitown` (Apache-2.0) with English primary documentation (`README.md`, `docs/en/`) and a 1:1 Portuguese mirror (`README.pt-BR.md`, `docs/pt-BR/`), backed by static leak detection (`sec-no-personal-data`).

## Consequences

- **Atomic cross-layer evolution:** Changes to `sandbox-broker`, Spoke K3s policies, or Forgejo routing can update `factory/` and its tests in the same commit.
- **Minimal supply chain in Go CLI:** Fewer external packages to audit, faster builds across platforms, and agent-friendly JSON/tabular CLI UX.
- **Portfolio-grade OSS baseline:** Clean structure with CI verification on both Go and Python (`pytest`) suites.
