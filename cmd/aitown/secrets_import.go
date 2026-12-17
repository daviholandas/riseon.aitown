package main

import (
	"errors"

	"github.com/daviholandas/riseon.aitown/internal/githubintegration"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/spf13/cobra"
)

const hubApplyCommand = "aitown configure secrets apply --target hub"

// importHubApplyReport describes whether the Hub still has to be updated. These commands only encrypt locally: they
// never apply, deploy or restart anything, so a changed profile is always pending until the operator applies it.
func importHubApplyReport(res secrets.ImportBootstrapResult) map[string]any {
	report := map[string]any{"hub_apply_pending": res.Changed}
	if res.Changed {
		report["next_steps"] = []string{hubApplyCommand, "recreate the credential-gateway and hermes containers on the Hub so they load the new profile"}
	} else {
		report["next_steps"] = []string{}
		report["hub_apply_note"] = "the encrypted profile already held these values and was not rewritten; this command cannot see whether an earlier change reached the Hub (use `" + hubApplyCommand + " --dry-run` and the Hub status)"
	}
	return report
}

func secretsBootstrapImportCommand() *cobra.Command {
	var appID, installationID string
	var keyStdin, obsoleteTokenStdin bool
	var obsoleteRepos []string
	cmd := &cobra.Command{
		Use: "bootstrap-import", Args: cobra.NoArgs,
		Short: "Headless: encrypt a dedicated GitHub App (id, installation id, private key from stdin) for agent imports; prefer `configure integrations github`",
		Long: "Headless equivalent of `aitown configure integrations github` for scripts that already know the numeric ids. It never contacts GitHub, so " +
			"it cannot verify the App or the installation; the guided command does. Repository access is authorized by the GitHub App installation " +
			"(selected repositories, Contents: read): no repository list is accepted or stored, and a legacy AITOWN_IMPORT_GITHUB_REPOSITORIES " +
			"allowlist is erased from the encrypted profile.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if obsoleteTokenStdin {
				return errors.New("--token-stdin is obsolete: private imports authenticate as a GitHub App; use --github-app-id, --github-installation-id and --private-key-stdin (no personal-access-token fallback)")
			}
			if len(obsoleteRepos) > 0 {
				return errors.New("--github-repo is obsolete: repository access is now authorized by the GitHub App installation (selected repositories with Contents: read) and no repository list is stored. " +
					"Remove the flag and rerun; the command erases any legacy AITOWN_IMPORT_GITHUB_REPOSITORIES allowlist from the encrypted profile. To change which repositories are importable, edit the App installation on GitHub. " +
					"The guided alternative is `aitown configure integrations github`")
			}
			if !keyStdin {
				return errors.New("--private-key-stdin is required; the GitHub App private key is never accepted as a command argument")
			}
			env, _, err := setupEnv()
			if err != nil {
				return err
			}
			raw, err := githubintegration.ReadBounded(cmd.InOrStdin())
			if err != nil {
				return err
			}
			ctx, cancel := signalContext()
			defer cancel()
			res, err := secrets.BootstrapImport(ctx, nil, env.RepoRoot, secrets.ImportBootstrapInput{
				AppID: appID, InstallationID: installationID, PrivateKeyPEM: raw,
			})
			if err != nil {
				return err
			}
			status := "encrypted"
			if !res.Changed {
				status = "unchanged"
			}
			result := map[string]any{
				"status": status, "profile": secrets.CredentialGatewayProfile, "credential_type": "github_app",
				"changed": res.Changed, "obsolete_github_token_removed": res.ObsoleteTokenRemoved,
				"legacy_repository_allowlist_removed": res.LegacyRepositoriesRemoved, "migration_performed": false,
			}
			for k, v := range importHubApplyReport(res) {
				result[k] = v
			}
			if flagJSON {
				return encodeJSON(cmd, result)
			}
			if res.Changed {
				cmd.Println("Private GitHub App import credentials encrypted. Run `" + hubApplyCommand + "` and recreate the credential-gateway/Hermes containers on the Hub. No migration was performed.")
			} else {
				cmd.Println("Private GitHub App import credentials already up to date; nothing was rewritten. No migration was performed.")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&appID, "github-app-id", "", "Numeric GitHub App id")
	cmd.Flags().StringVar(&installationID, "github-installation-id", "", "Numeric GitHub App installation id")
	cmd.Flags().BoolVar(&keyStdin, "private-key-stdin", false, "Read the GitHub App RSA private key PEM (PKCS#1 or PKCS#8, max 64 KiB) from stdin")
	cmd.Flags().BoolVar(&obsoleteTokenStdin, "token-stdin", false, "Obsolete; always fails (personal access tokens are no longer supported)")
	cmd.Flags().StringSliceVar(&obsoleteRepos, "github-repo", nil, "Obsolete; always fails (the GitHub App installation authorizes repositories)")
	_ = cmd.Flags().MarkHidden("token-stdin")
	_ = cmd.Flags().MarkHidden("github-repo")
	return cmd
}
