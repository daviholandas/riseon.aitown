// Package agents exposes machine-readable CLI capabilities and embedded operator skills.
package agents

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// CommandCapability describes one agent-callable aitown CLI operation.
type CommandCapability struct {
	Command     string `json:"command"`
	Target      string `json:"target"` // workstation | hub | spoke | all
	Mutates     bool   `json:"mutates"`
	PlanGated   bool   `json:"plan_gated"`
	Description string `json:"description"`
}

// Manifest is the machine-readable capability index returned by `aitown skills capabilities --json`.
type Manifest struct {
	SchemaVersion int                 `json:"schema_version"`
	Architecture  string              `json:"architecture"`
	Capabilities  []CommandCapability `json:"capabilities"`
	Skills        []string            `json:"skills"`
}

// BuildManifest constructs the public CLI capability catalog and embedded skill list.
func BuildManifest(skillsFS fs.FS) Manifest {
	var skillNames []string
	if skillsFS != nil {
		_ = fs.WalkDir(skillsFS, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if filepath.Base(p) == "SKILL.md" {
				dir := filepath.Base(filepath.Dir(p))
				if dir != "." && dir != "" {
					skillNames = append(skillNames, dir)
				}
			}
			return nil
		})
	}
	sort.Strings(skillNames)

	return Manifest{
		SchemaVersion: 1,
		Architecture:  "dual-vps-hub-spoke",
		Skills:        skillNames,
		Capabilities: []CommandCapability{
			{Command: "aitown release next [--gitops-repo URL] [--cloudflared]", Target: "workstation", Mutates: false, PlanGated: false, Description: "Universal multi-agent state machine entry point: inspects local workstation, secrets, deployment state and backup drill evidence, returning the single next step and required actor (`agent`, `operator_terminal`, or `human_approval`)"},
			{Command: "aitown configure", Target: "workstation", Mutates: true, PlanGated: false, Description: "Guided TUI (or `configure status --json` without a terminal) for workstation, provider, DNS, Hub, tailnet, Spoke and SSH lockdown; API tokens stay in memory and are never written to disk; the commands below are the same steps for scripts and CI"},
			{Command: "aitown configure config show|get|set", Target: "workstation", Mutates: true, PlanGated: false, Description: "Show or change config.yaml values by dotted key (hub.host, provider.hub_vps_id, ...); writes only when the result validates"},
			{Command: "aitown configure provider vps", Target: "workstation", Mutates: false, PlanGated: false, Description: "List the provider account's VPS (id, name, state, plan, IPv4) using $HOSTINGER_API_TOKEN from the environment; the token is never printed or stored"},
			{Command: "aitown configure provider sync [--dry-run]", Target: "workstation", Mutates: true, PlanGated: false, Description: "Fill provider.hub_vps_id/spoke_vps_id and the bootstrap IPs in config.yaml from the account; ids already in the config pin each role, ambiguity is an error, nodes already on the tailnet keep their host"},
			{Command: "aitown preflight", Target: "workstation", Mutates: false, PlanGated: false, Description: "Verify local tools, SSH key, and Hub/Spoke configuration"},
			{Command: "aitown configure host-key trust", Target: "workstation", Mutates: true, PlanGated: false, Description: "Verify out-of-band SHA256 host key and update known_hosts"},
			{Command: "aitown gitops publish --repo-url <url> [--create-private] [--cloudflared[=false]] [--dry-run]", Target: "workstation", Mutates: true, PlanGated: false, Description: "Render Spoke policies/manifests with real domain and push to private GitOps overlay repository in a temporary directory without touching local repo; --cloudflared runs the Cloudflare Tunnel (omitted keeps the published choice)"},
			{Command: "aitown configure secrets init [--bootstrap] [--cloudflared]", Target: "workstation", Mutates: true, PlanGated: false, Description: "Interactive TTY-only wizard that fetches signed Hub Images digests, collects minimal external credentials, derives S3 Restic prefixes, and encrypts hub-core + wave-1 SOPS profiles in memory"},
			{Command: "aitown configure secrets prepare [--stdin] [--bootstrap]", Target: "workstation", Mutates: true, PlanGated: false, Description: "Preview missing secret inputs or batch-encrypt profiles from private JSON on stdin"},
			{Command: "aitown configure secrets bootstrap-forgejo [--via-ssh-port-forward]", Target: "all", Mutates: true, PlanGated: false, Description: "Provision the 4 segregated Forgejo bot accounts/tokens and Woodpecker OAuth2 app via Forgejo API, prompt once on TTY for GitHub Renovate token, and encrypt wave-2 SOPS profiles"},
			{Command: "aitown configure secrets bootstrap-housekeeper-ops", Target: "all", Mutates: true, PlanGated: false, Description: "Mint a bounded least-privilege housekeeper-ops token over SSH and encrypt it (with the K3s CA) into the optional hub-housekeeper-spoke-ops SOPS profile; rerun to rotate"},
			{Command: "aitown configure secrets bootstrap-observer", Target: "all", Mutates: true, PlanGated: false, Description: "Mint a bounded hermes-observer token and the query-only vmauth token over SSH and encrypt them (with the K3s CA) into the hub-credential-gateway and spoke-vmauth SOPS profiles; rerun to rotate"},
			{Command: "aitown configure integrations github [--app-id ID] [--private-key-file PATH | --private-key-stdin] [--installation-account LOGIN | --installation-id ID] [--non-interactive] [--open-browser]", Target: "workstation", Mutates: true, PlanGated: false, Description: "Guided local wizard (prompts for the numeric App id and private key file path; --json/--non-interactive for scripts) that verifies a dedicated GitHub App against api.github.com with a short-lived App JWT (read-only metadata calls), lists installations so the operator picks an account instead of typing an installation id, requires an active installation limited to selected repositories with Contents: read or write (other grants only warn; the gateway always reduces tokens to Contents: read), and encrypts the App id, installation id and key (base64 PEM) plus the Forgejo import org/token into the hub-credential-gateway SOPS profile; no repository list is stored (GitHub authorizes repositories); erases the legacy repository allowlist and obsolete PAT; reports hub_apply_pending but never applies, deploys or migrates; key files must be regular, owned, mode 0600, no symlink, at most 64 KiB; the key is never accepted as an argument"},
			{Command: "aitown configure secrets bootstrap-import --github-app-id ID --github-installation-id ID --private-key-stdin", Target: "workstation", Mutates: true, PlanGated: false, Description: "Headless equivalent of `configure integrations github` for scripts that already know the numeric ids: encrypts the GitHub App (RSA private key PEM from stdin) without contacting GitHub; --github-repo and --token-stdin are obsolete and rejected; erases the legacy repository allowlist and obsolete PAT key; reports hub_apply_pending, never applies, deploys or migrates"},
			{Command: "aitown provision init --target hub|spoke", Target: "all", Mutates: true, PlanGated: false, Description: "Create the non-root admin user and harden SSH on a fresh VPS; then sets <target>.ssh_user to that user in config.yaml"},
			{Command: "aitown provision sync --target hub|spoke|all", Target: "all", Mutates: true, PlanGated: false, Description: "Ship the committed tree (git archive) to /opt/aitown on Hub/Spoke over SSH"},
			{Command: "aitown configure tailnet join --target hub|spoke|workstation", Target: "all", Mutates: true, PlanGated: false, Description: "Enroll a node in Headscale with a single-use tagged pre-auth key passed on stdin; records the node's tailnet IPv4 in config.yaml"},
			{Command: "aitown configure tailnet switch", Target: "workstation", Mutates: true, PlanGated: false, Description: "Point hub.host and spoke.host at their Headscale names once both nodes and the workstation are on the tailnet and the names resolve to the recorded IPs"},
			{Command: "aitown configure plan|apply|resume|verify", Target: "all", Mutates: true, PlanGated: true, Description: "Generate SHA-256 deployment plan, apply or resume existing-VPS convergence upon explicit --approve-plan, and verify live security and service health"},
			{Command: "aitown setup --role hub|spoke", Target: "all", Mutates: true, PlanGated: true, Description: "Converge Hub (Docker/gVisor) or Spoke (K3s/ArgoCD) locally via SHA256 plan approval"},
			{Command: "aitown provision --target hub|spoke|all", Target: "all", Mutates: true, PlanGated: true, Description: "Orchestrate Hub and Spoke provisioning from workstation over SSH"},
			{Command: "aitown configure secrets apply --target hub|spoke|all", Target: "all", Mutates: true, PlanGated: false, Description: "Stream SOPS+age secrets to Hub/Spoke without uploading age key"},
			{Command: "aitown security audit --static", Target: "workstation", Mutates: false, PlanGated: false, Description: "Run static security invariants audit across Hub, Spoke, Ansible, and Factory"},
			{Command: "aitown security lockdown-ssh --target all", Target: "all", Mutates: true, PlanGated: true, Description: "Disable public port 22 SSH across Hub and Spoke under a separate SHA-256 plan and 120s host rollback timer"},
			{Command: "aitown release check", Target: "all", Mutates: true, PlanGated: false, Description: "Verify static/runtime audits, smoke probes, persistent Tailnet SSH lockdown, and recent gVisor worker proof; a passing check records lockdown completion in local setup state (no remote change)"},
			{Command: "aitown release drill [--target hub|spoke|all]", Target: "all", Mutates: true, PlanGated: false, Description: "Trigger initial backups and run non-destructive SQLite restore drills over private SSH, recording drill evidence"},
			{Command: "aitown smoke", Target: "all", Mutates: false, PlanGated: false, Description: "Run end-to-end Hub and Spoke verification probes"},
			{Command: "aitown status [--strict] [--watch]", Target: "all", Mutates: false, PlanGated: false, Description: "Show Hub, Spoke, and Software Factory health table; --strict exits non-zero when a critical check is degraded"},
			{Command: "aitown tunnel", Target: "all", Mutates: false, PlanGated: false, Description: "Open authenticated SSH port-forwards to private Hub and Spoke dashboards"},
			{Command: "aitown repo harden", Target: "workstation", Mutates: true, PlanGated: false, Description: "Apply Forgejo or GitHub branch protection rules"},
			{Command: "aitown factory sync|verify", Target: "workstation", Mutates: true, PlanGated: false, Description: "Apply or verify the managed Software Factory profiles and governance plugins"},
			{Command: "aitown housekeeper setup|shell|omp|login|models|status|defects|logs|inspect|ops|work|apply|notify|bot", Target: "all", Mutates: true, PlanGated: false, Description: "Lean Hub-hosted Housekeeper (ADR-0013): runs 24/7 on the Hub under unprivileged aitown-hk (no sudo/docker group, systemd LoadCredential, socket-activated read-only inspector, fixed-action ops socket and post-merge applier for Tiers A/B/C), with direct SSH access via a persistent hc/herdr terminal or plain omp (`shell`, `omp`, `login`, `models`), 3 focused specialist skills, scrubbed ephemeral worktrees, and PR-only `housekeeper/*` enforcement"},
		},
	}
}

// InstallSkills writes embedded SKILL.md directories to destDir cleanly.
func InstallSkills(skillsFS fs.FS, destDir string) ([]string, error) {
	if skillsFS == nil {
		return nil, fmt.Errorf("skills filesystem is nil")
	}
	var installed []string
	err := fs.WalkDir(skillsFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		data, readErr := fs.ReadFile(skillsFS, p)
		if readErr != nil {
			return readErr
		}
		rel := strings.TrimPrefix(p, "skills/")
		target := filepath.Join(destDir, rel)
		if mkErr := os.MkdirAll(filepath.Dir(target), 0o700); mkErr != nil {
			return mkErr
		}
		if wErr := os.WriteFile(target, data, 0o600); wErr != nil {
			return wErr
		}
		installed = append(installed, rel)
		return nil
	})
	return installed, err
}
