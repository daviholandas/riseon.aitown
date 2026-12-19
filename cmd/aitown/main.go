// Command aitown orchestrates the AI Town Dual-VPS Hub & Spoke platform from the workstation.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/daviholandas/riseon.aitown/internal/agents"
	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/factorycli"
	"github.com/daviholandas/riseon.aitown/internal/provision"
	"github.com/daviholandas/riseon.aitown/internal/readiness"
	"github.com/daviholandas/riseon.aitown/internal/repoharden"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/security"
	"github.com/daviholandas/riseon.aitown/internal/setup"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
	"github.com/daviholandas/riseon.aitown/internal/tunnel"
	"github.com/daviholandas/riseon.aitown/skills"
)

var (
	flagConfig         string
	flagJSON           bool
	flagRepoDir        string
	flagTarget         string
	flagRole           string
	flagDryRun         bool
	flagApprovePlan    string
	flagStrict         bool
	flagWatch          bool
	flagInterval       time.Duration
	flagStatic         bool
	flagProveWorker    bool
	flagAdminUser      string
	flagPubKeyFile     string
	flagHost           string
	flagPort           int
	flagFingerprint    string
	flagSourceFile     string
	flagAgeRecip       string
	flagForgeProv      string
	flagForgeURL       string
	flagForgeToken     string
	flagBranch         string
	flagChecks         []string
	flagApprovalsUsers []string
	flagApprovalsTeams []string
	flagMergeUsers     []string
	flagMergeTeams     []string
	flagAgentBots      []string
	flagSignedCommits  bool
	flagCodeOwners     bool
	flagLinearHistory  bool
	flagLockdownTarget string
	flagLockdownDryRun bool
	flagProvisionRepo  string
	flagSetupAdminUser string
	flagGitOpsRepo     string
	flagGitOpsBranch   string
	flagRenderRepoURL  string
	flagRenderBranch   string
	flagDomain         string
	flagInternalDomain string
	flagOutDir         string
)

var rootCmd = &cobra.Command{
	Use:          "aitown",
	Short:        "Orchestrate the AI Town Hub & Spoke infrastructure and Software Factory; run `aitown configure` for guided setup",
	SilenceUsage: true,
}

func resolveRepoDir() string {
	if strings.TrimSpace(flagRepoDir) != "" {
		return flagRepoDir
	}
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return wd
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

var newSSHClient = sshx.NewClient // replaced in tests

func loadClient() (*sshx.Client, config.Config, error) {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, config.Config{}, err
	}
	return newSSHClient(cfg), cfg, nil
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

var capabilitiesCmd = &cobra.Command{
	Use:   "capabilities",
	Short: "Print machine-readable CLI capabilities and embedded operator skills (agent entry point)",
	RunE: func(cmd *cobra.Command, args []string) error {
		m := agents.BuildManifest(skills.FS)
		if flagJSON {
			return printJSON(m)
		}
		fmt.Printf("AI Town (%s) — %d capabilities, %d embedded skills\n", m.Architecture, len(m.Capabilities), len(m.Skills))
		for _, c := range m.Capabilities {
			fmt.Printf("  %-42s [%s] %s\n", c.Command, c.Target, c.Description)
		}
		return nil
	},
}

var preflightCmd = &cobra.Command{
	Use:   "preflight",
	Short: "Validate workstation tools, SSH key permissions, and Hub/Spoke configuration",
	RunE: func(cmd *cobra.Command, args []string) error {
		rep := provision.Preflight(context.Background(), flagConfig, nil)
		if flagJSON {
			if err := printJSON(rep); err != nil {
				return err
			}
		} else {
			for _, c := range rep.Checks {
				state := "PASS"
				if !c.OK {
					if c.Required {
						state = "FAIL"
					} else {
						state = "WARN"
					}
				}
				fmt.Printf("[%s] %-18s %s\n", state, c.Name, c.Detail)
			}
		}
		if !rep.Ready {
			return errors.New("preflight checks failed")
		}
		return nil
	},
}

var hostInitCmd = &cobra.Command{
	Use:   "init",
	Short: "Bootstrap non-root admin user and hardened SSH on a fresh VPS",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, _, err := loadClient()
		if err != nil {
			return err
		}
		if flagTarget != "hub" && flagTarget != "spoke" {
			return fmt.Errorf("--target must be hub or spoke")
		}
		pubPath := flagPubKeyFile
		if pubPath == "" {
			cfg, _ := config.Load(flagConfig)
			pubPath = cfg.SSH.KeyPath + ".pub"
		}
		pubBytes, err := os.ReadFile(config.ExpandTilde(pubPath))
		if err != nil {
			return fmt.Errorf("read public key %s: %w", pubPath, err)
		}
		ctx, cancel := signalContext()
		defer cancel()
		out, err := provision.HostInit(ctx, provision.HostInitOptions{
			Target: sshx.Target(flagTarget),
			Admin:  flagAdminUser,
			PubKey: string(pubBytes),
			DryRun: flagDryRun,
			SSH:    client,
		})
		if err != nil {
			return err
		}
		// From here on the node only accepts the admin user, so the config must stop pointing at the provider's user.
		var updated []string
		var updateErr error
		if !flagDryRun {
			updated, updateErr = recordConfig(func(c *config.Config) []string {
				node, name := nodeConfig(c, flagTarget)
				if node.SSHUser == flagAdminUser {
					return nil
				}
				node.SSHUser = flagAdminUser
				return []string{name + ".ssh_user"}
			})
		}
		if updateErr != nil {
			return fmt.Errorf("record admin login: %w", updateErr)
		}
		if flagJSON {
			return printJSON(map[string]any{"target": flagTarget, "dry_run": flagDryRun, "output": out, "config_updated": updated})
		}
		fmt.Println(out)
		for _, key := range updated {
			fmt.Printf("config: %s is now %s\n", key, flagAdminUser)
		}
		if updateErr != nil {
			fmt.Fprintf(os.Stderr, "warning: the node is ready but the config was not updated (%v): run `aitown configure config set %s.ssh_user=%s`\n", updateErr, flagTarget, flagAdminUser)
		}
		return nil
	},
}

