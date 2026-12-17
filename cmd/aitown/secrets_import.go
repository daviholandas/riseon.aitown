package main

import (
	"errors"
	"io"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/spf13/cobra"
)

func secretsBootstrapImportCommand() *cobra.Command {
	var repos []string
	var tokenStdin bool
	cmd := &cobra.Command{
		Use: "bootstrap-import", Args: cobra.NoArgs,
		Short: "Encrypt a dedicated read-only GitHub source token and exact repository allowlist for agent imports",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !tokenStdin {
				return errors.New("--token-stdin is required; credentials are never accepted as command arguments")
			}
			env, _, err := setupEnv()
			if err != nil {
				return err
			}
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 513))
			if err != nil || len(raw) > 512 {
				return errors.New("invalid GitHub source credential input")
			}
			ctx, cancel := signalContext()
			defer cancel()
			names, err := secrets.BootstrapImport(ctx, nil, env.RepoRoot, repos, strings.TrimSpace(string(raw)))
			if err != nil {
				return err
			}
			result := map[string]any{"status": "encrypted", "profile": "hub-credential-gateway", "github_repositories": names, "migration_performed": false}
			if flagJSON {
				return printJSON(result)
			}
			cmd.Println("Private GitHub import credentials encrypted. Apply the Hub profile and recreate the matching gateway/Hermes containers. No migration was performed.")
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&repos, "github-repo", nil, "Allowed private GitHub owner/repository (repeatable; exact names only)")
	cmd.Flags().BoolVar(&tokenStdin, "token-stdin", false, "Read the dedicated GitHub Contents:read token from stdin")
	return cmd
}
