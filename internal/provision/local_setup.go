package provision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// SetupOptions configures root-executed local VPS convergence for Hub or Spoke.
type SetupOptions struct {
	Role          string // hub | spoke
	RepoDir       string
	AdminUser     string
	GitOpsRepoURL string
	GitOpsBranch  string
	DryRun        bool
	ApprovePlan   string
	RunLocal      func(ctx context.Context, dir, name string, args ...string) error
}

// PlanSetup computes the deterministic SHA-256 plan for local Hub or Spoke convergence.
// Commands use canonical repo-relative paths so the plan hash matches across workstation and VPS.
func PlanSetup(role, repoDir string) (Plan, error) {
	_ = repoDir
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "hub" && role != "spoke" {
		return Plan{}, fmt.Errorf("invalid role %q (allowed: hub, spoke)", role)
	}
	p := Plan{
		Action: "setup-" + role,
		Target: role,
		Steps: []PlanStep{
			{
				ID:          "ansible-check",
				Target:      role,
				Description: "Syntax-check Ansible playbook for " + role,
				Command:     fmt.Sprintf("ansible-playbook --syntax-check -i localhost, ansible/%s.yml", role),
			},
			{
				ID:          "ansible-converge",
				Target:      role,
				Description: "Apply hardened OS, nftables, Tailscale, and " + role + " runtime roles",
				Command:     fmt.Sprintf("ansible-playbook -i localhost, -c local ansible/%s.yml", role),
			},
		},
	}
	if role == "hub" {
		p.Steps = append(p.Steps, PlanStep{
			ID:          "hub-compose",
			Target:      "hub",
			Description: "Render hub/headscale/config.yaml, build sandbox-broker/egress-proxy/hermes/sandbox-base images, and bring up Hub compose stack",
			Command:     "docker compose -f hub/compose.yaml up -d --build",
		})
	} else {
		p.Steps = append(p.Steps, PlanStep{
			ID:          "spoke-policies",
			Target:      "spoke",
			Description: "Converge K3s + checksum-verified Argo CD, then apply Spoke namespace PSA, NetworkPolicies, ResourceQuotas, and root Argo CD app",
			Command:     "k3s kubectl apply -f spoke/policies -f spoke/clusters/main/root-application.yaml",
		})
	}
	p.ComputeHash()
	return p, nil
}

func defaultLocalExec(ctx context.Context, dir, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = os.Stdout
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s failed: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// ApplySetup executes local Hub or Spoke setup after validating the explicit SHA-256 plan approval hash.
func ApplySetup(ctx context.Context, opts SetupOptions) (ExecutionReport, error) {
	plan, err := PlanSetup(opts.Role, opts.RepoDir)
	if err != nil {
		return ExecutionReport{}, err
	}
	if opts.DryRun {
		return ExecutionReport{DryRun: true, Plan: plan, Status: "planned"}, nil
	}
	if strings.TrimSpace(opts.ApprovePlan) == "" || strings.TrimSpace(opts.ApprovePlan) != plan.Hash {
		return ExecutionReport{}, fmt.Errorf("plan approval hash mismatch: re-run with --approve-plan %s", plan.Hash)
	}
	execFn := opts.RunLocal
	if execFn == nil {
		execFn = defaultLocalExec
	}
	playbook := filepath.Join(opts.RepoDir, "ansible", opts.Role+".yml")
	if _, statErr := os.Stat(playbook); statErr != nil {
		return ExecutionReport{}, fmt.Errorf("missing playbook %s: %w", playbook, statErr)
	}
	ansibleArgs := []string{"-i", "localhost,", "-c", "local"}
	if admin := strings.TrimSpace(opts.AdminUser); admin != "" {
		if err := ValidateAdminUser(admin); err != nil {
			return ExecutionReport{}, err
		}
		ansibleArgs = append(ansibleArgs, "-e", "admin_user="+admin)
	}
	ansibleArgs = append(ansibleArgs, playbook)

	if err := execFn(ctx, opts.RepoDir, "ansible-playbook", ansibleArgs...); err != nil {
		return ExecutionReport{}, err
	}
	if opts.Role == "hub" {
		tmplPath := filepath.Join(opts.RepoDir, "hub", "headscale", "config.yaml.tmpl")
		if _, statErr := os.Stat(tmplPath); statErr == nil {
			if _, err := RenderHubHeadscaleConfig(opts.RepoDir); err != nil {
				return ExecutionReport{}, err
			}
		}
		composePath := filepath.Join(opts.RepoDir, "hub", "compose.yaml")
		if err := execFn(ctx, opts.RepoDir, "docker", "compose", "-f", composePath, "up", "-d", "--build"); err != nil {
			return ExecutionReport{}, err
		}
	} else {
		policiesDir := filepath.Join(opts.RepoDir, "spoke", "policies")
		rootApp := filepath.Join(opts.RepoDir, "spoke", "clusters", "main", "root-application.yaml")
		if err := execFn(ctx, opts.RepoDir, "k3s", "kubectl", "apply", "-f", policiesDir); err != nil {
			return ExecutionReport{}, err
		}
		if strings.TrimSpace(opts.GitOpsRepoURL) != "" || strings.TrimSpace(opts.GitOpsBranch) != "" {
			rendered, err := RenderRootApplicationYAML(opts.RepoDir, opts.GitOpsRepoURL, opts.GitOpsBranch)
			if err != nil {
				return ExecutionReport{}, err
			}
			tmp, err := os.CreateTemp("", "aitown-root-app-*.yaml")
			if err != nil {
				return ExecutionReport{}, fmt.Errorf("create temp root application: %w", err)
			}
			tmpName := tmp.Name()
			defer os.Remove(tmpName)
			if _, err := tmp.Write(rendered); err != nil {
				_ = tmp.Close()
				return ExecutionReport{}, err
			}
			if err := tmp.Close(); err != nil {
				return ExecutionReport{}, err
			}
			rootApp = tmpName
		}
		if err := execFn(ctx, opts.RepoDir, "k3s", "kubectl", "apply", "-f", rootApp); err != nil {
			return ExecutionReport{}, err
		}
	}
	if os.Geteuid() == 0 {
		_ = os.MkdirAll("/var/lib/aitown", 0o750)
		_ = os.WriteFile(fmt.Sprintf("/var/lib/aitown/%s-ready", opts.Role), []byte(plan.Hash+"\n"), 0o600)
	}
	if len(plan.Steps) == 0 {
		return ExecutionReport{}, errors.New("empty setup plan")
	}
	return ExecutionReport{
		DryRun:  false,
		Plan:    plan,
		Applied: []bool{true},
		Status:  "applied",
	}, nil
}