var (
	flagSyncTarget    string
	flagSyncRef       string
	flagSyncRemoteDir string
	flagTailnetTarget string
	flagTailnetExpiry string
	flagTailnetDryRun bool
)

var hostSyncCmd = &cobra.Command{
	Use:   "sync",
	Short: "Ship the committed tree (git archive, never untracked or ignored files) to the repository dir on Hub/Spoke",
	RunE: func(cmd *cobra.Command, args []string) error {
		var targets []sshx.Target
		switch flagSyncTarget {
		case "hub":
			targets = []sshx.Target{sshx.TargetHub}
		case "spoke":
			targets = []sshx.Target{sshx.TargetSpoke}
		case "all":
			targets = []sshx.Target{sshx.TargetHub, sshx.TargetSpoke}
		default:
			return fmt.Errorf("--target must be hub, spoke or all")
		}
		var client *sshx.Client
		if !flagDryRun {
			c, _, err := loadClient()
			if err != nil {
				return err
			}
			client = c
		}
		ctx, cancel := signalContext()
		defer cancel()
		res, err := provision.HostSync(ctx, provision.HostSyncOptions{
			Targets:   targets,
			RepoDir:   resolveRepoDir(),
			Ref:       flagSyncRef,
			RemoteDir: flagSyncRemoteDir,
			DryRun:    flagDryRun,
			SSH:       client,
		})
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(res)
		}
		for _, r := range res {
			fmt.Printf("%-6s %-8s commit=%s -> %s (%d bytes)\n", r.Target, r.Status, r.Commit[:12], r.RemoteDir, r.Bytes)
		}
		return nil
	},
}

var tailnetCmd = &cobra.Command{
	Use:   "tailnet",
	Short: "Manage Headscale tailnet membership of the Hub, the Spoke and the workstation",
}

var tailnetJoinCmd = &cobra.Command{
	Use:   "join",
	Short: "Enroll a node with a single-use pre-auth key tagged tag:<target> (key passed on stdin, never printed)",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, cfg, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		res, err := provision.TailnetJoin(ctx, provision.TailnetJoinOptions{
			Target:     flagTailnetTarget,
			Domain:     cfg.Domain,
			Expiration: flagTailnetExpiry,
			DryRun:     flagTailnetDryRun,
			SSH:        client,
		})
		if err != nil {
			return err
		}
		var updateErr error
		if res.Status == "joined" && (res.Target == "hub" || res.Target == "spoke") {
			// `tailnet switch` and the Spoke kubeconfig need the node's tailnet address; record it so nobody types it.
			res.ConfigUpdated, updateErr = recordConfig(func(c *config.Config) []string {
				node, name := nodeConfig(c, res.Target)
				if node.TailscaleIP == res.TailnetIP {
					return nil
				}
				node.TailscaleIP = res.TailnetIP
				return []string{name + ".tailscale_ip"}
			})
		}
		if updateErr != nil {
			return fmt.Errorf("record tailnet address: %w", updateErr)
		}
		if flagJSON {
			return printJSON(res)
		}
		if res.Status == "planned" {
			for _, c := range res.Commands {
				fmt.Println("  " + c)
			}
			return nil
		}
		fmt.Printf("%s joined the tailnet as %s with IPv4 %s\n", res.Target, res.Tag, res.TailnetIP)
		for _, key := range res.ConfigUpdated {
			fmt.Printf("config: %s = %s\n", key, res.TailnetIP)
		}
		if updateErr != nil {
			fmt.Fprintf(os.Stderr, "warning: the node joined but the config was not updated (%v): run `aitown configure config set %s.tailscale_ip=%s`\n", updateErr, res.Target, res.TailnetIP)
		}
		switch res.Target {
		case "hub":
			fmt.Printf("Next: set HUB_TAILNET_IP=%s in the hub-core profile.\n", res.TailnetIP)
		case "spoke":
			fmt.Printf("Next: set SPOKE_TAILNET_IP=%s in the hub-core profile.\n", res.TailnetIP)
		case "workstation":
			fmt.Println("Next, once the Hub and the Spoke have joined too: aitown configure tailnet switch")
		}
		return nil
	},
}

