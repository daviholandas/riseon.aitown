package setup

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/security"
)

func TestNextStateMachineProgression(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	const repoURL = "https://git.acme.test/org/overlay.git"
	rev := strings.Repeat("a", 40)

	home := t.TempDir()
	repo := t.TempDir()
	t.Setenv("HOME", home)
	must(t, os.MkdirAll(filepath.Join(repo, "secrets", "examples"), 0o750))
	must(t, os.MkdirAll(filepath.Join(repo, "terraform"), 0o750))

	cfgPath := filepath.Join(home, ".config", "aitown", "config.yaml")
	cfg := config.ExampleConfig()
	env := Env{ConfigPath: cfgPath, RepoRoot: repo, Config: cfg}

	dirty := " M dirty.txt\n"
	auditOK := false
	hasTailscale := false
	tsPrefs := `{"ControlURL":""}`
	tsStatus := `{"BackendState":"NeedsLogin"}`

	opts := func(st State) NextOptions {
		env.Config = freshConfig(Env{ConfigPath: cfgPath, RepoRoot: repo, Config: cfg})
		return NextOptions{
			Env:   env,
			State: st,
			Now:   now,
			LookPath: func(bin string) (string, error) {
				if bin == "tailscale" && !hasTailscale {
					return "", os.ErrNotExist
				}
				return "/usr/bin/" + bin, nil
			},
			RunLocal: func(_ context.Context, _ io.Reader, name string, args ...string) (string, error) {
				joined := strings.Join(args, " ")
				if name == "git" && strings.Contains(joined, "status") {
					return dirty, nil
				}
				if name == "git" && strings.Contains(joined, "rev-parse") {
					return rev + "\n", nil
				}
				if name == "tailscale" && joined == "debug prefs" {
					return tsPrefs, nil
				}
				if name == "tailscale" && strings.Contains(joined, "status") {
					return tsStatus, nil
				}
				return "", nil
			},
			StaticAudit: func(_ string) security.AuditReport {
				if !auditOK {
					return security.AuditReport{
						Status: "failed",
						Failed: 1,
						Findings: []security.Finding{
							{ID: "sec-test", Status: security.StatusFail},
						},
					}
				}
				return security.AuditReport{Status: "success", Passed: 31, ChecksTotal: 31}
			},
		}
	}

	assertStep := func(st State, wantStep string, wantActor Actor, wantReady bool) NextReport {
		t.Helper()
		rep, err := Next(ctx, opts(st))
		if err != nil {
			t.Fatalf("Next(%s) error: %v", wantStep, err)
		}
		if rep.StepID != wantStep || rep.Actor != wantActor || rep.ReadyForRelease != wantReady {
			t.Fatalf("got step=%q actor=%q ready=%t, want step=%q actor=%q ready=%t (report=%+v)",
				rep.StepID, rep.Actor, rep.ReadyForRelease, wantStep, wantActor, wantReady, rep)
		}
		if strings.Contains(rep.Reason, "198.51.100") || strings.Contains(rep.Command, "198.51.100") {
			t.Fatalf("private/host IP leaked in report: %+v", rep)
		}
		return rep
	}

	// 1. Dirty repo
	st := State{Version: 1}
	assertStep(st, "repo.clean", ActorAgent, false)
	dirty = ""

	// 2. Failing static audit
	assertStep(st, "audit.static", ActorAgent, false)
	auditOK = true

	// 3. Missing tailscale binary
	assertStep(st, "workstation.tools", ActorOperatorTerminal, false)
	hasTailscale = true

	// 4. Incomplete config.base
	assertStep(st, "config.base", ActorOperatorTerminal, false)
	key := filepath.Join(home, ".ssh", "aitown_ed25519")
	must(t, os.MkdirAll(filepath.Dir(key), 0o700))
	must(t, os.WriteFile(key, []byte("priv"), 0o600))
	must(t, os.WriteFile(key+".pub", []byte("ssh-ed25519 AAAAC3Nza test\n"), 0o644))
	ageDir := filepath.Join(home, ".config", "sops", "age")
	must(t, os.MkdirAll(ageDir, 0o700))
	must(t, os.WriteFile(filepath.Join(ageDir, "keys.txt"), []byte("# public key: age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq\nAGE-SECRET-KEY-TEST\n"), 0o600))
	cfg.Domain, cfg.InternalDomain = "acme.test", "internal.acme.test"
	cfg.SSH.KeyPath = key
	cfg.SSH.KnownHostsPath = filepath.Join(home, ".ssh", "known_hosts")
	cfg.Hub.Host, cfg.Spoke.Host = "198.51.100.10", "198.51.100.20"
	cfg.DNS.Provider = "manual"
	must(t, config.Save(cfgPath, cfg))
	env.Config = cfg

	// 5. Missing rendered files (.sops.yaml / tfvars)
	assertStep(st, "config.rendered", ActorAgent, false)
	changes, err := Render(env, Options{})
	must(t, err)
	must(t, Apply(changes, Options{}))

	// 6. Untrusted host keys
	assertStep(st, "hostkeys.trusted", ActorOperatorTerminal, false)
	st.TrustedHosts = map[string]string{"hub": cfg.Hub.Host, "spoke": cfg.Spoke.Host}
	st.FingerprintsTrusted = map[string]string{
		"hub":   "SHA256:" + strings.Repeat("A", 43),
		"spoke": "SHA256:" + strings.Repeat("B", 43),
	}

	// 7. Missing GitOps repo
	assertStep(st, "gitops.published", ActorAgent, false)
	st.GitOpsRepo = repoURL

	// 8. Missing wave-1 secrets
	rep8 := assertStep(st, "secrets.wave1", ActorOperatorTerminal, false)
	if !rep8.RequiresTTY {
		t.Fatal("secrets.wave1 must require TTY")
	}
	for _, p := range secrets.Catalog(repo) {
		if p.Name == "spoke-cloudflared" || p.Optional || deferredProfile(p.Name) {
			continue
		}
		must(t, os.WriteFile(p.FilePath, []byte("enc-"+p.Name), 0o600))
	}

	// 9. Deploy wave-1 (Human Approval)
	rep9 := assertStep(st, "deploy.wave1", ActorHumanApproval, false)
	if !rep9.ApprovalGate {
		t.Fatal("deploy.wave1 must be approval-gated")
	}
	st.Completed = map[PhaseID]string{PhaseHub: now.Format(time.RFC3339)}
	st.DeploymentStep = "awaiting-forge-credentials"

	// 10. Wave-2 secrets missing
	rep10 := assertStep(st, "secrets.wave2", ActorOperatorTerminal, false)
	if !rep10.RequiresTTY || len(rep10.Blockers) != 3 {
		t.Fatalf("expected 3 wave-2 blockers, got %+v", rep10)
	}
	for _, p := range secrets.Catalog(repo) {
		if deferredProfile(p.Name) {
			must(t, os.WriteFile(p.FilePath, []byte("enc-"+p.Name), 0o600))
		}
	}

	// 11. Deploy resume + worker proof
	rep11 := assertStep(st, "deploy.resume", ActorHumanApproval, false)
	if !rep11.ApprovalGate {
		t.Fatal("deploy.resume must be approval-gated")
	}
	cfg.Hub.TailscaleIP = "100.64.0.10"
	cfg.Spoke.TailscaleIP = "100.64.0.20"
	must(t, config.Save(cfgPath, cfg))
	st.Completed[PhaseSpoke] = now.Format(time.RFC3339)
	st.DeploymentStep = ""
	st.WorkerEvidence = workerEvidence(cfg, st.FingerprintsTrusted["hub"], rev)
	st.WorkerVerifiedAt = now.Add(-10 * time.Minute).Unix()

	// 12. Security lockdown gate
	rep12 := assertStep(st, "security.lockdown", ActorHumanApproval, false)
	if !rep12.ApprovalGate {
		t.Fatal("security.lockdown must be approval-gated")
	}
	cfg.Hub.UseTailnet = true
	cfg.Spoke.UseTailnet = true
	must(t, config.Save(cfgPath, cfg))
	st.Completed[PhaseSecurity] = now.Format(time.RFC3339)

	// 13. Backup restore drills missing -> agent step
	rep13 := assertStep(st, "release.drills", ActorAgent, false)
	if len(rep13.Blockers) != 2 {
		t.Fatalf("expected hub and spoke drill blockers, got %+v", rep13.Blockers)
	}
	st.BackupDrillAt = map[string]int64{
		"hub":   now.Add(-time.Hour).Unix(),
		"spoke": now.Add(-time.Hour).Unix(),
	}

	// 14. Ready for final release check!
	rep14 := assertStep(st, "release.verify", ActorAgent, true)
	if !strings.Contains(rep14.Command, "release check") {
		t.Fatalf("unexpected final command: %s", rep14.Command)
	}
}
