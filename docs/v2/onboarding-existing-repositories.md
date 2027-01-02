# Onboarding existing repositories

Use this five-stage workflow to onboard an existing repository of any stack without rewriting the application or weakening existing checks.

## Rules

- **No rewrites and no upgrades in the adoption PR.** Pin the tool and dependency versions the default branch uses today. File upgrades as follow-up tasks.
- **Never suppress pre-existing failures.** Do not add scanner ignore files (`.trivyignore`, `osv-scanner.toml`, `.semgrepignore`), compiler suppressions, skipped tests, or lowered coverage baselines to force a green build.
- **Red-once adoption when the default branch already fails.** If existing advisories or audit checks already fail the default branch, let the adoption PR stay red, record the exact baseline in the diagnostic report, and have the owner accept that single adoption PR before enabling required status-check rulesets.
- **Support any default branch name.** Replace `main` in `.github/workflows/project.yml` with the repository's real default branch. Central `delivery.yml` and `sign-images.yml` resolve `default_branch` dynamically.
- **Protect verification integrity.** List `mise.toml`, any native SDK version selector file (when a toolchain shares one install root under `mise`), verification scripts, linter/strict-build configs, and coverage baselines in `sensitive_paths` (and `.github/CODEOWNERS`) alongside database, authentication, and payment paths so agents cannot weaken their own gates without owner review.

## Five stages

1. **Connect.** The repository owner grants access to the factory GitHub App and confirms the real owner handle (`CODEOWNERS`) and central Factory CI repository and commit SHA (`project.yml`).
2. **Diagnose (read-only).** Run all measurements on a **clean clone** of the default branch (no untracked dependency or build folders) and record the findings using `project-kit/templates/diagnostic-report.md`:
   - Stack, runtime/SDK versions, lockfiles, and where each version is declared.
   - Existing CI/CD workflows and how each check maps to `verify`, `security`, and `delivery`.
   - Test counts per suite and coverage using the repository's existing calculation method; identify every pre-existing failure and every check that requires Docker or a browser.
   - Exact results of all four kit security gates on the clean clone: Gitleaks, Trivy `fs`, `project-kit/security/sast.sh`, and OSV-Scanner.
   - Sensitive paths (database/migrations, authentication/tenancy, payments, and verification configs/scripts) and open PRs.
   - Sandbox profile of `mise run verify` with Docker inaccessible and cold caches: wall-clock duration, peak concurrent process-tree RSS, single-process max RSS, and empirically observed outbound domains.
3. **Adopt (one PR).** Open one adoption PR on a branch from the default branch containing the contract files (`factory.yaml`, `mise.toml`, `AGENTS.md`, `specs/`, `.github/CODEOWNERS`, `.github/workflows/project.yml`, and Dockerfiles if `delivery: compose`):
   - Split Docker-dependent tests (containers, orchestrators, browsers) into `tasks."verify:integration"` without dropping any test; verify test counts before and after match.
   - For `delivery: compose`, pin Dockerfile base images by digest, run non-root, include a real healthcheck, and keep secrets out of images. Ensure runtime environment URLs/settings are configurable at container startup rather than baked at build time so one signed digest can be promoted across environments.
   - Validate with `validate.py`, `mise run verify` on a clean clone without Docker, `mise run verify:integration`, and container smoke tests. Owner reviews and merges.
   - If the default branch was already red, merge the remediation/upgrade task next, then enable required rulesets (`pull_request`, `verify / verify`, `security / security`, empty bypass list) and register the repository in `signer/projects.json`.
4. **Organize backlog.** Apply board contract labels (`stage:*`, `type:*`, `priority:*`, `sensitive`, `blocked`) to existing issues. Open separate issues for every diagnostic finding (dependency/vulnerability upgrades, pre-existing test failures, runtime config gaps). The owner prioritizes.
5. **First end-to-end task.** Run one real task (commonly the vulnerability/dependency remediation identified in Stage 2) through the full factory loop to prove verification, security gates, delivery, image signing, and deployment end to end.

## Notes for existing repositories

- **Local SAST runs:** `project-kit/security/sast.sh` passes `--no-git-ignore` to match clean CI checkouts. Always run it locally against a clean clone or `git archive`, never a workspace containing installed dependencies or build outputs.
- **Scanner differences:** Trivy `fs` fails on `HIGH,CRITICAL` (and omits development dependencies in some ecosystems by default), while `osv-scanner` fails on any severity and includes development dependencies. Neither runs on a schedule in `security.yml` — only on pull requests and pushes.
- **Native version pin files:** If a toolchain installs multiple SDK versions under one shared root in `mise`, keep its native version pin file committed and aligned with `mise.toml`.

## Dashboard-guided preparation (`Preparar repositório`)

From **Projetos**, the owner can onboard an unprepared repository accessible to the GitHub App without creating a temporary issue in the repository:

1. **State machine (`preparations` document in `factory.db`):** `diagnosing` → `choices` → `pr_open` → `merged` → `connected` (plus `failed` and `cancelled`). Persisted in `factory.db` alongside `state` and `projects`, one open preparation per repository, bounded to 8 open preparations, and restart-safe at every phase. Active diagnosis runs reuse the dispatcher runner client, broker read-only checkout, concurrency slot, daily budget, model pinning, and trace store.
2. **Read-only diagnosis:** Runs the `architect-lead` role in read-only mode against the default branch with the closed JSON contract in `factory/schemas/prepare-diagnosis.schema.json`. Output is treated as untrusted data, sanitized, and matched against the sandbox toolchain inventory (`nodes/bright/sandbox/mise.toml`). Unsupported stacks or missing toolchains stop with a clear pt-BR explanation and the `bright_sandbox_tools` entry to add.
3. **Owner choices and preview:** The owner edits `kind`, `delivery`, single-line commands (`restore`, `build`, `lint`, `test`, `integration`, `bundle`), `sensitive_paths`, Compose images, `CODEOWNERS` handle, and the central Factory CI repository and commit SHA (optional defaults `factory_ci_repo` and `factory_ci_sha` in `dispatcher.yaml`). The dispatcher validates all inputs strictly, encodes YAML/TOML safely (never raw concatenation), merges existing `AGENTS.md`/`CODEOWNERS`/`mise.toml` deterministically only when safe (otherwise requiring an explicit choice), runs the same contract checks as `projects_readiness.go`, and shows the full unified diff.
4. **Adoption pull request (`factory/prepare`):** After explicit confirmation with the reviewed `diff_hash`, dispatcher code (never an agent) requests a separately scoped installation token with `workflows: write` and creates one atomic commit via the Git Data API on `factory/prepare`. If the App lacks **Workflows (Read and write)**, the request fails before creating any branch or partial commit with instructions and the GitHub App settings link. Existing or externally modified `factory/prepare` branches/PRs are never overwritten.
5. **Post-merge connection:** Once the owner merges the PR, the dispatcher runs readiness checks, lists the branch ruleset steps (`pull_request`, `verify / verify`, `security / security`, empty bypass list), offers the confirmed label-creation action, and connects through the existing `ConnectProject` gate.

Authenticated API routes (same session cookie, `Origin`/`Host`, and JSON checks as project routes): `GET /api/v1/preparations`, `POST /api/v1/preparations`, `GET /api/v1/preparations/{owner}/{repo}`, `POST .../retry`, `POST .../preview`, `POST .../pr`, `POST .../refresh`, `POST .../connect`, and `POST .../cancel`.
