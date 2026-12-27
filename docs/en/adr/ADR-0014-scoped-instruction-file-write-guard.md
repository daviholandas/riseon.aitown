[English](ADR-0014-scoped-instruction-file-write-guard.md) | [Português](../../pt-BR/adr/ADR-0014-scoped-instruction-file-write-guard.md)

# ADR-0014: Deterministic Scoped Instruction-File Write Guard for Headless Workers

- **Status:** Accepted
- **Date:** 2026-12-25
- **Refined:** 2026-12-26 (Option A: workspace-confined product-repo instruction writes for `engineer`, see the Refinement section below)

## Context

When the `engineer` worker attempted to update `AGENTS.md` inside its ephemeral gVisor workspace during a `repo-onboarding` run, Hermes v1.0.0 blocked `write_file` with `approval prompt timed out without a user response` after waiting 300 seconds.

Investigation established two structural causes:

1. **Unanswerable interactive prompt on headless Kanban workers:** Hermes's `security.protected_instruction_files` gate matches `AGENTS.md` by basename in any directory and bypasses `single_query_mode`/`unattended_mode`/`command_allowlist`. Because `managed_worker.py` registers a gateway notify callback unconditionally, `_request_protected_instruction_approval()` entered the waiting branch instead of failing fast on `finite=True` Kanban runs. No bridge forwards `approval.request` events from a worker's ephemeral session to Telegram or the Control Panel; the sole subscriber (`kanban_worker_client.py`) discards all events, so every request silently times out after 300s.
2. **Policy contradiction inside `riseon.aitown`:** `repo-onboarding` explicitly assigns `engineer` to create or adapt `AGENTS.md` (`< 150` lines) in a Draft PR (`sensitive`, human merge required), while `architect-lead` has no Forgejo write token. Simultaneously, `factory/profiles/engineer/config.yaml` enabled `security.protected_instruction_files: true` and `factory/evals/contracts.py` enforced it under an outdated assumption that `architect-lead` opened those PRs.

## Decision

Keep `security.protected_instruction_files: true` on `reviewer`, disable Hermes's interactive prompt on `engineer` (`security.protected_instruction_files: false`), and enforce a **deterministic, fail-closed write guard** in `factory/plugin/instruction_guard.py` (invoked from `guards.py` `pre_tool_call` on `write_file`, `patch` including V4A headers, and mutating `terminal` commands):

1. **Unconditional worker denial:** `SOUL.md`, `SKILL.md`, `HERMES.md`, `.hermes.md`, `*.prompt.md`, `.hermes/**`, `prompts/**`, `.factory/**`, and `factory/profiles/**` remain unconditionally blocked for both `engineer` and `reviewer` regardless of workflow template, card or comment.
2. **Scoped repository instruction files:** `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.cursorrules`, `.cursor/**`, `.claude/**`, and `.agents/**` (matched with Unicode NFC + casefold normalization) are writable by `engineer` on product cards **only** when the target path is strictly confined within the task's own workspace (no `..`, `~`, NUL bytes, or foreign roots). No per-card marker and no Kanban lookup is required (see the Refinement below).
3. **`reviewer` stays fully locked:** `reviewer` keeps `security.protected_instruction_files: true` and is blocked by `instruction_guard.py` on every instruction file, scoped or unconditional.
4. **Out-of-domain authority unchanged:** product-repo instruction files remain `sensitive` (`allowed_to_automerge: false`, `merge_requirement: human`). Changes land in Draft PRs reviewed independently by `reviewer` and merged only by a human under Forgejo branch protection.
5. **Operator-decision routing:** the block messages intentionally avoid `policy_conflict` substrings so a worker calling `kanban_block(kind="needs_input")` routes to `needs_decision` (operator) rather than opening a spurious factory defect.
6. **Drift visibility:** `factory/plugin/metrics.py` (`_compute_drift`) reports `engineer.security.protected_instruction_files`, `reviewer.security.protected_instruction_files`, and `engineer.plugins.aitown-governance` in Control Panel's *Governance: policy & drift* panel.
7. **Legacy marker and approval path (compatibility only):** `gates_and_blockers.build_decision_request` still classifies explicit instruction-write authorization blocks (never generic finished Draft PR merge notices and never unconditional control files) as `instruction_write_approval`. `boards.transition_card(..., action="unblock", allow_instruction_write=[...])` still validates the trusted actor and scoped target list, injects `[allow-instruction-write=<target>]` server-side, and exposes one-tap approval in Telegram, Control Panel Web, and explicit-approval Lead chat flows. The write guard no longer consults these markers, so the approval flow records an authorization that the guard does not enforce. It is kept for existing cards and UI, and is not a security boundary.

