package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/daviholandas/riseon.aitown/internal/nodeinstall"
)

var (
	nodeConfigDir         string
	nodeBrightConfigDir   string
	nodeRestore           bool
	nodeConfirmRestore    string
	nodeRev               string
	nodeAllowDowngrade    bool
	nodeAllowCheckoutDiff bool
	nodeSkipImageResolve  bool
	nodeSkipDNSCheck      bool
	nodeSkipBackupCheck   bool
	nodeAcceptHostKey     string
	nodeKnownHosts        string
	nodeSSHKey            string
	nodeNonInteractive    bool
	nodeSiblingDir        string

	// Test seams.
	runInstallBright   = nodeinstall.InstallBright
	runInstallHandover = nodeinstall.InstallHandover
	runSetupSecrets    = nodeinstall.SetupSecrets
)

var nodeCmd = &cobra.Command{
	Use:   "node",
	Short: "Install, update and prepare secrets for bright and handover servers",
}

func resolveNodeConfigDir(server, override string) (string, error) {
	if strings.TrimSpace(override) != "" {
		return override, nil
	}
	return nodeinstall.DefaultConfigDir(server)
}

func resolveSiblingConfigDir(server, override string) string {
	if strings.TrimSpace(override) != "" {
		return override
	}
	other := nodeinstall.ServerHandover
	if server == nodeinstall.ServerHandover {
		other = nodeinstall.ServerBright
	}
	d, err := nodeinstall.DefaultConfigDir(other)
	if err != nil {
		return ""
	}
	return d
}

func isStdinTerminal() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

var nodeInstallCmd = &cobra.Command{
	Use:   "install <bright|handover>",
	Short: "Install or update a server from zero with one command (new by default, --restore for backup)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		server := args[0]
		if err := nodeinstall.ValidateServerName(server); err != nil {
			return err
		}
		cfgDir, err := resolveNodeConfigDir(server, nodeConfigDir)
		if err != nil {
			return err
		}
		brightDir := nodeBrightConfigDir
		if brightDir == "" && server == nodeinstall.ServerHandover {
			brightDir = resolveSiblingConfigDir(server, "")
		}
		knownHosts := nodeKnownHosts
		if knownHosts == "" {
			if home, err := os.UserHomeDir(); err == nil {
				knownHosts = filepath.Join(home, ".ssh", "known_hosts")
			}
		}
		nonInteractive := nodeNonInteractive || !isStdinTerminal()
		ctx, cancel := signalContext()
		defer cancel()

		opts := nodeinstall.InstallOptions{
			Server:                server,
			ConfigDir:             cfgDir,
			BrightDir:             brightDir,
			RepoDir:               resolveRepoDir(),
			Restore:               nodeRestore,
			ConfirmRestore:        nodeConfirmRestore,
			RevFlag:               nodeRev,
			AllowDowngrade:        nodeAllowDowngrade,
			AllowCheckoutMismatch: nodeAllowCheckoutDiff,
			SkipImageResolve:      nodeSkipImageResolve,
			SkipDNSCheck:          nodeSkipDNSCheck,
			SkipBackupCheck:       nodeSkipBackupCheck,
			AcceptHostKey:         nodeAcceptHostKey,
			KnownHostsPath:        knownHosts,
			SSHKeyPath:            nodeSSHKey,
			NonInteractive:        nonInteractive,
			In:                    os.Stdin,
			Out:                   cmd.OutOrStdout(),
		}

		var res *nodeinstall.InstallResult
		if server == nodeinstall.ServerBright {
			res, err = runInstallBright(ctx, opts)
		} else {
			res, err = runInstallHandover(ctx, opts)
		}
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(res)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "\n==> %s (%s) completed in %s (tailnet IP: %s)\n",
			res.Server, res.Mode, res.Duration.Round(1e9), res.TailnetIP)
		if len(res.ManualSteps) > 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "\nRemaining manual steps (human only):")
			for _, step := range res.ManualSteps {
				fmt.Fprintf(cmd.OutOrStdout(), "  - %s\n", step)
			}
		}
		return nil
	},
}