var hostKeyCmd = &cobra.Command{
	Use:   "host-key",
	Short: "Verify out-of-band SSH host key fingerprints into known_hosts",
}

var hostKeyTrustCmd = &cobra.Command{
	Use:   "trust",
	Short: "Trust a host key only when its scanned SHA256 fingerprint matches",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load(flagConfig)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		kh := cfg.SSH.KnownHostsPath
		if kh == "" {
			kh = config.ExampleConfig().SSH.KnownHostsPath
		}
		ctx, cancel := signalContext()
		defer cancel()
		if err := sshx.VerifyAndTrustHostKey(ctx, flagHost, flagPort, flagFingerprint, kh); err != nil {
			return err
		}
		for role, h := range map[string]config.HostConfig{"hub": cfg.Hub, "spoke": cfg.Spoke} {
			if flagHost == h.Host && flagPort == 22 {
				if e := setup.RecordTrust(flagConfig, role, flagHost, flagFingerprint); e != nil {
					return e
				}
			}
		}
		if flagJSON {
			return printJSON(map[string]any{"host": flagHost, "fingerprint": flagFingerprint, "known_hosts": config.ExpandTilde(kh), "status": "trusted"})
		}
		fmt.Printf("Trusted host key %s (%s) in %s\n", flagHost, flagFingerprint, config.ExpandTilde(kh))
		return nil
	},
}

var setupCmd = &cobra.Command{
	Use:   "setup",
	Short: "Converge local Hub or Spoke host with deterministic SHA-256 plan approval",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := signalContext()
		defer cancel()
		rep, err := provision.ApplySetup(ctx, provision.SetupOptions{
			Role:          flagRole,
			RepoDir:       resolveRepoDir(),
			AdminUser:     flagSetupAdminUser,
			GitOpsRepoURL: flagGitOpsRepo,
			GitOpsBranch:  flagGitOpsBranch,
			DryRun:        flagDryRun,
			ApprovePlan:   flagApprovePlan,
		})
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(rep)
		}
		fmt.Printf("Setup %s (%s) plan=%s status=%s\n", rep.Plan.Target, rep.Plan.Action, rep.Plan.Hash, rep.Status)
		for _, s := range rep.Plan.Steps {
			fmt.Printf("  - [%s] %s\n", s.ID, s.Description)
		}
		if rep.Detail != "" {
			fmt.Printf("Next: %s\n", rep.Detail)
		}
		return nil
	},
}

var provisionCmd = &cobra.Command{
	Use:   "provision",
	Short: "Provision the Hub and Spoke over SSH: init (first login), sync (ship the repo), then the approved plan",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, cfg, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		rep, err := provision.Run(ctx, provision.ProvisionOptions{
			Target:        flagTarget,
			RepoDir:       resolveRepoDir(),
			RemoteRepoDir: flagProvisionRepo,
			GitOpsRepoURL: flagGitOpsRepo,
			GitOpsBranch:  flagGitOpsBranch,
			Config:        cfg,
			DryRun:        flagDryRun,
			ApprovePlan:   flagApprovePlan,
			SSH:           client,
		})
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(rep)
		}
		fmt.Printf("Provision %s plan=%s status=%s\n", rep.Plan.Target, rep.Plan.Hash, rep.Status)
		for _, target := range []string{"hub", "spoke"} {
			if out, ok := rep.RemoteOutput[target]; ok && strings.TrimSpace(out) != "" {
				fmt.Printf("--- %s (last lines)\n%s\n", target, out)
			}
		}
		if rep.Detail != "" {
			fmt.Printf("Next: %s\n", rep.Detail)
		}
		return nil
	},
}

var secretsCmd = &cobra.Command{
	Use:   "secrets",
	Short: "Manage workstation-only SOPS+age secret profiles",
}

var secretsListCmd = &cobra.Command{
	Use:   "list",
	Short: "List Hub and Spoke SOPS+age secret profiles",
	RunE: func(cmd *cobra.Command, args []string) error {
		cat := secrets.Catalog(resolveRepoDir())
		if flagJSON {
			return printJSON(cat)
		}
		for _, p := range cat {
			fmt.Printf("%-18s [%s] %-42s %s\n", p.Name, p.Target, filepath.Base(p.FilePath), p.Description)
		}
		return nil
	},
}

