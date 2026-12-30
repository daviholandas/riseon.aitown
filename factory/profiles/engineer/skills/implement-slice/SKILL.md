---
name: implement-slice
description: Implement an issue in small tested slices and verify with mise run verify.
version: 2.0.0
---

# Implement in Tested Slices

1. **Check the contract first.** For `type:feature`, verify an approved spec exists in `specs/<slug>.md`; if missing, set `blocked: true` and explain. For `type:bug`, `type:improvement`, `type:tech-debt`, and `type:security`, follow the issue's acceptance criteria.
2. **Slice vertically.** Break the work into the smallest working increments that keep the codebase buildable and green at each step.
3. **Test first (red -> green).** Add or update focused unit/behavior tests for each acceptance criterion before or alongside the implementation. Never delete, skip, or loosen existing tests or linters.
4. **Stay inside boundaries.** Never touch `.github/`, `factory.yaml`, or `CODEOWNERS`. Never run `git push` or `gh`. Keep changes minimal and stack-idiomatic per `AGENTS.md`.
5. **Verify before finishing.** Run `mise run verify` from the repository root and record the exact command and pass/fail result in `tests_run`. Fix any failure you introduced before returning.
6. **Report honest risks.** Note any database, login/auth, payment, or unverified integration-test areas in `risks` without claiming unrun checks passed.