var nodeSecretsCmd = &cobra.Command{
	Use:   "secrets <bright|handover>",
	Short: "Prompt without echo for missing human secrets, generate random ones, and write secrets.enc.yml",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		server := args[0]
		if err := nodeinstall.ValidateServerName(server); err != nil {
			return err
		}
		cfgDir, err := resolveNodeConfigDir(server, nodeConfigDir)
		if err != nil {
			return err
		}
		sibDir := resolveSiblingConfigDir(server, nodeSiblingDir)
		ctx, cancel := signalContext()
		defer cancel()
		res, err := runSetupSecrets(ctx, nodeinstall.SecretsOptions{
			Server:         server,
			ConfigDir:      cfgDir,
			SiblingDir:     sibDir,
			NonInteractive: nodeNonInteractive,
			In:             os.Stdin,
			Out:            cmd.OutOrStdout(),
		})
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(res)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Encrypted secrets written to %s\n", res.Path)
		if len(res.Generated) > 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "  Generated: %s\n", strings.Join(res.Generated, ", "))
		}
		if len(res.ReusedFromSibling) > 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "  Reused from other server: %s\n", strings.Join(res.ReusedFromSibling, ", "))
		}
		if len(res.Prompted) > 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "  Entered: %s\n", strings.Join(res.Prompted, ", "))
		}
		if len(res.Kept) > 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "  Kept existing: %s\n", strings.Join(res.Kept, ", "))
		}
		if res.NodeAgePublicKey != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "  Node age public key (add as recipient in deploy repo): %s\n", res.NodeAgePublicKey)
		}
		return nil
	},
}

func init() {
	nodeInstallCmd.Flags().StringVar(&nodeConfigDir, "config-dir", "", "Directory holding inventory.yml and secrets.enc.yml (default ~/.config/aitown/<server>)")
	nodeInstallCmd.Flags().StringVar(&nodeBrightConfigDir, "bright-config-dir", "", "Bright config directory (for handover to update handover_tailnet_ip and converge records)")
	nodeInstallCmd.Flags().BoolVar(&nodeRestore, "restore", false, "Bright only: restore latest daily restic backup instead of starting empty")
	nodeInstallCmd.Flags().StringVar(&nodeConfirmRestore, "confirm-restore", "", "Non-interactive confirmation for --restore (snapshot ID or 'bright', confirming old server is off)")
	nodeInstallCmd.Flags().StringVar(&nodeRev, "rev", "", "Bright only: image revision ('latest' or full 40-hex commit SHA)")
	nodeInstallCmd.Flags().BoolVar(&nodeAllowDowngrade, "allow-downgrade", false, "Bright only: allow downgrading to an older image revision")
	nodeInstallCmd.Flags().BoolVar(&nodeAllowCheckoutDiff, "allow-checkout-mismatch", false, "Bright only: allow a new install when checkout HEAD differs from the image revision")
	nodeInstallCmd.Flags().BoolVar(&nodeSkipImageResolve, "skip-image-resolve", false, "Bright only: use digests already present in inventory.yml")
	nodeInstallCmd.Flags().BoolVar(&nodeSkipDNSCheck, "skip-dns-check", false, "Skip DNS lookup check for the Headscale hostname")
	nodeInstallCmd.Flags().BoolVar(&nodeSkipBackupCheck, "skip-backup-check", false, "Skip running backup/restore drill during post-install verification")
	nodeInstallCmd.Flags().StringVar(&nodeAcceptHostKey, "accept-host-key", "", "Out-of-band confirmed SSH host key fingerprint (SHA256:...)")
	nodeInstallCmd.Flags().StringVar(&nodeKnownHosts, "known-hosts", "", "Path to SSH known_hosts file (default ~/.ssh/known_hosts)")
	nodeInstallCmd.Flags().StringVar(&nodeSSHKey, "ssh-key", "", "Path to SSH private key file")
	nodeInstallCmd.Flags().BoolVar(&nodeNonInteractive, "non-interactive", false, "Never prompt interactively")

	nodeSecretsCmd.Flags().StringVar(&nodeConfigDir, "config-dir", "", "Directory holding inventory.yml and secrets.enc.yml (default ~/.config/aitown/<server>)")
	nodeSecretsCmd.Flags().StringVar(&nodeSiblingDir, "sibling-config-dir", "", "Other server config directory to reuse shared metrics_token")
	nodeSecretsCmd.Flags().BoolVar(&nodeNonInteractive, "non-interactive", false, "Generate missing random values without prompting")

	nodeCmd.AddCommand(nodeInstallCmd, nodeSecretsCmd)
	rootCmd.AddCommand(nodeCmd)
}
