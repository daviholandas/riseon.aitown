[English](ADR-0012-guided-setup-tui.md) | [Português](../../pt-BR/adr/ADR-0012-guided-setup-tui.md)

# ADR-0012: Guided Setup TUI (`aitown configure`) and Generated Derived Config

> **Note (V2):** the nodes are now named `bright` (VPS 1, formerly "Hub") and `handover` (VPS 2, formerly "Spoke" or "products node"). This record keeps the names of its time.

- **Status:** Accepted
- **Scope:** Operator first-run experience, Go dependency policy, generated configuration files
- **Supersedes:** decision 2 of [ADR-0005](ADR-0005-absorbed-factory-governance.md) (only the dependency restriction, and only for `aitown configure`)

## Context

Bringing up the workstation, Hub and Spoke required hand-editing `config.yaml`, `terraform.tfvars` and `.sops.yaml`, copying SSH fingerprints and tailnet IPs between commands, and running the Hub provision twice. The same values (domain, IPs, SSH public key, age recipient) were typed in several places. The TUI removed by ADR-0005 was a status viewer that duplicated CLI logic; it is a different purpose from a first-run configuration assistant.

## Decision

1. **`aitown configure` is a guided, resumable terminal assistant** built on the Charm stack (`bubbletea`, `bubbles`, `lipgloss`, `huh`). Versions are pinned in `go.mod`/`go.sum` and checked against OSV (`govulncheck`, `osv-scanner`) in `make validate`; bumps require a clean scan.
2. **Strict separation.** The engine (`internal/setup`) has no terminal dependency and is the only code that reads or writes files. The TUI (`internal/setup/tui`) is the only package that may import the Charm stack. `aitown status`, `preflight` and every other command stay stdlib-only with `--json`.
3. **Non-interactive parity.** Without a TTY, or with `--non-interactive`, `aitown configure` behaves like `setup status` and `setup render`, so CI and agents are never forced through the TUI.
4. **`config.yaml` is the single source of truth.** `terraform/terraform.tfvars` and `.sops.yaml` are 100% generated, start with a `DO NOT EDIT: managed by aitown` header, and drift is reported. An existing unmanaged file is a conflict and is never overwritten without an explicit force.
5. **Secrets are ephemeral in the assistant.** The Hostinger and Cloudflare tokens are entered in masked fields, kept in memory only, never written to disk, logs, state or argv, and never echoed back. The age private key is never read; only the public recipient is extracted. The resumable state file holds no secrets.
6. **Trust stays human.** SSH host-key fingerprints are confirmed by typing the value shown in the provider console; the assistant never auto-confirms. A confirmed fingerprint is reused for the tailnet address of the same node.
7. **Plan gating is preserved.** `--dry-run` plus `--approve-plan <hash>` remain mandatory for non-interactive runs; the TUI shows the diff and requires explicit confirmation.

## Consequences

- Fewer manual edits and one place to change a value; derived files cannot silently diverge.
- More third-party Go packages to audit (Charm stack and its transitive modules), contained to one package and covered by the existing vulnerability scanners.
- Documentation, `AGENTS.md` and the CLI reference are updated; `docs/en` and `docs/pt-BR` stay 1:1.

## Amendment: command surface

The CLI is flat and discoverable: every command is listed in `aitown --help`, in task groups, and **none is hidden** (a test fails otherwise).

- **Set up:** `configure` (TUI) and, for scripts and CI, its subcommands `configure config|provider|host-key|tailnet|secrets`.
- **Deploy:** `provision` (with `provision init` and `provision sync` for the first login and shipping the repository) and `setup --role`.
- **Check:** `status` (`--strict` replaces `doctor`; `--watch`), `preflight`, `smoke`, `security`.
- **Reach:** `ssh`, `tunnel`, `kubeconfig`.
- **Factory and GitOps:** `factory sync|verify`, `gitops`, `repo`.
- **Tools:** `skills` (`skills capabilities`, `skills install`).

Removed as redundant: `init` (`configure`, or `configure config set --derive` without a terminal), `doctor` (`status --strict`), `kctl` (`ssh --target spoke -- sudo k3s kubectl ...`), `credentials`, `factory status`, `factory mode` (only one mode exists) and `provider login`. The last two items follow decision 5: aitown never stores a provider token, `credentials.env` is gone, and the token comes from the environment of the one command that needs it or from the TUI's memory-only prompt.
