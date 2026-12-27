---
name: factory-triage
description: "Read-only diagnosis playbook for riseon.aitown Factory defects and stalls. Maps symptoms across the 4 Factory failure planes (Sandbox/Broker/Egress, Governance/Kanban/Installer, Credential Gateway/Hermes, CI/Delivery/GitOps) using the read-only `aitown housekeeper ... --local` commands."
---

# Factory Triage (Read-Only)

Use this skill first whenever investigating a Factory defect card (`DF — …`), stalled product card, or degraded Hub/Spoke probe.

## Read-Only Evidence Commands

Never invoke `sudo`, `ssh`, or `docker`, and do not mutate anything while triaging. Gather evidence strictly through:
- `aitown housekeeper status --local --json` — Hub/Spoke probes and non-running containers.
- `aitown housekeeper defects --local --json` — open Factory Kanban defect cards (pass `--all` for closed cards).
- `aitown housekeeper logs <aitown-container> --local --tail 80` — redacted logs (`1..200` lines).
- `aitown housekeeper inspect boards --local`, `inspect cards <board> [all] --local`, `inspect card <board> <id> --local` — any Kanban board, with comments, runs and events.
- `aitown housekeeper inspect hermes-status --local` — deployed revision, profiles, active board, workspaces.
- `aitown housekeeper inspect spoke-k8s apps|renovate|pods <ns>|events <ns> --local`, `inspect spoke-forge repos|pulls [owner/repo] --local`, `inspect spoke-ci --local` — Argo CD, Renovate, workloads, Forgejo and Woodpecker.

## The 4 Factory Failure Planes

| Plane | Primary Files | Containers / Logs to Check | Common Symptoms |
|---|---|---|---|
| **1. Sandbox / Broker / Egress** | `factory/sandbox/__init__.py`, `internal/sandboxbroker/`, `hub/images/sandbox-base/`, `hub/sandbox/egress-allowlist.yaml` | `aitown-sandbox-broker`, `aitown-sandbox-egress-proxy` | `unsafe workdir`, missing `aitown/sandbox-base:1.0.0`, read-only `/toolchains` write errors, blocked NuGet/npm/mise/OCSP hosts, proxy OOM |
| **2. Governance / Kanban / Installer** | `factory/plugin/`, `factory/scripts/install_profiles.py`, `factory/config/`, `factory/profiles/` | `aitown-hermes` | Stuck card transitions, `meso_loop.py` CI polling bugs, profile/plugin drift, `install_profiles.py check` failures, missing CLI helpers in `SKILL.md` |
| **3. Credential Gateway / Hermes Egress** | `hub/credential-gateway/routes.yaml`, `internal/credgateway/`, `hub/hermes/egress-allowlist.yaml`, `internal/secrets/gateway.go` | `aitown-credential-gateway`, `aitown-hermes-egress-proxy`, `aitown-hermes` | HTTP 401/403/502 on LLM/Telegram/Woodpecker/Firecrawl, `provenance` rejections, blocked OAuth hosts, `tea` login failures |
| **4. CI / Delivery / GitOps** | `templates/pipelines/woodpecker/`, `internal/provision/gitops_publish.go`, `spoke/clusters/main/` | `aitown-hermes` + `status --local` (`spoke-forgejo`, `spoke-argocd`, `spoke-grafana`) | Promotion PR skipped on retry, GitOps republish wiping private product overlays, Kyverno image-signing denials, Renovate PSA rejections |

## Repository Not Activated (`ci_repo_not_activated`)

A PR carrying `.woodpecker/*.yaml` that returns `checks: []` means the repository is not activated in Woodpecker. The plugin records it as a `DF — ` card with `Categoria: needs_capability` and `Responsável: operator`. It is not a code bug: do not open a PR for it. The operator activates the repository (or uses the `woodpecker-activate` credential-gateway route where it is deployed) and then concludes the defect card.

## Container Runtime Requirement (`toolchain:docker@…`)

An engineer block naming `toolchain:docker@…` (or `podman`, `dind`, `testcontainers`) means an acceptance criterion needs a container runtime, for example an Aspire AppHost smoke with Keycloak/Ollama containers. Docker is never installed in the sandbox and the `ci` namespace runs zero DinD, so this is not a platform capability gap: the plugin escalates the card as an operator decision (`needs_decision:container_runtime`) and opens no defect card. A `DF — ` card with that cause, created before this routing existed, can be concluded without side effects: the product card stays blocked until the operator decides how the evidence is produced (`ci_integration` with Woodpecker `services:`, or a smoke run in an authorized environment). Do not open a PR for it.

## 24/7 Defect Watcher

The Hub bot polls open defects and containers (read-only, every `2m` by default) and alerts once per new defect or stopped container. With `/autowork on` it also starts one PR-only `/work` for an eligible new defect, so a `housekeeper/*` branch or PR may already exist for the card: check before opening another. Cards with `Responsável: operator`, `Categoria: needs_credential`, or without either line are never auto-started.

## Release Delivery and Tiers

After a PR is merged, the Hub bot delivers `origin/main` by itself (`/autoapply`, on by default on the Hub): Tiers 0/A/B/C auto-apply, and Tier D automatically sends the 1-tap Approver Bot prompt. Each commit is handled once, so a merged but undelivered change may already have been denied, expired or failed: check `/apply` before assuming the watcher will retry.
- **Tier D (1 tap):** includes all `spoke/**` except `spoke/tests/*`, plus `internal/secrets/*` and `cmd/aitown/secrets_*.go`. Spoke changes are published through GitOps and Argo CD is hard refreshed immediately.
- **Tier E (workstation only):** `secrets/*` except `examples/`, `.sops.yaml`, Headscale config/ACL, `hub/credential-gateway/routes.yaml`, `terraform/*`, `bootstrap/*`, host Ansible, unallowlisted `hub/*` and unrecognized paths.

## Triage Checklist

1. Correlate the defect card (`last_failure_error` + recent comments) with the failing container logs.
2. Check if the root cause is a **repository bug** (code/config fix -> `factory-fix-and-verify`) or a **live operational incident** (stopped container, missing image, disk full -> `hub-incident-recovery`).
3. Narrow down to the minimal root-cause file(s) before editing anything; avoid sweeping refactors. Do not add cosmetic or unrelated comment edits to Tier E files unless the fix strictly requires them: one such line blocks delivery of the whole release.
