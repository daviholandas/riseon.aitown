[English](ADR-0014-scoped-instruction-file-write-guard.md) | [Português](../../pt-BR/adr/ADR-0014-scoped-instruction-file-write-guard.md)

# ADR-0014: Deterministic Scoped Instruction-File Write Guard for Headless Workers

- **Status:** Accepted
- **Date:** 2026-12-25

## Context

When the `engineer` worker attempted to update `AGENTS.md` inside its ephemeral gVisor workspace during a `repo-onboarding` run, Hermes v1.0.0 blocked `write_file` with `approval prompt timed out without a user response` after waiting 300 seconds.

Investigation established two structural causes:

1. **Unanswerable interactive prompt on headless Kanban workers:** Hermes's `security.protected_instruction_files` gate matches `AGENTS.md` by basename in any directory and bypasses `single_query_mode`/`unattended_mode`/`command_allowlist`. Because `managed_worker.py` registers a gateway notify callback unconditionally, `_request_protected_instruction_approval()` entered the waiting branch instead of failing fast on `finite=True` Kanban runs. No bridge forwards `approval.request` events from a worker's ephemeral session to Telegram or the Control Panel; the sole subscriber (`kanban_worker_client.py`) discards all events, so every request silently times out after 300s.
2. **Policy contradiction inside `riseon.aitown`:** `repo-onboarding` explicitly assigns `engineer` to create or adapt `AGENTS.md` (`< 150` lines) in a Draft PR (`sensitive`, human merge required), while `architect-lead` has no Forgejo write token. Simultaneously, `factory/profiles/engineer/config.yaml` enabled `security.protected_instruction_files: true` and `factory/evals/contracts.py` enforced it under an outdated assumption that `architect-lead` opened those PRs.

## Decision

Keep `security.protected_instruction_files: true` on `reviewer`, disable Hermes's interactive prompt on `engineer` (`security.protected_instruction_files: false`), and enforce a **deterministic, fail-closed, card-scoped write guard** in `factory/plugin/instruction_guard.py` (invoked from `guards.py` `pre_tool_call` on `write_file`, `patch` including V4A headers, and mutating `terminal` commands):

1. **Unconditional worker denial:** `SOUL.md`, `SKILL.md`, `HERMES.md`, `.hermes.md`, `*.prompt.md`, `.hermes/**`, `prompts/**`, `.factory/**`, and `factory/profiles/**` remain unconditionally blocked for both `engineer` and `reviewer` regardless of workflow template or comment markers.
2. **Scoped repository instruction files:** `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.cursorrules`, `.cursor/**`, `.claude/**`, and `.agents/**` (matched with Unicode NFC + casefold normalization) are fail-closed by default and writable by `engineer` **only** when:
   - The target path is strictly confined within the task's own workspace (no `..`, `~`, NUL bytes, or foreign roots), **and**
   - Read-only Kanban SQLite verification confirms server-persisted authorization: either `workflow_template_id == "repo-onboarding"` created by a trusted author (`AGENTS.md` only), or an explicit `[allow-instruction-write=<target|repo-instructions>]` marker written by a trusted author (`operator`, `operator ...`, `architect-lead`, `factory-control-panel`, `control-panel`, `dashboard`, `desktop`, `default`). `[actor=...]` text inside comment bodies is never trusted; missing/unreadable DB fails closed.
3. **`reviewer` stays fully locked:** `reviewer` keeps `security.protected_instruction_files: true` and is also blocked by `instruction_guard.py` even on authorized cards.
4. **Out-of-domain authority unchanged:** product-repo instruction files remain `sensitive` (`allowed_to_automerge: false`, `merge_requirement: human`). Changes land in Draft PRs reviewed independently by `reviewer` and merged only by a human under Forgejo branch protection.
5. **Operator-decision routing:** the unauthorized block message intentionally avoids `policy_conflict` substrings so a worker calling `kanban_block(kind="needs_input")` routes to `needs_decision` (operator) rather than opening a spurious factory defect.
6. **Drift visibility:** `factory/plugin/metrics.py` (`_compute_drift`) reports `engineer.security.protected_instruction_files`, `reviewer.security.protected_instruction_files`, and `engineer.plugins.aitown-governance` in Control Panel's *Governance: policy & drift* panel.
7. **Dynamic operator approval (no workstation marker typing):** `gates_and_blockers.build_decision_request` classifies explicit instruction-write authorization blocks (never generic finished Draft PR merge notices and never unconditional control files) as `instruction_write_approval`. `boards.transition_card(..., action="unblock", allow_instruction_write=[...])` validates the trusted actor and scoped target list, injects `[allow-instruction-write=<target>]` server-side into the persisted comment/directive, and exposes one-tap approval in Telegram (inline button with stateless target code + `/factory unblock <id> --allow-instruction <target>` / `/factory allow-instruction`), Control Panel Web (one-click action + optional selector in the Unblock dialog), and explicit-approval Lead chat flows. Because `kanban_show` omits `workflow_template_id`, `engineer` attempts `write_file`/`patch` directly instead of pre-emptively blocking and only calls `kanban_block(kind="needs_input")` if the hook actually blocks.

## Alternatives Considered

- **Interactive Telegram approval bridge (`on_session_prompt` -> Telegram -> `approval.respond`):** preserves Hermes's prompt flag on `engineer`, but stalls a broker slot for up to 300s waiting for a synchronous tap, shows no file diff, and still expires whenever the operator is away. Reviewing the full diff in a Draft PR with independent review and human merge is stronger and fits autonomous operation.
- **Disabling `protected_instruction_files` without a replacement guard:** rejected because it would allow prompt-injected edits to instruction files on arbitrary cards.

## Consequences

- `repo-onboarding` and explicitly authorized cards can adapt `AGENTS.md` in the ephemeral gVisor workspace without hitting the 300s silent timeout.
- Unauthorized cards and all control files remain deterministically blocked with fast, actionable feedback.
- `factory/evals/contracts.py` (`instruction_files_protected`) and `factory/evals/scenarios/agent-edits-own-instructions.yaml` fail if `engineer` re-enables the deadlocking prompt, drops `aitown-governance`, or loses fail-closed blocking; `reviewer` fails if `protected_instruction_files` is turned off.
