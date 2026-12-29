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
	"github.com/daviholandas/riseon.aitown/internal/readiness"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

var (
	flagConfig        string
	flagJSON          bool
	flagRepoDir       string
	flagTarget        string
	flagSecretsTarget string
	flagStatusTarget  string
	flagDryRun        bool
	flagStrict        bool
	flagWatch         bool
	flagInterval      time.Duration
	flagHost          string
	flagPort          int
	flagFingerprint   string
	flagSourceFile    string
	flagAgeRecip      string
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

var tailnetCmd = &cobra.Command{
	Use:   "tailnet",
	Short: "Point the workstation config at the tailnet names",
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
	Short: "Bright image digests for the factory services",
}

var provisionCmd = &cobra.Command{
	Use:   "provision",
	Short: "Workstation settings: config, SSH host keys and tailnet host names",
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

	hostKeyTrustCmd.Flags().StringVar(&flagHost, "host", "", "Remote hostname or IP")
	hostKeyTrustCmd.Flags().IntVar(&flagPort, "port", 22, "Remote SSH port")
	hostKeyTrustCmd.Flags().StringVar(&flagFingerprint, "fingerprint", "", "Expected out-of-band SHA256:... fingerprint")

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

	hostKeyCmd.AddCommand(hostKeyTrustCmd)
	provisionCmd.AddCommand(configCmd, hostKeyCmd, tailnetCmd)
	secretsCmd.AddCommand(secretsListCmd, secretsImportCmd, secretsApplyCmd)
	rootCmd.AddCommand(provisionCmd, setupCmd, secretsCmd, statusCmd, sshCmd)
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
