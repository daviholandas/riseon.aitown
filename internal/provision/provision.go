package provision

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os/exec"
	"path"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// ProvisionOptions parameterizes external-first Bright orchestration over SSH.
type ProvisionOptions struct {
	Target        string // bright | handover | all
	RepoDir       string
	RemoteRepoDir string
	Config        config.Config
	DryRun        bool
	ApprovePlan   string
	SSH           *sshx.Client
}

func buildRemoteSetupCmd(role, remoteRepo, approveHash, adminUser string) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("sudo aitown setup --role %s --repo %s --approve-plan %s", role, remoteRepo, approveHash))
	if u := strings.TrimSpace(adminUser); u != "" && u != "ops" {
		parts = append(parts, "--admin-user "+u)
	}
	parts = append(parts, "--json")
	return strings.Join(parts, " ")
}

// PlanProvision builds the deterministic workstation -> Bright provisioning plan.
func PlanProvision(target string, cfg config.Config, repoDir string) (Plan, error) {
	return planWithOptions(ProvisionOptions{Target: target, Config: cfg, RepoDir: repoDir})
}

func planWithOptions(o ProvisionOptions) (Plan, error) {
	target, repoDir := o.Target, o.RepoDir
	t := strings.ToLower(strings.TrimSpace(target))
	if t == "" {
		t = "bright"
	}
	if t != "bright" {
		return Plan{}, fmt.Errorf("invalid target %q (allowed: bright)", target)
	}
	p := Plan{Action: "provision", Target: t}
	rev, _ := exec.Command("git", "-C", repoDir, "rev-parse", "--verify", "HEAD").Output()
	b, err := json.Marshal([]any{o.Config, o.RemoteRepoDir, strings.TrimSpace(string(rev))})
	if err != nil {
		return Plan{}, err
	}
	p.Inputs = fmt.Sprintf("%x", sha256.Sum256(b))

	brightPlan, _ := PlanSetup("bright", repoDir)
	p.Steps = append(p.Steps, PlanStep{
		ID: "bright-setup", Target: "bright",
		Description: "Converge the Bright host and factory containers",
		Command:     fmt.Sprintf("sudo aitown setup --role bright --approve-plan %s", brightPlan.Hash),
	})
	p.ComputeHash()
	return p, nil
}

// Run executes workstation -> remote Bright setup steps over hardened SSH.
func Run(ctx context.Context, opts ProvisionOptions) (ExecutionReport, error) {
	plan, err := planWithOptions(opts)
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
		remoteRepo = config.RemoteRepoDir
	}
	if err := validateSafeArg("remote-repo", remoteRepo); err != nil {
		return ExecutionReport{}, err
	}
	remoteRepo = path.Clean(remoteRepo)

	if u := strings.TrimSpace(opts.Config.Bright.SSHUser); u != "" {
		if err := ValidateAdminUser(u); err != nil {
			return ExecutionReport{}, err
		}
	}
	if opts.SSH == nil {
		return ExecutionReport{}, fmt.Errorf("ssh client is required")
	}
	brightPlan, _ := PlanSetup("bright", opts.RepoDir)
	cmd := buildRemoteSetupCmd("bright", remoteRepo, brightPlan.Hash, opts.Config.Bright.SSHUser)
	out, err := opts.SSH.Run(ctx, sshx.TargetBright, cmd)
	if err != nil {
		return ExecutionReport{}, fmt.Errorf("remote bright setup: %w", err)
	}
	var result ExecutionReport
	if json.Unmarshal([]byte(out), &result) != nil || (result.Status != "applied" && result.Status != StatusAwaitingTailnet) {
		return ExecutionReport{}, fmt.Errorf("invalid Bright setup report")
	}
	rep := ExecutionReport{
		DryRun:       false,
		Plan:         plan,
		Applied:      []bool{true},
		Status:       result.Status,
		RemoteOutput: map[string]string{"bright": lastLines(out, remoteOutputLines)},
	}
	if result.Status == StatusAwaitingTailnet {
		rep.Detail = "the Bright runs only headscale until BRIGHT_TAILNET_IP exists. " + AwaitingTailnetNext
	}
	return rep, nil
}

// remoteOutputLines is how much of each remote `aitown setup` output provision keeps (Ansible prints a lot).
const remoteOutputLines = 15

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
