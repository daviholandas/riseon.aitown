# Software Factory Governance (`docs/en/software-factory.md`)

> **[English](software-factory.md) | [Português (BR)](../pt-BR/software-factory.md)**

Historically maintained in a separate repository, the **AI Town GitSecOps Software Factory** now lives natively under `factory/` inside `riseon.aitown`.

## Layout (`factory/`)

- `factory/config/`: Fleet configuration (`home.yaml`, `execution.yaml`, `profiles.yaml`, `plugins.yaml`, `config-policy/architect-lead.yaml`, `hindsight/`).
- `factory/profiles/`: Three distinct Hermes agent personas with disjoint model families for independent review:
  - `architect-lead` (orchestration, planning, gate creation, Telegram/Desktop Control Tower; read-only on repos)
  - `engineer` (implementation, unit tests, lint, PR author; isolated sandbox)
  - `reviewer` (cold-diff + security audit on same Kanban card; strictly read-only)
- **Pinned Hermes Plugins (`factory/config/plugins.yaml`) & Native Memory:** Eight pinned plugins (`aitown-governance`, `aitown-sandbox`, `advanced-delegation`, `hermes-security`, `security-guidance`, `quota`, `tokeneconomizer`, `google`) paired with native `hindsight` episodic memory (read-write on `architect-lead`, read-only on workers). **Zero external coding agent CLIs** (`claude-code`, `codex`, etc.) are installed on the Hub.
- `factory/plugin/`: Backend governance engine (`boards.py`, `decisions.py`, `gates_and_blockers.py`, `meso_loop.py`, `metrics.py`, `policy/engine.py`, `project_contract.py`, `dashboard/plugin_api.py`, `desktop/plugin.js`, `tools.py`).
- `factory/plugin/forge/`: Pluggable Forge & CI adapter supporting **`ForgejoClient` + Woodpecker CI** (default) and optional **`GitHubClient`** (`AITOWN_FORGE_PROVIDER=forgejo|github`).
- `factory/sandbox/`: `RiskRoutedSandboxProvider` (`aitown-sandbox`) switching transparently between Hub gVisor containers (`aitown-docker-gvisor`) and Spoke K3s Pods (`aitown-k8s-sandbox`).
- `factory/scripts/install_profiles.py`: Deterministic idempotent installer & drift verifier, wrapped by `aitown factory sync` and `aitown factory verify`.

## Risk Routing & GitSecOps Delivery Tracks

Configured in `factory/config/execution.yaml` (`sandbox_mode: risk`):
- `routine` & `feature` slices execute inside Hub **gVisor (`docker-gvisor`)** via `sandbox-broker`.
- `sensitive` & `infra` slices (auth, migrations, lockfiles, `.github/`, Terraform/Ansible/K8s manifests) automatically escalate into Spoke **K3s `sandbox`** Pods (`PSA restricted`).
- Container promotions use `templates/pipelines/woodpecker/container-delivery.woodpecker.yaml`, enforcing `gitleaks`, `trivy` FS & CycloneDX SBOM/CVE gates, and rootless Buildah `--digestfile` pushes to Forgejo Registry before Argo CD reconciliation.

Toggle execution modes safely from CLI:
```bash
./bin/aitown factory status
./bin/aitown factory mode risk    # or docker-gvisor | k8s
```

### Google Gemini Plugin Authentication (`google`)

- **Google AI Ultra (OAuth PKCE + DPoP):** Credentials are device-bound—never copy auth files from a workstation. Enroll directly inside the Hub `hermes` container over SSH port forwarding (`hermes model` -> Google AI Ultra).
- **Gemini API Key:** Stream `GOOGLE_API_KEY` into the Hub `hermes` runtime via SOPS+age (`secrets/examples/hermes-runtime.example.yaml`).