var secretsImportCmd = &cobra.Command{
	Use:   "import-file <profile>",
	Short: "Encrypt a plaintext secret file with SOPS+age (deleted manually after import)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		repoDir := resolveRepoDir()
		prof, err := secrets.FindProfile(repoDir, args[0])
		if err != nil {
			return err
		}
		rec := strings.TrimSpace(flagAgeRecip)
		if rec == "" {
			rec = strings.TrimSpace(os.Getenv("SOPS_AGE_RECIPIENTS"))
		}
		ctx, cancel := signalContext()
		defer cancel()
		if err := secrets.EncryptFile(ctx, nil, prof, flagSourceFile, rec); err != nil {
			return err
		}
		if flagJSON {
			return printJSON(map[string]any{"profile": prof.Name, "file": prof.FilePath, "status": "encrypted"})
		}
		fmt.Printf("Encrypted secret profile %s -> %s\n", prof.Name, prof.FilePath)
		return nil
	},
}

var secretsApplyCmd = &cobra.Command{
	Use:   "apply",
	Short: "Stream decrypted secrets over SSH to Hub/Spoke without uploading age key",
	RunE: func(cmd *cobra.Command, args []string) error {
		var client *sshx.Client
		if !flagDryRun {
			c, _, err := loadClient()
			if err != nil {
				return err
			}
			client = c
		}
		ctx, cancel := signalContext()
		defer cancel()
		res, err := secrets.Apply(ctx, nil, client, flagTarget, resolveRepoDir(), flagDryRun)
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(res)
		}
		for _, r := range res {
			fmt.Printf("%-18s [%s] %-8s %s\n", r.Profile, r.Target, r.Status, r.Detail)
		}
		return nil
	},
}

var securityCmd = &cobra.Command{
	Use:   "security",
	Short: "Security posture audits and hardening actions for Hub, Spoke, and Factory",
}

var securityAuditCmd = &cobra.Command{
	Use:   "audit",
	Short: "Run static invariant checks (--static) and/or live SSH runtime checks",
	RunE: func(cmd *cobra.Command, args []string) error {
		rep := security.AuditStatic(resolveRepoDir())
		if !flagStatic {
			client, cfg, err := loadClient()
			if err != nil {
				return err
			}
			ctx, cancel := signalContext()
			defer cancel()
			rt := security.AuditRuntime(ctx, client)
			rep.Mode = "full"
			rep.Findings = append(rep.Findings, rt.Findings...)
			rep.ChecksTotal += rt.ChecksTotal
			rep.Passed += rt.Passed
			rep.Failed += rt.Failed
			rep.Warnings += rt.Warnings
			if rep.Failed > 0 {
				rep.Status = "failed"
			}
			reconcileWorkerAudit(ctx, client, cfg, flagConfig, flagProveWorker, &rep)
		}
		if flagJSON {
			if err := printJSON(rep); err != nil {
				return err
			}
		} else {
			fmt.Printf("Security Audit (%s): %d/%d passed, %d failed, %d warnings\n", rep.Mode, rep.Passed, rep.ChecksTotal, rep.Failed, rep.Warnings)
			for _, f := range rep.Findings {
				fmt.Printf("[%s] %-30s %s (%s)\n", strings.ToUpper(string(f.Status)), f.ID, f.Title, f.Detail)
			}
		}
		if rep.Failed > 0 {
			return fmt.Errorf("security audit failed (%d failing check(s))", rep.Failed)
		}
		return nil
	},
}

var securityLockdownSSHCmd = &cobra.Command{
	Use:   "lockdown-ssh",
	Args:  cobra.NoArgs,
	Short: "Disable public SSH after separate approval and verified Tailnet access",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, cfg, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		res, err := security.LockdownSSH(ctx, client, cfg, flagLockdownTarget, flagLockdownDryRun, flagApprovePlan, func(role sshx.Target) error {
			current, err := config.Load(flagConfig)
			if err != nil {
				return err
			}
			node, _ := nodeConfig(&current, string(role))
			approved, _ := nodeConfig(&cfg, string(role))
			if *node != *approved || current.SSH != cfg.SSH {
				return errors.New("SSH configuration changed during lockdown")
			}
			node.UseTailnet = true
			return config.Save(flagConfig, current)
		})
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(res)
		}
		for _, r := range res.Results {
			fmt.Printf("%-6s [%-7s] %s@%s %s\n  %s (%s)\n  Policy SHA-256: %s\n", r.Target, r.Status, r.User, r.TailnetIP, r.Fingerprint, r.Detail, r.Command, r.PolicyHash)
		}
		if flagLockdownDryRun {
			fmt.Printf("Review the SSH lockdown plan and approve separately with --approve-plan %s\n", res.Hash)
		}
		return nil
	},
}

var smokeCmd = &cobra.Command{
	Use:   "smoke",
	Short: "Run end-to-end runtime proofs across Hub & Spoke (release acceptance gate)",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, _, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		rep := readiness.Smoke(ctx, client, flagTarget)
		if flagJSON {
			if err := printJSON(rep); err != nil {
				return err
			}
		} else {
			fmt.Print(readiness.FormatTable(rep))
		}
		if !rep.Healthy {
			return errors.New("smoke check failed")
		}
		return nil
	},
}

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show Hub, Spoke, and Factory health status table (supports --watch and --json)",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, _, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		if flagWatch {
			return readiness.Watch(ctx, client, flagTarget, flagInterval, os.Stdout, nil)
		}
		rep := readiness.Doctor(ctx, client, flagTarget)
		rep.Mode = "status"
		if flagJSON {
			if err := printJSON(rep); err != nil {
				return err
			}
		} else {
			fmt.Print(readiness.FormatTable(rep))
		}
		if flagStrict && !rep.Healthy {
			return errors.New("status reported degraded critical checks")
		}
		return nil
	},
}

