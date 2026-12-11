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

// Manifest is the machine-readable capability index returned by `aitown capabilities --json`.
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
			{Command: "aitown init [--domain <d> --hub-host <h> --spoke-host <h> --discover ...]", Target: "workstation", Mutates: true, PlanGated: false, Description: "Write workstation config (~/.config/aitown/config.yaml) from flags or prompts; the domain derives internal domain, Headscale and Forgejo URLs; --discover (and the interactive prompt) reads the VPS ids and bootstrap IPs from the provider account with the registered token; never overwrites without --force"},
			{Command: "aitown config show|get|set", Target: "workstation", Mutates: true, PlanGated: false, Description: "Show or change config.yaml values by dotted key (hub.host, provider.hub_vps_id, ...); writes only when the result validates"},
			{Command: "aitown provider login hostinger", Target: "workstation", Mutates: true, PlanGated: false, Description: "OPERATOR ONLY, in the operator's own terminal: read the Hostinger API token from a hidden prompt (or --token-stdin), verify it with a read-only listing and store it 0600 in credentials.env; never pass the token as an argument, never ask for it in chat"},
			{Command: "aitown provider vps", Target: "workstation", Mutates: false, PlanGated: false, Description: "List the provider account's VPS (id, name, state, plan, IPv4) using the registered token; the token is never printed"},
			{Command: "aitown provider sync [--dry-run]", Target: "workstation", Mutates: true, PlanGated: false, Description: "Fill provider.hub_vps_id/spoke_vps_id and the bootstrap IPs in config.yaml from the account; ids already in the config pin each role, ambiguity is an error, nodes already on the tailnet keep their host"},
			{Command: "aitown preflight", Target: "workstation", Mutates: false, PlanGated: false, Description: "Verify local tools, SSH key, and Hub/Spoke configuration"},
			{Command: "aitown host-key trust", Target: "workstation", Mutates: true, PlanGated: false, Description: "Verify out-of-band SHA256 host key and update known_hosts"},
			{Command: "aitown host init --target hub|spoke", Target: "all", Mutates: true, PlanGated: false, Description: "Create the non-root admin user and harden SSH on a fresh VPS; then sets <target>.ssh_user to that user in config.yaml"},
			{Command: "aitown host sync --target hub|spoke|all", Target: "all", Mutates: true, PlanGated: false, Description: "Ship the committed tree (git archive) to /opt/aitown on Hub/Spoke over SSH"},
			{Command: "aitown tailnet join --target hub|spoke|workstation", Target: "all", Mutates: true, PlanGated: false, Description: "Enroll a node in Headscale with a single-use tagged pre-auth key passed on stdin; records the node's tailnet IPv4 in config.yaml"},
			{Command: "aitown tailnet switch", Target: "workstation", Mutates: true, PlanGated: false, Description: "Point hub.host and spoke.host at their Headscale names once both nodes and the workstation are on the tailnet and the names resolve to the recorded IPs"},
			{Command: "aitown setup --role hub|spoke", Target: "all", Mutates: true, PlanGated: true, Description: "Converge Hub (Docker/gVisor) or Spoke (K3s/ArgoCD) locally via SHA256 plan approval"},
			{Command: "aitown provision --target hub|spoke|all", Target: "all", Mutates: true, PlanGated: true, Description: "Orchestrate Hub and Spoke provisioning from workstation over SSH"},
			{Command: "aitown secrets apply --target hub|spoke|all", Target: "all", Mutates: true, PlanGated: false, Description: "Stream SOPS+age secrets to Hub/Spoke without uploading age key"},
			{Command: "aitown security audit --static", Target: "workstation", Mutates: false, PlanGated: false, Description: "Run static security invariants audit across Hub, Spoke, Ansible, and Factory"},
			{Command: "aitown doctor", Target: "all", Mutates: false, PlanGated: false, Description: "Inspect Hub and Spoke readiness over SSH"},
			{Command: "aitown smoke", Target: "all", Mutates: false, PlanGated: false, Description: "Run end-to-end Hub and Spoke verification probes"},
			{Command: "aitown status", Target: "all", Mutates: false, PlanGated: false, Description: "Show Hub, Spoke, and Software Factory health table"},
			{Command: "aitown tunnel", Target: "all", Mutates: false, PlanGated: false, Description: "Open authenticated SSH port-forwards to private Hub and Spoke dashboards"},
			{Command: "aitown repo harden", Target: "workstation", Mutates: true, PlanGated: false, Description: "Apply Forgejo or GitHub branch protection rules"},
			{Command: "aitown factory status|mode|sync|verify", Target: "workstation", Mutates: true, PlanGated: false, Description: "Inspect or toggle absorbed Software Factory execution mode and profiles"},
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
