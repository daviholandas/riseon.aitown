package main

import (
	"errors"
	"io"

	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/spf13/cobra"
)

func secretsBootstrapImportCommand() *cobra.Command {
	var repos []string
	var appID, installationID string
	var keyStdin, obsoleteTokenStdin bool
	cmd := &cobra.Command{
		Use: "bootstrap-import", Args: cobra.NoArgs,
		Short: "Encrypt a dedicated GitHub App (id, installation id, private key) and exact repository allowlist for agent imports",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if obsoleteTokenStdin {
				return errors.New("--token-stdin is obsolete: private imports authenticate as a GitHub App; use --github-app-id, --github-installation-id and --private-key-stdin (no personal-access-token fallback)")
			}
			if !keyStdin {
				return errors.New("--private-key-stdin is required; the GitHub App private key is never accepted as a command argument")
			}
			env, _, err := setupEnv()
			if err != nil {
				return err
			}
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), secrets.MaxGitHubAppKeyBytes+1))
			if err != nil || len(raw) > secrets.MaxGitHubAppKeyBytes {
				return errors.New("invalid GitHub App private key input: read failed or larger than 64 KiB")
			}
			ctx, cancel := signalContext()
			defer cancel()
			res, err := secrets.BootstrapImport(ctx, nil, env.RepoRoot, secrets.ImportBootstrapInput{
				AppID: appID, InstallationID: installationID, Repositories: repos, PrivateKeyPEM: raw,
			})
			if err != nil {
				return err
			}
			result := map[string]any{
				"status": "encrypted", "profile": "hub-credential-gateway", "credential_type": "github_app",
				"github_repositories": res.Repositories, "obsolete_github_token_removed": res.ObsoleteTokenRemoved,
				"migration_performed": false,
			}
			if flagJSON {
				return printJSON(result)
			}
			cmd.Println("Private GitHub App import credentials encrypted. Apply the Hub profile and recreate the matching gateway/Hermes containers. No migration was performed.")
			return nil
		},
	}
	cmd.Flags().StringVar(&appID, "github-app-id", "", "Numeric GitHub App id")
	cmd.Flags().StringVar(&installationID, "github-installation-id", "", "Numeric GitHub App installation id")
	cmd.Flags().StringSliceVar(&repos, "github-repo", nil, "Allowed private GitHub owner/repository (repeatable; exact names only; infrastructure repositories are always denied)")
	cmd.Flags().BoolVar(&keyStdin, "private-key-stdin", false, "Read the GitHub App RSA private key PEM (PKCS#1 or PKCS#8, max 64 KiB) from stdin")
	cmd.Flags().BoolVar(&obsoleteTokenStdin, "token-stdin", false, "Obsolete; always fails (personal access tokens are no longer supported)")
	_ = cmd.Flags().MarkHidden("token-stdin")
	return cmd
}