var sshCmd = &cobra.Command{
	Use:   "ssh [command...]",
	Short: "Open SSH session or run a command on Hub (--target hub) or Spoke (--target spoke)",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, _, err := loadClient()
		if err != nil {
			return err
		}
		if flagTarget != "hub" && flagTarget != "spoke" {
			flagTarget = "hub"
		}
		ctx, cancel := signalContext()
		defer cancel()
		if len(args) == 0 {
			return client.ExecInteractive(ctx, sshx.Target(flagTarget), "")
		}
		return client.RunStream(ctx, sshx.Target(flagTarget), os.Stdout, os.Stderr, strings.Join(args, " "))
	},
}

var kubeconfigCmd = &cobra.Command{
	Use:   "kubeconfig",
	Short: "Fetch Spoke K3s kubeconfig rewritten to its Tailnet IP (0600)",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, cfg, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		raw, err := client.Run(ctx, sshx.TargetSpoke, "sudo cat /etc/rancher/k3s/k3s.yaml")
		if err != nil {
			return err
		}
		host := cfg.Spoke.TailscaleIP
		if host == "" {
			host = cfg.Spoke.EffectiveHost()
		}
		rewritten := strings.ReplaceAll(raw, "127.0.0.1", host)
		outPath := filepath.Join(filepath.Dir(config.ResolvePath(flagConfig)), "spoke.kubeconfig")
		if err := os.MkdirAll(filepath.Dir(outPath), 0o700); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(filepath.Dir(outPath), ".spoke-kubeconfig-*")
		if err != nil {
			return err
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return err
		}
		if _, err := tmp.WriteString(rewritten); err != nil {
			_ = tmp.Close()
			return err
		}
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			return err
		}
		if err := tmp.Close(); err != nil {
			return err
		}
		if err := os.Rename(tmpName, outPath); err != nil {
			return err
		}
		fmt.Printf("Saved Spoke kubeconfig to %s (server=%s)\n", outPath, host)
		return nil
	},
}

var tunnelCmd = &cobra.Command{
	Use:   "tunnel",
	Short: "Open loopback SSH tunnels to private Hub & Spoke dashboards",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, cfg, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		return tunnel.Run(ctx, client, cfg, flagTarget, os.Stdout)
	},
}

var repoCmd = &cobra.Command{
	Use:   "repo",
	Short: "Repository governance operations",
}

var repoHardenCmd = &cobra.Command{
	Use:   "harden <owner/repo>",
	Short: "Enforce branch protection and required checks on Forgejo or GitHub",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		parts := strings.SplitN(args[0], "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return fmt.Errorf("expected <owner>/<repo>, got %q", args[0])
		}
		tok := strings.TrimSpace(flagForgeToken)
		if tok == "" {
			if flagForgeProv == "github" {
				tok = strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
			} else {
				tok = strings.TrimSpace(os.Getenv("AITOWN_FORGEJO_TOKEN"))
			}
		}
		ctx, cancel := signalContext()
		defer cancel()
		res, err := repoharden.Harden(ctx, repoharden.Options{
			Provider:       flagForgeProv,
			BaseURL:        flagForgeURL,
			Token:          tok,
			Owner:          parts[0],
			Repo:           parts[1],
			Branch:         flagBranch,
			RequiredChecks: flagChecks,

			ApprovalsWhitelistUsers: flagApprovalsUsers,
			ApprovalsWhitelistTeams: flagApprovalsTeams,
			MergeWhitelistUsers:     flagMergeUsers,
			MergeWhitelistTeams:     flagMergeTeams,
			AgentBots:               flagAgentBots,
			RequireSignedCommits:    flagSignedCommits,
			RequireCodeOwnerReviews: flagCodeOwners,
			RequireLinearHistory:    flagLinearHistory,
		})
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(res)
		}
		fmt.Printf("Hardened %s (%s branch %s): %s\n", res.Repo, res.Provider, res.Branch, res.Status)
		if len(res.Applied) > 0 {
			fmt.Printf("  enforced: %s\n", strings.Join(res.Applied, ", "))
		}
		for _, w := range res.Warnings {
			fmt.Printf("  warning: %s\n", w)
		}
		return nil
	},
}

var factoryCmd = &cobra.Command{
	Use:   "factory",
	Short: "Apply and verify the managed Software Factory profiles and governance plugins",
}

