package provision

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// ProvisionOptions parameterizes external-first Hub & Spoke orchestration over SSH.
type ProvisionOptions struct {
	Target        string // hub | spoke | all
	RepoDir       string
	RemoteRepoDir string
	GitOpsRepoURL string
	GitOpsBranch  string
	Config        config.Config
	DryRun        bool
	ApprovePlan   string
	SSH           *sshx.Client
}

func buildRemoteSetupCmd(role, remoteRepo, approveHash, adminUser, gitopsRepo, gitopsBranch string) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("sudo aitown setup --role %s --repo %s --approve-plan %s", role, remoteRepo, approveHash))
	if u := strings.TrimSpace(adminUser); u != "" && u != "ops" {
		parts = append(parts, "--admin-user "+u)
	}
	if role == "spoke" {
		if r := strings.TrimSpace(gitopsRepo); r != "" {
			parts = append(parts, "--gitops-repo "+r)
		}
		if b := strings.TrimSpace(gitopsBranch); b != "" {
			parts = append(parts, "--gitops-branch "+b)
		}
	}
	parts = append(parts, "--json")
	return strings.Join(parts, " ")
}

// PlanProvision builds the deterministic workstation -> Hub/Spoke provisioning plan.
func PlanProvision(target string, cfg config.Config, repoDir string) (Plan, error) {
	t := strings.ToLower(strings.TrimSpace(target))
	if t == "" {
		t = "all"
	}
	if t != "hub" && t != "spoke" && t != "all" {
		return Plan{}, fmt.Errorf("invalid target %q (allowed: hub, spoke, all)", target)
	}
	p := Plan{Action: "provision", Target: t}
	p.Steps = append(p.Steps, PlanStep{
		ID:          "tf-plan",
		Target:      "workstation",
		Description: "Plan infrastructure and Cloudflare DNS records in terraform/",
		Command:     fmt.Sprintf("terraform -chdir=%s plan -input=false", filepath.Join(repoDir, "terraform")),
	})
	if t == "hub" || t == "all" {
		hubPlan, _ := PlanSetup("hub", repoDir)
		p.Steps = append(p.Steps, PlanStep{
			ID:          "hub-setup",
			Target:      "hub",
			Description: "Converge Hub host (Docker Engine + gVisor + Headscale + Caddy + Komodo + Hermes + sandbox-broker)",
			Command:     fmt.Sprintf("sudo aitown setup --role hub --approve-plan %s", hubPlan.Hash),
		})
	}
	if t == "spoke" || t == "all" {
		spokePlan, _ := PlanSetup("spoke", repoDir)
		p.Steps = append(p.Steps, PlanStep{
			ID:          "spoke-setup",
			Target:      "spoke",
			Description: "Converge Spoke host (K3s + AppArmor + PSA + NetworkPolicies + Argo CD + Forgejo + Woodpecker + Envoy Gateway)",
			Command:     fmt.Sprintf("sudo aitown setup --role spoke --approve-plan %s", spokePlan.Hash),
		})
	}
	_ = cfg
	p.ComputeHash()
	return p, nil
}

// Run executes workstation -> remote Hub/Spoke setup steps over hardened SSH.
func Run(ctx context.Context, opts ProvisionOptions) (ExecutionReport, error) {
	plan, err := PlanProvision(opts.Target, opts.Config, opts.RepoDir)
	if err != nil {
		return ExecutionReport{}, err
	}
	if opts.DryRun {
		return ExecutionReport{DryRun: true, Plan: plan, Status: "planned"}, nil
	}
	if strings.TrimSpace(opts.ApprovePlan) == "" || strings.TrimSpace(opts.ApprovePlan) != plan.Hash {
		return ExecutionReport{}, fmt.Errorf("provision plan hash mismatch: re-run with --approve-plan %s", plan.Hash)
	}
	remoteRepo := strings.TrimSpace(opts.RemoteRepoDir)
	if remoteRepo == "" {
		remoteRepo = "/opt/aitown/repo"
	}
	if err := validateSafeArg("remote-repo", remoteRepo); err != nil {
		return ExecutionReport{}, err
	}
	remoteRepo = path.Clean(remoteRepo)

	gitopsRepo := strings.TrimSpace(opts.GitOpsRepoURL)
	if gitopsRepo != "" {
		if err := validateRepoURL(gitopsRepo); err != nil {
			return ExecutionReport{}, err
		}
	}
	gitopsBranch := strings.TrimSpace(opts.GitOpsBranch)
	if gitopsBranch != "" {
		if err := validateSafeArg("gitops-branch", gitopsBranch); err != nil {
			return ExecutionReport{}, err
		}
	}
	if u := strings.TrimSpace(opts.Config.Hub.SSHUser); u != "" {
		if err := ValidateAdminUser(u); err != nil {
			return ExecutionReport{}, err
		}
	}
	if u := strings.TrimSpace(opts.Config.Spoke.SSHUser); u != "" {
		if err := ValidateAdminUser(u); err != nil {
			return ExecutionReport{}, err
		}
	}
	if opts.SSH == nil {
		return ExecutionReport{}, fmt.Errorf("ssh client is required")
	}
	t := plan.Target
	if t == "hub" || t == "all" {
		hubPlan, _ := PlanSetup("hub", opts.RepoDir)
		cmd := buildRemoteSetupCmd("hub", remoteRepo, hubPlan.Hash, opts.Config.Hub.SSHUser, "", "")
		if _, err := opts.SSH.Run(ctx, sshx.TargetHub, cmd); err != nil {
			return ExecutionReport{}, fmt.Errorf("remote hub setup: %w", err)
		}
	}
	if t == "spoke" || t == "all" {
		spokePlan, _ := PlanSetup("spoke", opts.RepoDir)
		cmd := buildRemoteSetupCmd("spoke", remoteRepo, spokePlan.Hash, opts.Config.Spoke.SSHUser, gitopsRepo, gitopsBranch)
		if _, err := opts.SSH.Run(ctx, sshx.TargetSpoke, cmd); err != nil {
			return ExecutionReport{}, fmt.Errorf("remote spoke setup: %w", err)
		}
	}
	return ExecutionReport{
		DryRun:  false,
		Plan:    plan,
		Applied: []bool{true},
		Status:  "applied",
	}, nil
}
