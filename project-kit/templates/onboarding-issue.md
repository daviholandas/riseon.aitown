# Onboard `<owner>/<repo>` to Factory v2

<!--
Board contract labels (apply exactly one `stage:` and one `type:`):
- Stage: `stage:backlog` (moves to `stage:ready` only after owner approval because `sensitive` is set; full flow uses `stage:backlog`, `stage:refining`, `stage:ready`, `stage:in-progress`, `stage:review`, `stage:pull-request`, `stage:staging`, `stage:done`)
- Type: `type:improvement`
- Priority: `priority:high`
- Flags: `sensitive` (touches CI, CODEOWNERS, auth/database/payment boundaries); add `blocked` while waiting on owner decisions
-->

## Summary
Onboard `<owner>/<repo>` to the Factory v2 project contract without rewriting the application, upgrading dependencies, or suppressing pre-existing failures.

## Five-Stage Checklist

- [ ] **1. Connect** — Owner grants repository access to the factory GitHub App and confirms the CODEOWNERS handle and Factory CI workflow SHA.
- [ ] **2. Diagnose (read-only)** — Produce the clean-clone diagnostic report (`project-kit/templates/diagnostic-report.md`) covering stack/versions, legacy CI/CD mapping, security gates, test/coverage baseline, sensitive paths, open PRs, and sandbox memory/time/egress profile.
- [ ] **3. Adopt (one PR)** — Open one adoption PR adding `factory.yaml`, `mise.toml`, `AGENTS.md`, `specs/`, `.github/CODEOWNERS`, `.github/workflows/project.yml`, and Dockerfiles (if `compose`), with `mise.toml` and verification scripts/baselines in `sensitive_paths`. Owner reviews and merges.
- [ ] **4. Organize backlog** — Label existing issues with board contract labels (`stage:*`, `type:*`, `priority:*`, `sensitive`, `blocked`), file separate issues for diagnostic findings (dependency upgrades, pre-existing failures, runtime config gaps), and have the owner prioritize.
- [ ] **5. First end-to-end task** — Complete one real task through the full factory loop (verify, security, delivery, signing, deploy) and enable required status-check rulesets once gates are green.

## Guardrails
- No dependency or runtime upgrades in the adoption PR.
- No scanner ignore lists, compiler suppressions, skipped tests, or lowered baselines.
- Default branch name (`<default-branch>`) preserved everywhere.
- All tests accounted for (count before == count after across `verify` and `verify:integration`).

## Artifacts & Owner Decisions
- **Diagnostic report:** `<link or path>`
- **Adoption PR:** `<link>`
- **Pending owner decisions:** `<list or None>`
