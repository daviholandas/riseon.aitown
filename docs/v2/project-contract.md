# Factory v2 project contract

The factory runs `mise run verify` from the repository root in the gVisor sandbox and in CI. Keep this task free of Docker dependencies. If the project declares `tasks."verify:integration"`, CI runs it on an Ubuntu runner with Docker. It must pass for the required verify check to pass. Projects without the task skip integration.

## Required files

| Path | Contents |
| --- | --- |
| `factory.yaml` | The project's kind and delivery mode. Optionally list sensitive paths and Compose images. |
| `mise.toml` | Pin tool versions. Define `tasks.verify` to restore dependencies, check the code and run real tests. Failures must exit nonzero. |
| `AGENTS.md` | Short repository instructions covering where to work and how to run verification. |
| `specs/` | Approved feature specs. An index suffices initially. Bugs and small tasks can use the issue's acceptance criteria. |
| `.github/CODEOWNERS` | Owner review rules for CI, scanner configuration and sensitive paths. |
| `.github/workflows/project.yml` | Thin caller for the central verify, security and delivery workflows. |

```yaml
kind: service
delivery: compose
images:
  - name: api
    dockerfile: services/api/Dockerfile
    context: services/api
  - name: worker
    dockerfile: services/worker/Dockerfile
    context: services/worker
sensitive_paths:
  - db/migrations
  - src/auth
  - src/payments
```

`kind` accepts `service`, `web`, `worker`, `cli`, `library`, `mobile`, `desktop` or `static`. List sensitive files or directories such as database, authentication, payment code, and verification controls (`mise.toml`, verification scripts, strict build/lint configs, and coverage baselines). Use literal repository-relative paths with slash separators, ASCII letters, digits, dots, hyphens and underscores.

## Delivery

| Mode | Project supplies | CI result |
| --- | --- | --- |
| `compose` | A root Dockerfile or an `images` list. Pin Dockerfile base images by digest. | Scanned GHCR images and CycloneDX SBOM artifacts on pushes to the default branch and `v*` tags. |
| `release` | `tasks.bundle`, which writes final release assets to `dist/`. | A GitHub Release on a pushed `v*` tag. |
| `package` | `tasks.bundle`, which writes distributable packages to `dist/`. | A workflow artifact on pushes to the default branch and `v*` tags. |
| `none` | Verification. | Verification and security checks. |

Use unique image names with lowercase letters, digits and hyphens. Dockerfiles and contexts must resolve inside the repository. Use `.` for the root context. Without `images`, the root Dockerfile builds from the root context and publishes to `ghcr.io/<owner>/<repo>`. Named images publish under `ghcr.io/<owner>/<repo>/<name>`. The `images` JSON output and `factory-images` artifact map names to digests. `image` returns the reference for single-image delivery. The matching CycloneDX document is in `factory-sbom-<name>`.

Delivery records a digest receipt in the collector job log. The separate
`sign-images.yml` workflow runs in the central Factory CI repository and signs
approved default-branch deliveries with the factory's private key. Projects have
no access to the key. Verify project digests on the deployer against the factory
public key.

Write bundle files directly into `dist/`. Use letters, digits, dots, hyphens and underscores in filenames, starting with a letter or digit. Delivery follows successful verify and security checks on the same push. For `compose`, inject per-environment URLs and settings at runtime rather than baking them at build time so the same signed digest can be promoted across environments.

## Onboard a repository

For existing repositories, follow the five-stage workflow in [Onboarding existing repositories](onboarding-existing-repositories.md) using `project-kit/templates/diagnostic-report.md` and `project-kit/templates/onboarding-issue.md`.

