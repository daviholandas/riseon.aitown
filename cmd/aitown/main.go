// Command aitown orchestrates the AI Town Dual-VPS Bright & Handover platform from the workstation.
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

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/provision"
	"github.com/daviholandas/riseon.aitown/internal/readiness"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

var (
	flagConfig          string
	flagJSON            bool
	flagRepoDir         string
	flagTarget          string
	flagProvisionTarget string
	flagSecretsTarget   string
	flagStatusTarget    string
	flagInitTarget      string
	flagRole            string
	flagDryRun          bool
	flagApprovePlan     string
	flagStrict          bool
	flagWatch           bool
	flagInterval        time.Duration
	flagAdminUser       string
	flagPubKeyFile      string
	flagHost            string
	flagPort            int
	flagFingerprint     string
	flagSourceFile      string
	flagAgeRecip        string
	flagProvisionRepo   string
	flagSetupAdminUser  string
)

var rootCmd = &cobra.Command{
	Use:          "aitown",
	Short:        "Operate the AI Town factory infrastructure",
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

var preflightCmd = &cobra.Command{
	Use:   "preflight",
	Short: "Validate workstation tools, SSH key permissions, and Bright/Handover configuration",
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
		if flagInitTarget != "bright" && flagInitTarget != "handover" {
			return fmt.Errorf("--target must be bright or handover")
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
			Target: sshx.Target(flagInitTarget),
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
				node, name := nodeConfig(c, flagInitTarget)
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
			return printJSON(map[string]any{"target": flagInitTarget, "dry_run": flagDryRun, "output": out, "config_updated": updated})
		}
		fmt.Println(out)
		for _, key := range updated {
			fmt.Printf("config: %s is now %s\n", key, flagAdminUser)
		}
		if updateErr != nil {
			fmt.Fprintf(os.Stderr, "warning: the node is ready but the config was not updated (%v): run `aitown provision config set %s.ssh_user=%s`\n", updateErr, flagInitTarget, flagAdminUser)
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
	Short: "Ship the committed tree to the Bright",
	RunE: func(cmd *cobra.Command, args []string) error {
		if flagSyncTarget != "bright" {
			return fmt.Errorf("invalid sync target %q (allowed: bright)", flagSyncTarget)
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
			Targets:   []sshx.Target{sshx.TargetBright},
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
	Short: "Manage Headscale tailnet membership of the Bright, the Handover and the workstation",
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
		if res.Status == "joined" && (res.Target == "bright" || res.Target == "handover") {
			// `tailnet switch` needs the node's tailnet address; record it so nobody types it.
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
			fmt.Fprintf(os.Stderr, "warning: the node joined but the config was not updated (%v): run `aitown provision config set %s.tailscale_ip=%s`\n", updateErr, res.Target, res.TailnetIP)
		}
		switch res.Target {
		case "bright":
			fmt.Printf("Next: set BRIGHT_TAILNET_IP=%s in the bright-core profile.\n", res.TailnetIP)
		case "handover":
			fmt.Printf("Next: set HANDOVER_TAILNET_IP=%s in the bright-core profile.\n", res.TailnetIP)
		case "workstation":
			fmt.Println("Next, once the Bright and the Handover have joined too: aitown provision tailnet switch")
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
		if flagJSON {
			return printJSON(map[string]any{"host": flagHost, "fingerprint": flagFingerprint, "known_hosts": config.ExpandTilde(kh), "status": "trusted"})
		}
		fmt.Printf("Trusted host key %s (%s) in %s\n", flagHost, flagFingerprint, config.ExpandTilde(kh))
		return nil
	},
}

var setupCmd = &cobra.Command{
	Use:   "setup",
	Short: "Converge the local Bright with deterministic SHA-256 plan approval",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := signalContext()
		defer cancel()
		rep, err := provision.ApplySetup(ctx, provision.SetupOptions{
			Role:        flagRole,
			RepoDir:     resolveRepoDir(),
			AdminUser:   flagSetupAdminUser,
			DryRun:      flagDryRun,
			ApprovePlan: flagApprovePlan,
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
	Short: "Provision the Bright over SSH: init (first login), sync (ship the repo), then the approved plan",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, cfg, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		rep, err := provision.Run(ctx, provision.ProvisionOptions{
			Target:        flagProvisionTarget,
			RepoDir:       resolveRepoDir(),
			RemoteRepoDir: flagProvisionRepo,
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
		for _, target := range []string{"bright", "handover"} {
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
	Short: "List Bright SOPS+age secret profiles",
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
	Short: "Stream decrypted secrets over SSH to the Bright without uploading the age key",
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
		res, err := secrets.Apply(ctx, nil, client, flagSecretsTarget, resolveRepoDir(), flagDryRun)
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

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show Bright and handover VPS health (supports --watch and --json)",
	RunE: func(cmd *cobra.Command, args []string) error {
		if flagStatusTarget != "bright" && flagStatusTarget != "handover" && flagStatusTarget != "all" {
			return fmt.Errorf("invalid status target %q", flagStatusTarget)
		}
		client, _, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		if flagWatch {
			return readiness.Watch(ctx, client, flagStatusTarget, flagInterval, os.Stdout, nil)
		}
		rep := readiness.Smoke(ctx, client, flagStatusTarget)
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
	Short: "Open SSH session or run a command on Bright (--target bright) or Handover (--target handover)",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, _, err := loadClient()
		if err != nil {
			return err
		}
		if flagTarget != "bright" && flagTarget != "handover" {
			return fmt.Errorf("invalid SSH target %q", flagTarget)
		}
		ctx, cancel := signalContext()
		defer cancel()
		if len(args) == 0 {
			return client.ExecInteractive(ctx, sshx.Target(flagTarget), "")
		}
		return client.RunStream(ctx, sshx.Target(flagTarget), os.Stdout, os.Stderr, strings.Join(args, " "))
	},
}

func init() {
	rootCmd.PersistentFlags().StringVar(&flagConfig, "config", "", "Path to aitown config.yaml (overrides $AITOWN_CONFIG)")
	rootCmd.PersistentFlags().BoolVar(&flagJSON, "json", false, "Emit structured JSON output")
	rootCmd.PersistentFlags().StringVar(&flagRepoDir, "repo", "", "Repository root directory (defaults to CWD)")

	hostInitCmd.Flags().StringVar(&flagInitTarget, "target", "bright", "Target node: bright | handover")
	hostInitCmd.Flags().StringVar(&flagAdminUser, "admin-user", "ops", "Non-root sudo username to create")
	hostInitCmd.Flags().StringVar(&flagPubKeyFile, "pubkey", "", "SSH public key path")
	hostInitCmd.Flags().BoolVar(&flagDryRun, "dry-run", false, "Print generated bootstrap script without executing")

	hostKeyTrustCmd.Flags().StringVar(&flagHost, "host", "", "Remote hostname or IP")
	hostKeyTrustCmd.Flags().IntVar(&flagPort, "port", 22, "Remote SSH port")
	hostKeyTrustCmd.Flags().StringVar(&flagFingerprint, "fingerprint", "", "Expected out-of-band SHA256:... fingerprint")

	setupCmd.Flags().StringVar(&flagRole, "role", "bright", "Node role: bright")
	setupCmd.Flags().StringVar(&flagSetupAdminUser, "admin-user", "", "Override Ansible admin_user during setup")
	setupCmd.Flags().BoolVar(&flagDryRun, "dry-run", false, "Compute deterministic SHA-256 setup plan without mutating host")
	setupCmd.Flags().StringVar(&flagApprovePlan, "approve-plan", "", "Expected SHA-256 plan approval hash")

	provisionCmd.Flags().StringVar(&flagProvisionTarget, "target", "bright", "Provision target: bright")
	provisionCmd.Flags().StringVar(&flagProvisionRepo, "remote-repo", config.RemoteRepoDir, "Repository path on the Bright (its nodes/bright/ must be where secrets apply writes)")
	provisionCmd.Flags().BoolVar(&flagDryRun, "dry-run", false, "Plan workstation -> Bright provisioning without mutating")
	provisionCmd.Flags().StringVar(&flagApprovePlan, "approve-plan", "", "Expected SHA-256 plan approval hash")

	secretsImportCmd.Flags().StringVar(&flagSourceFile, "source", "", "Plaintext source file to encrypt")
	secretsImportCmd.Flags().StringVar(&flagAgeRecip, "age", "", "Age public recipient (defaults to $SOPS_AGE_RECIPIENTS)")
	_ = secretsImportCmd.MarkFlagRequired("source")

	secretsApplyCmd.Flags().StringVar(&flagSecretsTarget, "target", "bright", "Apply target: bright")
	secretsApplyCmd.Flags().BoolVar(&flagDryRun, "dry-run", false, "Verify local decryption without streaming over SSH")

	statusCmd.Flags().StringVar(&flagStatusTarget, "target", "all", "Target: bright | handover | all")
	statusCmd.Flags().BoolVar(&flagStrict, "strict", false, "Exit non-zero when a critical check is degraded (for scripts and CI)")
	statusCmd.Flags().BoolVar(&flagWatch, "watch", false, "Continuously refresh status output")
	statusCmd.Flags().DurationVar(&flagInterval, "interval", 5*time.Second, "Refresh interval for --watch")

	sshCmd.Flags().StringVar(&flagTarget, "target", "bright", "SSH target: bright | handover")
	hostSyncCmd.Flags().StringVar(&flagSyncTarget, "target", "bright", "Sync target: bright")
	hostSyncCmd.Flags().StringVar(&flagSyncRef, "ref", "HEAD", "Git ref whose committed tree is shipped")
	hostSyncCmd.Flags().StringVar(&flagSyncRemoteDir, "remote-dir", config.RemoteRepoDir, "Repository directory on the VPS (must match provision --remote-repo)")
	hostSyncCmd.Flags().BoolVar(&flagDryRun, "dry-run", false, "Build the archive and print the plan without connecting")
	tailnetJoinCmd.Flags().StringVar(&flagTailnetTarget, "target", "", "Node to enroll: bright | handover | workstation")
	tailnetJoinCmd.Flags().StringVar(&flagTailnetExpiry, "expiration", "15m", "Pre-auth key lifetime (single use)")
	tailnetJoinCmd.Flags().BoolVar(&flagTailnetDryRun, "dry-run", false, "Print the commands without creating a key")
	tailnetCmd.AddCommand(tailnetJoinCmd)

	hostKeyCmd.AddCommand(hostKeyTrustCmd)
	provisionCmd.AddCommand(hostInitCmd, hostSyncCmd, configCmd, hostKeyCmd, tailnetCmd, preflightCmd)
	secretsCmd.AddCommand(secretsListCmd, secretsImportCmd, secretsApplyCmd)
	rootCmd.AddCommand(provisionCmd, setupCmd, secretsCmd, statusCmd, sshCmd)
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
