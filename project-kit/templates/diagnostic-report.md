# Onboarding Diagnostic Report: `<owner>/<repo>`

## 1. Identification & Baseline
- **Repository:** `<owner>/<repo>` (`private` | `public`)
- **Default branch & baseline SHA:** `<default-branch>` @ `<40-char-sha>`
- **Adoption branch & commits:** `<branch>` (`<count>` local commits, no version upgrades)
- **Open PRs reviewed:** `<list or none>`

## 2. Stack & Version Inventory
| Component | Current version | Declared in |
| --- | --- | --- |
| Runtime / SDK | `<version>` | `<manifest / mise.toml / version file>` |
| Package manager & lockfile | `<tool + lockfile>` | `<path>` |
| Primary frameworks / libraries | `<versions>` | `<path>` |

## 3. Legacy CI/CD -> Factory v2 Mapping
| Legacy check (file / job) | Factory v2 destination | Notes / gaps |
| --- | --- | --- |
| `<legacy workflow / job>` | `verify` / `verify:integration` / `security` / `delivery` / Removed | `<details>` |

## 4. Clean-Clone Security Gate Results
Measured on a clean clone of `<default-branch>@<sha>` with no ignore lists or suppressions:

| Gate | Tool & version | Result (exit code) | Findings summary |
| --- | --- | --- | --- |
| Secret scan | Gitleaks | PASS / FAIL (`<code>`) | `<count>` leaks |
| Filesystem scan | Trivy `fs` (`HIGH,CRITICAL`) | PASS / FAIL (`<code>`) | `<count>` vulns, `<count>` secrets, `<count>` misconfig |
| SAST | Semgrep + pinned catalog (`ERROR`) | PASS / FAIL (`<code>`) | `<count>` findings across `<files>` files |
| Dependency scan | OSV-Scanner | PASS / FAIL (`<code>`) | `<count>` advisories (`<prod>` prod / `<dev>` dev) |
| Native restore audit (if any) | `<tool>` | PASS / FAIL (`<code>`) | `<codes / packages>` |

### Vulnerability Breakdown (No Fixes Applied)
| Ecosystem | Package | Scope (prod / dev) | Severity | Installed | Fixed | Advisory |
| --- | --- | --- | --- | --- | --- | --- |
| `<eco>` | `<pkg>` | `prod` / `dev` | `<sev>` | `<ver>` | `<fixed>` | `<CVE/GHSA>` |

**PR ordering impact:** `<State whether adoption PR will be red on default branch and how ruleset activation is sequenced.>`

## 5. Test & Coverage Baseline
| Suite | Before | `verify` (no Docker) | `verify:integration` (Docker) | Delta |
| --- | ---: | ---: | ---: | --- |
| `<suite>` | `<n>` | `<n>` | `<n>` | `0` |

- **Pre-existing test failures:** `<exact test name, file:line, output, and observed cause, or None>`
- **Coverage (reproducing historical calculation):** `<metric, baseline, measured value, least-covered areas>`
- **Docker-only checks:** `<list containers, orchestrators, browser tests, image scans>`

## 6. Sandbox Resource & Egress Profile (`mise run verify`)
Measured on a clean clone with Docker inaccessible and cold dependency caches:
- **Wall-clock duration:** `<seconds>`
- **Peak concurrent process-tree RSS:** `<MiB>`
- **Max single-process RSS:** `<MiB>`
- **Observed outbound domains (`host:port`):** `<exact list for verify runtime and for tool bootstrap>`

## 7. Delivery, Runtime & Operations
- **Delivery mode:** `compose` | `release` | `package` | `none`
- **Images (if `compose`):** `<name, size, non-root UID, healthcheck, Trivy image scan result, runtime config notes>`
- **Measured runtime memory per service:** `<service -> idle MiB, recommended limit>`
- **Volumes, backups & secrets:** `<persistent volumes, backup cadence, required secret names (never values)>`
- **Migrations & rollback:** `<pre-deploy migration step and digest rollback procedure>`

## 8. Sensitive Paths & Open Owner Decisions
- **Proposed `sensitive_paths`:** `<database, auth/login, payments, mise.toml, verification scripts/baselines>`
- **Owner decisions required:**
  1. `<decision>`
