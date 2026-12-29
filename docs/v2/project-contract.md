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

`kind` accepts `service`, `web`, `worker`, `cli`, `library`, `mobile`, `desktop` or `static`. List sensitive files or directories such as database, authentication or payment code. Use literal repository-relative paths with slash separators, ASCII letters, digits, dots, hyphens and underscores.

## Delivery

| Mode | Project supplies | CI result |
| --- | --- | --- |
| `compose` | A root Dockerfile or an `images` list. Pin Dockerfile base images by digest. | Scanned GHCR images and CycloneDX SBOM artifacts on pushes to `main` and `v*` tags. |
| `release` | `tasks.bundle`, which writes final release assets to `dist/`. | A GitHub Release on a pushed `v*` tag. |
| `package` | `tasks.bundle`, which writes distributable packages to `dist/`. | A workflow artifact on pushes to `main` and `v*` tags. |
| `none` | Verification. | Verification and security checks. |

Use unique image names with lowercase letters, digits and hyphens. Dockerfiles and contexts must resolve inside the repository. Use `.` for the root context. Without `images`, the root Dockerfile builds from the root context and publishes to `ghcr.io/<owner>/<repo>`. Named images publish under `ghcr.io/<owner>/<repo>/<name>`. The `images` JSON output and `factory-images` artifact map names to digests. `image` returns the reference for single-image delivery. The matching CycloneDX document is in `factory-sbom-<name>`.

Public keyless signing is disabled by default. Enable it with `sign: true` and set `signer` to the pinned reusable workflow reference only after approving disclosure of the repository and build metadata to public Sigstore services. When enabled, delivery signs the digest and publishes a signed CycloneDX attestation. The deployer requires an accepted signature before deploying a project image.

Write bundle files directly into `dist/`. Use letters, digits, dots, hyphens and underscores in filenames, starting with a letter or digit. Delivery follows successful verify and security checks on the same push.

## Onboard a repository

1. Publish `project-kit/workflows/{verify,security,delivery}.yml` under `.github/workflows/` in the private `factory-ci` repository. Copy the kit's `schema/`, `security/` and `delivery/` directories to its root and enable Actions access for participating repositories. GitHub.com's `$/` syntax loads those actions from the same commit. [Private workflow sharing](https://docs.github.com/en/actions/how-tos/reuse-automations/share-across-private-repositories) · [Self repository references](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#jobsjob_idstepsuses)
2. Copy `project-kit/workflows/project.yml` to `.github/workflows/` in the project and replace the owner and placeholder SHAs.
3. Copy `project-kit/CODEOWNERS` to `.github/CODEOWNERS`. Replace the placeholder with a trusted GitHub user or visible team with write access. Keep the final rules assigned to that owner and add an anchored `/path` rule for each sensitive path. A final `*` rule also covers the required paths. GitHub gives precedence to the last matching rule and uses the PR's base branch for review. Require code owner approval and the verify and security checks in the repository ruleset before allowing agent PRs. Restrict release tag creation. [GitHub CODEOWNERS](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-code-owners)
4. Run `uv run --no-project --script project-kit/schema/validate.py /path/to/project` from the kit repository, then `mise install` and `mise run verify` from the project. Commit supported dependency lockfiles or manifests.

## Coverage and extensions

- For iOS and macOS, set `runner: macos-latest` for verify and delivery and configure Xcode and simulators. Native Windows builds can request `windows-latest`. Hardware or licensed SDKs may require project-specific runners. Keep privileged runners and signing credentials out of untrusted PR jobs.
- Security runs Gitleaks on the checked-out revision's Git history, plus Trivy, SAST with the pinned rule catalog, and OSV. SAST ERROR findings fail CI. OSV reports when it finds no packages. Add required ecosystem-specific scanners where coverage is inadequate.
- Package registry publishing, store submission, platform signing, and staging or production promotion need separate workflows. For Compose, pass the signed GHCR digest to the protected deployment process, which owns the environment Compose files, approvals, migrations and rollback.
