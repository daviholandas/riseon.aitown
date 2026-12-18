package setup

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/provision"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/security"
)

// Actor identifies who must execute or approve the next step in the release state machine.
type Actor string

const (
	ActorAgent            Actor = "agent"
	ActorOperatorTerminal Actor = "operator_terminal"
	ActorHumanApproval    Actor = "human_approval"
)

const backupDrillFreshness = 30 * 24 * time.Hour

// NextOptions configures read-only inspection of the workstation release state.
type NextOptions struct {
	Env         Env
	State       State
	GitOpsRepo  string
	Cloudflared bool
	Now         time.Time

	LookPath    provision.LookPathFunc
	RunLocal    provision.LocalRunner
	StaticAudit func(repo string) security.AuditReport
}

// NextReport describes the single next required action across workstation, secrets, deployment, lockdown, and drills.
type NextReport struct {
	StepID          string   `json:"step_id"`
	Phase           string   `json:"phase"`
	Actor           Actor    `json:"actor"`
	ReadyForRelease bool     `json:"ready_for_release"`
	Title           string   `json:"title"`
	Reason          string   `json:"reason"`
	Command         string   `json:"command,omitempty"`
	RequiresTTY     bool     `json:"requires_tty"`
	ApprovalGate    bool     `json:"approval_gate"`
	GitOpsRepo      string   `json:"gitops_repo,omitempty"`
	Blockers        []string `json:"blockers,omitempty"`
	CompletedSteps  []string `json:"completed_steps"`
}

func runLocalCommand(ctx context.Context, _ io.Reader, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%w: %s", err, strings.TrimSpace(errBuf.String()))
	}
	return out.String(), nil
}