var factorySyncCmd = &cobra.Command{
	Use:   "sync",
	Short: "Apply managed Hermes factory profiles and governance plugins locally",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := signalContext()
		defer cancel()
		out, err := factorycli.RunInstaller(ctx, resolveRepoDir(), "apply", args...)
		if err != nil {
			return err
		}
		fmt.Print(out)
		return nil
	},
}

var factoryVerifyCmd = &cobra.Command{
	Use:   "verify",
	Short: "Check Hermes factory profiles for configuration drift",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := signalContext()
		defer cancel()
		out, err := factorycli.RunInstaller(ctx, resolveRepoDir(), "check", args...)
		if err != nil {
			return err
		}
		fmt.Print(out)
		return nil
	},
}

var gitopsCmd = &cobra.Command{
	Use:   "gitops",
	Short: "Render private GitOps overlays and Headscale configurations without committing personal domains",
}

var gitopsRenderCmd = &cobra.Command{
	Use:   "render",
	Short: "Render spoke/policies and spoke/clusters/main into --out with custom domains and GitOps URL",
	RunE: func(cmd *cobra.Command, args []string) error {
		rep, err := provision.RenderSpokeGitOps(provision.GitOpsRenderOptions{
			RepoDir:        resolveRepoDir(),
			OutDir:         config.ExpandTilde(flagOutDir),
			Domain:         flagDomain,
			InternalDomain: flagInternalDomain,
			RepoURL:        flagRenderRepoURL,
			TargetRevision: flagRenderBranch,
		})
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(rep)
		}
		fmt.Printf("Rendered %d Spoke GitOps files into %s (domain=%s, internal_domain=%s)\n",
			len(rep.FilesWritten), rep.OutDir, rep.Domain, rep.InternalDomain)
		return nil
	},
}

var gitopsRenderHeadscaleCmd = &cobra.Command{
	Use:   "render-headscale",
	Short: "Render hub/headscale/config.yaml from config.yaml.tmpl and hub/.env",
	RunE: func(cmd *cobra.Command, args []string) error {
		dest, err := provision.RenderHubHeadscaleConfig(resolveRepoDir())
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(map[string]any{"status": "rendered", "path": dest})
		}
		fmt.Printf("Rendered Headscale config at %s\n", dest)
		return nil
	},
}

var skillsCmd = &cobra.Command{
	Use:   "skills",
	Short: "Inspect or export embedded AI Town operator skills",
}

var skillsInstallCmd = &cobra.Command{
	Use:   "install [dest-dir]",
	Short: "Install embedded skills into local ~/.hermes/skills or target directory",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		dest := "~/.hermes/skills"
		if len(args) > 0 {
			dest = args[0]
		}
		installed, err := agents.InstallSkills(skills.FS, config.ExpandTilde(dest))
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(map[string]any{"dest": config.ExpandTilde(dest), "installed": installed})
		}
		fmt.Printf("Installed %d skill files into %s\n", len(installed), config.ExpandTilde(dest))
		return nil
	},
}