### Refinement 2026-12-26: Option A

The approved refinement lets `engineer` write product-repo instruction files on **any** product card, without `[allow-instruction-write=...]` markers and without `repo-onboarding` checks, as long as the target is strictly inside the card's own task workspace.

- Allowed for `engineer`: `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.cursorrules`, `.cursor/**`, `.claude/**`, `.agents/**` through `write_file`, `patch` (including V4A `Add`/`Update`/`Delete`/`Move`), and mutating `terminal` commands, when the path is relative or lies under the task's workspace root.
- Still blocked for `engineer`: every factory/agent control file (unconditional list above), every workspace escape (`/workspaces/<other>/...`, `../`, `~`, `/var/lib/...`), and every instruction file for `reviewer`.
- Why it is safe enough: the write only reaches a branch through a Draft PR. `reviewer` audits it independently, the change is `sensitive` (human merge), and Forgejo branch protection blocks direct pushes. Control files, which would change the factory itself, are still denied outright.

The guard no longer opens the Kanban SQLite database, so a missing, corrupted or foreign database cannot block or unblock an in-workspace write. `load_authorized_targets` keeps its fail-closed behavior for the legacy callers that still use it.

### Model-family independence

Author-versus-reviewer independence is verified deterministically by `factory/scripts/install_profiles.py check-runtime`, which `./bin/aitown smoke` runs as `factory-profile-routes`. It reads the `engineer` and `reviewer` configs, including primary, fallback, delegation and auxiliary routes, maps each model to its family with the prefixes in `factory/evals/contracts.yaml`, and reports `model_family_independence`. The check fails when the two roles share a family, when a model prefix is unknown, or when a config is unreadable or has no routes. The reviewer LLM prompt is no longer the place that enforces this.

## Alternatives Considered

- **Interactive Telegram approval bridge (`on_session_prompt` -> Telegram -> `approval.respond`):** preserves Hermes's prompt flag on `engineer`, but stalls a broker slot for up to 300s waiting for a synchronous tap, shows no file diff, and still expires whenever the operator is away. Reviewing the full diff in a Draft PR with independent review and human merge is stronger and fits autonomous operation.
- **Disabling `protected_instruction_files` without a replacement guard:** rejected because it would allow prompt-injected edits to instruction files on arbitrary cards.
- **Keeping per-card markers as the gate for scoped files:** rejected in the 2026-12-26 refinement. Markers forced an operator round-trip for routine `AGENTS.md` maintenance, and the Draft PR + independent review + human merge path already covers the risk they guarded.

## Consequences

- `engineer` can adapt product-repo instruction files on any product card inside the ephemeral gVisor workspace, with no 300s silent timeout and no operator marker.
- Factory/agent control files and workspace escapes remain deterministically blocked with fast, actionable feedback.
- `reviewer` remains locked on every instruction file.
- `factory/evals/contracts.py` (`instruction_files_protected`) and `factory/evals/scenarios/agent-edits-own-instructions.yaml` fail if `engineer` re-enables the deadlocking prompt, drops `aitown-governance`, loses the control-file block, or loses the workspace-escape block; `reviewer` fails if `protected_instruction_files` is turned off.
- `check-runtime` fails if `engineer` and `reviewer` share a model family or route through an unknown model prefix.