// Next evaluates local workstation, SOPS profile, deployment state, and backup drill evidence in strict order.
// It performs zero remote mutations and never prints secrets or private host addresses.
func Next(ctx context.Context, opts NextOptions) (NextReport, error) {
	if err := ctx.Err(); err != nil {
		return NextReport{}, err
	}
	repoRoot := strings.TrimSpace(opts.Env.RepoRoot)
	if repoRoot == "" {
		repoRoot = "."
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	runLocal := opts.RunLocal
	if runLocal == nil {
		runLocal = runLocalCommand
	}
	auditFn := opts.StaticAudit
	if auditFn == nil {
		auditFn = security.AuditStatic
	}

	completed := []string{}
	gitopsRepo := strings.TrimSpace(opts.GitOpsRepo)
	if gitopsRepo == "" {
		gitopsRepo = strings.TrimSpace(opts.State.GitOpsRepo)
	}
	step := func(id, phase string, actor Actor, title, reason, command string, blockers []string) NextReport {
		rep := NextReport{
			StepID:         id,
			Phase:          phase,
			Actor:          actor,
			Title:          title,
			Reason:         reason,
			Command:        command,
			Blockers:       blockers,
			CompletedSteps: completed,
		}
		if validCredentialFreeRepoURL(gitopsRepo) {
			rep.GitOpsRepo = gitopsRepo
		}
		return rep
	}

	// 1. Clean Git checkout required before deployment plans or host syncs.
	dirty, err := runLocal(ctx, nil, "git", "-C", repoRoot, "status", "--porcelain", "--untracked-files=normal")
	if err != nil || strings.TrimSpace(dirty) != "" {
		return step("repo.clean", "workstation", ActorAgent,
			"Ensure clean Git working tree",
			"Deployments ship `git archive HEAD`; uncommitted or untracked repository changes must be committed or removed.",
			"git status --short", nil), nil
	}
	completed = append(completed, "repo.clean")

	// 2. Local static security audit (41 invariants).
	auditRep := auditFn(repoRoot)
	if !strings.EqualFold(auditRep.Status, "success") || auditRep.Failed > 0 {
		var failedIDs []string
		for _, f := range auditRep.Findings {
			if f.Status == security.StatusFail {
				failedIDs = append(failedIDs, f.ID)
			}
		}
		return step("audit.static", "workstation", ActorAgent,
			"Pass static security audit",
			"Static security invariants must pass before workstation preparation or remote deployment.",
			"./bin/aitown security audit --static --json", failedIDs), nil
	}
	completed = append(completed, "audit.static")

	// 3. Required workstation tools and local tailscaled state.
	pf := provision.Preflight(ctx, opts.Env.ConfigPath, opts.LookPath)
	var toolBlockers []string
	tailscaleOK := false
	for _, c := range pf.Checks {
		if strings.HasPrefix(c.Name, "bin:") && c.Required && !c.OK {
			toolBlockers = append(toolBlockers, c.Name)
		}
		if c.Name == "bin:tailscale" && c.OK {
			tailscaleOK = true
		}
	}
	cfg := freshConfig(opts.Env)
	if tailscaleOK && cfg.Domain != "" && cfg.Domain != "example.com" {
		if _, err := provision.CheckTailnetMembership(ctx, provision.TailnetJoinOptions{
			Target:   "workstation",
			Domain:   cfg.Domain,
			RunLocal: runLocal,
		}); err != nil {
			toolBlockers = append(toolBlockers, "tailscaled:ready")
		}
	}
	if len(toolBlockers) > 0 {
		return step("workstation.tools", "workstation", ActorOperatorTerminal,
			"Install required workstation tools and enable tailscaled",
			"Install missing binaries (`ssh`, `git`, `sops`, `age`, `tailscale`), enable `tailscaled` in NeedsLogin state, and ensure passwordless sudo for `tailscale up`.",
			"./bin/aitown preflight --json", toolBlockers), nil
	}
	completed = append(completed, "workstation.tools")

	// 4. Inspect workstation configuration, derived files, and host-key trust.
	snap, err := Inspect(ctx, opts.Env, opts.State)
	if err != nil {
		return NextReport{}, err
	}
	checkDone := map[string]bool{}
	for _, p := range snap.Phases {
		for _, c := range p.Checks {
			checkDone[c.ID] = c.Status == StatusDone
		}
	}

	var baseMissing []string
	for _, id := range []string{"ssh.keypair", "age.keypair", "config.valid", "vps.addresses", "dns.zone"} {
		if !checkDone[id] {
			baseMissing = append(baseMissing, id)
		}
	}
	if len(baseMissing) > 0 {
		rep := step("config.base", "workstation", ActorOperatorTerminal,
			"Complete base configuration, keys, VPS addresses, and DNS zone",
			"Run the guided configurator locally to create/verify workstation keys, VPS addresses, domain, and DNS settings.",
			"./bin/aitown configure", baseMissing)
		rep.RequiresTTY = true
		return rep, nil
	}
	completed = append(completed, "config.base")

	// 5. Render terraform.tfvars and .sops.yaml atomically.
	var renderMissing []string
	for _, id := range []string{"tfvars.generated", "sops.generated"} {
		if !checkDone[id] {
			renderMissing = append(renderMissing, id)
		}
	}
	if len(renderMissing) > 0 {
		return step("config.rendered", "dns", ActorAgent,
			"Render terraform.tfvars and .sops.yaml from config.yaml",
			"Derived IaC and SOPS configuration files are missing or drifted.",
			"./bin/aitown configure render --write", renderMissing), nil
	}
	completed = append(completed, "config.rendered")

	// 6. Out-of-band SSH host-key trust.
	var hkMissing []string
	for _, id := range []string{"hub.hostkey", "spoke.hostkey"} {
		if !checkDone[id] {
			hkMissing = append(hkMissing, id)
		}
	}
	if len(hkMissing) > 0 {
		return step("hostkeys.trusted", "hub", ActorOperatorTerminal,
			"Trust Hub and Spoke SSH host-key fingerprints out-of-band",
			"Read each VPS SHA256 fingerprint from your provider console and pin both hosts into known_hosts.",
			"./bin/aitown configure host-key trust --host <VPS_HOST> --fingerprint SHA256:<FROM_PROVIDER_CONSOLE>", hkMissing), nil
	}
	completed = append(completed, "hostkeys.trusted")

	// 7. Private GitOps overlay repository must be published and credential-free.
	if !validCredentialFreeRepoURL(gitopsRepo) {
		publish := "./bin/aitown gitops publish --create-private --repo-url https://github.com/<owner>/<private-gitops-repo>.git"
		if opts.Cloudflared {
			publish += " --cloudflared"
		}
		return step("gitops.published", "spoke", ActorAgent,
			"Render and publish private Spoke GitOps overlay repository",
			"Spoke Argo CD reconciliation requires a credential-free HTTPS private GitOps repository URL.",
			publish+" --json", nil), nil
	}
	completed = append(completed, "gitops.published")

	// 8. Wave-1 SOPS profiles (--bootstrap mode: hub-core + 11 initial profiles, optional cloudflared).
	var wave1Missing []string
	hubCorePath := filepath.Join(repoRoot, "secrets", "hub-core.sops.yaml")
	if info, statErr := os.Lstat(hubCorePath); statErr != nil || !info.Mode().IsRegular() {
		wave1Missing = append(wave1Missing, "hub-core")
	}
	bootItems, err := secrets.MissingProfiles(secrets.PrepareOptions{
		Repo:        repoRoot,
		Bootstrap:   true,
		Cloudflared: opts.Cloudflared,
	})
	if err != nil {
		return NextReport{}, err
	}
	for _, it := range bootItems {
		wave1Missing = append(wave1Missing, it.Profile)
	}
	if len(wave1Missing) > 0 {
		cmd := fmt.Sprintf("./bin/aitown configure secrets init --bootstrap --gitops-repo %q", gitopsRepo)
		reason := "Run the guided TUI wizard (`./bin/aitown configure`) or the masked TTY wizard locally so Hub digests and initial external credentials are encrypted without exposing secrets to any AI chat."
		if opts.Cloudflared {
			cmd += " --cloudflared"
			reason += " If the GitOps overlay was published without --cloudflared, republish it with that flag or the tunnel stays at zero replicas."
		}
		rep := step("secrets.wave1", "hub", ActorOperatorTerminal,
			"Initialize hub-core and wave-1 encrypted SOPS profiles",
			reason,
			cmd, wave1Missing)
		rep.RequiresTTY = true
		return rep, nil
	}
	completed = append(completed, "secrets.wave1")

	// Check wave-2 profile completeness upfront to distinguish bootstrap pause from full upfront provisioning.
	wave2Items, err := secrets.MissingProfiles(secrets.PrepareOptions{
		Repo:        repoRoot,
		Bootstrap:   false,
		Cloudflared: opts.Cloudflared,
	})
	if err != nil {
		return NextReport{}, err
	}
	var wave2Missing []string
	for _, it := range wave2Items {
		wave2Missing = append(wave2Missing, it.Profile)
	}

	// Terraform reads the token from the environment of the plan/apply/resume process; it is never stored.
	dnsNote := ""
	if cfg.DNS.Provider == "cloudflare" {
		dnsNote = " Export CLOUDFLARE_API_TOKEN in the shell that runs plan, apply and resume (dns.provider=cloudflare)."
	}

	// 9. Wave-1 deployment (Plan + Human SHA-256 Approval + Apply).
	if opts.State.Completed[PhaseHub] == "" ||
		(opts.State.Completed[PhaseSpoke] == "" && opts.State.DeploymentStep != "awaiting-forge-credentials" && len(wave2Missing) > 0) {
		verb := "apply"
		if opts.State.DeploymentStep != "" {
			verb = "resume"
		}
		rep := step("deploy.wave1", "hub", ActorHumanApproval,
			"Review deployment plan and approve initial Hub + Spoke convergence",
			"Generate a deterministic plan, review commit/hosts/fingerprints/DNS, then apply using the 64-hex Approval.Hash."+dnsNote,
			fmt.Sprintf("./bin/aitown configure plan --gitops-repo %q --json && ./bin/aitown configure %s --gitops-repo %q --approve-plan <DEPLOY_HASH> --json", gitopsRepo, verb, gitopsRepo),
			nil)
		rep.ApprovalGate = true
		return rep, nil
	}
	completed = append(completed, "deploy.wave1")

	// 10. Wave-2 Forgejo-dependent SOPS profiles.
	if len(wave2Missing) > 0 {
		rep := step("secrets.wave2", "spoke", ActorOperatorTerminal,
			"Provision Forgejo bots + Woodpecker OAuth and encrypt wave-2 SOPS profiles",
			"Run the guided TUI (`./bin/aitown configure` -> Spoke -> Provision Forgejo bots & Wave-2 secrets) or `bootstrap-forgejo` in your local terminal to create the Forgejo bots, the private riseon import organization, the Woodpecker OAuth app, and wave-2 SOPS files.",
			"./bin/aitown configure secrets bootstrap-forgejo", wave2Missing)
		rep.RequiresTTY = true
		return rep, nil
	}
	completed = append(completed, "secrets.wave2")

	// 11. Wave-2 resume / full convergence + disposable gVisor worker proof (<24h).
	headRev, _ := runLocal(ctx, nil, "git", "-C", repoRoot, "rev-parse", "--verify", "HEAD")
	headRev = strings.TrimSpace(headRev)
	workerOK := WorkerVerified(opts.State, cfg, headRev, now)
	if opts.State.Completed[PhaseSpoke] == "" || !workerOK {
		rep := step("deploy.resume", "spoke", ActorHumanApproval,
			"Review updated deployment plan and approve full convergence + gVisor worker proof",
			"Generate a fresh plan reflecting wave-2 secrets and approve resume until Argo CD sync, Spoke smoke, and gVisor worker proof pass."+dnsNote,
			fmt.Sprintf("./bin/aitown configure plan --gitops-repo %q --json && ./bin/aitown configure resume --gitops-repo %q --approve-plan <DEPLOY_HASH> --json", gitopsRepo, gitopsRepo),
			nil)
		rep.ApprovalGate = true
		return rep, nil
	}
	completed = append(completed, "deploy.resume")

	// 12. Pre-lockdown live check + separate SSH lockdown approval.
	if opts.State.Completed[PhaseSecurity] == "" || !cfg.Hub.UseTailnet || !cfg.Spoke.UseTailnet {
		var blockers []string
		if !cfg.Hub.UseTailnet {
			blockers = append(blockers, "hub.use_tailnet")
		}
		if !cfg.Spoke.UseTailnet {
			blockers = append(blockers, "spoke.use_tailnet")
		}
		if len(blockers) == 0 {
			// Both hosts are already on the private route: only the recorded proof is missing.
			return step("security.lockdown", "security", ActorAgent,
				"Verify the SSH lockdown and record it",
				"Both hosts use the Tailnet route but no verification is recorded. A passing release check records it; if it reports a host as not locked, preview the lockdown again and obtain approval.",
				"./bin/aitown release check --json", nil), nil
		}
		rep := step("security.lockdown", "security", ActorHumanApproval,
			"Verify live services over Tailnet and separately approve public SSH lockdown",
			"Run pre-lockdown checks and the Tailnet dry-run, keep your provider console open, then apply with --approve-plan <SSH_HASH> from the preview (120s host rollback safeguard). The final release check records the lockdown.",
			"./bin/aitown configure verify --json && ./bin/aitown security audit --full --json && ./bin/aitown security lockdown-ssh --target all --dry-run --json && ./bin/aitown security lockdown-ssh --target all --approve-plan <SSH_HASH> --json && ./bin/aitown release check --json",
			blockers)
		rep.ApprovalGate = true
		return rep, nil
	}
	completed = append(completed, "security.lockdown")

	// 13. Non-destructive backup restore drills on Hub and Spoke (<30 days).
	var drillMissing []string
	for _, role := range []string{"hub", "spoke"} {
		ts := opts.State.BackupDrillAt[role]
		age := now.Sub(time.Unix(ts, 0))
		if ts <= 0 || age < 0 || age > backupDrillFreshness {
			drillMissing = append(drillMissing, role)
		}
	}
	if len(drillMissing) > 0 {
		targetArg := "all"
		if len(drillMissing) == 1 {
			targetArg = drillMissing[0]
		}
		return step("release.drills", "verify", ActorAgent,
			"Run non-destructive backup restore drills on Hub and Spoke",
			"Trigger initial backups and verify SQLite PRAGMA integrity_check via temporary restore drills before declaring release readiness.",
			"./bin/aitown release drill --target "+targetArg+" --json", drillMissing), nil
	}
	completed = append(completed, "release.drills")

	// 14. Final live acceptance check.
	rep := step("release.verify", "verify", ActorAgent,
		"Run final live release verification",
		"All local prerequisites, SOPS profiles, two-step approvals, gVisor worker proof, SSH lockdown, and backup drills are satisfied.",
		"./bin/aitown release check --json", nil)
	rep.ReadyForRelease = true
	return rep, nil
}