1. Publish `project-kit/workflows/{verify,security,delivery,sign-images}.yml` under `.github/workflows/` in the private `factory-ci` repository. Copy the kit's `schema/`, `security/`, `delivery/` and `signer/` directories to its root and enable Actions access for participating repositories. Preserve the Factory CI project allowlist when syncing code. GitHub.com's `$/` syntax loads those actions from the same commit. [Private workflow sharing](https://docs.github.com/en/actions/how-tos/reuse-automations/share-across-private-repositories) · [Self repository references](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#jobsjob_idstepsuses)
2. Copy `project-kit/workflows/project.yml` to `.github/workflows/` in the project and replace the owner, placeholder SHAs, and default branch name if not `main`.
3. Copy `project-kit/CODEOWNERS` to `.github/CODEOWNERS`. Replace the placeholder with a trusted GitHub user or visible team with write access. Keep the final rules assigned to that owner and add an anchored `/path` rule for each sensitive path (including `mise.toml` and verification scripts/baselines). A final `*` rule also covers the required paths. GitHub gives precedence to the last matching rule and uses the PR's base branch for review. Require code owner approval, a pull request and the `verify / verify` and `security / security` checks in a repository ruleset before allowing agent PRs. Restrict release tag creation. [GitHub CODEOWNERS](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-code-owners)
4. Run `uv run --no-project --script project-kit/schema/validate.py /path/to/project` from the kit repository, then `mise install` and `mise run verify` from the project. Commit supported dependency lockfiles or manifests.

## Sign images

1. Protect the default branches of Factory CI and its source projects. In Factory CI, create the `image-signing` environment, restrict deployments to its default branch and put the encrypted Cosign private key and its password in `FACTORY_COSIGN_KEY` and `FACTORY_COSIGN_PASSWORD` in that environment. Install the public key on the deployer.
2. Add the project's lowercase repository name to the central `signer/projects.json`. Set `workflow_sha` to the pinned reusable workflow commit and `caller_sha256` to the SHA-256 of the reviewed template after substitution. Set `images` to the exact image-name-to-package-suffix map, for example `{"app": ""}` or `{"api": "/api", "worker": "/worker"}`. Add `"public": true` for a public repository; without it only a private one is accepted. `reviewer` (a GitHub login) is optional. Review caller changes before updating the hash.
3. In Factory CI, set `FACTORY_SOURCE_READ_TOKEN` to a fine-grained credential for only the allowed private source repositories with Actions, Contents and Pull requests read access. For each GHCR package, grant Factory CI Write in Manage Actions access so the signing job's built-in token can publish signatures.
4. After the PR is merged, wait for the successful first delivery run on the default branch. Dispatch `sign-images.yml` on the Factory CI default branch with `repository` and `run_id`. The default `verify_only` mode validates the receipt. Dispatch with `verify_only=false` to attach signatures. Dispatch through the UI as a trusted operator or use a fine-grained credential with Actions write limited to Factory CI.

### What the signer requires

Every request needs a successful first-attempt push run of the pinned caller and workflows on the default branch, with the verify, security, image delivery and collector jobs successful, and one delivery receipt for the allowed packages.

The owner approves production in the deploy repository (`CODEOWNERS` of `production/`), so a source PR needs no human review to be signed and reach staging. Without `reviewer`, the signer also requires:

- the commit is the merge of a pull request into the default branch;
- active **rulesets** on that branch require a pull request and the status checks `verify / verify` and `security / security`.

It reads the rules with `GET /repos/{owner}/{repo}/rules/branches/{branch}`, which needs no administration access. Classic branch protection is not read and does not count. If the rules cannot be read, the request is refused. GitHub offers rulesets on private repositories only on paid plans; on a free plan, use `reviewer` or a public repository. The rules are those in force when signing, and the signer cannot see who may bypass them, so keep the bypass list empty.

With `reviewer`, that login must instead have approved the final head of the merged PR before the merge.

Only the central job opens the key. It uses a Cosign signing configuration
with no public services. A signature proves that the factory approved the
digest under its current policy. Preserve the GitHub job logs until signing is
complete. Releases from tags and reruns fall outside this signing policy.

For rotation, the deployer must accept either the old or the new public key
during the overlap. Switch the central signing key, sign the retained rollback
digests with the new key, then remove the old trust. On compromise, stop the
signer and remove trust in the old key immediately. Reconcile running
deployments and re-approve any digest you need to sign with the replacement.

**Revoking a key stops new deploys, not what is already running.** The deployer
verifies a signature when it deploys new content. Releases it already accepted
keep running, and it re-applies them after drift or a failed rollback without
verifying again. After a compromise, replace or remove the affected apps in the
`deploy` repository.

## Coverage and extensions

- For iOS and macOS, set `runner: macos-latest` for verify and delivery and configure Xcode and simulators. Native Windows builds can request `windows-latest`. Hardware or licensed SDKs may require project-specific runners. Keep privileged runners and signing credentials out of untrusted PR jobs.
- Security runs Gitleaks on the checked-out revision's Git history, plus Trivy (`HIGH,CRITICAL` vulnerabilities, secrets, misconfigurations), SAST with the pinned rule catalog (`--no-git-ignore`, run locally against a clean clone), and OSV (all severities including development dependencies). SAST ERROR findings fail CI. OSV reports when it finds no packages. Security runs on pull requests and pushes, not on a schedule; add required ecosystem-specific scanners where coverage is inadequate.
- Package registry publishing, store submission, platform signing, and staging or production promotion need separate workflows. For Compose, pass the signed GHCR digest to the protected deployment process, which owns the environment Compose files, approvals, migrations and rollback.
