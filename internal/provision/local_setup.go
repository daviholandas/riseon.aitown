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
	Role        string // hub | spoke
	RepoDir     string
	DryRun      bool
	ApprovePlan string
	RunLocal    func(ctx context.Context, dir, name string, args ...string) error
}

// PlanSetup computes the deterministic SHA-256 plan for local Hub or Spoke convergence.
func PlanSetup(role, repoDir string) (Plan, error) {
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "hub" && role != "spoke" {
		return Plan{}, fmt.Errorf("invalid role %q (allowed: hub, spoke)", role)
	}
	playbook := filepath.Join(repoDir, "ansible", role+".yml")
	p := Plan{
		Action: "setup-" + role,
		Target: role,
		Steps: []PlanStep{
			{
				ID:          "ansible-check",
				Target:      role,
				Description: "Syntax-check Ansible playbook for " + role,
				Command:     fmt.Sprintf("ansible-playbook --syntax-check -i localhost, %s", playbook),
			},
			{
				ID:          "ansible-converge",
				Target:      role,
				Description: "Apply hardened OS, nftables, Tailscale, and " + role + " runtime roles",
				Command:     fmt.Sprintf("ansible-playbook -i localhost, -c local %s", playbook),
			},
		},
	}
	if role == "hub" {
		p.Steps = append(p.Steps, PlanStep{
			ID:          "hub-compose",
			Target:      "hub",
			Description: "Build sandbox-broker/hermes/sandbox-base images and bring up Hub compose stack",
			Command:     fmt.Sprintf("docker compose -f %s up -d --build", filepath.Join(repoDir, "hub", "compose.yaml")),
		})
	} else {
		p.Steps = append(p.Steps, PlanStep{
			ID:          "spoke-policies",
			Target:      "spoke",
			Description: "Apply Spoke namespace PSA, NetworkPolicies, ResourceQuotas, and root Argo CD app",
			Command:     fmt.Sprintf("k3s kubectl apply -f %s -f %s", filepath.Join(repoDir, "spoke", "policies"), filepath.Join(repoDir, "spoke", "clusters", "main", "root-application.yaml")),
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
	if err := execFn(ctx, opts.RepoDir, "ansible-playbook", "-i", "localhost,", "-c", "local", playbook); err != nil {
		return ExecutionReport{}, err
	}
	if opts.Role == "hub" {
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