func init() {
	rootCmd.PersistentFlags().StringVar(&flagConfig, "config", "", "Path to aitown config.yaml (overrides $AITOWN_CONFIG)")
	rootCmd.PersistentFlags().BoolVar(&flagJSON, "json", false, "Emit structured JSON output")
	rootCmd.PersistentFlags().StringVar(&flagRepoDir, "repo", "", "Repository root directory (defaults to CWD)")

	hostInitCmd.Flags().StringVar(&flagTarget, "target", "hub", "Target node: hub | spoke")
	hostInitCmd.Flags().StringVar(&flagAdminUser, "admin-user", "ops", "Non-root sudo username to create")
	hostInitCmd.Flags().StringVar(&flagPubKeyFile, "pubkey", "", "SSH public key path")
	hostInitCmd.Flags().BoolVar(&flagDryRun, "dry-run", false, "Print generated bootstrap script without executing")

	hostKeyTrustCmd.Flags().StringVar(&flagHost, "host", "", "Remote hostname or IP")
	hostKeyTrustCmd.Flags().IntVar(&flagPort, "port", 22, "Remote SSH port")
	hostKeyTrustCmd.Flags().StringVar(&flagFingerprint, "fingerprint", "", "Expected out-of-band SHA256:... fingerprint")

	setupCmd.Flags().StringVar(&flagRole, "role", "", "Node role: hub | spoke")
	setupCmd.Flags().StringVar(&flagSetupAdminUser, "admin-user", "", "Override Ansible admin_user during setup")
	setupCmd.Flags().StringVar(&flagGitOpsRepo, "gitops-repo", "", "Override Argo CD root repoURL (spoke setup)")
	setupCmd.Flags().StringVar(&flagGitOpsBranch, "gitops-branch", "", "Override Argo CD root targetRevision (spoke setup)")
	setupCmd.Flags().BoolVar(&flagDryRun, "dry-run", false, "Compute deterministic SHA-256 setup plan without mutating host")
	setupCmd.Flags().StringVar(&flagApprovePlan, "approve-plan", "", "Expected SHA-256 plan approval hash")

	provisionCmd.Flags().StringVar(&flagTarget, "target", "all", "Provision target: hub | spoke | all")
	provisionCmd.Flags().StringVar(&flagProvisionRepo, "remote-repo", config.RemoteRepoDir, "Repository path on remote Hub/Spoke VPS (its hub/ must be where secrets apply writes)")
	provisionCmd.Flags().StringVar(&flagGitOpsRepo, "gitops-repo", "", "Override Argo CD root repoURL on Spoke")
	provisionCmd.Flags().StringVar(&flagGitOpsBranch, "gitops-branch", "", "Override Argo CD root targetRevision on Spoke")
	provisionCmd.Flags().BoolVar(&flagDryRun, "dry-run", false, "Plan workstation -> Hub/Spoke provisioning without mutating")
	provisionCmd.Flags().StringVar(&flagApprovePlan, "approve-plan", "", "Expected SHA-256 plan approval hash")

	gitopsRenderCmd.Flags().StringVar(&flagDomain, "domain", "", "Primary public domain (required)")
	gitopsRenderCmd.Flags().StringVar(&flagInternalDomain, "internal-domain", "", "Private Tailnet domain (defaults to internal.<domain>)")
	gitopsRenderCmd.Flags().StringVar(&flagOutDir, "out", "", "Destination output directory outside source repo (required)")
	gitopsRenderCmd.Flags().StringVar(&flagRenderRepoURL, "repo-url", "", "Private GitOps repository URL for root-application.yaml")
	gitopsRenderCmd.Flags().StringVar(&flagRenderBranch, "branch", "main", "Target revision branch for root-application.yaml")
	_ = gitopsRenderCmd.MarkFlagRequired("domain")
	_ = gitopsRenderCmd.MarkFlagRequired("out")

	secretsImportCmd.Flags().StringVar(&flagSourceFile, "source", "", "Plaintext source file to encrypt")
	secretsImportCmd.Flags().StringVar(&flagAgeRecip, "age", "", "Age public recipient (defaults to $SOPS_AGE_RECIPIENTS)")
	_ = secretsImportCmd.MarkFlagRequired("source")

	secretsApplyCmd.Flags().StringVar(&flagTarget, "target", "all", "Apply target: hub | spoke | all")
	secretsApplyCmd.Flags().BoolVar(&flagDryRun, "dry-run", false, "Verify local decryption without streaming over SSH")

	securityAuditCmd.Flags().BoolVar(&flagStatic, "static", false, "Run local repository static security invariants only")
	securityAuditCmd.Flags().BoolVar(&flagProveWorker, "prove-worker", false, "Launch and verify a disposable gVisor worker when idle")
	securityAuditCmd.MarkFlagsMutuallyExclusive("prove-worker", "static")

	securityLockdownSSHCmd.Flags().StringVar(&flagLockdownTarget, "target", "all", "Target node: hub | spoke | all")
	securityLockdownSSHCmd.Flags().BoolVar(&flagLockdownDryRun, "dry-run", false, "Preview Tailnet-only SSH lockdown commands without applying")
	securityLockdownSSHCmd.Flags().StringVar(&flagApprovePlan, "approve-plan", "", "Separate SHA-256 approval from the verified SSH lockdown preview")
	securityLockdownSSHCmd.MarkFlagsMutuallyExclusive("dry-run", "approve-plan")

	smokeCmd.Flags().StringVar(&flagTarget, "target", "all", "Target: hub | spoke | all")
	statusCmd.Flags().StringVar(&flagTarget, "target", "all", "Target: hub | spoke | all")
	statusCmd.Flags().BoolVar(&flagStrict, "strict", false, "Exit non-zero when a critical check is degraded (for scripts and CI)")
	statusCmd.Flags().BoolVar(&flagWatch, "watch", false, "Continuously refresh status output")
	statusCmd.Flags().DurationVar(&flagInterval, "interval", 5*time.Second, "Refresh interval for --watch")

	sshCmd.Flags().StringVar(&flagTarget, "target", "hub", "SSH target: hub | spoke")
	tunnelCmd.Flags().StringVar(&flagTarget, "target", "all", "Tunnel target: hub | spoke | all")

	repoHardenCmd.Flags().StringVar(&flagForgeProv, "provider", "forgejo", "Forge provider: forgejo | github")
	repoHardenCmd.Flags().StringVar(&flagForgeURL, "url", "", "Forge API base URL (required for forgejo)")
	repoHardenCmd.Flags().StringVar(&flagForgeToken, "token", "", "Forge API token (or $AITOWN_FORGEJO_TOKEN / $GITHUB_TOKEN)")
	repoHardenCmd.Flags().StringVar(&flagBranch, "branch", "main", "Protected branch name")
	repoHardenCmd.Flags().StringSliceVar(&flagChecks, "checks", nil, "Required CI status check contexts (default: the mandatory security workflow: forgejo ci/woodpecker/pr/security, github security)")
	repoHardenCmd.Flags().StringSliceVar(&flagApprovalsUsers, "approvals-whitelist-users", nil, "Forgejo: only these users' approvals count (enable_approvals_whitelist); never list agent bots")
	repoHardenCmd.Flags().StringSliceVar(&flagApprovalsTeams, "approvals-whitelist-teams", nil, "Forgejo: only these teams' approvals count")
	repoHardenCmd.Flags().StringSliceVar(&flagMergeUsers, "merge-whitelist-users", nil, "Forgejo: only these users may merge (enable_merge_whitelist); never list agent bots")
	repoHardenCmd.Flags().StringSliceVar(&flagMergeTeams, "merge-whitelist-teams", nil, "Forgejo: only these teams may merge")
	repoHardenCmd.Flags().StringSliceVar(&flagAgentBots, "agent-bots", nil, "Agent bot accounts (lead/engineer/reviewer); harden refuses to whitelist them")
	repoHardenCmd.Flags().BoolVar(&flagSignedCommits, "require-signed-commits", false, "Require signed commits (Forgejo require_signed_commits, GitHub required_signatures); opt-in")
	repoHardenCmd.Flags().BoolVar(&flagCodeOwners, "require-code-owner-reviews", false, "GitHub: require code owner reviews (CODEOWNERS); opt-in")
	repoHardenCmd.Flags().BoolVar(&flagLinearHistory, "require-linear-history", false, "GitHub: require linear history; opt-in")

	hostSyncCmd.Flags().StringVar(&flagSyncTarget, "target", "all", "Target: hub | spoke | all")
	hostSyncCmd.Flags().StringVar(&flagSyncRef, "ref", "HEAD", "Git ref whose committed tree is shipped")
	hostSyncCmd.Flags().StringVar(&flagSyncRemoteDir, "remote-dir", config.RemoteRepoDir, "Repository directory on the VPS (must match provision --remote-repo)")
	hostSyncCmd.Flags().BoolVar(&flagDryRun, "dry-run", false, "Build the archive and print the plan without connecting")
	tailnetJoinCmd.Flags().StringVar(&flagTailnetTarget, "target", "", "Node to enroll: hub | spoke | workstation")
	tailnetJoinCmd.Flags().StringVar(&flagTailnetExpiry, "expiration", "15m", "Pre-auth key lifetime (single use)")
	tailnetJoinCmd.Flags().BoolVar(&flagTailnetDryRun, "dry-run", false, "Print the commands without creating a key")
	tailnetCmd.AddCommand(tailnetJoinCmd)

	provisionCmd.AddCommand(hostInitCmd, hostSyncCmd)
	hostKeyCmd.AddCommand(hostKeyTrustCmd)
	secretsCmd.AddCommand(secretsListCmd, secretsImportCmd, secretsApplyCmd)
	securityCmd.AddCommand(securityAuditCmd, securityLockdownSSHCmd)
	repoCmd.AddCommand(repoHardenCmd)
	factoryCmd.AddCommand(factorySyncCmd, factoryVerifyCmd)
	gitopsCmd.AddCommand(gitopsRenderCmd, gitopsRenderHeadscaleCmd)
	skillsCmd.AddCommand(capabilitiesCmd, skillsInstallCmd)
	registerReleaseCommands()
	configureCmd.AddCommand(configCmd, providerCmd, hostKeyCmd, tailnetCmd, secretsCmd, housekeeperCommand())

	rootCmd.AddGroup(
		&cobra.Group{ID: groupSetup, Title: "Set up (start here):"},
		&cobra.Group{ID: groupDeploy, Title: "Deploy to the VPS:"},
		&cobra.Group{ID: groupVerify, Title: "Check and verify:"},
		&cobra.Group{ID: groupAccess, Title: "Reach the nodes:"},
		&cobra.Group{ID: groupFactory, Title: "Software Factory, GitOps and repositories:"},
		&cobra.Group{ID: groupTools, Title: "Tools:"},
	)
	rootCmd.SetHelpCommandGroupID(groupTools)
	rootCmd.SetCompletionCommandGroupID(groupTools)
	for group, cmds := range map[string][]*cobra.Command{
		groupSetup:   {configureCmd},
		groupDeploy:  {provisionCmd, setupCmd},
		groupVerify:  {statusCmd, preflightCmd, smokeCmd, securityCmd},
		groupAccess:  {sshCmd, tunnelCmd, kubeconfigCmd},
		groupFactory: {factoryCmd, gitopsCmd, repoCmd, housekeeperOpsCommand()},
		groupTools:   {skillsCmd},
	} {
		for _, c := range cmds {
			c.GroupID = group
			rootCmd.AddCommand(c)
		}
	}
}

// Help groups of the top-level commands. Every top-level command belongs to exactly one, and none is hidden.
const (
	groupSetup   = "setup"
	groupDeploy  = "deploy"
	groupVerify  = "verify"
	groupAccess  = "access"
	groupFactory = "factory"
	groupTools   = "tools"
)

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
